//go:build linux

package sysnet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// Read-only ethtool ioctls (SIOCETHTOOL). None of these need CAP_NET_ADMIN.
const (
	siocEthtool      = 0x8946
	ethtoolGSet      = 0x00000001 // legacy ETHTOOL_GSET, still served by all drivers
	ethtoolGDrvInfo  = 0x00000003
	ethtoolGPermAddr = 0x00000020
)

type ifreq struct {
	name [16]byte
	data unsafe.Pointer
	_    [24]byte // pad to at least sizeof(struct ifreq)
}

type ethtoolDrvInfo struct {
	cmd                                                    uint32
	driver, version, fwVersion, busInfo, eromVersion       [32]byte
	reserved2                                              [12]byte
	nPrivFlags, nStats, testinfoLen, eedumpLen, regdumpLen uint32
}

type ethtoolPermAddr struct {
	cmd, size uint32
	data      [32]byte // MAX_ADDR_LEN
}

type ethtoolCmd struct {
	cmd, supported, advertising                                 uint32
	speed                                                       uint16
	duplex, port, phyAddress, transceiver, autoneg, mdioSupport uint8
	maxtxpkt, maxrxpkt                                          uint32
	speedHi                                                     uint16
	mdix, mdixCtrl                                              uint8
	lpAdvertising                                               uint32
	reserved                                                    [2]uint32
}

type ethtoolInfo struct {
	driver, version, firmware, permAddr, port, autoneg string
}

var portNames = map[uint8]string{
	0x00: "tp", 0x01: "aui", 0x02: "bnc", 0x03: "mii", 0x04: "fibre", 0x05: "da", 0xef: "none", 0xff: "other",
}

func queryEthtool(name string) ethtoolInfo {
	var r ethtoolInfo
	if len(name) > 15 {
		return r
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return r
	}
	defer syscall.Close(fd)

	di := ethtoolDrvInfo{cmd: ethtoolGDrvInfo}
	if ioctlEthtool(fd, name, unsafe.Pointer(&di)) == nil {
		r.driver = cstr(di.driver[:])
		r.version = cstr(di.version[:])
		r.firmware = cstr(di.fwVersion[:])
		if r.firmware == "N/A" {
			r.firmware = ""
		}
	}

	pa := ethtoolPermAddr{cmd: ethtoolGPermAddr, size: 32}
	if ioctlEthtool(fd, name, unsafe.Pointer(&pa)) == nil && pa.size > 0 && pa.size <= 32 {
		addr := pa.data[:pa.size]
		if !bytes.Equal(addr, make([]byte, len(addr))) {
			parts := make([]string, len(addr))
			for i, b := range addr {
				parts[i] = fmt.Sprintf("%02x", b)
			}
			r.permAddr = strings.Join(parts, ":")
		}
	}

	ec := ethtoolCmd{cmd: ethtoolGSet}
	if ioctlEthtool(fd, name, unsafe.Pointer(&ec)) == nil {
		r.port = portNames[ec.port]
		if ec.autoneg == 1 {
			r.autoneg = "on"
		} else {
			r.autoneg = "off"
		}
	}
	return r
}

func ioctlEthtool(fd int, name string, data unsafe.Pointer) error {
	var ifr ifreq
	copy(ifr.name[:15], name)
	ifr.data = data
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), siocEthtool, uintptr(unsafe.Pointer(&ifr)))
	if e != 0 {
		return e
	}
	return nil
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}

const (
	ethtoolGModuleInfo   = 0x00000042
	ethtoolGModuleEEPROM = 0x00000043
)

type ethtoolModInfo struct {
	cmd, typ, eepromLen uint32
	reserved            [8]uint32
}

// ErrNoModuleSupport means the driver has no module EEPROM access (virtio,
// VFs, most onboard copper NICs).
var ErrNoModuleSupport = errors.New("driver does not expose module EEPROM")

// readModuleEEPROM returns the module type and EEPROM contents. It needs
// CAP_NET_ADMIN; without it the kernel returns EPERM.
func readModuleEEPROM(name string) (uint32, []byte, error) {
	if len(name) > 15 {
		return 0, nil, syscall.EINVAL
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, err
	}
	defer syscall.Close(fd)

	mi := ethtoolModInfo{cmd: ethtoolGModuleInfo}
	if err := ioctlEthtool(fd, name, unsafe.Pointer(&mi)); err != nil {
		if err == syscall.EOPNOTSUPP {
			return 0, nil, ErrNoModuleSupport
		}
		return 0, nil, err
	}
	if mi.eepromLen == 0 || mi.eepromLen > 4096 {
		return mi.typ, nil, fmt.Errorf("unexpected module EEPROM length %d", mi.eepromLen)
	}
	// struct ethtool_eeprom { u32 cmd, magic, offset, len; u8 data[]; }
	buf := make([]byte, 16+mi.eepromLen)
	binary.NativeEndian.PutUint32(buf[0:], ethtoolGModuleEEPROM)
	binary.NativeEndian.PutUint32(buf[8:], 0)
	binary.NativeEndian.PutUint32(buf[12:], mi.eepromLen)
	if err := ioctlEthtool(fd, name, unsafe.Pointer(&buf[0])); err != nil {
		return mi.typ, nil, err
	}
	n := min(binary.NativeEndian.Uint32(buf[12:]), mi.eepromLen)
	return mi.typ, buf[16 : 16+n], nil
}

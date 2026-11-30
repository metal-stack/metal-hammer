// Package sysdisk enumerates the disks of a Linux host and reports their
// identity (serial, WWN/WWID, model, firmware), geometry, media type and
// transport. It reads sysfs only, with an optional fallback to the udev
// database for devices that do not expose a serial number in sysfs.
//
// Supported: SATA/PATA (libata), SAS (including SATA disks behind a SAS HBA),
// NVMe (PCIe and NVMe-oF, with or without native multipath), virtio-blk,
// virtio-scsi, USB mass storage, FC, iSCSI, MMC/eMMC and Xen PV disks.
// Anything else that registers as a SCSI disk is reported as TransportSCSI.
package sysdisk

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Transport is the bus through which the host reaches the disk.
type Transport string

const (
	TransportUnknown    Transport = "unknown"
	TransportSATA       Transport = "sata"        // libata: AHCI, PATA, ...
	TransportSAS        Transport = "sas"         // SAS HBA; see Disk.Protocol for SATA-on-SAS
	TransportNVMe       Transport = "nvme"        // see Disk.Protocol for tcp/rdma/fc/loop
	TransportVirtioBlk  Transport = "virtio-blk"  // vdX
	TransportVirtioSCSI Transport = "virtio-scsi" // sdX behind a virtio-scsi controller
	TransportUSB        Transport = "usb"         // usb-storage or UAS
	TransportFC         Transport = "fc"
	TransportISCSI      Transport = "iscsi"
	TransportMMC        Transport = "mmc"
	TransportXen        Transport = "xen"
	TransportSCSI       Transport = "scsi" // other SCSI HBAs, RAID logical drives, Hyper-V, ...
)

// Disk describes one whole-disk block device.
type Disk struct {
	Name    string `json:"name"`     // sda, nvme0n1, vda
	DevPath string `json:"dev_path"` // /dev/sda
	MajMin  string `json:"maj_min"`  // 8:0
	SysPath string `json:"sys_path"` // resolved /sys/devices/... path of the block device

	Transport Transport `json:"transport"`
	// Protocol is set when the drive speaks something other than what the
	// transport implies: "sata" for a SATA disk on a SAS HBA, or the NVMe
	// fabric ("tcp", "rdma", "fc", "loop") for NVMe-oF.
	Protocol string `json:"protocol,omitempty"`

	SizeBytes         uint64 `json:"size_bytes"`
	LogicalBlockSize  uint64 `json:"logical_block_size"`
	PhysicalBlockSize uint64 `json:"physical_block_size"`
	// Rotational is the kernel's queue/rotational flag. For virtual disks
	// (virtio, iSCSI, RAID volumes) it says nothing reliable about the media.
	Rotational bool `json:"rotational"`
	Removable  bool `json:"removable"`
	ReadOnly   bool `json:"read_only"`

	Vendor       string `json:"vendor,omitempty"`
	Model        string `json:"model,omitempty"`
	Firmware     string `json:"firmware,omitempty"`
	Serial       string `json:"serial,omitempty"`
	SerialSource string `json:"serial_source,omitempty"` // which attribute the serial came from

	WWID  string `json:"wwid,omitempty"`  // kernel wwid attribute (naa., t10., eui., nvme. ...)
	WWN   string `json:"wwn,omitempty"`   // NAA logical-unit identifier from VPD 0x83, as 0x...
	EUI64 string `json:"eui64,omitempty"` // NVMe namespace identifiers
	NGUID string `json:"nguid,omitempty"`
	UUID  string `json:"uuid,omitempty"`
	NSID  string `json:"nsid,omitempty"`

	NVMeController string `json:"nvme_controller,omitempty"` // nvme0
	HCTL           string `json:"hctl,omitempty"`            // SCSI host:channel:target:lun
	SASAddress     string `json:"sas_address,omitempty"`
	PCIAddress     string `json:"pci_address,omitempty"` // controller's PCI function
	Driver         string `json:"driver,omitempty"`      // controller's PCI driver (ahci, mpt3sas, nvme, virtio-pci, ...)
	NUMANode       int    `json:"numa_node"`             // -1 if unknown

	Scheduler       string `json:"scheduler,omitempty"`
	DiscardMaxBytes uint64 `json:"discard_max_bytes"`
}

// Options controls Scan and Get. The zero value is usable.
type Options struct {
	SysRoot        string // sysfs mount point; default "/sys"
	UdevDataDir    string // udev database; default "/run/udev/data"
	UdevFallback   bool   // fill missing Serial/WWN from the udev database
	IncludeVirtual bool   // keep loop, dm, md, zram, nbd, sr, ... devices
}

func (o *Options) withDefaults() Options {
	var r Options
	if o != nil {
		r = *o
	}
	if r.SysRoot == "" {
		r.SysRoot = "/sys"
	}
	if r.UdevDataDir == "" {
		r.UdevDataDir = "/run/udev/data"
	}
	return r
}

var (
	skipPrefixes = []string{"loop", "ram", "zram", "dm-", "md", "nbd", "sr", "fd", "zd"}
	nvmeHiddenRe = regexp.MustCompile(`^nvme\d+c\d+n\d+$`) // per-path nodes under native multipath
	hctlRe       = regexp.MustCompile(`^\d+:\d+:\d+:\d+$`)
	pciRe        = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	usbRe        = regexp.MustCompile(`^usb\d+$`)
	ataRe        = regexp.MustCompile(`^ata\d+$`)
	sessionRe    = regexp.MustCompile(`^session\d+$`)
	virtioRe     = regexp.MustCompile(`^virtio\d+$`)
)

// Scan returns all disks found under <SysRoot>/block, sorted by name.
func Scan(opts *Options) ([]Disk, error) {
	o := opts.withDefaults()
	ents, err := os.ReadDir(filepath.Join(o.SysRoot, "block"))
	if err != nil {
		return nil, err
	}
	var disks []Disk
	for _, e := range ents {
		name := e.Name()
		if nvmeHiddenRe.MatchString(name) {
			continue
		}
		if !o.IncludeVirtual && hasAnyPrefix(name, skipPrefixes) {
			continue
		}
		d, ok, err := o.inspect(name, false)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if ok {
			disks = append(disks, d)
		}
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Name < disks[j].Name })
	return disks, nil
}

// Get returns a single disk by kernel name (e.g. "sda"), with no filtering.
func Get(name string, opts *Options) (Disk, error) {
	o := opts.withDefaults()
	d, _, err := o.inspect(name, true)
	return d, err
}

func (o Options) inspect(name string, force bool) (Disk, bool, error) {
	blk := filepath.Join(o.SysRoot, "block", name)
	real, err := filepath.EvalSymlinks(blk)
	if err != nil {
		return Disk{}, false, err
	}
	// NVMe multipath heads live under /devices/virtual/nvme-subsystem but are real disks.
	if !force && !o.IncludeVirtual &&
		strings.Contains(real, "/devices/virtual/") && !strings.Contains(real, "/nvme-subsystem/") {
		return Disk{}, false, nil
	}

	d := Disk{
		Name:              name,
		DevPath:           "/dev/" + name,
		SysPath:           real,
		Transport:         TransportUnknown,
		NUMANode:          -1,
		MajMin:            readStr(blk, "dev"),
		SizeBytes:         readUint(blk, "size") * 512, // always 512-byte units
		LogicalBlockSize:  readUint(blk, "queue/logical_block_size"),
		PhysicalBlockSize: readUint(blk, "queue/physical_block_size"),
		Rotational:        readStr(blk, "queue/rotational") == "1",
		Removable:         readStr(blk, "removable") == "1",
		ReadOnly:          readStr(blk, "ro") == "1",
		DiscardMaxBytes:   readUint(blk, "queue/discard_max_bytes"),
		Scheduler:         activeScheduler(readStr(blk, "queue/scheduler")),
	}

	dev := filepath.Join(blk, "device")
	devReal, _ := filepath.EvalSymlinks(dev) // "" when there is no device link

	switch {
	case strings.HasPrefix(name, "nvme"):
		o.fillNVMe(&d, blk, dev)
	case strings.HasPrefix(name, "vd"):
		d.Transport = TransportVirtioBlk
		d.setSerial(readStr(blk, "serial"), "serial")
		o.fillPCI(&d, devReal)
	case strings.HasPrefix(name, "mmcblk"):
		d.Transport = TransportMMC
		d.Vendor = readStr(dev, "manfid")
		d.Model = readStr(dev, "name")
		d.Firmware = readStr(dev, "fwrev")
		d.setSerial(readStr(dev, "serial"), "device/serial")
		o.fillPCI(&d, devReal)
	case strings.HasPrefix(name, "xvd"):
		d.Transport = TransportXen
	case devReal != "" && (hctlRe.MatchString(filepath.Base(devReal)) || exists(dev, "scsi_level")):
		o.fillSCSI(&d, dev, devReal)
	}

	if o.UdevFallback && (d.Serial == "" || d.WWN == "") && d.MajMin != "" {
		o.fillUdev(&d)
	}
	return d, true, nil
}

func (o Options) fillSCSI(d *Disk, dev, devReal string) {
	d.Vendor = readStr(dev, "vendor")
	d.Model = readStr(dev, "model")
	d.Firmware = readStr(dev, "rev")
	d.WWID = readStr(dev, "wwid")
	d.SASAddress = readStr(dev, "sas_address")
	if hctlRe.MatchString(filepath.Base(devReal)) {
		d.HCTL = filepath.Base(devReal)
	}
	if b, err := os.ReadFile(filepath.Join(dev, "vpd_pg80")); err == nil {
		d.setSerial(parseVPD80(b), "device/vpd_pg80")
	}
	if b, err := os.ReadFile(filepath.Join(dev, "vpd_pg83")); err == nil {
		d.WWN = parseVPD83NAA(b)
	}
	if d.WWN == "" && strings.HasPrefix(d.WWID, "naa.") {
		d.WWN = "0x" + strings.TrimPrefix(d.WWID, "naa.")
	}

	comps := strings.Split(devReal, "/")
	switch {
	case anyMatch(comps, usbRe):
		d.Transport = TransportUSB
	case strings.Contains(devReal, "/end_device-") || d.SASAddress != "":
		d.Transport = TransportSAS
		if d.Vendor == "ATA" || anyMatch(comps, ataRe) {
			d.Protocol = "sata"
		}
	case anyMatch(comps, ataRe):
		d.Transport = TransportSATA
	case strings.Contains(devReal, "/rport-"):
		d.Transport = TransportFC
	case anyMatch(comps, sessionRe):
		d.Transport = TransportISCSI
	case anyMatch(comps, virtioRe):
		d.Transport = TransportVirtioSCSI
	default:
		d.Transport = TransportSCSI
	}

	// USB bridges rarely implement VPD 0x80; fall back to the USB device's
	// iSerial descriptor. That is the bridge's serial, which for most
	// enclosures is not the drive's.
	if d.Transport == TransportUSB && d.Serial == "" {
		for dir := devReal; len(dir) > len(o.SysRoot); dir = filepath.Dir(dir) {
			if exists(dir, "idVendor") {
				d.setSerial(readStr(dir, "serial"), "usb:serial")
				break
			}
		}
	}
	o.fillPCI(d, devReal)
}

func (o Options) fillNVMe(d *Disk, blk, dev string) {
	d.Transport = TransportNVMe
	// device -> controller (nvmeX) or, under native multipath, nvme-subsysN.
	// Both carry model, serial and firmware_rev.
	d.Model = readStr(dev, "model")
	d.Firmware = readStr(dev, "firmware_rev")
	d.setSerial(readStr(dev, "serial"), "device/serial")
	d.WWID = readStr(blk, "wwid")
	d.EUI64 = nonZero(readStr(blk, "eui"))
	d.NGUID = nonZero(readStr(blk, "nguid"))
	d.UUID = nonZero(readStr(blk, "uuid"))
	d.NSID = readStr(blk, "nsid")

	ctrl := dev
	if !exists(ctrl, "transport") {
		paths, _ := filepath.Glob(filepath.Join(blk, "multipath", "*"))
		for _, p := range paths {
			if c := filepath.Join(p, "device"); exists(c, "transport") {
				ctrl = c
				break
			}
		}
	}
	ctrlReal, _ := filepath.EvalSymlinks(ctrl)
	if exists(ctrl, "transport") {
		d.NVMeController = filepath.Base(ctrlReal)
	}
	if t := readStr(ctrl, "transport"); t != "" && t != "pcie" {
		d.Protocol = t
	}
	o.fillPCI(d, ctrlReal)
}

// fillPCI finds the closest PCI function above path and records its
// address, bound driver and NUMA node.
func (o Options) fillPCI(d *Disk, path string) {
	if path == "" {
		return
	}
	comps := strings.Split(path, "/")
	for i, comp := range slices.Backward(comps) {
		if !pciRe.MatchString(comp) {
			continue
		}
		pciDir := strings.Join(comps[:i+1], "/")
		d.PCIAddress = comp
		if drv, err := filepath.EvalSymlinks(filepath.Join(pciDir, "driver")); err == nil {
			d.Driver = filepath.Base(drv)
		}
		if n, err := strconv.Atoi(readStr(pciDir, "numa_node")); err == nil {
			d.NUMANode = n
		}
		return
	}
}

func (o Options) fillUdev(d *Disk) {
	b, err := os.ReadFile(filepath.Join(o.UdevDataDir, "b"+d.MajMin))
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "E:"), "=")
		if !ok || !strings.HasPrefix(line, "E:") {
			continue
		}
		switch k {
		case "ID_SERIAL_SHORT":
			d.setSerial(v, "udev:ID_SERIAL_SHORT")
		case "ID_WWN":
			if d.WWN == "" {
				d.WWN = v
			}
		}
	}
}

func (d *Disk) setSerial(s, src string) {
	if d.Serial == "" && s != "" {
		d.Serial, d.SerialSource = s, src
	}
}

func readStr(dir, rel string) string {
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.Trim(string(b), "\x00"))
}

func readUint(dir, rel string) uint64 {
	n, _ := strconv.ParseUint(readStr(dir, rel), 10, 64)
	return n
}

func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, rel))
	return err == nil
}

func activeScheduler(s string) string {
	if i := strings.IndexByte(s, '['); i >= 0 {
		if j := strings.IndexByte(s[i:], ']'); j > 0 {
			return s[i+1 : i+j]
		}
	}
	return s
}

func nonZero(s string) string {
	if strings.Trim(s, "0-:. ") == "" {
		return ""
	}
	return s
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func anyMatch(comps []string, re *regexp.Regexp) bool {
	for _, c := range comps {
		if re.MatchString(c) {
			return true
		}
	}
	return false
}

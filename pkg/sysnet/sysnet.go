// Package sysnet enumerates the network interfaces of a Linux host and
// reports their identity (MAC, permanent MAC, PCI IDs, driver, firmware),
// link state, bus, kind (physical, SR-IOV VF, bond, bridge, VLAN, ...) and
// topology (bond slaves, bridge ports, VLAN parent, SR-IOV parent).
//
// Data comes from sysfs (/sys/class/net/<if>), /proc/net/vlan for VLAN IDs,
// and, unless disabled, the read-only ethtool ioctls for driver/firmware
// version, permanent MAC and port type. None of it needs root.
package sysnet

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/u-root/u-root/pkg/pci"
)

// Kind is what sort of interface this is.
type Kind string

const (
	KindPhysical   Kind = "physical"   // backed by a device: PCI/USB/virtio/vmbus NIC or SR-IOV PF
	KindVF         Kind = "sriov-vf"   // SR-IOV virtual function
	KindWireless   Kind = "wireless"   // 802.11
	KindInfiniBand Kind = "infiniband" // IPoIB
	KindLoopback   Kind = "loopback"
	KindBond       Kind = "bond"
	KindBridge     Kind = "bridge"
	KindTeam       Kind = "team"
	KindVLAN       Kind = "vlan"
	KindTun        Kind = "tun"
	KindTap        Kind = "tap"
	KindVeth       Kind = "veth"
	KindVirtual    Kind = "virtual" // other software device; see Driver / DevType
)

// Bus is how the device behind the interface is attached. BusNone for
// software interfaces.
type Bus string

const (
	BusNone     Bus = ""
	BusPCI      Bus = "pci"
	BusUSB      Bus = "usb"
	BusVirtio   Bus = "virtio" // virtio-net (the virtio device itself sits on PCI or MMIO)
	BusVMBus    Bus = "vmbus"  // Hyper-V netvsc
	BusXen      Bus = "xen"
	BusPlatform Bus = "platform" // SoC / device-tree NICs
)

// Stats are the kernel's cumulative interface counters.
type Stats struct {
	RxBytes   uint64 `json:"rx_bytes"`
	TxBytes   uint64 `json:"tx_bytes"`
	RxPackets uint64 `json:"rx_packets"`
	TxPackets uint64 `json:"tx_packets"`
	RxErrors  uint64 `json:"rx_errors"`
	TxErrors  uint64 `json:"tx_errors"`
	RxDropped uint64 `json:"rx_dropped"`
	TxDropped uint64 `json:"tx_dropped"`
}

// NIC describes one network interface.
type NIC struct {
	Name    string `json:"name"`
	SysPath string `json:"sys_path"`
	Kind    Kind   `json:"kind"`
	Bus     Bus    `json:"bus,omitempty"`
	DevType string `json:"devtype,omitempty"` // DEVTYPE from uevent (vlan, bond, wlan, vxlan, macvlan, ...)
	ArpType int    `json:"arp_type"`          // 1 ether, 32 infiniband, 772 loopback, 65534 none

	IfIndex int    `json:"ifindex"`
	IfLink  int    `json:"iflink"` // != IfIndex for stacked devices and veth peers
	Alias   string `json:"alias,omitempty"`

	MAC       string `json:"mac,omitempty"`
	PermMAC   string `json:"perm_mac,omitempty"`   // burned-in MAC (differs from MAC on bond slaves, etc.)
	MACAssign string `json:"mac_assign,omitempty"` // permanent, random, stolen, set

	OperState  string `json:"operstate"`
	Carrier    bool   `json:"carrier"`
	SpeedMbps  int    `json:"speed_mbps"` // -1 when unknown or link down
	Duplex     string `json:"duplex,omitempty"`
	Port       string `json:"port,omitempty"`    // ethtool: tp, fibre, da, aui, bnc, mii, none, other
	Autoneg    string `json:"autoneg,omitempty"` // ethtool: on/off
	MTU        int    `json:"mtu"`
	TxQueueLen int    `json:"tx_queue_len"`
	RxQueues   int    `json:"rx_queues"`
	TxQueues   int    `json:"tx_queues"`

	Driver        string `json:"driver,omitempty"`
	DriverVersion string `json:"driver_version,omitempty"`
	Firmware      string `json:"firmware,omitempty"`

	PCIAddress   string `json:"pci_address,omitempty"`
	PCIVendor    string `json:"pci_vendor,omitempty"` // hex IDs, e.g. 8086; look up names in pci.ids
	PCIDevice    string `json:"pci_device,omitempty"`
	PCISubVendor string `json:"pci_subvendor,omitempty"`
	PCISubDevice string `json:"pci_subdevice,omitempty"`
	PCIClass     string `json:"pci_class,omitempty"` // e.g. 020000

	// Human-readable names from the pci.ids table compiled into
	// github.com/u-root/u-root/pkg/pci. Empty when the ID is not listed.
	VendorName       string `json:"vendor_name,omitempty"`    // "Intel Corporation"
	DeviceName       string `json:"device_name,omitempty"`    // "Ethernet Controller X710 for 10GbE SFP+"
	SubVendorName    string `json:"subvendor_name,omitempty"` // card maker, e.g. "Dell"
	ClassName        string `json:"class_name,omitempty"`     // "NetworkEthernet"
	PCIeLinkSpeed    string `json:"pcie_link_speed,omitempty"`
	PCIeLinkWidth    string `json:"pcie_link_width,omitempty"`
	PCIeMaxLinkSpeed string `json:"pcie_max_link_speed,omitempty"`
	PCIeMaxLinkWidth string `json:"pcie_max_link_width,omitempty"`
	NUMANode         int    `json:"numa_node"` // -1 if unknown

	DevPort      int    `json:"dev_port"` // port index on multi-port devices sharing one PCI function
	PhysPortName string `json:"phys_port_name,omitempty"`
	PhysPortID   string `json:"phys_port_id,omitempty"`
	PhysSwitchID string `json:"phys_switch_id,omitempty"`

	SRIOVTotalVFs int    `json:"sriov_total_vfs,omitempty"` // on a PF
	SRIOVNumVFs   int    `json:"sriov_num_vfs,omitempty"`
	PhysFn        string `json:"physfn,omitempty"`        // on a VF: PF's PCI address
	PhysFnNetdev  string `json:"physfn_netdev,omitempty"` // on a VF: PF's interface name

	Master      string   `json:"master,omitempty"` // bond/bridge/team/vrf this interface is enslaved to
	Lower       []string `json:"lower,omitempty"`
	Upper       []string `json:"upper,omitempty"`
	BondMode    string   `json:"bond_mode,omitempty"`
	BondSlaves  []string `json:"bond_slaves,omitempty"`
	BondActive  string   `json:"bond_active,omitempty"`
	BridgePorts []string `json:"bridge_ports,omitempty"`
	VLANID      int      `json:"vlan_id,omitempty"`
	VLANParent  string   `json:"vlan_parent,omitempty"`
	Wiphy       string   `json:"wiphy,omitempty"`

	// Transceiver is the plugged SFP/QSFP module, read from its EEPROM.
	// Needs root (CAP_NET_ADMIN); see TransceiverError otherwise.
	Transceiver      *Transceiver `json:"transceiver,omitempty"`
	TransceiverError string       `json:"transceiver_error,omitempty"`

	Addrs []string `json:"addrs,omitempty"`
	Stats Stats    `json:"stats"`
}

// Options controls Scan and Get. The zero value is usable.
type Options struct {
	SysRoot   string // default "/sys"
	ProcRoot  string // default "/proc"
	NoEthtool bool   // skip ethtool ioctls (driver/firmware version, permanent MAC, port)
	NoAddrs   bool   // skip IP address lookup
	// PhysicalOnly keeps only interfaces backed by a device
	// (physical, sriov-vf, wireless, infiniband).
	PhysicalOnly bool
	// NoTransceiver skips reading SFP/QSFP module EEPROMs. Reading them
	// needs CAP_NET_ADMIN and takes a few ms per port (I2C).
	NoTransceiver bool
	// NoPCINames skips the vendor/device name lookup.
	NoPCINames bool
	// PCIIDs is the ID table used for name lookup; default pci.IDs from
	// github.com/u-root/u-root/pkg/pci.
	PCIIDs []pci.Vendor
}

func (o *Options) withDefaults() Options {
	var r Options
	if o != nil {
		r = *o
	}
	if r.SysRoot == "" {
		r.SysRoot = "/sys"
	}
	if r.ProcRoot == "" {
		r.ProcRoot = "/proc"
	}
	if r.PCIIDs == nil {
		r.PCIIDs = pci.IDs
	}
	return r
}

var (
	pciRe    = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	usbRe    = regexp.MustCompile(`^usb\d+$`)
	virtioRe = regexp.MustCompile(`^virtio\d+$`)
)

// Scan returns all interfaces under <SysRoot>/class/net, sorted by name.
func Scan(opts *Options) ([]NIC, error) {
	o := opts.withDefaults()
	ents, err := os.ReadDir(filepath.Join(o.SysRoot, "class", "net"))
	if err != nil {
		return nil, err
	}
	var nics []NIC
	for _, e := range ents {
		if !exists(filepath.Join(o.SysRoot, "class", "net", e.Name()), "ifindex") {
			continue // bonding_masters and other non-interface files
		}
		n, err := o.inspect(e.Name())
		if err != nil {
			return nil, err
		}
		if o.PhysicalOnly && !n.HasDevice() {
			continue
		}
		nics = append(nics, n)
	}
	sort.Slice(nics, func(i, j int) bool { return nics[i].Name < nics[j].Name })
	return nics, nil
}

// Get returns a single interface by name.
func Get(name string, opts *Options) (NIC, error) {
	o := opts.withDefaults()
	return o.inspect(name)
}

// HasDevice reports whether the interface is backed by a hardware (or
// paravirtual) device rather than being a pure software interface.
func (n NIC) HasDevice() bool {
	switch n.Kind {
	case KindPhysical, KindVF, KindWireless, KindInfiniBand:
		return true
	}
	return false
}

func (o Options) inspect(name string) (NIC, error) {
	p := filepath.Join(o.SysRoot, "class", "net", name)
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return NIC{}, err
	}
	n := NIC{
		Name:       name,
		SysPath:    real,
		NUMANode:   -1,
		SpeedMbps:  -1,
		ArpType:    readInt(p, "type", 0),
		IfIndex:    readInt(p, "ifindex", 0),
		IfLink:     readInt(p, "iflink", 0),
		Alias:      readStr(p, "ifalias"),
		MAC:        readStr(p, "address"),
		OperState:  readStr(p, "operstate"),
		Carrier:    readStr(p, "carrier") == "1", // read fails (EINVAL) when admin-down
		Duplex:     readStr(p, "duplex"),
		MTU:        readInt(p, "mtu", 0),
		TxQueueLen: readInt(p, "tx_queue_len", 0),
		DevPort:    readInt(p, "dev_port", 0),
		// these return EOPNOTSUPP on most devices; readStr yields ""
		PhysPortName: readStr(p, "phys_port_name"),
		PhysPortID:   readStr(p, "phys_port_id"),
		PhysSwitchID: readStr(p, "phys_switch_id"),
		DevType:      ueventValue(p, "DEVTYPE"),
		Stats:        readStats(p),
	}
	if s := readInt(p, "speed", -1); s > 0 {
		n.SpeedMbps = s
	}
	switch readStr(p, "addr_assign_type") {
	case "0":
		n.MACAssign = "permanent"
	case "1":
		n.MACAssign = "random"
	case "2":
		n.MACAssign = "stolen"
	case "3":
		n.MACAssign = "set"
	}
	n.RxQueues, n.TxQueues = countQueues(p)
	n.Master = linkBase(filepath.Join(p, "master"))
	n.Lower = prefixedLinks(p, "lower_")
	n.Upper = prefixedLinks(p, "upper_")
	n.PermMAC = readStr(p, "bonding_slave/perm_hwaddr") // bond slaves; ethtool overrides below

	// Topology details for software devices.
	if exists(p, "bonding") {
		n.BondMode = firstField(readStr(p, "bonding/mode"))
		n.BondSlaves = strings.Fields(readStr(p, "bonding/slaves"))
		n.BondActive = readStr(p, "bonding/active_slave")
	}
	if ents, err := os.ReadDir(filepath.Join(p, "brif")); err == nil {
		for _, e := range ents {
			n.BridgePorts = append(n.BridgePorts, e.Name())
		}
	}
	if n.DevType == "vlan" {
		n.VLANID, n.VLANParent = o.readVLAN(name)
		if n.VLANParent == "" && len(n.Lower) == 1 {
			n.VLANParent = n.Lower[0]
		}
	}
	if w := linkBase(filepath.Join(p, "phy80211")); w != "" {
		n.Wiphy = w
	}

	dev := filepath.Join(p, "device")
	devReal, _ := filepath.EvalSymlinks(dev)
	if devReal != "" {
		n.Driver = linkBase(filepath.Join(dev, "driver"))
		n.Bus = busOf(devReal, n.Driver)
		o.fillPCI(&n, devReal)
	}

	var et ethtoolInfo
	if !o.NoEthtool {
		et = queryEthtool(name)
		if et.driver != "" {
			n.Driver = et.driver
		}
		n.DriverVersion = et.version
		n.Firmware = et.firmware
		if et.permAddr != "" {
			n.PermMAC = et.permAddr
		}
		n.Port, n.Autoneg = et.port, et.autoneg
	}

	n.Kind = classify(p, devReal, &n)

	if !o.NoTransceiver && !o.NoEthtool && n.Kind == KindPhysical &&
		(n.Bus == BusPCI || n.Bus == BusPlatform || n.Bus == BusUSB) {
		n.Transceiver, n.TransceiverError = queryTransceiver(name)
	}

	if !o.NoAddrs {
		if ifc, err := net.InterfaceByName(name); err == nil {
			if addrs, err := ifc.Addrs(); err == nil {
				for _, a := range addrs {
					n.Addrs = append(n.Addrs, a.String())
				}
			}
		}
	}
	return n, nil
}

func classify(p, devReal string, n *NIC) Kind {
	switch {
	case n.ArpType == 772:
		return KindLoopback
	case exists(p, "bonding"), n.DevType == "bond":
		return KindBond
	case exists(p, "bridge"), n.DevType == "bridge":
		return KindBridge
	case n.DevType == "vlan":
		return KindVLAN
	case exists(p, "tun_flags"):
		if flags, err := strconv.ParseUint(readStr(p, "tun_flags"), 0, 32); err == nil && flags&0x2 != 0 {
			return KindTap
		}
		return KindTun
	}
	if devReal != "" {
		switch {
		case exists(filepath.Join(p, "device"), "physfn"):
			return KindVF
		case n.ArpType == 32:
			return KindInfiniBand
		case n.DevType == "wlan", exists(p, "wireless"), n.Wiphy != "":
			return KindWireless
		}
		return KindPhysical
	}
	switch n.Driver { // known only with ethtool
	case "veth":
		return KindVeth
	case "team":
		return KindTeam
	case "tun":
		return KindTun
	}
	if n.Driver == "" && n.DevType == "" && n.ArpType == 1 && n.IfLink != n.IfIndex {
		return KindVeth // heuristic: ethernet, no device, linked to a peer
	}
	return KindVirtual
}

func busOf(devReal, driver string) Bus {
	comps := strings.Split(devReal, "/")
	switch {
	case anyMatch(comps, usbRe):
		return BusUSB
	case anyMatch(comps, virtioRe):
		return BusVirtio
	case strings.Contains(devReal, "/VMBUS") || strings.Contains(devReal, "/vmbus") || driver == "hv_netvsc":
		return BusVMBus
	case strings.Contains(devReal, "/vif-") || driver == "vif":
		return BusXen
	case anyMatch(comps, pciRe):
		return BusPCI
	}
	return BusPlatform
}

func (o Options) fillPCI(n *NIC, devReal string) {
	comps := strings.Split(devReal, "/")
	for i, comp := range slices.Backward(comps) {
		if !pciRe.MatchString(comp) {
			continue
		}
		dir := strings.Join(comps[:i+1], "/")
		n.PCIAddress = comp
		n.PCIVendor = strings.TrimPrefix(readStr(dir, "vendor"), "0x")
		n.PCIDevice = strings.TrimPrefix(readStr(dir, "device"), "0x")
		n.PCISubVendor = strings.TrimPrefix(readStr(dir, "subsystem_vendor"), "0x")
		n.PCISubDevice = strings.TrimPrefix(readStr(dir, "subsystem_device"), "0x")
		n.PCIClass = strings.TrimPrefix(readStr(dir, "class"), "0x")
		if !o.NoPCINames {
			n.VendorName, n.DeviceName = lookupPCI(o.PCIIDs, n.PCIVendor, n.PCIDevice)
			n.SubVendorName, _ = lookupPCI(o.PCIIDs, n.PCISubVendor, "")
			n.ClassName = className(n.PCIClass)
		}
		n.PCIeLinkSpeed = readStr(dir, "current_link_speed")
		n.PCIeLinkWidth = readStr(dir, "current_link_width")
		n.PCIeMaxLinkSpeed = readStr(dir, "max_link_speed")
		n.PCIeMaxLinkWidth = readStr(dir, "max_link_width")
		n.NUMANode = readInt(dir, "numa_node", -1)
		n.SRIOVTotalVFs = readInt(dir, "sriov_totalvfs", 0)
		n.SRIOVNumVFs = readInt(dir, "sriov_numvfs", 0)
		if pf, err := filepath.EvalSymlinks(filepath.Join(dir, "physfn")); err == nil {
			n.PhysFn = filepath.Base(pf)
			if ents, err := os.ReadDir(filepath.Join(pf, "net")); err == nil && len(ents) > 0 {
				n.PhysFnNetdev = ents[0].Name()
			}
		}
		return
	}
}

// readVLAN parses /proc/net/vlan/<name> ("<name>  VID: 100  REORDER_HDR: 1 ..."
// and "Device: eth0").
func (o Options) readVLAN(name string) (int, string) {
	b, err := os.ReadFile(filepath.Join(o.ProcRoot, "net", "vlan", name))
	if err != nil {
		return 0, ""
	}
	var id int
	var parent string
	f := strings.Fields(string(b))
	for i := 0; i+1 < len(f); i++ {
		switch f[i] {
		case "VID:":
			id, _ = strconv.Atoi(f[i+1])
		case "Device:":
			parent = f[i+1]
		}
	}
	return id, parent
}

func readStats(p string) Stats {
	s := filepath.Join(p, "statistics")
	u := func(f string) uint64 { v, _ := strconv.ParseUint(readStr(s, f), 10, 64); return v }
	return Stats{
		RxBytes: u("rx_bytes"), TxBytes: u("tx_bytes"),
		RxPackets: u("rx_packets"), TxPackets: u("tx_packets"),
		RxErrors: u("rx_errors"), TxErrors: u("tx_errors"),
		RxDropped: u("rx_dropped"), TxDropped: u("tx_dropped"),
	}
}

func countQueues(p string) (rx, tx int) {
	ents, _ := os.ReadDir(filepath.Join(p, "queues"))
	for _, e := range ents {
		switch {
		case strings.HasPrefix(e.Name(), "rx-"):
			rx++
		case strings.HasPrefix(e.Name(), "tx-"):
			tx++
		}
	}
	return
}

func prefixedLinks(p, prefix string) []string {
	ents, _ := os.ReadDir(p)
	var out []string
	for _, e := range ents {
		if after, ok := strings.CutPrefix(e.Name(), prefix); ok {
			out = append(out, after)
		}
	}
	return out
}

func ueventValue(p, key string) string {
	b, _ := os.ReadFile(filepath.Join(p, "uevent"))
	for l := range strings.SplitSeq(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func linkBase(p string) string {
	t, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

func readStr(dir, rel string) string {
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readInt(dir, rel string, def int) int {
	n, err := strconv.Atoi(readStr(dir, rel))
	if err != nil {
		return def
	}
	return n
}

func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, rel))
	return err == nil
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

func anyMatch(comps []string, re *regexp.Regexp) bool {
	return slices.ContainsFunc(comps, re.MatchString)
}

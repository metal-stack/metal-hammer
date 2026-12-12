package sysnet

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

type fixture struct {
	t    *testing.T
	root string
}

func (f fixture) file(rel, content string) {
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) dir(rel string) {
	if err := os.MkdirAll(filepath.Join(f.root, rel), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) link(rel, target string) {
	f.dir(filepath.Dir(rel))
	f.dir(target)
	if err := os.Symlink(filepath.Join(f.root, target), filepath.Join(f.root, rel)); err != nil {
		f.t.Fatal(err)
	}
}

// netdev creates sys/<netRel> with basic attributes and links
// sys/class/net/<name> to it. devRel, if set, becomes the "device" link.
func (f fixture) netdev(name, netRel, devRel string, idx, iflink int, attrs map[string]string) {
	base := map[string]string{
		"ifindex": itoa(idx), "iflink": itoa(iflink), "type": "1", "mtu": "1500",
		"address": "02:00:00:00:00:" + itoa(10+idx), "operstate": "up", "carrier": "1",
		"addr_assign_type": "0", "dev_port": "0", "tx_queue_len": "1000",
		"statistics/rx_bytes": "1234", "statistics/tx_bytes": "5678",
	}
	maps.Copy(base, attrs)
	for k, v := range base {
		f.file(netRel+"/"+k, v)
	}
	if _, ok := base["uevent"]; !ok {
		f.file(netRel+"/uevent", "INTERFACE="+name+"\nIFINDEX="+itoa(idx))
	}
	f.link("class/net/"+name, netRel)
	if devRel != "" {
		f.link(netRel+"/device", devRel)
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestScan(t *testing.T) {
	f := fixture{t, t.TempDir()}

	// Intel X710 PF with SR-IOV, in a bond
	pf := "devices/pci0000:00/0000:00:03.0/0000:3b:00.0"
	f.file(pf+"/vendor", "0x8086")
	f.file(pf+"/device", "0x1572")
	f.file(pf+"/subsystem_vendor", "0x8086")
	f.file(pf+"/subsystem_device", "0x0006")
	f.file(pf+"/class", "0x020000")
	f.file(pf+"/current_link_speed", "8.0 GT/s PCIe")
	f.file(pf+"/current_link_width", "8")
	f.file(pf+"/numa_node", "0")
	f.file(pf+"/sriov_totalvfs", "64")
	f.file(pf+"/sriov_numvfs", "2")
	f.link(pf+"/driver", "bus/pci/drivers/i40e")
	f.netdev("ens1f0", pf+"/net/ens1f0", pf, 2, 2, map[string]string{
		"speed": "10000", "duplex": "full", "address": "aa:bb:cc:00:00:01", "addr_assign_type": "2",
		"bonding_slave/perm_hwaddr": "3c:fd:fe:00:00:01",
	})

	// One of its VFs
	vf := "devices/pci0000:00/0000:00:03.0/0000:3b:02.0"
	f.link(vf+"/driver", "bus/pci/drivers/iavf")
	f.link(vf+"/physfn", pf)
	f.netdev("ens1f0v0", vf+"/net/ens1f0v0", vf, 3, 3, nil)

	// Bond over ens1f0, and a VLAN on the bond, and a bridge on the VLAN
	f.netdev("bond0", "devices/virtual/net/bond0", "", 4, 4, map[string]string{
		"address": "aa:bb:cc:00:00:01", "bonding/mode": "802.3ad 4", "bonding/slaves": "ens1f0",
		"uevent": "DEVTYPE=bond\nINTERFACE=bond0\nIFINDEX=4", "speed": "10000",
	})
	f.link("devices/pci0000:00/0000:00:03.0/0000:3b:00.0/net/ens1f0/master", "devices/virtual/net/bond0")
	f.link("devices/virtual/net/bond0/lower_ens1f0", pf+"/net/ens1f0")
	f.netdev("bond0.100", "devices/virtual/net/bond0.100", "", 5, 4, map[string]string{
		"uevent": "DEVTYPE=vlan\nINTERFACE=bond0.100\nIFINDEX=5",
	})
	f.link("devices/virtual/net/bond0.100/lower_bond0", "devices/virtual/net/bond0")
	f.file("proc/net/vlan/bond0.100", "bond0.100  VID: 100\t REORDER_HDR: 1  dev->priv_flags: 1\nDevice: bond0\n")
	f.netdev("br0", "devices/virtual/net/br0", "", 6, 6, map[string]string{
		"uevent": "DEVTYPE=bridge\nINTERFACE=br0\nIFINDEX=6", "bridge/stp_state": "0",
	})
	f.dir("devices/virtual/net/br0/brif/bond0.100")

	// virtio-net
	vio := "devices/pci0000:00/0000:00:08.0/virtio7"
	f.link(vio+"/driver", "bus/virtio/drivers/virtio_net")
	f.netdev("eth0", vio+"/net/eth0", vio, 7, 7, map[string]string{"speed": "-1"})
	f.dir(vio + "/net/eth0/queues/rx-0")
	f.dir(vio + "/net/eth0/queues/rx-1")
	f.dir(vio + "/net/eth0/queues/tx-0")

	// USB NIC
	usb := "devices/pci0000:00/0000:00:14.0/usb2/2-1/2-1:1.0"
	f.link(usb+"/driver", "bus/usb/drivers/r8152")
	f.netdev("enx001122334455", usb+"/net/enx001122334455", usb, 8, 8, map[string]string{"carrier": "0", "operstate": "down"})

	// veth (no device, peer in another netns), tap, loopback
	f.netdev("veth1a2b", "devices/virtual/net/veth1a2b", "", 9, 20, nil)
	f.netdev("tap0", "devices/virtual/net/tap0", "", 10, 10, map[string]string{"tun_flags": "0x1002"})
	f.netdev("lo", "devices/virtual/net/lo", "", 1, 1, map[string]string{"type": "772"})

	f.file("class/net/bonding_masters", "bond0") // not an interface

	nics, err := Scan(&Options{SysRoot: f.root, ProcRoot: filepath.Join(f.root, "proc"), NoEthtool: true, NoAddrs: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]NIC{}
	for _, n := range nics {
		got[n.Name] = n
	}

	want := map[string]struct {
		kind   Kind
		bus    Bus
		driver string
		pci    string
	}{
		"ens1f0":          {KindPhysical, BusPCI, "i40e", "0000:3b:00.0"},
		"ens1f0v0":        {KindVF, BusPCI, "iavf", "0000:3b:02.0"},
		"bond0":           {KindBond, BusNone, "", ""},
		"bond0.100":       {KindVLAN, BusNone, "", ""},
		"br0":             {KindBridge, BusNone, "", ""},
		"eth0":            {KindPhysical, BusVirtio, "virtio_net", "0000:00:08.0"},
		"enx001122334455": {KindPhysical, BusUSB, "r8152", "0000:00:14.0"},
		"veth1a2b":        {KindVeth, BusNone, "", ""},
		"tap0":            {KindTap, BusNone, "", ""},
		"lo":              {KindLoopback, BusNone, "", ""},
	}
	if len(got) != len(want) {
		t.Errorf("got %d interfaces, want %d", len(got), len(want))
	}
	for name, w := range want {
		n, ok := got[name]
		if !ok {
			t.Errorf("%s: missing", name)
			continue
		}
		if n.Kind != w.kind || n.Bus != w.bus || n.Driver != w.driver || n.PCIAddress != w.pci {
			t.Errorf("%s: kind=%s bus=%q driver=%q pci=%q, want %+v", name, n.Kind, n.Bus, n.Driver, n.PCIAddress, w)
		}
	}

	pfN := got["ens1f0"]
	if pfN.PCIVendor != "8086" || pfN.PCIDevice != "1572" || pfN.SRIOVTotalVFs != 64 || pfN.SRIOVNumVFs != 2 ||
		pfN.NUMANode != 0 || pfN.SpeedMbps != 10000 || pfN.Master != "bond0" || pfN.MACAssign != "stolen" ||
		pfN.PermMAC != "3c:fd:fe:00:00:01" || pfN.PCIeLinkWidth != "8" || pfN.Stats.RxBytes != 1234 {
		t.Errorf("ens1f0 details: %+v", pfN)
	}
	if pfN.VendorName != "Intel Corporation" || pfN.DeviceName == "" || pfN.SubVendorName != "Intel Corporation" ||
		pfN.ClassName != "NetworkEthernet" || pfN.PCIClass != "020000" {
		t.Errorf("ens1f0 names: vendor=%q device=%q subvendor=%q class=%q", pfN.VendorName, pfN.DeviceName, pfN.SubVendorName, pfN.ClassName)
	}
	if v := got["ens1f0v0"]; v.PhysFn != "0000:3b:00.0" || v.PhysFnNetdev != "ens1f0" {
		t.Errorf("VF parent: %q %q", v.PhysFn, v.PhysFnNetdev)
	}
	if b := got["bond0"]; b.BondMode != "802.3ad" || !reflect.DeepEqual(b.BondSlaves, []string{"ens1f0"}) ||
		!reflect.DeepEqual(b.Lower, []string{"ens1f0"}) {
		t.Errorf("bond0: %+v", b)
	}
	if v := got["bond0.100"]; v.VLANID != 100 || v.VLANParent != "bond0" {
		t.Errorf("vlan: id=%d parent=%q", v.VLANID, v.VLANParent)
	}
	if b := got["br0"]; !reflect.DeepEqual(b.BridgePorts, []string{"bond0.100"}) {
		t.Errorf("br0 ports: %v", b.BridgePorts)
	}
	if e := got["eth0"]; e.RxQueues != 2 || e.TxQueues != 1 || e.SpeedMbps != -1 {
		t.Errorf("eth0: rx=%d tx=%d speed=%d", e.RxQueues, e.TxQueues, e.SpeedMbps)
	}
	if u := got["enx001122334455"]; u.Carrier || u.OperState != "down" {
		t.Errorf("usb link state: %+v", u)
	}

	phys, _ := Scan(&Options{SysRoot: f.root, NoEthtool: true, NoAddrs: true, PhysicalOnly: true})
	if len(phys) != 4 {
		t.Errorf("PhysicalOnly returned %d, want 4", len(phys))
	}
}

func TestLookupPCI(t *testing.T) {
	if v, d := lookupPCI(nil, "8086", "1572"); v != "" || d != "" {
		t.Errorf("empty table: %q %q", v, d)
	}
	o := (&Options{}).withDefaults()
	if v, d := lookupPCI(o.PCIIDs, "1af4", "1041"); v == "" || d == "" {
		t.Errorf("virtio-net: %q %q", v, d)
	}
	if v, d := lookupPCI(o.PCIIDs, "8086", "fffe"); v != "Intel Corporation" || d != "" {
		t.Errorf("unknown device: %q %q", v, d)
	}
	if v, d := lookupPCI(o.PCIIDs, "zz", "1"); v != "" || d != "" {
		t.Errorf("bad hex: %q %q", v, d)
	}
	if c := className("028000"); c != "NetworkOther" {
		t.Errorf("class: %q", c)
	}
	if c := className("02ff00"); c != "Network" {
		t.Errorf("base class fallback: %q", c)
	}
}

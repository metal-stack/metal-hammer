package sysdisk

import (
	"os"
	"path/filepath"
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
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) link(rel, target string) {
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, target), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, target), p); err != nil {
		f.t.Fatal(err)
	}
}

// disk creates a block device at blockRel, links /sys/block/<name> to it and
// its "device" link to devRel. rot is the queue/rotational value.
func (f fixture) disk(name, blockRel, devRel, rot string, files map[string]string) {
	f.file(blockRel+"/size", "1953525168\n")
	f.file(blockRel+"/dev", "8:0\n")
	f.file(blockRel+"/queue/rotational", rot+"\n")
	f.file(blockRel+"/queue/logical_block_size", "512\n")
	f.file(blockRel+"/queue/physical_block_size", "4096\n")
	f.file(blockRel+"/queue/scheduler", "none [mq-deadline]\n")
	f.link("block/"+name, blockRel)
	f.link(blockRel+"/device", devRel)
	for k, v := range files {
		f.file(k, v)
	}
}

var (
	pg80 = append([]byte{0x00, 0x80, 0x00, 0x0c}, []byte("  ZA1B2C3D  ")...)
	pg83 = []byte{0x00, 0x83, 0x00, 0x0c,
		0x01, 0x03, 0x00, 0x08, 0x50, 0x00, 0xc5, 0x00, 0xa1, 0xb2, 0xc3, 0xd4}
)

func TestScanTransports(t *testing.T) {
	f := fixture{t, t.TempDir()}
	f.link("devices/pci0000:00/0000:00:17.0/driver", "bus/pci/drivers/ahci")
	f.link("devices/pci0000:00/0000:00:1c.0/0000:03:00.0/driver", "bus/pci/drivers/mpt3sas")
	f.link("devices/pci0000:00/0000:00:1d.0/0000:3d:00.0/driver", "bus/pci/drivers/nvme")

	// SATA HDD on AHCI
	sata := "devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0"
	f.disk("sda", sata+"/block/sda", sata, "1", map[string]string{
		sata + "/vendor": "ATA     \n", sata + "/model": "ST2000DM008-2FR1\n", sata + "/rev": "0001\n",
		sata + "/wwid": "naa.5000c500a1b2c3d4\n", sata + "/vpd_pg80": string(pg80), sata + "/vpd_pg83": string(pg83),
	})
	// SAS HDD behind mpt3sas
	sas := "devices/pci0000:00/0000:00:1c.0/0000:03:00.0/host1/port-1:0/end_device-1:0/target1:0:0/1:0:0:0"
	f.disk("sdb", sas+"/block/sdb", sas, "1", map[string]string{
		sas + "/vendor": "SEAGATE \n", sas + "/model": "ST1200MM0009\n", sas + "/sas_address": "0x5000c500a1b2c3d5\n",
		sas + "/vpd_pg80": string(pg80),
	})
	// SATA SSD behind the same SAS HBA
	sos := "devices/pci0000:00/0000:00:1c.0/0000:03:00.0/host1/port-1:1/end_device-1:1/target1:0:1/1:0:1:0"
	f.disk("sdc", sos+"/block/sdc", sos, "0", map[string]string{sos + "/vendor": "ATA     \n"})
	// USB enclosure without VPD 0x80
	usbDev := "devices/pci0000:00/0000:00:14.0/usb2/2-1"
	usb := usbDev + "/2-1:1.0/host6/target6:0:0/6:0:0:0"
	f.disk("sdd", usb+"/block/sdd", usb, "1", map[string]string{
		usbDev + "/idVendor": "152d\n", usbDev + "/serial": "0123456789ABCDEF\n",
	})
	// virtio-scsi
	vs := "devices/pci0000:00/0000:00:03.0/virtio0/host2/target2:0:0/2:0:0:0"
	f.disk("sde", vs+"/block/sde", vs, "1", nil)
	// virtio-blk
	vb := "devices/pci0000:00/0000:00:05.0/virtio2"
	f.disk("vda", vb+"/block/vda", vb, "1", map[string]string{vb + "/block/vda/serial": "vol-123\n"})
	// NVMe PCIe without multipath
	ctrl := "devices/pci0000:00/0000:00:1d.0/0000:3d:00.0/nvme/nvme0"
	f.disk("nvme0n1", ctrl+"/nvme0n1", ctrl, "0", map[string]string{
		ctrl + "/serial": "S4EWNX0R123456\n", ctrl + "/model": "Samsung SSD 970 EVO\n",
		ctrl + "/firmware_rev": "2B2QEXE7\n", ctrl + "/transport": "pcie\n",
		ctrl + "/nvme0n1/wwid": "eui.0025385b91b0e1a2\n", ctrl + "/nvme0n1/eui": "00 25 38 5b 91 b0 e1 a2\n",
		ctrl + "/nvme0n1/nsid": "1\n",
	})
	// NVMe/TCP with native multipath: head node under nvme-subsystem
	subsys := "devices/virtual/nvme-subsystem/nvme-subsys1"
	tcp := "devices/virtual/nvme-fabrics/ctl/nvme1"
	f.disk("nvme1n1", subsys+"/nvme1n1", subsys, "0", map[string]string{
		subsys + "/serial": "abcdef0123\n", subsys + "/model": "Linux\n",
		tcp + "/transport": "tcp\n",
	})
	f.link(subsys+"/nvme1n1/multipath/nvme1c1n1", tcp+"/nvme1c1n1")
	f.link(tcp+"/nvme1c1n1/device", tcp)
	f.link("block/nvme1c1n1", tcp+"/nvme1c1n1") // hidden path node: must be skipped
	// loop device: must be skipped
	f.disk("loop0", "devices/virtual/block/loop0", "devices/virtual/block/loop0", "0", nil)

	disks, err := Scan(&Options{SysRoot: f.root})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Disk{}
	for _, d := range disks {
		got[d.Name] = d
	}

	want := []struct {
		name, transport, protocol, serial, wwn, pci, driver string
		rota                                                bool
	}{
		{"sda", "sata", "", "ZA1B2C3D", "0x5000c500a1b2c3d4", "0000:00:17.0", "ahci", true},
		{"sdb", "sas", "", "ZA1B2C3D", "", "0000:03:00.0", "mpt3sas", true},
		{"sdc", "sas", "sata", "", "", "0000:03:00.0", "mpt3sas", false},
		{"sdd", "usb", "", "0123456789ABCDEF", "", "0000:00:14.0", "", true},
		{"sde", "virtio-scsi", "", "", "", "0000:00:03.0", "", true},
		{"vda", "virtio-blk", "", "vol-123", "", "0000:00:05.0", "", true},
		{"nvme0n1", "nvme", "", "S4EWNX0R123456", "", "0000:3d:00.0", "nvme", false},
		{"nvme1n1", "nvme", "tcp", "abcdef0123", "", "", "", false},
	}
	if len(got) != len(want) {
		t.Errorf("got %d disks, want %d: %v", len(got), len(want), keys(got))
	}
	for _, w := range want {
		d, ok := got[w.name]
		if !ok {
			t.Errorf("%s: missing", w.name)
			continue
		}
		check := func(field, g, e string) {
			if g != e {
				t.Errorf("%s: %s = %q, want %q", w.name, field, g, e)
			}
		}
		check("transport", string(d.Transport), w.transport)
		check("protocol", d.Protocol, w.protocol)
		check("serial", d.Serial, w.serial)
		check("wwn", d.WWN, w.wwn)
		check("pci", d.PCIAddress, w.pci)
		check("driver", d.Driver, w.driver)
		if d.Rotational != w.rota {
			t.Errorf("%s: rotational = %v", w.name, d.Rotational)
		}
		if d.SizeBytes != 1953525168*512 {
			t.Errorf("%s: size = %d", w.name, d.SizeBytes)
		}
	}
	if d := got["sda"]; d.HCTL != "0:0:0:0" || d.Scheduler != "mq-deadline" || d.PhysicalBlockSize != 4096 {
		t.Errorf("sda details: %+v", d)
	}
	if d := got["nvme0n1"]; d.NVMeController != "nvme0" || d.WWID != "eui.0025385b91b0e1a2" || d.Firmware != "2B2QEXE7" {
		t.Errorf("nvme0n1 details: %+v", d)
	}
	if d := got["nvme1n1"]; d.NVMeController != "nvme1" {
		t.Errorf("nvme1n1 controller = %q", d.NVMeController)
	}
}

func TestUdevFallback(t *testing.T) {
	f := fixture{t, t.TempDir()}
	sas := "devices/pci0000:00/0000:00:1c.0/0000:03:00.0/host1/port-1:1/end_device-1:1/target1:0:1/1:0:1:0"
	f.disk("sdc", sas+"/block/sdc", sas, "0", nil)
	f.file("udev/b8:0", "S:disk/by-id/wwn-0x5002538e000000\nE:ID_SERIAL_SHORT=S3Z9NB0K\nE:ID_WWN=0x5002538e000000\n")
	d, err := Get("sdc", &Options{SysRoot: f.root, UdevDataDir: filepath.Join(f.root, "udev"), UdevFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	if d.Serial != "S3Z9NB0K" || d.SerialSource != "udev:ID_SERIAL_SHORT" || d.WWN != "0x5002538e000000" {
		t.Errorf("udev fallback: %+v", d)
	}
}

func TestVPDParsers(t *testing.T) {
	if s := parseVPD80(pg80); s != "ZA1B2C3D" {
		t.Errorf("pg80 = %q", s)
	}
	if s := parseVPD83NAA(pg83); s != "0x5000c500a1b2c3d4" {
		t.Errorf("pg83 = %q", s)
	}
	if parseVPD80([]byte{0, 0x80, 0xff}) != "" || parseVPD83NAA([]byte{0, 0x83, 0, 50, 1, 3, 0, 40}) != "" {
		t.Error("truncated pages should yield empty strings")
	}
}

func keys(m map[string]Disk) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	return k
}

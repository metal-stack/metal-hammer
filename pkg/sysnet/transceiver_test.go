package sysnet

import (
	"encoding/binary"
	"reflect"
	"testing"
)

func put(b []byte, off int, s string, width int) {
	copy(b[off:off+width], []byte(s + "                ")[:width])
}

func be16(b []byte, off int, v uint16) { binary.BigEndian.PutUint16(b[off:], v) }

func sfpSR() []byte {
	b := make([]byte, 512)
	b[0], b[2] = 0x03, 0x07 // SFP, LC
	b[3] = 0x10             // 10GBASE-SR
	b[12] = 103             // 10.3 Gb/s
	put(b, 20, "FINISAR CORP.", 16)
	copy(b[37:40], []byte{0x00, 0x90, 0x65})
	put(b, 40, "FTLX8571D3BCL", 16)
	put(b, 56, "A", 4)
	be16(b, 60, 850)
	put(b, 68, "AQK0ABC", 16)
	put(b, 84, "190417", 8)
	b[92] = 0x68 // DDM implemented, internally calibrated
	a2 := b[256:]
	be16(a2, 96, uint16(int16(35*256+128))) // 35.5 °C
	be16(a2, 98, 33000)                     // 3.3 V
	be16(a2, 100, 3500)                     // 7 mA
	be16(a2, 102, 5000)                     // 0.5 mW
	be16(a2, 104, 0)                        // no light
	return b
}

func TestParseSFP(t *testing.T) {
	tr, err := parseModuleEEPROM(ModuleSFF8472, sfpSR())
	if err != nil {
		t.Fatal(err)
	}
	if tr.Identifier != "SFP/SFP+/SFP28" || tr.Connector != "LC" || tr.Media != "optical" ||
		tr.Vendor != "FINISAR CORP." || tr.VendorOUI != "00:90:65" || tr.PartNumber != "FTLX8571D3BCL" ||
		tr.Serial != "AQK0ABC" || tr.DateCode != "2019-04-17" || tr.Wavelength != 850 ||
		tr.BitRateMbps != 10300 || !reflect.DeepEqual(tr.Compliance, []string{"10GBASE-SR"}) {
		t.Errorf("identity: %+v", tr)
	}
	d := tr.Diagnostics
	if d == nil || d.TemperatureC != 35.5 || d.SupplyV != 3.3 || len(d.Lanes) != 1 {
		t.Fatalf("diagnostics: %+v", d)
	}
	l := d.Lanes[0]
	if l.TxBiasMA != 7 || l.TxPowerMW != 0.5 || l.TxPowerDBm == nil || *l.TxPowerDBm != -3.01 || l.RxPowerDBm != nil {
		t.Errorf("lane: %+v", l)
	}
}

func TestParseSFPNoDDM(t *testing.T) {
	b := sfpSR()[:256] // SFF-8079: A0h only
	tr, err := parseModuleEEPROM(ModuleSFF8079, b)
	if err != nil || tr.Diagnostics != nil || tr.Standard != "SFF-8079" {
		t.Errorf("%+v %v", tr, err)
	}
}

func TestParseSFPDAC(t *testing.T) {
	b := make([]byte, 512)
	b[0], b[2] = 0x03, 0x21 // copper pigtail
	b[8] = 0x04             // passive cable
	b[18] = 3               // 3 m
	b[36] = 0x0b
	put(b, 20, "Mellanox", 16)
	be16(b, 60, 0x0c00) // for cables these bytes are compliance, not wavelength
	tr, _ := parseModuleEEPROM(ModuleSFF8472, b)
	if tr.Media != "copper-passive" || tr.CableLength != 3 || tr.Wavelength != 0 || tr.Diagnostics != nil ||
		!reflect.DeepEqual(tr.Compliance, []string{"100GBASE-CR4 or 25GBASE-CR CA-L"}) {
		t.Errorf("DAC: %+v", tr)
	}
}

func TestParseQSFP28(t *testing.T) {
	b := make([]byte, 640)
	b[0], b[128], b[130] = 0x11, 0x11, 0x0c // QSFP28, MPO 1x12
	b[131] = 0x80                           // extended compliance
	b[192] = 0x02                           // 100GBASE-SR4
	b[140] = 0xff
	b[222] = 103 // 25.75 Gb/s per lane
	put(b, 148, "Arista Networks", 16)
	put(b, 168, "QSFP-100G-SR4", 16)
	be16(b, 186, 850*20)
	put(b, 196, "XYZ123", 16)
	put(b, 212, "220101", 8)
	be16(b, 22, 40*256)
	be16(b, 26, 32900)
	for i := range 4 {
		be16(b, 34+2*i, 6000)           // rx 0.6 mW
		be16(b, 42+2*i, 3000+uint16(i)) // bias
		be16(b, 50+2*i, 7000)           // tx 0.7 mW
	}
	tr, err := parseModuleEEPROM(ModuleSFF8636, b)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Identifier != "QSFP28" || tr.Connector != "MPO 1x12" || tr.Wavelength != 850 || tr.BitRateMbps != 25750 ||
		tr.PartNumber != "QSFP-100G-SR4" || !reflect.DeepEqual(tr.Compliance, []string{"100GBASE-SR4 or 25GBASE-SR"}) {
		t.Errorf("identity: %+v", tr)
	}
	d := tr.Diagnostics
	if d == nil || len(d.Lanes) != 4 || d.TemperatureC != 40 || d.Lanes[3].TxBiasMA != 6.006 ||
		d.Lanes[0].RxPowerMW != 0.6 || *d.Lanes[0].RxPowerDBm != -2.22 {
		t.Errorf("diagnostics: %+v", d)
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := parseModuleEEPROM(0, make([]byte, 10)); err == nil {
		t.Error("short EEPROM accepted")
	}
	b := make([]byte, 256)
	b[0] = 0x77
	if _, err := parseModuleEEPROM(0, b); err == nil {
		t.Error("unknown identifier accepted")
	}
}

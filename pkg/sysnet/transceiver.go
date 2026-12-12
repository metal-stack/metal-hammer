package sysnet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"syscall"
)

// Module EEPROM layouts as reported by ETHTOOL_GMODULEINFO.
const (
	ModuleSFF8079 = 0x1 // SFP, 256 bytes (A0h only)
	ModuleSFF8472 = 0x2 // SFP with diagnostics, 512 bytes (A0h + A2h)
	ModuleSFF8636 = 0x3 // QSFP+/QSFP28, 256 or 640 bytes
	ModuleSFF8436 = 0x4 // QSFP+, 256 or 640 bytes
)

// Transceiver describes a pluggable module (SFP, SFP+, SFP28, QSFP+, QSFP28,
// QSFP-DD, OSFP, ...) as read from its EEPROM.
type Transceiver struct {
	Standard    string   `json:"standard"`             // SFF-8472, SFF-8636, CMIS, ...
	Identifier  string   `json:"identifier"`           // "SFP/SFP+/SFP28", "QSFP28", ...
	Connector   string   `json:"connector,omitempty"`  // LC, MPO 1x12, Copper pigtail, RJ45, ...
	Media       string   `json:"media,omitempty"`      // optical, copper-passive, copper-active, base-t
	Compliance  []string `json:"compliance,omitempty"` // 10GBASE-SR, 100GBASE-SR4 or 25GBASE-SR, ...
	Vendor      string   `json:"vendor,omitempty"`
	VendorOUI   string   `json:"vendor_oui,omitempty"`
	PartNumber  string   `json:"part_number,omitempty"`
	Revision    string   `json:"revision,omitempty"`
	Serial      string   `json:"serial,omitempty"`
	DateCode    string   `json:"date_code,omitempty"` // 2023-04-17
	Wavelength  float64  `json:"wavelength_nm,omitempty"`
	BitRateMbps int      `json:"bitrate_mbps,omitempty"` // nominal signalling rate
	CableLength int      `json:"cable_length_m,omitempty"`

	Diagnostics *ModuleDiagnostics `json:"diagnostics,omitempty"`
	EEPROMLen   int                `json:"eeprom_len"`
}

// ModuleDiagnostics are the digital optical monitoring (DOM/DDM) values.
type ModuleDiagnostics struct {
	TemperatureC float64           `json:"temperature_c"`
	SupplyV      float64           `json:"supply_v"`
	Lanes        []LaneDiagnostics `json:"lanes,omitempty"`
}

// LaneDiagnostics holds per-lane laser bias and optical power.
// The dBm values are nil when the power is zero (no light).
type LaneDiagnostics struct {
	Lane       int      `json:"lane"`
	TxBiasMA   float64  `json:"tx_bias_ma"`
	TxPowerMW  float64  `json:"tx_power_mw"`
	TxPowerDBm *float64 `json:"tx_power_dbm,omitempty"`
	RxPowerMW  float64  `json:"rx_power_mw"`
	RxPowerDBm *float64 `json:"rx_power_dbm,omitempty"`
}

var errShortEEPROM = errors.New("module EEPROM too short")

// parseModuleEEPROM decodes a module EEPROM dump. modType is the
// ETHTOOL_GMODULEINFO type (0 if unknown); the layout is chosen from the
// SFF-8024 identifier in byte 0.
func parseModuleEEPROM(modType uint32, b []byte) (*Transceiver, error) {
	if len(b) < 128 {
		return nil, errShortEEPROM
	}
	var t *Transceiver
	var err error
	switch id := b[0]; id {
	case 0x01, 0x02, 0x03:
		t, err = parseSFF8472(b)
	case 0x0c, 0x0d, 0x11:
		t, err = parseSFF8636(b)
	case 0x18, 0x19, 0x1e, 0x1f, 0x20, 0x21:
		t, err = parseCMIS(b)
	default:
		return nil, fmt.Errorf("unsupported module identifier 0x%02x", id)
	}
	if err != nil {
		return nil, err
	}
	switch modType {
	case ModuleSFF8079:
		t.Standard = "SFF-8079"
	case ModuleSFF8472:
		t.Standard = "SFF-8472"
	case ModuleSFF8636:
		t.Standard = "SFF-8636"
	case ModuleSFF8436:
		t.Standard = "SFF-8436"
	}
	t.EEPROMLen = len(b)
	return t, nil
}

// parseSFF8472 handles SFP/SFP+/SFP28: A0h at 0..255, A2h (diagnostics) at 256..511.
func parseSFF8472(b []byte) (*Transceiver, error) {
	if len(b) < 96 {
		return nil, errShortEEPROM
	}
	t := &Transceiver{
		Standard:   "SFF-8472",
		Identifier: idName(b[0]),
		Connector:  connName(b[2]),
		Vendor:     str(b[20:36]),
		VendorOUI:  oui(b[37:40]),
		PartNumber: str(b[40:56]),
		Revision:   str(b[56:60]),
		Serial:     str(b[68:84]),
		DateCode:   dateCode(b[84:92]),
		Media:      "optical",
	}
	switch {
	case b[8]&0x04 != 0:
		t.Media = "copper-passive"
	case b[8]&0x08 != 0:
		t.Media = "copper-active"
	case b[2] == 0x22 || b[6]&0x08 != 0:
		t.Media = "base-t"
	}
	if strings.HasPrefix(t.Media, "copper") {
		t.CableLength = int(b[18])
	} else if t.Media == "optical" {
		t.Wavelength = float64(binary.BigEndian.Uint16(b[60:62]))
	}
	t.BitRateMbps = int(b[12]) * 100
	if b[12] == 0xff {
		t.BitRateMbps = int(b[66]) * 250
	}

	for bit, name := range map[uint8]string{7: "10GBASE-ER", 6: "10GBASE-LRM", 5: "10GBASE-LR", 4: "10GBASE-SR"} {
		if b[3]&(1<<bit) != 0 {
			t.Compliance = append(t.Compliance, name)
		}
	}
	for bit, name := range map[uint8]string{0: "1000BASE-SX", 1: "1000BASE-LX", 2: "1000BASE-CX", 3: "1000BASE-T",
		4: "100BASE-LX/LX10", 5: "100BASE-FX", 6: "BASE-BX10", 7: "BASE-PX"} {
		if b[6]&(1<<bit) != 0 {
			t.Compliance = append(t.Compliance, name)
		}
	}
	if s, ok := extCompliance[b[36]]; ok {
		t.Compliance = append(t.Compliance, s)
	}
	sortStrings(t.Compliance)

	// Diagnostics: implemented (bit 6) and internally calibrated (bit 5).
	// Externally calibrated modules (bit 4) are rare and not decoded.
	if len(b) >= 512 && b[92]&0x40 != 0 && b[92]&0x20 != 0 {
		a2 := b[256:512]
		t.Diagnostics = &ModuleDiagnostics{
			TemperatureC: temp(a2[96:98]),
			SupplyV:      volts(a2[98:100]),
			Lanes:        []LaneDiagnostics{lane(0, a2[100:102], a2[102:104], a2[104:106])},
		}
	}
	return t, nil
}

// parseSFF8636 handles QSFP+/QSFP28: lower page 0..127, upper page 00h at 128..255.
func parseSFF8636(b []byte) (*Transceiver, error) {
	if len(b) < 256 {
		return nil, errShortEEPROM
	}
	t := &Transceiver{
		Standard:   "SFF-8636",
		Identifier: idName(b[0]),
		Connector:  connName(b[130]),
		Vendor:     str(b[148:164]),
		VendorOUI:  oui(b[165:168]),
		PartNumber: str(b[168:184]),
		Revision:   str(b[184:186]),
		Serial:     str(b[196:212]),
		DateCode:   dateCode(b[212:220]),
		Media:      "optical",
	}
	if tech := b[147] >> 4; tech >= 0x0a {
		t.Media = "copper-passive"
		if tech >= 0x0c {
			t.Media = "copper-active"
		}
		t.CableLength = int(b[146])
	} else {
		t.Wavelength = float64(binary.BigEndian.Uint16(b[186:188])) / 20
	}
	t.BitRateMbps = int(b[140]) * 100
	if b[140] == 0xff {
		t.BitRateMbps = int(b[222]) * 250
	}
	for bit, name := range map[uint8]string{0: "40G Active Cable (XLPPI)", 1: "40GBASE-LR4", 2: "40GBASE-SR4",
		3: "40GBASE-CR4", 4: "10GBASE-SR", 5: "10GBASE-LR", 6: "10GBASE-LRM"} {
		if b[131]&(1<<bit) != 0 {
			t.Compliance = append(t.Compliance, name)
		}
	}
	if b[131]&0x80 != 0 {
		if s, ok := extCompliance[b[192]]; ok {
			t.Compliance = append(t.Compliance, s)
		}
	}
	sortStrings(t.Compliance)

	if t.Media == "optical" {
		d := &ModuleDiagnostics{TemperatureC: temp(b[22:24]), SupplyV: volts(b[26:28])}
		for i := range 4 {
			d.Lanes = append(d.Lanes, lane(i, b[42+2*i:44+2*i], b[50+2*i:52+2*i], b[34+2*i:36+2*i]))
		}
		t.Diagnostics = d
	}
	return t, nil
}

// parseCMIS handles QSFP-DD, OSFP and CMIS QSFP modules. Only the lower page
// and upper page 00h are available through the ioctl interface, so per-lane
// monitors (page 11h) are not decoded.
func parseCMIS(b []byte) (*Transceiver, error) {
	if len(b) < 256 {
		return nil, errShortEEPROM
	}
	t := &Transceiver{
		Standard:   "CMIS",
		Identifier: idName(b[0]),
		Connector:  connName(b[203]),
		Vendor:     str(b[129:145]),
		VendorOUI:  oui(b[145:148]),
		PartNumber: str(b[148:164]),
		Revision:   str(b[164:166]),
		Serial:     str(b[166:182]),
		DateCode:   dateCode(b[182:190]),
		Diagnostics: &ModuleDiagnostics{
			TemperatureC: temp(b[14:16]),
			SupplyV:      volts(b[16:18]),
		},
	}
	switch b[85] { // module media type
	case 0x01, 0x02:
		t.Media = "optical"
	case 0x03:
		t.Media = "copper-passive"
		t.Diagnostics = nil
	case 0x04:
		t.Media = "copper-active"
	case 0x05:
		t.Media = "base-t"
	}
	return t, nil
}

func lane(i int, bias, tx, rx []byte) LaneDiagnostics {
	l := LaneDiagnostics{
		Lane:      i,
		TxBiasMA:  round(float64(binary.BigEndian.Uint16(bias))*0.002, 3), // 2 µA units
		TxPowerMW: round(float64(binary.BigEndian.Uint16(tx))/10000, 4),   // 0.1 µW units
		RxPowerMW: round(float64(binary.BigEndian.Uint16(rx))/10000, 4),
	}
	l.TxPowerDBm, l.RxPowerDBm = dBm(l.TxPowerMW), dBm(l.RxPowerMW)
	return l
}

func temp(b []byte) float64  { return round(float64(int16(binary.BigEndian.Uint16(b)))/256, 2) }
func volts(b []byte) float64 { return round(float64(binary.BigEndian.Uint16(b))/10000, 4) }

func dBm(mw float64) *float64 {
	if mw <= 0 {
		return nil
	}
	v := round(10*math.Log10(mw), 2)
	return &v
}

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

func str(b []byte) string { return strings.TrimSpace(strings.Trim(string(b), "\x00 ")) }

func oui(b []byte) string {
	if b[0]|b[1]|b[2] == 0 {
		return ""
	}
	return fmt.Sprintf("%02x:%02x:%02x", b[0], b[1], b[2])
}

// dateCode converts "YYMMDDLL" to "20YY-MM-DD".
func dateCode(b []byte) string {
	s := str(b)
	if len(s) < 6 {
		return s
	}
	return "20" + s[0:2] + "-" + s[2:4] + "-" + s[4:6]
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// SFF-8024 Table 4-1: identifier values.
func idName(id byte) string {
	names := map[byte]string{
		0x01: "GBIC", 0x02: "SFP (soldered)", 0x03: "SFP/SFP+/SFP28", 0x0c: "QSFP", 0x0d: "QSFP+",
		0x11: "QSFP28", 0x18: "QSFP-DD", 0x19: "OSFP", 0x1e: "QSFP+ (CMIS)", 0x1f: "SFP-DD (CMIS)",
		0x20: "SFP+ (CMIS)", 0x21: "OSFP-XD",
	}
	if n, ok := names[id]; ok {
		return n
	}
	return fmt.Sprintf("0x%02x", id)
}

// SFF-8024 Table 4-3: connector types.
func connName(c byte) string {
	names := map[byte]string{
		0x00: "", 0x01: "SC", 0x07: "LC", 0x0b: "Optical pigtail", 0x0c: "MPO 1x12", 0x0d: "MPO 2x16",
		0x21: "Copper pigtail", 0x22: "RJ45", 0x23: "No separable connector", 0x24: "MXC 2x16",
		0x25: "CS optical", 0x26: "SN optical", 0x27: "MPO 2x12", 0x28: "MPO 1x16",
	}
	if n, ok := names[c]; ok {
		return n
	}
	return fmt.Sprintf("0x%02x", c)
}

// SFF-8024 Table 4-4: extended compliance codes (subset).
var extCompliance = map[byte]string{
	0x01: "100G AOC or 25GAUI C2M AOC",
	0x02: "100GBASE-SR4 or 25GBASE-SR",
	0x03: "100GBASE-LR4 or 25GBASE-LR",
	0x04: "100GBASE-ER4 or 25GBASE-ER",
	0x05: "100GBASE-SR10",
	0x06: "100G CWDM4",
	0x07: "100G PSM4",
	0x08: "100G ACC or 25GAUI C2M ACC",
	0x0b: "100GBASE-CR4 or 25GBASE-CR CA-L",
	0x0c: "25GBASE-CR CA-S",
	0x0d: "25GBASE-CR CA-N",
	0x10: "40GBASE-ER4",
	0x16: "10GBASE-T with SFI",
	0x17: "100G CLR4",
	0x18: "100G AOC or 25GAUI C2M AOC (low BER)",
	0x19: "100G ACC or 25GAUI C2M ACC (low BER)",
	0x1a: "100GE-DWDM2",
	0x1c: "10GBASE-T Short Reach",
	0x20: "100G SWDM4",
	0x25: "100GBASE-DR",
	0x26: "100G-FR or 100GBASE-FR1",
	0x27: "100G-LR or 100GBASE-LR1",
}

// queryTransceiver reads and decodes the module EEPROM of an interface.
// "No module support" and "no module plugged" are not reported as errors.
func queryTransceiver(name string) (*Transceiver, string) {
	typ, b, err := readModuleEEPROM(name)
	switch {
	case errors.Is(err, ErrNoModuleSupport), errors.Is(err, syscall.ENODEV), errors.Is(err, syscall.EIO), errors.Is(err, syscall.EINVAL):
		return nil, "" // no cage, or cage empty
	case errors.Is(err, syscall.EPERM):
		return nil, "reading module EEPROM needs root (CAP_NET_ADMIN)"
	case err != nil:
		return nil, err.Error()
	}
	t, err := parseModuleEEPROM(typ, b)
	if err != nil {
		return nil, err.Error()
	}
	return t, ""
}

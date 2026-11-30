package sysdisk

import (
	"encoding/binary"
	"encoding/hex"
	"strings"
)

// parseVPD80 extracts the product serial number from a raw SCSI VPD page
// 0x80 (Unit Serial Number), as found in /sys/block/sdX/device/vpd_pg80.
func parseVPD80(b []byte) string {
	if len(b) < 4 || b[1] != 0x80 {
		return ""
	}
	end := min(4+int(binary.BigEndian.Uint16(b[2:4])), len(b))
	return strings.TrimSpace(strings.Trim(string(b[4:end]), "\x00"))
}

// parseVPD83NAA returns the first NAA designator for the logical unit from a
// raw SCSI VPD page 0x83 (Device Identification), formatted as "0x<hex>".
// This is the value lsblk shows as WWN.
func parseVPD83NAA(b []byte) string {
	if len(b) < 4 || b[1] != 0x83 {
		return ""
	}
	end := min(4+int(binary.BigEndian.Uint16(b[2:4])), len(b))
	for i := 4; i+4 <= end; {
		codeSet := b[i] & 0x0f
		assoc := (b[i+1] >> 4) & 0x03
		typ := b[i+1] & 0x0f
		l := int(b[i+3])
		if i+4+l > end {
			break
		}
		if typ == 3 && assoc == 0 && codeSet == 1 && l > 0 { // NAA, logical unit, binary
			return "0x" + hex.EncodeToString(b[i+4:i+4+l])
		}
		i += 4 + l
	}
	return ""
}

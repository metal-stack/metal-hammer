package sysnet

import (
	"fmt"
	"strconv"

	"github.com/u-root/u-root/pkg/pci"
)

// lookupPCI resolves hex vendor/device IDs (as read from sysfs, without 0x)
// to names. pci.Lookup returns the hex ID itself when an entry is missing;
// that is turned into "" so callers can tell "unknown" from a name.
// An empty dev looks up the vendor only.
func lookupPCI(ids []pci.Vendor, ven, dev string) (vendorName, deviceName string) {
	v, err := strconv.ParseUint(ven, 16, 16)
	if err != nil {
		return "", ""
	}
	d, err := strconv.ParseUint(dev, 16, 16)
	if err != nil {
		dev, d = "", 0
	}
	vn, dn := pci.Lookup(ids, uint16(v), uint16(d))
	if vn == fmt.Sprintf("%04x", v) {
		vn = ""
	}
	if dev == "" || dn == fmt.Sprintf("%04x", d) {
		dn = ""
	}
	return vn, dn
}

// className maps a sysfs class value (e.g. "020000") to u-root's class name,
// falling back to the base-class name ("Network") for unlisted subclasses.
func className(class string) string {
	c, err := strconv.ParseUint(class, 16, 32)
	if err != nil {
		return ""
	}
	if n, ok := pci.ClassNames[uint32(c)]; ok {
		return n
	}
	return pci.ClassNames[uint32(c>>16)]
}

// Package usbhost is what the engines share about the host's USB devices (docs/usb.md): how a device of Incus's resources list becomes
// the API's, which devices are never attached, and how the text the host and the device wrote is made fit to show and to log.
package usbhost

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/logtext"
)

// TextMax is the longest name that is shown or logged.
const TextMax = 120

// Text makes a name that the host's USB database or the device wrote fit to show and to log: its hidden characters are made visible, its
// white space is one space, and it is cut.
func Text(s string) string {
	s = strings.Join(strings.Fields(logtext.Visible(s)), " ")
	if utf8.RuneCountInString(s) > TextMax {
		s = string([]rune(s)[:TextMax]) + "..."
	}
	return s
}

// ID is the bus-address name of a device (`1-3`).
func ID(d iapi.ResourcesUSBDevice) string { return fmt.Sprintf("%d-%d", d.BusAddress, d.DeviceAddress) }

// Refusal is why a device is never attached ("" for one that may be): what the host can't give away or would not want to lose, and what the
// daemon's allow and deny lists say.
func Refusal(d iapi.ResourcesUSBDevice, cfg config.USB) string {
	for _, i := range d.Interfaces {
		if i.ClassID == 9 {
			return "a USB hub"
		}
	}
	if d.VendorID == "1d6b" {
		return "a root hub of the host (Linux Foundation)"
	}
	for _, i := range d.Interfaces {
		if i.ClassID == 3 && i.SubClassID == 1 {
			return "a keyboard or mouse (a boot interface of class HID): the host's own input devices can't be told from a spare one"
		}
	}
	return Listed(d.VendorID, d.ProductID, cfg)
}

// Listed is Refusal's part about the daemon's usb.allow and usb.deny, which needs nothing but the ids.
func Listed(vendor, product string, cfg config.USB) string {
	for _, p := range cfg.Deny {
		if config.USBPatternMatches(p, vendor, product) {
			return "listed in usb.deny of the daemon's configuration"
		}
	}
	if len(cfg.Allow) > 0 && !slices.ContainsFunc(cfg.Allow, func(p string) bool { return config.USBPatternMatches(p, vendor, product) }) {
		return "not listed in usb.allow of the daemon's configuration"
	}
	return ""
}

// Settings is what the daemon's configuration says, as the API shows it.
func Settings(c config.USB) api.USBSettings {
	s := api.USBSettings{Enabled: c.On(), Spec: c.Spec, AllowIsolated: c.AllowIsolated, Allow: slices.Clone(c.Allow), Deny: slices.Clone(c.Deny)}
	if s.Spec == "" {
		s.Spec = api.USBSpecRefuse
	}
	if s.Allow == nil {
		s.Allow = []string{}
	}
	if s.Deny == nil {
		s.Deny = []string{}
	}
	return s
}

// View is the API form of a device of the host, without who holds it.
func View(d iapi.ResourcesUSBDevice, c config.USB) api.USBHostDevice {
	v := api.USBHostDevice{ID: ID(d), Bus: int(d.BusAddress), Address: int(d.DeviceAddress), VendorID: d.VendorID, ProductID: d.ProductID,
		Vendor: Text(d.Vendor), Product: Text(d.Product), Serial: Text(d.Serial), Speed: d.Speed, Interfaces: []api.USBInterface{}, HeldBy: []api.USBHolder{}}
	for _, i := range d.Interfaces {
		v.Interfaces = append(v.Interfaces, api.USBInterface{Class: Text(i.Class), ClassID: int(i.ClassID), SubClassID: int(i.SubClassID), Driver: Text(i.Driver)})
	}
	v.Reason = Refusal(d, c)
	v.Attachable = v.Reason == ""
	return v
}

// SysRoot is where the kernel lists USB devices; a test points it elsewhere.
var SysRoot = "/sys/bus/usb/devices"

func sysText(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// SysfsSerial is the serial number of the device at a bus and device number, read from the host's sysfs. Incus 7.7's resources API
// reports every USB serial number as empty (it reads a file `iSerial`, and the attribute is `serial`), and its `usb` device matches on the
// real one, so a serial number can only come from here. "" when the device has none or sysfs can't be read (not Linux, no /sys).
func SysfsSerial(bus, addr uint64) string {
	ents, err := os.ReadDir(SysRoot)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), ":") { // an interface, not a device
			continue
		}
		dir := filepath.Join(SysRoot, e.Name())
		if sysText(dir, "busnum") == strconv.FormatUint(bus, 10) && sysText(dir, "devnum") == strconv.FormatUint(addr, 10) {
			return sysText(dir, "serial")
		}
	}
	return ""
}

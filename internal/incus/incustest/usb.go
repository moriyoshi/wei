package incustest

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
)

// USB devices: what `GET /1.0/resources` lists of the host's USB bus, and what Incus does with a `usb` device of an instance
// (doc/reference/devices_usb.md, internal/server/device/usb.go of Incus 7.7.0).
//
//   - A device entry matches every host device whose bus, device number, vendor, product and serial equal the entry's keys that are
//     set (usbIsOurDevice): an entry with only the ids takes twins too, and one with no ids at all takes every device.
//   - The ids are four lower-case hex digits; `required` and `attached` are booleans; busnum and devnum, uid and gid are numbers.
//   - Devices are hot-plugged: a running instance that has an entry has the matching devices passed in at once, and one that is
//     plugged in later. A stopped one gets them when it starts. `required: true` (not the default) makes a start fail when nothing
//     matches.
//
// ASSUMPTION: a device passed to a VM still shows in the host's resources (QEMU's host passthrough goes through libusb, which
// leaves it in /sys/bus/usb); a real Incus is where that is confirmed (the `host` target scenario in e2e/).

var usbHexRE = regexp.MustCompile(`^[0-9a-f]{4}$`)

// SetHostUSB replaces the list of USB devices the host has. Interfaces are as given.
func (f *Fake) SetHostUSB(devs []api.ResourcesUSBDevice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usb = slices.Clone(devs)
}

// PlugUSB adds a device to the host's bus, and passes it to the running instances that have a matching entry.
func (f *Fake) PlugUSB(d api.ResourcesUSBDevice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usb = append(f.usb, d)
}

// UnplugUSB removes the device at a bus address from the host.
func (f *Fake) UnplugUSB(bus, addr uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usb = slices.DeleteFunc(f.usb, func(d api.ResourcesUSBDevice) bool { return d.BusAddress == bus && d.DeviceAddress == addr })
}

// USBPassedTo lists the devices of the host that are passed into the instance now: for each `usb` entry it has (and that is
// `attached`), the matching devices, while it runs (a frozen one keeps them).
func (f *Fake) USBPassedTo(name string) []api.ResourcesUSBDevice {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil || (fi.inst.StatusCode != api.Running && fi.inst.StatusCode != api.Frozen) {
		return nil
	}
	return f.usbMatchLocked(fi.inst.Devices)
}

func (f *Fake) usbMatchLocked(dev map[string]map[string]string) []api.ResourcesUSBDevice {
	var out []api.ResourcesUSBDevice
	for _, d := range f.usb {
		for _, e := range dev {
			if e["type"] == "usb" && usbEntryMatches(e, d) && !slices.ContainsFunc(out, func(o api.ResourcesUSBDevice) bool {
				return o.BusAddress == d.BusAddress && o.DeviceAddress == d.DeviceAddress
			}) {
				out = append(out, d)
			}
		}
	}
	return out
}

// usbEntryMatches is usbIsOurDevice, with Incus's `attached` key.
func usbEntryMatches(e map[string]string, d api.ResourcesUSBDevice) bool {
	if v, ok := e["attached"]; ok && v != "" && v != "true" && v != "1" && v != "yes" && v != "on" {
		return false
	}
	return (e["vendorid"] == "" || e["vendorid"] == d.VendorID) &&
		(e["productid"] == "" || e["productid"] == d.ProductID) &&
		(e["serial"] == "" || e["serial"] == d.Serial) &&
		(e["busnum"] == "" || e["busnum"] == strconv.FormatUint(d.BusAddress, 10)) &&
		(e["devnum"] == "" || e["devnum"] == strconv.FormatUint(d.DeviceAddress, 10))
}

// ListUSBDevices implements incus.API.
func (f *Fake) ListUSBDevices(ctx context.Context) ([]api.ResourcesUSBDevice, error) {
	if err := f.begin("ListUSBDevices", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]api.ResourcesUSBDevice, len(f.usb))
	for i, d := range f.usb {
		d.Interfaces = slices.Clone(d.Interfaces)
		// What Incus 7.7 does: its resources API reads a sysfs file `iSerial`, which does not exist (the attribute is `serial`), so the
		// serial number of every USB device is empty here, while the `usb` device's own matching (on `serial`) sees the real one. Code that
		// pins by serial must read sysfs itself (USBSerialOf stands for that).
		d.Serial = ""
		out[i] = d
	}
	return out, nil
}

// validateUSB is the part of Incus's validateConfig that matters here.
func validateUSB(name string, d map[string]string) error {
	bad := func(key, why string) error {
		return incus.Errorf(http.StatusBadRequest, "Failed to validate device %q: Invalid value for device option %q: %s", name, key, why)
	}
	for _, k := range []string{"vendorid", "productid"} {
		if v := d[k]; v != "" && !usbHexRE.MatchString(v) {
			return bad(k, "Invalid value, must be four lower case hex characters")
		}
	}
	for _, k := range []string{"busnum", "devnum", "uid", "gid"} {
		if v := d[k]; v != "" {
			if _, err := strconv.ParseUint(v, 10, 32); err != nil {
				return bad(k, fmt.Sprintf("Invalid value %q, must be a number", v))
			}
		}
	}
	for _, k := range []string{"required", "attached"} {
		if v := d[k]; v != "" {
			switch strings.ToLower(v) {
			case "true", "false", "1", "0", "yes", "no", "on", "off":
			default:
				return bad(k, "Invalid value, must be a boolean")
			}
		}
	}
	for k := range d {
		switch k {
		case "type", "vendorid", "productid", "serial", "busnum", "devnum", "uid", "gid", "mode", "required", "attached":
		default:
			return incus.Errorf(http.StatusBadRequest, "Failed to validate device %q: Invalid device option %q", name, k)
		}
	}
	return nil
}

// checkUSBStartLocked is Incus starting the devices of an instance: a `required` entry that matches nothing fails the start.
func (f *Fake) checkUSBStartLocked(dev map[string]map[string]string) error {
	for name, e := range dev {
		if e["type"] != "usb" {
			continue
		}
		switch strings.ToLower(e["required"]) {
		case "true", "1", "yes", "on":
		default:
			continue
		}
		if !slices.ContainsFunc(f.usb, func(d api.ResourcesUSBDevice) bool { return usbEntryMatches(e, d) }) {
			return incus.Errorf(http.StatusBadRequest, "Failed to start device %q: Required USB device not found", name)
		}
	}
	return nil
}

// USBSerialOf is the serial number of the device at a bus address, as sysfs has it (`/sys/bus/usb/devices/*/serial`), which the
// resources API does not give (see ListUSBDevices). The engine's test rig uses it as the engine's reader of sysfs.
func (f *Fake) USBSerialOf(bus, addr uint64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.usb {
		if d.BusAddress == bus && d.DeviceAddress == addr {
			return d.Serial
		}
	}
	return ""
}

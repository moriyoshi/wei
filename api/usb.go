package api

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// USB: a person attaches one of the USB devices of the host to a machine, through an Incus `usb` device on the instance
// (docs/usb.md, .agents/docs/design/usb-redirect.md, "Option C as planned"). These are the shapes of the routes of tag `usb` in
// openapi.yaml; the spec's part is MachineSpec.USB and the machine's is Machine.USB.

// USBDevicePrefix starts the name of every Incus device that wei adds for an attachment (and USBKeyPrefix the instance config key
// of its record): a device without it is never touched. It is not `provision-`, whose devices `up` replaces from the spec.
const (
	USBDevicePrefix = "wei-usb-"
	USBKeyPrefix    = "user.wei.usb-"
)

// MaxUSBPerMachine is the most devices one machine may have attached (and a Vagrantfile list): a VM has few free ports.
const MaxUSBPerMachine = 8

// Who attached a device (USBAttachment.By).
const (
	USBByPerson      = "person"
	USBByVagrantfile = "vagrantfile"
)

// How the daemon treats the `usb` entries of a Vagrantfile (usb.spec).
const (
	USBSpecRefuse = "refuse"
	USBSpecHonor  = "honor"
)

// The codes of the USB routes (409 unless said).
const (
	// CodeUSBOff: the daemon's configuration turns USB attachment off (usb.enabled).
	CodeUSBOff = "usb_off"
	// CodeUSBInUse: the device is attached to another machine (or an Incus instance that is not a machine of ours); the text names it.
	CodeUSBInUse = "usb_device_in_use"
	// CodeUSBIsolated: the machine is isolated and the daemon does not allow USB on isolated machines (usb.allow_isolated).
	CodeUSBIsolated = "usb_isolated"
	// CodeUSBRefused: a device that is never attached (a hub, a boot keyboard or mouse) or that the daemon's allow and deny lists refuse.
	CodeUSBRefused = "usb_refused"
	// CodeUSBAmbiguous: `vendor:product` names more than one device on the host; the answer says which (by their bus-address ids).
	CodeUSBAmbiguous = "usb_ambiguous"
	// CodeUSBChanged: the device at that bus address is no longer the one the person chose (it was unplugged and another plugged in).
	CodeUSBChanged = "usb_device_changed"
	// CodeUSBSpec: a Vagrantfile has a `usb` entry and the daemon's usb.spec is refuse (400, on the field).
	CodeUSBSpec = "usb_spec_refused"
)

// USBSpec is an entry of the machine's `usb` list: a device the Vagrantfile wishes the machine to have. It counts only when the
// daemon's usb.spec is honor. Without a serial number it names every device of the two ids, which `up` refuses when the host has more
// than one.
type USBSpec struct {
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
	Serial    string `json:"serial,omitempty"`
}

var usbHexID = regexp.MustCompile(`^[0-9a-f]{4}$`)

// ValidUSBID reports whether s is a vendor or product id as Incus takes it: four lower-case hexadecimal digits.
func ValidUSBID(s string) bool { return usbHexID.MatchString(s) }

// ValidUSBSerial says that a serial number is short and has no control characters.
func ValidUSBSerial(s string) bool {
	if len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// USBSpecErrors judges the `usb` entries of machine number i (the list of mp, the machine's pointer). allow is whether the daemon honours
// them (usb.spec: honor); when it does not, the first entry is refused, naming the field and the setting.
func USBSpecErrors(list []USBSpec, mp string, allow bool) FieldErrors {
	var errs FieldErrors
	if len(list) == 0 {
		return nil
	}
	if !allow {
		return FieldErrors{{Pointer: mp + "/usb", Reason: "this daemon does not take USB devices from a Vagrantfile (usb.spec is refuse in its configuration); attach one with `wei usb attach`, or set usb.spec to honor", Code: CodeUSBSpec}}
	}
	if len(list) > MaxUSBPerMachine {
		errs = append(errs, FieldError{Pointer: mp + "/usb", Reason: fmt.Sprintf("at most %d devices", MaxUSBPerMachine)})
	}
	seen := map[string]bool{}
	for j, u := range list {
		p := fmt.Sprintf("%s/usb/%d", mp, j)
		if !ValidUSBID(u.VendorID) {
			errs = append(errs, FieldError{Pointer: p + "/vendor_id", Reason: "four lower-case hexadecimal digits (as `lsusb` shows: 0557)"})
		}
		if !ValidUSBID(u.ProductID) {
			errs = append(errs, FieldError{Pointer: p + "/product_id", Reason: "four lower-case hexadecimal digits (as `lsusb` shows: 2221)"})
		}
		if !ValidUSBSerial(u.Serial) {
			errs = append(errs, FieldError{Pointer: p + "/serial", Reason: "at most 128 characters, no control characters"})
		}
		k := u.VendorID + ":" + u.ProductID + ":" + u.Serial
		if seen[k] {
			errs = append(errs, FieldError{Pointer: p, Reason: "the same device is listed twice"})
		}
		seen[k] = true
	}
	return errs
}

// USBInterface is one interface of a host device, as the host's kernel describes it.
type USBInterface struct {
	// Class is the name of the class ("Human Interface Device"); ClassID its number (3, 8 for mass storage, 9 for a hub).
	Class      string `json:"class,omitempty"`
	ClassID    int    `json:"class_id"`
	SubClassID int    `json:"subclass_id"`
	// Driver is the kernel driver of the host that is bound to the interface now ("usbhid", "usb-storage"), when there is one.
	Driver string `json:"driver,omitempty"`
}

// USBHolder is a machine (or Incus instance) that has a device.
type USBHolder struct {
	Environment string `json:"environment,omitempty"`
	Machine     string `json:"machine,omitempty"`
	// Instance is the Incus instance of one that is not a wei machine (never set with Machine).
	Instance string `json:"instance,omitempty"`
}

// USBHostDevice is a USB device that the host has, as Incus lists it. Its text comes from the host's USB database and from the
// device: it is shown cleaned and never acted on.
type USBHostDevice struct {
	// ID names the device for `wei usb attach`: the bus and the address, `1-3`. It changes when the device is plugged in again.
	ID        string `json:"id"`
	Bus       int    `json:"bus"`
	Address   int    `json:"address"`
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
	Vendor    string `json:"vendor,omitempty"`
	Product   string `json:"product,omitempty"`
	// Serial is the device's serial number, when it has one. It is a fingerprint: it is shown to the person and kept with the
	// attachment, and is in no log.
	Serial     string         `json:"serial,omitempty"`
	Speed      float64        `json:"speed_mbit,omitempty"`
	Interfaces []USBInterface `json:"interfaces"`
	// Attachable is false for a device that is never attached, and Reason says why (a hub, a boot keyboard or mouse, a device the
	// daemon's usb.allow and usb.deny refuse).
	Attachable bool   `json:"attachable"`
	Reason     string `json:"reason,omitempty"`
	// HeldBy lists the machines that have a USB device matching this one now (usually none or one).
	HeldBy []USBHolder `json:"held_by"`
}

// USBSettings is what the daemon's configuration says about USB, so that a page can explain a refusal before it happens.
type USBSettings struct {
	Enabled       bool     `json:"enabled"`
	Spec          string   `json:"spec"`
	AllowIsolated bool     `json:"allow_isolated"`
	Allow         []string `json:"allow"`
	Deny          []string `json:"deny"`
}

// USBHostList is GET /usb.
type USBHostList struct {
	Devices  []USBHostDevice `json:"devices"`
	Settings USBSettings     `json:"settings"`
}

// USBAttachment is a USB device of the host that a machine has. It is a `usb` device of the Incus instance that wei added.
type USBAttachment struct {
	// ID names it for `wei usb detach` and the DELETE route: the vendor and product ids and six hexadecimal digits that tell twins apart.
	ID        string `json:"id"`
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
	Vendor    string `json:"vendor,omitempty"`
	Product   string `json:"product,omitempty"`
	// Serial is what the device was matched by, when it has one; never in the change log.
	Serial string `json:"serial,omitempty"`
	// Bus and Address are set when the device was matched by its place on the host (it has no serial number, or has a twin): the
	// attachment then ends when it is plugged into another port.
	Bus     int `json:"bus,omitempty"`
	Address int `json:"address,omitempty"`
	// By is who attached it: person or vagrantfile.
	By string    `json:"by"`
	At time.Time `json:"at"`
	// Present says whether the host has a device that matches now. Absent when it was not looked up (in Machine.usb).
	Present *bool `json:"present,omitempty"`
}

// USBAttachRequest is the body of POST .../usb.
type USBAttachRequest struct {
	// Device is a host device's ID (`1-3`) or its ids (`0557:2221`), which must name exactly one device of the host.
	Device string `json:"device"`
	// VendorID and ProductID, when set, must be those of the device that Device names now: a page that showed a list sends them so
	// that a device plugged in again in between is not taken for the one that was chosen.
	VendorID  string `json:"vendor_id,omitempty"`
	ProductID string `json:"product_id,omitempty"`
}

var (
	usbBusAddr = regexp.MustCompile(`^([0-9]{1,4})-([0-9]{1,4})$`)
	usbIDs     = regexp.MustCompile(`^([0-9a-fA-F]{4}):([0-9a-fA-F]{4})$`)
)

// USBTarget is how a person named a device: by bus and address, or by ids.
type USBTarget struct {
	Bus, Address int
	ByAddress    bool
	VendorID     string
	ProductID    string
}

// ParseUSBTarget reads `1-3` or `0557:2221` (either case).
func ParseUSBTarget(s string) (USBTarget, bool) {
	s = strings.TrimSpace(s)
	if m := usbBusAddr.FindStringSubmatch(s); m != nil {
		var t USBTarget
		bus, err1 := strconv.Atoi(m[1])
		addr, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil {
			return USBTarget{}, false // a number too large for an int
		}
		t.Bus, t.Address = bus, addr
		t.ByAddress = true
		return t, true
	}
	if m := usbIDs.FindStringSubmatch(s); m != nil {
		return USBTarget{VendorID: strings.ToLower(m[1]), ProductID: strings.ToLower(m[2])}, true
	}
	return USBTarget{}, false
}

// Validate checks the request's own fields (what the host has is the engine's to say).
func (r USBAttachRequest) Validate() FieldErrors {
	var errs FieldErrors
	if _, ok := ParseUSBTarget(r.Device); !ok {
		errs = append(errs, FieldError{Pointer: "/device", Reason: "a bus and address such as 1-3 (as `wei usb list` shows) or ids such as 0557:2221"})
	}
	if r.VendorID != "" && !ValidUSBID(r.VendorID) {
		errs = append(errs, FieldError{Pointer: "/vendor_id", Reason: "four lower-case hexadecimal digits"})
	}
	if r.ProductID != "" && !ValidUSBID(r.ProductID) {
		errs = append(errs, FieldError{Pointer: "/product_id", Reason: "four lower-case hexadecimal digits"})
	}
	return errs
}

// Actions of a ChangeUSB entry.
const (
	ChangeUSBAttach  = "attach"
	ChangeUSBDetach  = "detach"
	ChangeUSBRefused = "refused"
)

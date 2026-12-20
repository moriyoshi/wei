package api

import (
	"fmt"
	"strings"
	"time"
)

// USB redirection: a person's USB device, in their browser (WebUSB), used inside a virtual machine through QEMU's usbredir
// (.agents/docs/design/usb-redirect.md, "Option A", phase 1: the protocol and the daemon; the page comes later). These are the shapes of the
// routes `.../machines/{machine}/usb-redirects` of tag `usb` in openapi.yaml. The host's own USB devices (USBAttachment) are another thing.
//
// A redirection is a session of its own: it does not need the screen viewer open and it does not survive a reload of the page. The grant
// is the request that makes it: one device, one machine, the interfaces that go and the ones that don't. It never holds the device's
// serial number.

// The most devices that can be redirected into one machine at once: QEMU's usb-redir devices in an Incus VM are three.
const USBRedirectSlots = 3

// MaxUSBRedirectInterfaces bounds the interfaces of a grant (the tables of the protocol hold 32 endpoints).
const MaxUSBRedirectInterfaces = 32

// USBRedirectFirstConnectTimeout is how long a new redirection waits for its WebSocket before it ends.
const USBRedirectFirstConnectTimeout = 30 * time.Second

// Codes of the redirection routes.
const (
	// CodeUSBRedirectSlots: the machine has its three USB slots in use (409; the field is `/machine/usb_slots`).
	CodeUSBRedirectSlots = "usb_slots_full"
)

// States of a redirection (USBRedirect.State).
const (
	// USBRedirectWaiting: the grant was made and the browser has not connected the channel yet.
	USBRedirectWaiting = "waiting"
	// USBRedirectConnecting: the channel is linked to the machine and the device is being presented.
	USBRedirectConnecting = "connecting"
	// USBRedirectAttached: the machine has the device.
	USBRedirectAttached = "attached"
)

// Actions of a ChangeUSB entry for a redirection (the same kind as the host's devices; its subject is vendor:product and its detail says
// that the device came from the browser).
const (
	ChangeUSBRedirect   = "redirect"
	ChangeUSBUnredirect = "unredirect"
)

// USBRedirectInterface is an interface of the device, as the browser's WebUSB describes it.
type USBRedirectInterface struct {
	Number     int `json:"number" api:"required,min=0,max=255"`
	ClassID    int `json:"class_id" api:"min=0,max=255"`
	SubClassID int `json:"subclass_id" api:"min=0,max=255"`
	ProtocolID int `json:"protocol_id" api:"min=0,max=255"`
}

// USBRedirectRequest is the body of POST .../usb-redirects: the grant.
type USBRedirectRequest struct {
	VendorID  string `json:"vendor_id" api:"required,pattern=usbid"`
	ProductID string `json:"product_id" api:"required,pattern=usbid"`
	// Name is what the page calls the device (the product name). It comes from hardware: it is cleaned and shortened, and shown, never
	// acted on.
	Name string `json:"name,omitempty" api:"maxlen=64"`
	// ClassID is the device's class (bDeviceClass), 0 when the classes are those of its interfaces.
	ClassID int `json:"class_id" api:"min=0,max=255"`
	// Configuration is the value of the device's configuration that the page selected; the machine can't select another.
	Configuration int `json:"configuration" api:"required,min=1,max=255"`
	// Interfaces are the interfaces that the machine gets; Hidden are the numbers of the device's other interfaces, which are left out of
	// the device the machine sees.
	Interfaces []USBRedirectInterface `json:"interfaces" api:"required,minitems=1,maxitems=32"`
	Hidden     []int                  `json:"hidden_interfaces,omitempty" api:"maxitems=32"`
}

// usbProtectedClasses are the interface classes that WebUSB does not let a page claim (audio, HID, mass storage, hub, smart card, video,
// audio/video, wireless controller). A grant for one is refused: the browser would fail, and a guest would be given a way to the person's
// keyboard or disks if some browser did not.
var usbProtectedClasses = map[int]string{0x01: "audio", 0x03: "HID", 0x08: "mass storage", 0x09: "hub", 0x0b: "smart card", 0x0e: "video", 0x10: "audio/video", 0xe0: "wireless controller"}

// Validate checks what the request says of itself.
func (r USBRedirectRequest) Validate() FieldErrors {
	var errs FieldErrors
	if c, ok := usbProtectedClasses[r.ClassID]; ok {
		errs = append(errs, FieldError{Pointer: "/class_id", Reason: "a " + c + " device can't be redirected: browsers don't let a page use it"})
	}
	seen := map[int]bool{}
	for i, f := range r.Interfaces {
		p := fmt.Sprintf("/interfaces/%d", i)
		if seen[f.Number] {
			errs = append(errs, FieldError{Pointer: p + "/number", Reason: "the interface is listed twice"})
		}
		seen[f.Number] = true
		if c, ok := usbProtectedClasses[f.ClassID]; ok {
			errs = append(errs, FieldError{Pointer: p + "/class_id", Reason: "an interface of class " + c + " can't be redirected: browsers don't let a page use it (list it under hidden_interfaces)"})
		}
	}
	for i, n := range r.Hidden {
		p := fmt.Sprintf("/hidden_interfaces/%d", i)
		switch {
		case n < 0 || n > 255:
			errs = append(errs, FieldError{Pointer: p, Reason: "an interface number is 0 to 255"})
		case seen[n]:
			errs = append(errs, FieldError{Pointer: p, Reason: "the interface is both granted and hidden"})
		}
	}
	return errs
}

// Subject is the device as the change log names it: vendor:product.
func (r USBRedirectRequest) Subject() string {
	return strings.ToLower(r.VendorID) + ":" + strings.ToLower(r.ProductID)
}

// USBRedirectStats is what the daemon saw go by on a redirection's channel. It holds no content.
type USBRedirectStats struct {
	PacketsToMachine   int64 `json:"packets_to_machine"`
	PacketsFromMachine int64 `json:"packets_from_machine"`
	BytesToMachine     int64 `json:"bytes_to_machine"`
	BytesFromMachine   int64 `json:"bytes_from_machine"`
	// ThrottledMsToMachine and ThrottledMsFromMachine are how long, in milliseconds, each direction was held back to stay within
	// its rate budget (the daemon stops reading until the budget is back; nothing is dropped).
	ThrottledMsToMachine   int64 `json:"throttled_ms_to_machine"`
	ThrottledMsFromMachine int64 `json:"throttled_ms_from_machine"`
}

// USBRedirect is a redirection as the list shows it.
type USBRedirect struct {
	ID         string                 `json:"id"`
	VendorID   string                 `json:"vendor_id"`
	ProductID  string                 `json:"product_id"`
	Name       string                 `json:"name,omitempty"`
	ClassID    int                    `json:"class_id"`
	Interfaces []USBRedirectInterface `json:"interfaces"`
	Hidden     []int                  `json:"hidden_interfaces"`
	// State is waiting, connecting or attached.
	State string `json:"state"`
	// Slot is the machine's USB channel (0 to 2) the redirection has, once it is linked.
	Slot      *int      `json:"slot,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// By is who made it: web or socket.
	By    string           `json:"by"`
	Stats USBRedirectStats `json:"stats"`
}

// USBRedirectCreated is the answer to POST .../usb-redirects: the redirection and the ticket that opens its channel on the web UI
// listener. The ticket is a secret.
type USBRedirectCreated struct {
	USBRedirect
	Ticket    string    `json:"ticket"`
	ExpiresAt time.Time `json:"expires_at"`
}

// USBRedirectList is GET .../usb-redirects.
type USBRedirectList struct {
	Sessions []USBRedirect `json:"sessions"`
	// Slots is how many devices the machine can have redirected at once, and Used how many it has (a redirection waiting for its channel
	// counts).
	Slots int `json:"slots"`
	Used  int `json:"used"`
	// Available says whether a redirection can be made now, and Reason says why not, in words for a person.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

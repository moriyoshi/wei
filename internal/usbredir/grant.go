package usbredir

// GrantInterface is an interface a person let the machine have.
type GrantInterface struct {
	Number   uint8
	Class    uint8
	SubClass uint8
	Protocol uint8
}

// Grant is what a person agreed to give a machine: one device, with the interfaces that go and the ones that don't. It never holds the
// device's serial number. The usb-host passes only the Interfaces to the guest (it hides the rest by rewriting the configuration
// descriptor), and the daemon's Guard checks that what the host says about the device is no more than this.
type Grant struct {
	VendorID  uint16
	ProductID uint16
	// Class is the device's bDeviceClass (0 when the classes are per interface).
	Class uint8
	// Configuration is the configuration the grant describes; a guest may not select another.
	Configuration uint8
	Interfaces    []GrantInterface
	// Hidden are the numbers of the device's interfaces that are not given (the browser can't claim them, or the person left them out).
	Hidden []uint8
}

// Allows says whether the interface number is one of the interfaces that go to the guest.
func (g *Grant) Allows(n uint8) bool {
	for _, i := range g.Interfaces {
		if i.Number == n {
			return true
		}
	}
	return false
}

// Interface returns the granted interface with that number.
func (g *Grant) Interface(n uint8) (GrantInterface, bool) {
	for _, i := range g.Interfaces {
		if i.Number == n {
			return i, true
		}
	}
	return GrantInterface{}, false
}

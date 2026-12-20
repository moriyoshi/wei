package usbredir

import "context"

// Setup is the setup packet of a control transfer.
type Setup struct {
	RequestType, Request uint8
	Value, Index, Length uint16
}

// Device is the physical device, as the usb-host side needs it. A WebUSB adapter implements it in the browser; FakeDevice does in
// tests. Every method that waits takes the context of the one request, which is cancelled when the machine cancels the packet
// (cancel_data_packet) or the link ends; a cancelled transfer returns StatusCancelled.
//
// The interfaces the guest may use are claimed by the implementation (WebUSB: claimInterface for each interface of the grant, before
// the Host starts, and again after SetConfiguration); the Host never asks for an interface that the grant does not name.
type Device interface {
	// Info is the device's state now: its ids, and the interfaces of the active configuration. Cheap; the Host asks again after
	// SetConfiguration, SetAlt and Reset.
	Info() DeviceInfo
	// Control runs a control transfer on endpoint 0. For an OUT request (RequestType's top bit clear) out is the data, for an IN
	// request the answer is at most Setup.Length bytes.
	Control(ctx context.Context, s Setup, out []byte) ([]byte, Status)
	// Transfer runs one bulk or interrupt transfer: for an OUT endpoint it writes out, for an IN endpoint it reads at most inLen
	// bytes.
	Transfer(ctx context.Context, ep uint8, out []byte, inLen int) ([]byte, Status)
	// SetConfiguration selects a configuration and claims the interfaces the grant names in it.
	SetConfiguration(ctx context.Context, value uint8) Status
	// SetAlt selects an alternate setting of an interface.
	SetAlt(ctx context.Context, iface, alt uint8) Status
	// ClearHalt clears a halt (stall) on an endpoint.
	ClearHalt(ctx context.Context, ep uint8) Status
	// Reset resets the device.
	Reset(ctx context.Context) Status
	// Gone is closed when the device is unplugged.
	Gone() <-chan struct{}
	// Close gives the device back: it releases the interfaces and closes it.
	Close() error
}

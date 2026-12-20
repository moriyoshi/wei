package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

// USB is what the REST layer needs for the host's USB devices going into machines (docs/usb.md). An engine that does not have it
// answers the routes with 501. The calls are for a person: `by` is "web" or "socket" (what the REST layer knows of the listener) and
// goes to the change log.
type USB interface {
	// USBHostDevices lists the host's USB devices with whether each can be attached and who holds it. A Conflict with api.CodeUSBOff
	// when the daemon's configuration turns USB off.
	USBHostDevices(ctx context.Context) (api.USBHostList, error)
	// USBAttachments lists the devices a machine has, with whether the host has each now.
	USBAttachments(ctx context.Context, env, machine string) ([]api.USBAttachment, error)
	// USBAttach gives the machine a device of the host. NotFound for a machine or device that doesn't exist; Conflict, with a code
	// (api.CodeUSBInUse, CodeUSBIsolated, CodeUSBRefused, CodeUSBAmbiguous, CodeUSBChanged, CodeUSBOff), for what the rules refuse.
	USBAttach(ctx context.Context, env, machine string, req api.USBAttachRequest, by string) (api.USBAttachment, error)
	// USBDetach takes a device off the machine: device is the attachment's ID, or its ids (`0557:2221`) when the machine has one
	// such, or its bus-address. NotFound when it has none.
	USBDetach(ctx context.Context, env, machine, device, by string) (api.USBAttachment, error)
}

package client

import (
	"context"
	neturl "net/url"

	"github.com/moriyoshi/wei/api"
)

// HostUSB is GET /usb: the host's USB devices, which can be attached and who holds them.
func (c *Client) HostUSB(ctx context.Context) (api.USBHostList, error) {
	var out api.USBHostList
	err := c.do(ctx, "GET", "/usb", nil, &out)
	return out, err
}

// MachineUSB lists the host's USB devices a machine has.
func (c *Client) MachineUSB(ctx context.Context, env, machine string) ([]api.USBAttachment, error) {
	var out []api.USBAttachment
	err := c.do(ctx, "GET", machinePath(env, machine)+"/usb", nil, &out)
	return out, err
}

// AttachUSB gives a machine a USB device of the host. Only a person does this.
func (c *Client) AttachUSB(ctx context.Context, env, machine string, req api.USBAttachRequest) (api.USBAttachment, error) {
	var out api.USBAttachment
	err := c.do(ctx, "POST", machinePath(env, machine)+"/usb", req, &out)
	return out, err
}

// DetachUSB takes a device off a machine: device is the attachment's ID, `vendor:product` or the bus and address.
func (c *Client) DetachUSB(ctx context.Context, env, machine, device string) error {
	return c.do(ctx, "DELETE", machinePath(env, machine)+"/usb/"+neturl.PathEscape(device), nil, nil)
}

package vagrantcli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// UsbCmd is `usb`: the USB devices of the host, and giving one to a machine (docs/usb.md). Only a person does this: a Vagrantfile can
// wish for a device only when the daemon's usb.spec says so, and there is no MCP tool. A bare `usb` is `usb list`.
type UsbCmd struct {
	List   UsbListCmd   `cmd:"" default:"withargs" help:"Lists the USB devices of the host, whether each can be attached, and which machine has it."`
	Status UsbStatusCmd `cmd:"" help:"Shows the USB devices that machines have."`
	Attach UsbAttachCmd `cmd:"" help:"Gives a machine a USB device of the host."`
	Detach UsbDetachCmd `cmd:"" help:"Takes a USB device off a machine; it goes back to the host."`
}

type UsbListCmd struct{}

func usbSpeed(mbit float64) string {
	switch {
	case mbit <= 0:
		return ""
	case mbit >= 1000:
		return fmt.Sprintf("%g Gbit/s", mbit/1000)
	}
	return fmt.Sprintf("%g Mbit/s", mbit)
}

func usbHolders(h []api.USBHolder) string {
	var w []string
	for _, x := range h {
		if x.Machine != "" {
			w = append(w, x.Environment+"/"+x.Machine)
		} else {
			w = append(w, "Incus instance "+x.Instance)
		}
	}
	return strings.Join(w, ", ")
}

func (c *UsbListCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	l, err := s.cl.HostUSB(s.ctx)
	if err != nil {
		return usbError(err)
	}
	if s.ui.mr {
		for _, d := range l.Devices {
			s.ui.Record(d.ID, "usb-device", d.VendorID+":"+d.ProductID, d.Vendor, d.Product, fmt.Sprint(d.Attachable), d.Reason, usbHolders(d.HeldBy))
		}
		return nil
	}
	if len(l.Devices) == 0 {
		s.ui.Say("The host has no USB devices. (On WSL, attach one with `usbipd attach --wsl` in Windows first.)")
		return nil
	}
	for _, d := range l.Devices {
		name := strings.TrimSpace(d.Vendor + " " + d.Product)
		if name == "" {
			name = "(unnamed device)"
		}
		line := fmt.Sprintf("%-7s %s:%s  %s", d.ID, d.VendorID, d.ProductID, name)
		if sp := usbSpeed(d.Speed); sp != "" {
			line += "  " + sp
		}
		switch {
		case len(d.HeldBy) > 0:
			line += "  [attached to " + usbHolders(d.HeldBy) + "]"
		case !d.Attachable:
			line += "  [not attachable: " + d.Reason + "]"
		}
		s.ui.Say(line)
	}
	if !l.Settings.Enabled {
		s.ui.Warn("", "USB is turned off in the daemon's configuration (usb.enabled).")
	}
	return nil
}

type UsbStatusCmd struct {
	machineArgs
}

func (c *UsbStatusCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: true}, c.Machines)
	if err != nil {
		return err
	}
	listed := false
	for _, mi := range ts.Selected {
		list, err := s.cl.MachineUSB(s.ctx, ts.Env, mi.Name)
		if err != nil {
			return usbError(err)
		}
		for _, a := range list {
			listed = true
			if s.ui.mr {
				s.ui.Record(mi.Name, "usb-attached", a.ID, a.VendorID+":"+a.ProductID, a.Vendor, a.Product, a.By, fmt.Sprint(a.Present != nil && *a.Present))
				continue
			}
			name := strings.TrimSpace(a.Vendor + " " + a.Product)
			line := fmt.Sprintf("%-20s %s:%s  %-34s %s (by %s)", ts.Env+"/"+mi.Name, a.VendorID, a.ProductID, name, a.ID, a.By)
			if a.Present != nil && !*a.Present {
				line += "  [not plugged in now]"
			}
			s.ui.Say(line)
		}
	}
	if !listed && !s.ui.mr {
		s.ui.Say("No machine has a USB device.")
	}
	return nil
}

type UsbAttachCmd struct {
	Machine string `arg:"" name:"machine" help:"The machine, by name or ID."`
	Device  string `arg:"" name:"device" help:"The device: its bus and address as 'usb list' shows (1-3), or its ids (0557:2221) when the host has only one."`
}

func (c *UsbAttachCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: oneMachine, needsIncus: true}, []string{c.Machine})
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		a, err := s.cl.AttachUSB(s.ctx, ts.Env, mi.Name, api.USBAttachRequest{Device: c.Device})
		if err != nil {
			return usbError(err)
		}
		name := strings.TrimSpace(a.Vendor + " " + a.Product)
		s.ui.Info(mi.Name, fmt.Sprintf("Attached %s:%s %s (%s).", a.VendorID, a.ProductID, name, a.ID))
		if a.Bus != 0 {
			s.ui.Info(mi.Name, "The device has no serial number of its own (or has a twin): it is matched by its place, so another port ends the attachment.")
		}
	}
	return nil
}

type UsbDetachCmd struct {
	Machine string `arg:"" name:"machine" help:"The machine, by name or ID."`
	Device  string `arg:"" name:"device" help:"The device: its id from 'usb status', its ids (0557:2221) when the machine has one such, or its bus and address."`
}

func (c *UsbDetachCmd) Run(s *session) error {
	ts, err := s.targets(targetSpec{mode: oneMachine, needsIncus: true}, []string{c.Machine})
	if err != nil {
		return err
	}
	for _, mi := range ts.Selected {
		if err := s.cl.DetachUSB(s.ctx, ts.Env, mi.Name, c.Device); err != nil {
			return usbError(err)
		}
		s.ui.Info(mi.Name, "Detached "+c.Device+".")
	}
	return nil
}

// usbError says a refusal in the words of the command line (the daemon's text already names the machine, the device and the setting).
func usbError(err error) error {
	var ce *client.Error
	if client.IsNotFound(err) || errors.As(err, &ce) && ce.Code != "" {
		return failf("%s", err.Error())
	}
	return err
}

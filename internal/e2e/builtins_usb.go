package e2e

import (
	"encoding/json"
	"errors"
	"os"

	"go.starlark.net/starlark"
)

// The USB scenarios (docs/usb.md). A real host has the devices that are plugged into it; the fake engine has the ones a scenario says.

// usbPaths is implemented by a target whose engine reads the host's USB devices from a file of the runner (the fake target).
type usbPaths interface {
	// USBFile is the JSON file of the devices: a list of what Incus's resources API gives for the USB bus.
	USBFile() string
}

func usbBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "usb_fake_host", Usage: "usb_fake_host(devices)",
			Doc: "Fake target only: sets the USB devices the fake host has, replacing the earlier ones. `devices` is a list of dicts as Incus's resources API gives them: `bus_address`, `device_address`, `vendor_id`, `product_id` (four lower-case hexadecimal digits), `vendor`, `product`, `serial` and `interfaces` (each with `class_id` and `subclass_id`; class 9 is a hub, class 3 with subclass 1 a keyboard or mouse). An empty list unplugs everything. A real target has the devices that are plugged into the computer: a scenario for it reads them with `GET /usb` and skips when there is none to use.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var devices starlark.Value
				if err := starlark.UnpackArgs("usb_fake_host", args, kwargs, "devices", &devices); err != nil {
					return nil, err
				}
				up, ok := s.target.(usbPaths)
				if !ok {
					return nil, errors.New("usb_fake_host works on the fake target only: this target's host has the USB devices that are plugged into it")
				}
				g, err := fromStarlark(devices)
				if err != nil {
					return nil, err
				}
				if _, ok := g.([]any); !ok {
					return nil, errors.New("devices is not a list")
				}
				b, _ := json.Marshal(g)
				return starlark.None, os.WriteFile(up.USBFile(), b, 0o600)
			}},
	}
}

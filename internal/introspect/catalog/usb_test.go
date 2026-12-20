package catalog

import "testing"

// A machine's AI agent can never be granted a tool that attaches the host's USB devices (docs/usb.md): a person does that.
func TestUSBIsNeverGrantable(t *testing.T) {
	for _, n := range []string{"usb", "usb_attach", "usb_list", "USB_detach"} {
		if why, never := Never(n); !never || why == "" {
			t.Errorf("%s should be on the never list", n)
		}
		if err := CheckName(n); err == nil {
			t.Errorf("%s should not be grantable", n)
		}
	}
}

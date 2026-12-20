package vagrantcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

const usbHost = `[
 {"bus_address":1,"device_address":3,"vendor_id":"0483","product_id":"df11","vendor":"STMicroelectronics","product":"DFU Mode","serial":"SECRET-SERIAL","speed":12,"interfaces":[{"class_id":254}]},
 {"bus_address":1,"device_address":1,"vendor_id":"1d6b","product_id":"0002","vendor":"Linux Foundation","product":"2.0 root hub","speed":480,"interfaces":[{"class_id":9}]},
 {"bus_address":2,"device_address":5,"vendor_id":"10c4","product_id":"ea60","vendor":"Silicon Labs","product":"CP210x","interfaces":[{"class_id":255}]},
 {"bus_address":2,"device_address":6,"vendor_id":"10c4","product_id":"ea60","vendor":"Silicon Labs","product":"CP210x","interfaces":[{"class_id":255}]}
]`

func usbRig(t *testing.T) *run {
	t.Helper()
	f := filepath.Join(t.TempDir(), "usb.json")
	if err := os.WriteFile(f, []byte(usbHost), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(enginetest.USBHostEnv, f)
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web"), machine("db")}})
	p.must("up")
	return p
}

func TestUSBListAttachDetach(t *testing.T) {
	p := usbRig(t)
	out := p.must("usb").out // a bare `usb` is `usb list`
	contains(t, "usb", out, "1-3", "0483:df11", "STMicroelectronics DFU Mode", "12 Mbit/s", "[not attachable: ", "hub")
	lacks(t, "usb", out, "SECRET-SERIAL")
	if got := p.must("usb", "list").out; got != out {
		t.Errorf("list is the default: %q", got)
	}

	res := p.must("usb", "attach", "web", "1-3")
	contains(t, "attach", res.out, "Attached 0483:df11")
	lacks(t, "attach", res.out, "matched by its place")
	contains(t, "list", p.must("usb", "list").out, "[attached to ")
	contains(t, "status", p.must("usb", "status").out, "0483:df11", "by person")
	lacks(t, "status", p.must("usb", "status").out, "SECRET-SERIAL")

	// The refusals say why, and the exit status is not 0.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"attach", "db", "1-3"}, "web"},        // one device, one machine
		{[]string{"attach", "db", "1-1"}, "hub"},        // a hub
		{[]string{"attach", "db", "10c4:ea60"}, "2-5"},  // two have these ids
		{[]string{"attach", "db", "8-8"}, "no USB"},     // nothing there
		{[]string{"attach", "db", "garbage"}, "device"}, // not a device name
	} {
		res = p.do(append([]string{"usb"}, c.args...)...)
		if res.code == 0 || !strings.Contains(res.errOut+res.out, c.want) {
			t.Errorf("%v: %d %s%s", c.args, res.code, res.out, res.errOut)
		}
	}

	// A twin is matched by its place, and the command says so.
	contains(t, "twin", p.must("usb", "attach", "db", "2-6").out, "matched by its place")

	// Machine-readable.
	mr := p.must("usb", "list", "--machine-readable").out
	contains(t, "machine-readable", mr, "usb-device", "0483:df11")
	lacks(t, "machine-readable", mr, "SECRET-SERIAL")

	contains(t, "detach", p.must("usb", "detach", "web", "0483:df11").out, "Detached")
	if res = p.do("usb", "detach", "web", "0483:df11"); res.code == 0 {
		t.Errorf("nothing left to detach: %s%s", res.out, res.errOut)
	}
	contains(t, "status", p.must("usb", "status", "web").out, "No machine has a USB device")
}

func TestUSBOffIsSaid(t *testing.T) {
	f := filepath.Join(t.TempDir(), "usb.json")
	_ = os.WriteFile(f, []byte("[]"), 0o600)
	t.Setenv(enginetest.USBHostEnv, f)
	r := startRigWith(t, func(o *daemon.Options) { off := false; o.Config.USB.Enabled = &off })
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	res := p.do("usb")
	if res.code == 0 || !strings.Contains(res.errOut, "usb.enabled") {
		t.Errorf("%d %s%s", res.code, res.out, res.errOut)
	}
}

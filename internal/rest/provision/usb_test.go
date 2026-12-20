package provision_test

import (
	"strings"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

func hostDev(bus, addr uint64, vid, pid, serial string, class uint64) iapi.ResourcesUSBDevice {
	return iapi.ResourcesUSBDevice{BusAddress: bus, DeviceAddress: addr, VendorID: vid, ProductID: pid, Serial: serial, Vendor: "V", Product: "P",
		Interfaces: []iapi.ResourcesUSBDeviceInterface{{ClassID: class}}}
}

// usbEnv is an environment "shop" whose machines are running, over a host with a board, a hub and two identical adapters.
func usbEnv(t *testing.T, origin string, honor bool, cfg config.USB) *env {
	t.Helper()
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		d.USBSpecHonored = honor
		f := d.Engine.(*enginetest.Fake)
		f.SetUSB(cfg, nil)
		f.SetHostUSB([]iapi.ResourcesUSBDevice{hostDev(1, 3, "0483", "df11", "SECRET-SERIAL", 254), hostDev(1, 1, "1d6b", "0002", "", 9),
			hostDev(2, 5, "10c4", "ea60", "", 255), hostDev(2, 6, "10c4", "ea60", "", 255)})
	})
	e.put("shop")
	if r := e.do("POST", "/environments/shop/:up", `{}`); r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	} else {
		e.waitOp(r)
	}
	return e
}

func TestUSBThroughTheAPI(t *testing.T) {
	e := usbEnv(t, "", false, config.USB{})
	m := "/environments/shop/machines/"
	r := e.do("GET", "/usb", nil)
	if r.status != 200 || len(r.meta()["devices"].([]any)) != 4 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if s := r.meta()["settings"].(map[string]any); s["spec"] != "refuse" || s["enabled"] != true {
		t.Errorf("settings: %v", s)
	}

	for _, c := range []struct {
		body   string
		status int
		code   string
		field  string
	}{
		{`{"device":"1-1"}`, 409, api.CodeUSBRefused, ""},
		{`{"device":"7-7"}`, 404, "", ""},
		{`{"device":"10c4:ea60"}`, 409, api.CodeUSBAmbiguous, ""},
		{`{"device":"1-3","vendor_id":"aaaa"}`, 409, api.CodeUSBChanged, ""},
		{`{"device":"nonsense"}`, 400, "", "/device"},
		{`{}`, 400, "", "/device"},
		{`{"device":"1-3","colour":"red"}`, 400, "", ""},
	} {
		r = e.do("POST", m+"web/usb", c.body)
		if r.status != c.status || (c.code != "" && r.meta()["code"] != c.code) || (c.field != "" && !strings.Contains(string(r.raw), c.field)) {
			t.Errorf("%s: %d %s", c.body, r.status, r.raw)
		}
	}
	if r = e.do("POST", m+"nosuch/usb", `{"device":"1-3"}`); r.status != 404 {
		t.Errorf("a machine that is not there: %d %s", r.status, r.raw)
	}

	r = e.do("POST", m+"web/usb", `{"device":"0483:df11"}`)
	if r.status != 201 || r.meta()["by"] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	if r = e.do("POST", m+"db/usb", `{"device":"1-3"}`); r.status != 409 || r.meta()["code"] != api.CodeUSBInUse || !strings.Contains(string(r.raw), "web") {
		t.Errorf("one device, one machine, and the refusal names the machine: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", m+"web/usb", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", m+"web", nil); r.status != 200 || r.meta()["usb"] == nil {
		t.Errorf("the machine says it has the device: %d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", m+"web/usb/"+id, nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", m+"web/usb/"+id, nil); r.status != 404 {
		t.Errorf("twice: %d %s", r.status, r.raw)
	}
}

func TestUSBIsDecidedOnASecureOriginOnly(t *testing.T) {
	e := usbEnv(t, "http://192.0.2.7:8460", false, config.USB{})
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/environments/shop/machines/web/usb", `{"device":"1-3"}`},
		{"DELETE", "/environments/shop/machines/web/usb/x", ``},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if r := e.do("GET", "/usb", nil); r.status != 200 {
		t.Errorf("looking is not deciding: %d %s", r.status, r.raw)
	}
}

func TestUSBTurnedOffAndTheIsolatedMachine(t *testing.T) {
	off := false
	e := usbEnv(t, "", false, config.USB{Enabled: &off})
	if r := e.do("GET", "/usb", nil); r.status != 409 || r.meta()["code"] != api.CodeUSBOff {
		t.Errorf("%d %s", r.status, r.raw)
	}
	e = usbEnv(t, "", false, config.USB{})
	body := specBody()
	body["machines"].([]any)[1].(map[string]any)["egress"] = map[string]any{"isolation": "alone"}
	if r := e.do("PUT", "/environments/shop", body); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("POST", "/environments/shop/machines/db/usb", `{"device":"1-3"}`)
	if r.status != 409 || r.meta()["code"] != api.CodeUSBIsolated || !strings.Contains(string(r.raw), "isolation") {
		t.Errorf("an isolated machine: %d %s", r.status, r.raw)
	}
}

// A Vagrantfile's `usb` is refused naming the field unless the daemon honors it, and the refusal changes nothing.
func TestUSBSpecEntriesAreRefusedUnlessHonored(t *testing.T) {
	spec := func() map[string]any {
		b := specBody()
		b["machines"].([]any)[0].(map[string]any)["usb"] = []any{map[string]any{"vendor_id": "0483", "product_id": "df11"}}
		return b
	}
	e := newEnvAt(t, provision.Socket, "")
	r := e.do("PUT", "/environments/shop", spec())
	if r.status != 400 || len(r.fields()) != 1 || r.fields()[0]["pointer"] != "/machines/0/usb" || r.fields()[0]["code"] != api.CodeUSBSpec {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop", nil); r.status != 404 {
		t.Errorf("nothing was stored: %d %s", r.status, r.raw)
	}
	e = newEnvAt(t, provision.Socket, "", func(d *provision.Deps) { d.USBSpecHonored = true })
	if r = e.do("PUT", "/environments/shop", spec()); r.status != 200 {
		t.Errorf("honored: %d %s", r.status, r.raw)
	}
	// A wish that is not well formed is refused either way, naming the field.
	b := spec()
	b["machines"].([]any)[0].(map[string]any)["usb"] = []any{map[string]any{"vendor_id": "ZZZZ", "product_id": "df11"}}
	if r = e.do("PUT", "/environments/shop", b); r.status != 400 || !strings.Contains(string(r.raw), "/machines/0/usb/0/vendor_id") {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

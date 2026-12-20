package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the daemon sends for the USB routes is what api/openapi.yaml says (as for egress: egress_contract_test.go).
func TestUSBJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(0, 0)
	present := true
	hostFull := USBHostDevice{ID: "1-3", Bus: 1, Address: 3, VendorID: "0557", ProductID: "2221", Vendor: "v", Product: "p", Serial: "s", Speed: 12,
		Interfaces: []USBInterface{{Class: "c", ClassID: 3, SubClassID: 1, Driver: "d"}}, Attachable: true, Reason: "r", HeldBy: []USBHolder{{Environment: "e", Machine: "m", Instance: "i"}}}
	hostZero := USBHostDevice{Interfaces: []USBInterface{}, HeldBy: []USBHolder{}}
	att := USBAttachment{ID: "i", VendorID: "0557", ProductID: "2221", Vendor: "v", Product: "p", Serial: "s", Bus: 1, Address: 3, By: "person", At: when, Present: &present}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"USBInterface", USBInterface{Class: "c", ClassID: 3, SubClassID: 1, Driver: "d"}, USBInterface{}},
		{"USBHolder", USBHolder{Environment: "e", Machine: "m", Instance: "i"}, USBHolder{}},
		{"USBHostDevice", hostFull, hostZero},
		{"USBSettings", USBSettings{Enabled: true, Spec: "honor", AllowIsolated: true, Allow: []string{"*:*"}, Deny: []string{"1:2"}}, USBSettings{Allow: []string{}, Deny: []string{}}},
		{"USBHostList", USBHostList{Devices: []USBHostDevice{hostFull}}, USBHostList{Devices: []USBHostDevice{}}},
		{"USBAttachment", att, USBAttachment{}},
		{"USBAttachRequest", USBAttachRequest{Device: "1-3", VendorID: "0557", ProductID: "2221"}, USBAttachRequest{}},
		{"USBSpec", USBSpec{VendorID: "0557", ProductID: "2221", Serial: "s"}, USBSpec{}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		keys := func(v any) []string {
			b, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			var ks []string
			for k := range m {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			return ks
		}
		zero := keys(c.zero)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it (omitempty?): sent %v", c.schema, r, zero)
			}
		}
		for _, k := range keys(c.full) {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(keys(c.full), p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}

func TestUSBSpecErrors(t *testing.T) {
	ok := []USBSpec{{VendorID: "0557", ProductID: "2221"}, {VendorID: "0557", ProductID: "2221", Serial: "A1"}}
	if errs := USBSpecErrors(ok, "/machines/0", true); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
	if errs := USBSpecErrors(nil, "/machines/0", false); len(errs) != 0 {
		t.Fatalf("no entries is no refusal: %v", errs)
	}
	errs := USBSpecErrors(ok, "/machines/2", false)
	if len(errs) != 1 || errs[0].Pointer != "/machines/2/usb" || errs[0].Code != CodeUSBSpec || !strings.Contains(errs[0].Reason, "usb.spec") {
		t.Fatalf("refused, naming the field and the setting: %v", errs)
	}
	for _, c := range []struct {
		name string
		in   []USBSpec
		ptr  string
	}{
		{"upper case", []USBSpec{{VendorID: "0A57", ProductID: "2221"}}, "/machines/0/usb/0/vendor_id"},
		{"short", []USBSpec{{VendorID: "0557", ProductID: "221"}}, "/machines/0/usb/0/product_id"},
		{"serial with a control character", []USBSpec{{VendorID: "0557", ProductID: "2221", Serial: "a\nb"}}, "/machines/0/usb/0/serial"},
		{"twice", []USBSpec{ok[0], ok[0]}, "/machines/0/usb/1"},
	} {
		got := USBSpecErrors(c.in, "/machines/0", true)
		if len(got) != 1 || got[0].Pointer != c.ptr {
			t.Errorf("%s: want one error at %s, got %v", c.name, c.ptr, got)
		}
	}
	many := make([]USBSpec, MaxUSBPerMachine+1)
	for i := range many {
		many[i] = USBSpec{VendorID: "0557", ProductID: "22" + string(rune('0'+i/10)) + string(rune('0'+i%10))}
	}
	if got := USBSpecErrors(many, "/machines/0", true); len(got) == 0 {
		t.Error("too many entries are refused")
	}
}

func TestParseUSBTarget(t *testing.T) {
	for in, want := range map[string]USBTarget{
		"1-3":       {Bus: 1, Address: 3, ByAddress: true},
		"001-012":   {Bus: 1, Address: 12, ByAddress: true},
		"0557:2221": {VendorID: "0557", ProductID: "2221"},
		"0A57:ABCD": {VendorID: "0a57", ProductID: "abcd"},
	} {
		got, ok := ParseUSBTarget(in)
		if !ok || got != want {
			t.Errorf("%q: %+v %v, want %+v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "1", "1-", "0557", "0557:22", "x-y", "1-3-4", "../../x", "0557:2221/extra"} {
		if _, ok := ParseUSBTarget(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
	if errs := (USBAttachRequest{Device: "nope"}).Validate(); len(errs) != 1 || errs[0].Pointer != "/device" {
		t.Errorf("%v", errs)
	}
}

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

// What the daemon sends for the redirection routes is what api/openapi.yaml says.
func TestUSBRedirectJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
				AllOf      []struct {
					Required   []string                  `yaml:"required"`
					Properties map[string]map[string]any `yaml:"properties"`
				} `yaml:"allOf"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	slot := 1
	ifs := []USBRedirectInterface{{Number: 0, ClassID: 255, SubClassID: 1, ProtocolID: 2}}
	full := USBRedirect{ID: "i", VendorID: "1209", ProductID: "7e10", Name: "n", ClassID: 255, Interfaces: ifs, Hidden: []int{1}, State: USBRedirectAttached,
		Slot: &slot, CreatedAt: time.Unix(0, 0), By: "web", Stats: USBRedirectStats{PacketsToMachine: 1}}
	zero := USBRedirect{Interfaces: []USBRedirectInterface{}, Hidden: []int{}}
	for _, c := range []struct {
		schema     string
		full, zero any
	}{
		{"USBRedirectInterface", ifs[0], USBRedirectInterface{}},
		{"USBRedirectRequest", USBRedirectRequest{VendorID: "1209", ProductID: "7e10", Name: "n", ClassID: 255, Configuration: 1, Interfaces: ifs, Hidden: []int{1}}, USBRedirectRequest{}},
		{"USBRedirectStats", full.Stats, USBRedirectStats{}},
		{"USBRedirect", full, zero},
		{"USBRedirectCreated", USBRedirectCreated{USBRedirect: full, Ticket: "t", ExpiresAt: time.Unix(0, 0)}, USBRedirectCreated{USBRedirect: zero}},
		{"USBRedirectList", USBRedirectList{Sessions: []USBRedirect{full}, Slots: 3, Used: 1, Available: true, Reason: "r"}, USBRedirectList{Sessions: []USBRedirect{}}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		props, required := sch.Properties, sch.Required
		if props == nil {
			props = map[string]map[string]any{}
		}
		for _, a := range sch.AllOf { // USBRedirectCreated: the schema above plus two fields
			for k, v := range a.Properties {
				props[k] = v
			}
			required = append(required, a.Required...)
		}
		if c.schema == "USBRedirectCreated" {
			for _, k := range []string{"id", "state", "stats", "by", "created_at"} { // the allOf's first part
				props[k] = nil
			}
			props["vendor_id"], props["product_id"], props["name"], props["class_id"], props["interfaces"], props["hidden_interfaces"], props["slot"] = nil, nil, nil, nil, nil, nil, nil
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
		zk := keys(c.zero)
		for _, r := range required {
			if !slices.Contains(zk, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it: %v", c.schema, r, zk)
			}
		}
		for _, k := range keys(c.full) {
			if _, ok := props[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range props {
			if !slices.Contains(keys(c.full), p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}

func TestUSBRedirectRequestValidate(t *testing.T) {
	ok := USBRedirectRequest{VendorID: "1209", ProductID: "7e10", Configuration: 1, Interfaces: []USBRedirectInterface{{Number: 0, ClassID: 255}, {Number: 1, ClassID: 2}}, Hidden: []int{2}}
	if errs := ok.Validate(); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
	for name, c := range map[string]struct {
		mut func(*USBRedirectRequest)
		ptr string
	}{
		"hub":            {func(r *USBRedirectRequest) { r.ClassID = 9 }, "/class_id"},
		"HID":            {func(r *USBRedirectRequest) { r.Interfaces[0].ClassID = 3 }, "/interfaces/0/class_id"},
		"mass storage":   {func(r *USBRedirectRequest) { r.Interfaces[1].ClassID = 8 }, "/interfaces/1/class_id"},
		"twice":          {func(r *USBRedirectRequest) { r.Interfaces[1].Number = 0 }, "/interfaces/1/number"},
		"hidden granted": {func(r *USBRedirectRequest) { r.Hidden = []int{1} }, "/hidden_interfaces/0"},
	} {
		r := ok
		r.Interfaces = slices.Clone(ok.Interfaces)
		c.mut(&r)
		errs := r.Validate()
		if len(errs) != 1 || errs[0].Pointer != c.ptr {
			t.Errorf("%s: want one error at %s, got %v", name, c.ptr, errs)
		}
	}
	// The request has no field for a serial number: a body that has one is refused, naming it.
	var req USBRedirectRequest
	errs := DecodeRequest([]byte(`{"vendor_id":"1209","product_id":"7e10","configuration":1,"interfaces":[{"number":0}],"serial":"X"}`), &req)
	if len(errs) != 1 || !strings.Contains(errs[0].Pointer, "serial") {
		t.Errorf("serial: %v", errs)
	}
}

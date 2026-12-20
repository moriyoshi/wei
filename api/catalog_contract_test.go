package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the daemon sends and takes for the catalog is what api/openapi.yaml says (as for volumes: see volume_contract_test.go).
func TestCatalogJSONMatchesTheContract(t *testing.T) {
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
	box := CatalogBox{Version: "13", Type: MachineContainer, Built: true, BoxID: "abc", RecipeHash: "h", BuiltRecipeHash: "g", BuiltAt: &when, Outdated: true, Reason: "r"}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"CatalogSource", CatalogSource{Name: "base", Version: "13", Type: MachineVM}, CatalogSource{}},
		{"CatalogBoxCreate", CatalogBoxCreate{Catalog: CatalogSource{Name: "base"}, Force: true}, CatalogBoxCreate{}},
		{"BoxCatalogRef", BoxCatalogRef{Entry: "base", RecipeHash: "h"}, BoxCatalogRef{}},
		{"CatalogService", CatalogService{Ports: []ServicePort{{Name: "p", Port: 1}}, CredentialsVolume: "v", CredentialsKeys: []string{"k"}, Connection: "c"},
			CatalogService{Ports: []ServicePort{}, CredentialsKeys: []string{}}},
		{"LifecycleDecl", LifecycleDecl{Launcher: &LifecycleLauncherDecl{Unit: "k3s.service", RestartTimeout: 300}, Ready: &LifecycleReadyDecl{TCP: 1, Exec: []string{"x"}}, Data: "/d",
			Hooks: map[string]LifecycleHookDecl{"upgrade": {Script: "u.sh", Timeout: 5, From: []string{"1"}}}}, LifecycleDecl{}},
		{"Parameter", Parameter{Name: "o", Title: "t", Description: "d", When: ParameterWhenMachine, Required: true, Default: "x", Pattern: "p", MaxLength: 9, Secret: true, Multiline: true, Apply: ParameterApplyRefuse}, Parameter{}},
		{"MachineLifecycle", MachineLifecycle{Supported: true, Phase: LifecyclePhaseIdle, Launcher: &MachineLauncher{Kind: "unit", State: ServiceReady, RestartTimeout: 300},
			Pending: []PendingParameter{{Name: "n", Apply: ParameterApplyRestart}}, Last: &LifecycleLast{Hook: "configure", OK: false, Refused: true, Exit: new(int), At: time.Unix(0, 0)}}, MachineLifecycle{}},
		{"PendingParameter", PendingParameter{Name: "n", Apply: ParameterApplyRestart}, PendingParameter{}},
		{"MachineParameter", MachineParameter{Name: "n", Title: "t", Value: "v", Truncated: true, Apply: ParameterApplyNone}, MachineParameter{}},
		{"RestartAppRequest", RestartAppRequest{}, RestartAppRequest{}},
		{"ServicePort", ServicePort{Name: "p", Port: 1}, ServicePort{}},
		{"ServiceCredentials", ServiceCredentials{Volume: "v", Path: "/p", Keys: []string{"k"}}, ServiceCredentials{Keys: []string{}}},
		{"ServiceStatus", ServiceStatus{Entry: "e", Version: "1", State: ServiceReady, Detail: "d", Watching: true, Ports: []ServicePort{{Name: "p", Port: 1}}, Connection: "c", Credentials: &ServiceCredentials{}},
			ServiceStatus{Ports: []ServicePort{}}},
		{"CatalogProblem", CatalogProblem{Origin: "/etc/wei/catalogs", Path: "x.yaml", Entry: "x", Pointer: "/grants/0", Reason: "r"}, CatalogProblem{}},
		{"CatalogVersion", CatalogVersion{Version: "13", Default: true}, CatalogVersion{}},
		{"CatalogBox", box, CatalogBox{}},
		{"CatalogEntry", CatalogEntry{Name: "base", Box: "wei/base", Title: "t", Description: "d", Licence: "l", Upstream: "u", Preview: true, Origin: "built-in", Grants: []string{"nesting"}, PluginImage: "gossip", SuggestedPlugins: []string{"certs"},
			Types: []MachineType{MachineContainer}, Arch: []string{"amd64"}, Supported: true, Egress: []string{"a:80"}, Versions: []CatalogVersion{{Version: "13"}}, Boxes: []CatalogBox{box}, Parameters: []Parameter{{Name: "o"}}, Lifecycle: &LifecycleDecl{Data: "/d"},
			Service: &CatalogService{Ports: []ServicePort{{Name: "p", Port: 1}}, CredentialsVolume: "v", CredentialsKeys: []string{"k"}, Connection: "c"}},
			CatalogEntry{Types: []MachineType{}, Arch: []string{}, Egress: []string{}, Versions: []CatalogVersion{}, Boxes: []CatalogBox{}}},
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
	b := doc.Components.Schemas["Box"]
	if _, ok := b.Properties["catalog"]; !ok {
		t.Error("Box has no catalog in the contract")
	}
}

func TestCatalogBoxCreateIsDecodedStrictly(t *testing.T) {
	var ok CatalogBoxCreate
	if errs := DecodeRequest([]byte(`{"catalog":{"name":"base","version":"13","type":"vm"},"force":true}`), &ok); len(errs) > 0 || ok.Catalog.Name != "base" || ok.Catalog.Type != MachineVM || !ok.Force {
		t.Fatalf("%+v %v", ok, errs)
	}
	for body, ptr := range map[string]string{
		`{"catalog":{"name":"wei/base"}}`:           "/catalog/name",
		`{"catalog":{"name":"Base"}}`:               "/catalog/name",
		`{"catalog":{}}`:                            "/catalog/name",
		`{"catalog":{"name":"base","type":"lxc"}}`:  "/catalog/type",
		`{"catalog":{"name":"base","edition":"1"}}`: "/catalog/edition",
		`{"catalog":{"name":"base"},"upload":"x"}`:  "/upload",
	} {
		var c CatalogBoxCreate
		errs := DecodeRequest([]byte(body), &c)
		found := false
		for _, e := range errs {
			found = found || e.Pointer == ptr
		}
		if !found {
			t.Errorf("%s: want a refusal naming %s; got %v", body, ptr, errs)
		}
	}
}

package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A box suggests plugins (.agents/docs/design/box-plugin-suggestions.md): the contract says so on the box, on the add and on the change, and the
// decoder refuses what is wrong naming /suggested_plugins/N.
func TestBoxSuggestedPluginsAreInTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string       `yaml:"required"`
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Box", "BoxAdd", "BoxSuggestedPlugins", "CatalogEntry"} {
		if _, ok := doc.Components.Schemas[s].Properties["suggested_plugins"]; !ok {
			t.Errorf("%s has no suggested_plugins in the contract", s)
		}
	}
	if r := doc.Components.Schemas["BoxSuggestedPlugins"].Required; len(r) != 1 || r[0] != "suggested_plugins" {
		t.Errorf("the change needs the list, even an empty one: %v", r)
	}
	if _, ok := doc.Paths["/boxes/{id}/suggested-plugins"]["put"]; !ok {
		t.Error("the contract has no PUT /boxes/{id}/suggested-plugins")
	}
	// The same shape on the wire.
	b, _ := json.Marshal(Box{SuggestedPlugins: []string{"certs"}})
	if !strings.Contains(string(b), `"suggested_plugins":["certs"]`) {
		t.Errorf("%s", b)
	}
	if b, _ := json.Marshal(Box{}); strings.Contains(string(b), "suggested_plugins") {
		t.Errorf("a box that suggests nothing says nothing: %s", b)
	}
}

func TestBoxAddSuggestedPluginsAreRefusedNamingTheField(t *testing.T) {
	var ok BoxAdd
	if errs := DecodeRequest([]byte(`{"name":"images:debian/13","suggested_plugins":["certs","gossip"]}`), &ok); len(errs) > 0 || len(ok.SuggestedPlugins) != 2 {
		t.Fatalf("%+v %v", ok, errs)
	}
	var none BoxAdd
	if errs := DecodeRequest([]byte(`{"name":"images:debian/13"}`), &none); len(errs) > 0 || none.SuggestedPlugins != nil {
		t.Fatalf("%+v %v", none, errs)
	}
	nine := `["a","b","c","d","e","f","g","h","i"]`
	for body, ptr := range map[string]string{
		`{"name":"x:y","suggested_plugins":["certs","Not A Plugin"]}`: "/suggested_plugins/1",
		`{"name":"x:y","suggested_plugins":["certs","certs"]}`:        "/suggested_plugins/1",
		`{"name":"x:y","suggested_plugins":[""]}`:                     "/suggested_plugins/0",
		`{"name":"x:y","suggested_plugins":[7]}`:                      "/suggested_plugins/0",
		`{"name":"x:y","suggested_plugins":"certs"}`:                  "/suggested_plugins",
		`{"name":"x:y","suggested_plugins":` + nine + `}`:             "/suggested_plugins",
	} {
		var r BoxAdd
		if !refusedAt(DecodeRequest([]byte(body), &r), ptr) {
			t.Errorf("%s: want a refusal naming %s", body, ptr)
		}
	}
}

func TestBoxSuggestedPluginsBodyNeedsTheList(t *testing.T) {
	var ok BoxSuggestedPlugins
	if errs := DecodeRequest([]byte(`{"suggested_plugins":[]}`), &ok); len(errs) > 0 || len(ok.SuggestedPlugins) != 0 {
		t.Fatalf("an empty list says none: %v", errs)
	}
	for body, ptr := range map[string]string{
		`{}`: "/suggested_plugins",
		`{"suggested_plugins":["certs","certs"]}`: "/suggested_plugins/1",
		`{"suggested_plugins":[],"force":true}`:   "/force",
	} {
		var r BoxSuggestedPlugins
		errs := DecodeRequest([]byte(body), &r)
		if !refusedAt(errs, ptr) {
			t.Errorf("%s: want a refusal naming %s; got %v", body, ptr, errs)
		}
	}
}

func refusedAt(errs FieldErrors, ptr string) bool {
	for _, e := range errs {
		if e.Pointer == ptr {
			return true
		}
	}
	return false
}

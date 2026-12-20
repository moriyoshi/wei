package provision_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// shipsTwo is a plugin service that ships certs and gossip.
type shipsTwo struct{ *stubPlugins }

func (shipsTwo) Shipped() []api.ShippedPlugin {
	return []api.ShippedPlugin{
		{Name: "certs", Title: "Certs", Manifest: api.PluginManifest{Hash: "h1"}, Source: api.PluginSource{Kind: api.PluginSourceBuiltin}},
		{Name: "gossip", Title: "Gossip", Manifest: api.PluginManifest{Hash: "h1"}, Source: api.PluginSource{Kind: api.PluginSourceBuiltin}},
	}
}

func suggestEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, provision.Socket, func(d *provision.Deps) { d.Plugins = shipsTwo{newStubPlugins()} })
}

func suggestedOf(e *env, name string) []any {
	e.t.Helper()
	for _, b := range e.do("GET", "/boxes", nil).body["metadata"].([]any) {
		m := b.(map[string]any)
		if m["name"] == name {
			l, _ := m["suggested_plugins"].([]any)
			return l
		}
	}
	e.t.Fatalf("no box %s", name)
	return nil
}

// A box suggests plugins when it is added, and a person changes them afterwards; a box that suggests none says nothing.
func TestAddingABoxWithSuggestedPluginsAndChangingThem(t *testing.T) {
	e := suggestEnv(t)
	op := e.waitOp(e.do("POST", "/boxes", map[string]any{"name": "team/web", "suggested_plugins": []any{"gossip", "certs"}}))
	if op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
	if got := suggestedOf(e, "team/web"); len(got) != 2 || got[0] != "gossip" || got[1] != "certs" {
		t.Fatalf("%v", got)
	}
	e.waitOp(e.do("POST", "/boxes", map[string]any{"name": "team/plain"}))
	if got := suggestedOf(e, "team/plain"); got != nil {
		t.Fatalf("a box that said nothing suggests nothing: %v", got)
	}
	var id string
	for _, b := range e.do("GET", "/boxes", nil).body["metadata"].([]any) {
		if m := b.(map[string]any); m["name"] == "team/web" {
			id = m["id"].(string)
		}
	}
	r := e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{"suggested_plugins": []any{"certs"}})
	if r.status != 200 || !slices.Equal(toStrings(r.meta()["suggested_plugins"]), []string{"certs"}) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := suggestedOf(e, "team/web"); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	r = e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{"suggested_plugins": []any{}})
	if r.status != 200 || r.meta()["suggested_plugins"] != nil {
		t.Fatalf("an empty list says none: %d %s", r.status, r.raw)
	}
	// The launch is unchanged by a suggestion: nothing is turned on by a launch that asks for nothing.
	if op := e.waitOp(e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch"})); op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
}

func toStrings(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		out = append(out, x.(string))
	}
	return out
}

// Each refusal names the field. Nothing is added or changed by a refused request.
func TestSuggestedPluginRefusalsNameTheField(t *testing.T) {
	e := suggestEnv(t)
	id := e.boxID("team/web", "")
	nine := []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
	for _, c := range []struct {
		what    string
		list    any
		pointer string
	}{
		{"a plugin nobody ships", []any{"certs", "nothing"}, "/suggested_plugins/1"},
		{"a third-party name", []any{"pgbackup"}, "/suggested_plugins/0"},
		{"a name that is not a plugin's", []any{"Not A Name"}, "/suggested_plugins/0"},
		{"a plugin listed twice", []any{"certs", "certs"}, "/suggested_plugins/1"},
		{"too many", nine, "/suggested_plugins"},
		{"not a list", "certs", "/suggested_plugins"},
	} {
		put := e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{"suggested_plugins": c.list})
		if put.status != 400 || !hasPointer(put.fields(), c.pointer) {
			t.Errorf("change, %s: %d %s (want %s)", c.what, put.status, put.raw, c.pointer)
		}
		add := e.do("POST", "/boxes", map[string]any{"name": "team/new", "suggested_plugins": c.list})
		if add.status != 400 || !hasPointer(add.fields(), c.pointer) {
			t.Errorf("add, %s: %d %s (want %s)", c.what, add.status, add.raw, c.pointer)
		}
	}
	if got := suggestedOf(e, "team/web"); got != nil {
		t.Errorf("a refused change changed the box: %v", got)
	}
	for _, b := range e.do("GET", "/boxes", nil).body["metadata"].([]any) {
		if b.(map[string]any)["name"] == "team/new" {
			t.Error("a refused add made a box")
		}
	}
	if r := e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{}); r.status != 400 || !hasPointer(r.fields(), "/suggested_plugins") {
		t.Errorf("the list is needed: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/boxes/0123456789ab/suggested-plugins", map[string]any{"suggested_plugins": []any{"certs"}}); r.status != 404 {
		t.Errorf("an unknown box: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/boxes/NOT-AN-ID/suggested-plugins", map[string]any{"suggested_plugins": []any{}}); r.status != 400 {
		t.Errorf("a bad id: %d %s", r.status, r.raw)
	}
}

// Without a plugin service nothing can be validated: a list is refused (plugins_unavailable), an empty one is the same as none.
func TestSuggestedPluginsWithoutAPluginService(t *testing.T) {
	e := newEnv(t, provision.Socket)
	id := e.boxID("team/web", "")
	r := e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{"suggested_plugins": []any{"certs"}})
	if r.status != 409 || r.meta()["code"] != api.CodePluginsUnavailable {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/boxes", map[string]any{"name": "team/new", "suggested_plugins": []any{"certs"}}); r.status != 409 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/boxes/"+id+"/suggested-plugins", map[string]any{"suggested_plugins": []any{}}); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// A box made from a running machine (docs/cli.md#package): a running machine needs live or stop_first, which exclude each other; the plugins it
// suggests are checked as for any box and named by field; a live copy suggests what was asked, leaves the machine running, and a stop first leaves it halted.
func TestPackageARunningMachineLiveOrStoppedAndWithSuggestions(t *testing.T) {
	e := suggestEnv(t)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	pkg := "/environments/shop/machines/web/:package"
	state := func() any { return e.do("GET", "/environments/shop/machines/web", nil).meta()["state"] }

	if r := e.do("POST", pkg, map[string]any{"box": "mine"}); r.status != 409 {
		t.Fatalf("a running machine without live or stop_first: %d %s", r.status, r.raw)
	}
	r := e.do("POST", pkg, map[string]any{"box": "mine", "live": true, "stop_first": true})
	if r.status != 400 || !strings.Contains(string(r.raw), "/stop_first") {
		t.Fatalf("both: %d %s", r.status, r.raw)
	}
	r = e.do("POST", pkg, map[string]any{"box": "mine", "live": true, "suggested_plugins": []any{"gossip", "nothing"}})
	if r.status != 400 || !strings.Contains(string(r.raw), "/suggested_plugins/1") {
		t.Fatalf("an unknown plugin: %d %s", r.status, r.raw)
	}
	r = e.do("POST", pkg, map[string]any{"box": "mine", "live": true, "suggested_plugins": []any{"certs", "certs"}})
	if r.status != 400 || !strings.Contains(string(r.raw), "/suggested_plugins/1") {
		t.Fatalf("a plugin twice: %d %s", r.status, r.raw)
	}
	for _, b := range e.do("GET", "/boxes", nil).body["metadata"].([]any) {
		if b.(map[string]any)["name"] == "mine" {
			t.Fatalf("a refused request made a box: %v", b)
		}
	}

	op := e.waitOp(e.do("POST", pkg, map[string]any{"box": "mine", "live": true, "suggested_plugins": []any{"certs"}}))
	if op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
	if state() != "running" {
		t.Fatalf("a live copy changed the machine: %v", state())
	}
	if got := suggestedOf(e, "mine"); len(got) != 1 || got[0] != "certs" {
		t.Fatalf("suggestions: %v", got)
	}

	op = e.waitOp(e.do("POST", pkg, map[string]any{"box": "clean", "stop_first": true}))
	if op["status"] != "succeeded" || state() != "poweroff" {
		t.Fatalf("stop first: %v %v", op["status"], state())
	}
	if got := suggestedOf(e, "clean"); got != nil {
		t.Fatalf("a box that said nothing suggests nothing: %v", got)
	}
}

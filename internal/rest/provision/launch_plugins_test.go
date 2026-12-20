package provision_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// launchEnv is an environment with a plugin service that knows certs (the manifest hash h1) and the box that launches are made from.
func launchEnv(t *testing.T, origin string) (*env, *stubPlugins, string) {
	t.Helper()
	s := newStubPlugins()
	s.extra = map[string]bool{"gossip": true}
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) { d.Plugins = s })
	return e, s, e.boxID("team/web", "")
}

func plug(name, accept string) map[string]any { return map[string]any{"name": name, "accept": accept} }

// A launch turns its plugins on as a person, in the new environment, after the environment is stored and before its machine starts.
func TestLaunchTurnsPluginsOn(t *testing.T) {
	e, s, id := launchEnv(t, "")
	var seen string
	s.onEnable = func(env, name string) {
		// Called inside the launch: the environment is there, and its machine is not started.
		got := e.do("GET", "/environments/"+env, nil)
		ms, _ := got.meta()["machines"].([]any)
		if got.status != 200 || len(ms) != 1 {
			seen = "no environment yet: " + string(got.raw)
			return
		}
		seen = ms[0].(map[string]any)["state"].(string)
	}
	op := e.waitOp(e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": []any{plug("certs", "h1"), plug("gossip", "h1")}}))
	if op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
	if seen != "not_created" {
		t.Errorf("the machine was %q when the plugin was turned on", seen)
	}
	if !slices.Equal(s.enabled, []string{"scratch/certs", "scratch/gossip"}) {
		t.Errorf("turned on: %v", s.enabled)
	}
	if !slices.Equal(s.by, []string{"person", "person"}) {
		t.Errorf("who: %v", s.by)
	}
	if !s.on["scratch/certs"] || !s.on["scratch/gossip"] {
		t.Errorf("on: %v", s.on)
	}
}

// What is wrong with one entry refuses the launch, naming the entry's field, and nothing is made: no environment, no plugin turned on.
func TestLaunchPluginsRefusals(t *testing.T) {
	e, s, id := launchEnv(t, "")
	s.on["scratch/certs"] = true // left over from an environment of the name
	many := make([]any, 9)
	for i := range many {
		many[i] = plug("certs", "h1")
	}
	for _, c := range []struct {
		what    string
		plugins any
		pointer string
	}{
		{"a plugin nobody ships", []any{plug("nothing", "h1")}, "/plugins/0/name"},
		{"a name that is not a plugin's", []any{plug("Not A Name", "h1")}, "/plugins/0/name"},
		{"a hash that is not the manifest's", []any{plug("gossip", "old")}, "/plugins/0/accept"},
		{"no hash", []any{map[string]any{"name": "gossip"}}, "/plugins/0/accept"},
		{"a plugin listed twice", []any{plug("gossip", "h1"), plug("gossip", "h1")}, "/plugins/1/name"},
		{"a plugin that is on already", []any{plug("certs", "h1")}, "/plugins/0/name"},
		{"machines for a built-in plugin", []any{map[string]any{"name": "gossip", "accept": "h1", "machines": map[string]any{"all": true}}}, "/plugins/0/machines"},
		{"a scope that says nothing", []any{map[string]any{"name": "gossip", "accept": "h1", "machines": map[string]any{"names": []any{}}}}, "/plugins/0/machines"},
		{"a scope of all and a list", []any{map[string]any{"name": "gossip", "accept": "h1", "machines": map[string]any{"all": true, "names": []any{"scratch"}}}}, "/plugins/0/machines/names"},
		{"a machine the launch does not make", []any{map[string]any{"name": "gossip", "accept": "h1", "machines": map[string]any{"names": []any{"other"}}}}, "/plugins/0/machines/names/0"},
		{"a package that is not a digest", []any{map[string]any{"name": "gossip", "accept": "h1", "package": "abc"}}, "/plugins/0/package"},
		{"too many", many, "/plugins"},
		{"not a list", map[string]any{"name": "certs"}, "/plugins"},
	} {
		r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": c.plugins})
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || !hasPointer(fs, c.pointer) {
			t.Errorf("%s: %d %s (want %s)", c.what, r.status, r.raw, c.pointer)
		}
		if g := e.do("GET", "/environments/scratch", nil); g.status != 404 {
			t.Errorf("%s: the refused launch made an environment: %d", c.what, g.status)
		}
		if len(s.enabled) != 0 {
			t.Errorf("%s: a plugin was turned on: %v", c.what, s.enabled)
		}
	}
}

func hasPointer(fs []map[string]any, want string) bool {
	for _, f := range fs {
		if f["pointer"] == want {
			return true
		}
	}
	return false
}

// A person turns plugins on: plain http at another computer's address is refused, as the enable call refuses it, and no environment is made.
func TestLaunchPluginsNeedASecureOrigin(t *testing.T) {
	e, s, id := launchEnv(t, "http://192.0.2.7:8460")
	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": []any{plug("certs", "h1")}})
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if g := e.do("GET", "/environments/scratch", nil); g.status != 404 || len(s.by) != 0 {
		t.Errorf("a refused launch did something: %d %v", g.status, s.by)
	}
	// The same launch without plugins is not held to it.
	e.waitOp(e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "plain"}))
}

// A daemon without a plugin service has no plugin to turn on: the launch says so and makes nothing.
func TestLaunchPluginsNeedThePluginService(t *testing.T) {
	e := newEnv(t, provision.Socket)
	id := e.boxID("team/web", "")
	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": []any{plug("certs", "h1")}})
	if r.status != 409 || r.meta()["code"] != api.CodePluginsUnavailable {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if g := e.do("GET", "/environments/scratch", nil); g.status != 404 {
		t.Errorf("%d", g.status)
	}
}

// A plugin that can't be turned on when the environment is stored undoes the launch: the ones turned on before it are turned off with their data,
// and the environment is not left behind.
func TestLaunchPluginsAreAllOrNothing(t *testing.T) {
	e, s, id := launchEnv(t, "")
	s.setFail = map[string]error{"gossip": &plugin.Refusal{Status: 409, Code: api.CodePoolWithoutQuotas, Message: "this pool keeps no limits", Pointer: "/volumes"}}
	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": []any{plug("certs", "h1"), plug("gossip", "h1")}})
	if r.status != 409 || r.meta()["code"] != api.CodePoolWithoutQuotas || !hasPointer(r.fields(), "/plugins/1") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if g := e.do("GET", "/environments/scratch", nil); g.status != 404 {
		t.Errorf("the launch left an environment: %d", g.status)
	}
	if s.on["scratch/certs"] || !slices.Equal(s.wiped, []string{"scratch/certs"}) {
		t.Errorf("certs stayed on, or its data was not deleted: on=%v wiped=%v", s.on, s.wiped)
	}

	// A plain error of the plugin service is the launch's error too.
	s.setFail = map[string]error{"certs": errors.New("boom")}
	if r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "plugins": []any{plug("certs", "h1")}}); r.status != 500 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if g := e.do("GET", "/environments/scratch", nil); g.status != 404 {
		t.Errorf("the launch left an environment: %d", g.status)
	}
}

// A launch that is refused because the name is taken turns nothing on.
func TestLaunchPluginsOfATakenName(t *testing.T) {
	e, s, id := launchEnv(t, "")
	e.put("shop")
	s.on["shop/certs"] = true // an environment that exists may have it on: the launch's own conflict is the answer
	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "shop", "plugins": []any{plug("certs", "h1")}})
	if r.status != 409 || len(s.enabled) != 0 {
		t.Errorf("%d %s %v", r.status, r.raw, s.enabled)
	}
	if !strings.Contains(string(r.raw), "already exists") {
		t.Errorf("%s", r.raw)
	}
}

func TestShippedPlugins(t *testing.T) {
	e, _, _ := launchEnv(t, "http://192.0.2.7:8460")
	r := e.do("GET", "/plugins/shipped", nil)
	list, _ := r.body["metadata"].([]any)
	if r.status != 200 || len(list) != 1 || list[0].(map[string]any)["manifest"].(map[string]any)["hash"] != "h1" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	off := newEnv(t, provision.Socket)
	if r := off.do("GET", "/plugins/shipped", nil); r.status != 409 || r.meta()["code"] != api.CodePluginsUnavailable {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

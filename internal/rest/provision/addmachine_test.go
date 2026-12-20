package provision_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// scopedPlugins is a plugin service with plugins that serve a list of machines: what View says of them, what Set was asked, and which Set fails.
type scopedPlugins struct {
	*stubPlugins
	scopes map[string]*api.PluginMachines // "env/name"
	review map[string]bool
	sets   []string // "env/name=a,b" for each widening, in order
	fail   map[string]error
}

func (s *scopedPlugins) View(ctx context.Context, env, name string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.scopes[env+"/"+name]
	if !ok {
		return s.stubPlugins.viewOrUnknown(env, name)
	}
	v := s.stubPlugins.view(env, name)
	v.Enabled, v.State, v.AcceptedHash, v.Machines, v.NeedsReview = true, api.PluginRunning, "h1", sc, s.review[name]
	if name == "thirdparty" {
		v.Source = api.PluginSource{Kind: api.PluginSourcePackage, Digest: "d1d1"}
	}
	return v, nil
}

func (s *scopedPlugins) Set(ctx context.Context, env, name string, req api.PluginSetRequest, by string) (api.Plugin, error) {
	s.mu.Lock()
	if _, ok := s.scopes[env+"/"+name]; ok && req.Enabled && req.Machines != nil {
		if err := s.fail[name]; err != nil && len(s.sets) > 0 {
			s.mu.Unlock()
			return api.Plugin{}, err
		}
		s.sets = append(s.sets, env+"/"+name+"="+join(req.Machines.Names)+"/"+req.Package+"/"+req.Accept)
		s.scopes[env+"/"+name] = req.Machines
		s.mu.Unlock()
		return api.Plugin{Name: name}, nil
	}
	s.mu.Unlock()
	return s.stubPlugins.Set(ctx, env, name, req, by)
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

func addEnv(t *testing.T, origin string) (*env, *scopedPlugins, string) {
	t.Helper()
	sp := newStubPlugins()
	sp.extra = map[string]bool{}
	s := &scopedPlugins{stubPlugins: sp, scopes: map[string]*api.PluginMachines{}, review: map[string]bool{}, fail: map[string]error{}}
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) { d.Plugins = s })
	id := e.boxID("team/web", "")
	e.waitOp(e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch"}))
	return e, s, id
}

const addPath = "/environments/scratch/:add-machine"

func machinesOf(e *env, env string) []string {
	var out []string
	for _, m := range e.do("GET", "/environments/"+env, nil).meta()["machines"].([]any) {
		out = append(out, m.(map[string]any)["name"].(string))
	}
	return out
}

func TestAddMachineEndpoint(t *testing.T) {
	e, _, id := addEnv(t, "")
	op := e.waitOp(e.do("POST", addPath, map[string]any{"box": id, "name": "second", "cpus": 2,
		"forwarded_ports": []any{map[string]any{"type": "forwarded_port", "guest": 80, "host": 18082}}}))
	if op["action"] != "up" || op["status"] != "succeeded" || op["environment"] != "scratch" {
		t.Fatalf("%v", op)
	}
	if ms, _ := op["machines"].([]any); len(ms) != 1 || ms[0] != "second" {
		t.Fatalf("the operation is for %v", op["machines"])
	}
	env := e.do("GET", "/environments/scratch", nil).meta()
	if env["launched_from"] != "team/web" || !slices.Equal(machinesOf(e, "scratch"), []string{"scratch", "second"}) {
		t.Fatalf("%v", env)
	}
	spec := e.do("GET", "/environments/scratch/spec", nil).meta()
	if _, has := spec["project_path"]; has || len(spec["machines"].([]any)) != 2 {
		t.Fatalf("%v", spec)
	}
	// Destroying the first machine leaves the environment; destroying the second forgets it.
	e.waitOp(e.do("POST", "/environments/scratch/:destroy", map[string]any{"machines": []any{"scratch"}}))
	if r := e.do("GET", "/environments/scratch", nil); r.status != 200 {
		t.Fatalf("the environment went with one of two machines: %d", r.status)
	}
	e.waitOp(e.do("POST", "/environments/scratch/:destroy", map[string]any{"machines": []any{"second"}}))
	if r := e.do("GET", "/environments/scratch", nil); r.status != 404 {
		t.Fatalf("the environment survived its last machine: %d", r.status)
	}
}

// Every refusal says which field, or why, and adds nothing.
func TestAddMachineRefusals(t *testing.T) {
	e, _, id := addEnv(t, "")
	e.put("project") // a Vagrantfile's environment (it has a project_path)
	if r := e.do("PUT", "/environments/ordinary", map[string]any{"owner": map[string]any{"uid": 1000, "gid": 1000}, "machines": []any{map[string]any{"name": "web", "box": "images:debian/13/cloud"}}}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, c := range []struct {
		what    string
		path    string
		body    any
		status  int
		pointer string
		code    string
	}{
		{"no body", addPath, nil, 400, "", ""},
		{"a name that is not one", addPath, map[string]any{"box": id, "name": "bad name"}, 400, "/name", ""},
		{"no box", addPath, map[string]any{"name": "x"}, 400, "/box", ""},
		{"a box that is not an id", addPath, map[string]any{"box": "not-an-id", "name": "x"}, 400, "/box", ""},
		{"a field a launch has and this has not", addPath, map[string]any{"box": id, "name": "x", "plugins": []any{}}, 400, "/plugins", ""},
		{"resources the launch refuses", addPath, map[string]any{"box": id, "name": "x", "cpus": 0}, 400, "/cpus", ""},
		{"a plugin's name", addPath, map[string]any{"box": id, "name": "certs"}, 400, "/name", ""},
		{"the name of a machine of the environment", addPath, map[string]any{"box": id, "name": "scratch"}, 400, "/name", ""},
		{"a plugin listed twice", addPath, map[string]any{"box": id, "name": "x", "plugin_machines": []any{"a", "a"}}, 400, "/plugin_machines/1", ""},
		{"an unknown environment", "/environments/nothing/:add-machine", map[string]any{"box": id, "name": "x"}, 404, "", ""},
		{"an unknown box", addPath, map[string]any{"box": "abcdef012345", "name": "x"}, 404, "", ""},
		{"a Vagrantfile's environment", "/environments/project/:add-machine", map[string]any{"box": id, "name": "x"}, 409, "", api.CodeMachinesFromVagrantfile},
		{"an environment that was put", "/environments/ordinary/:add-machine", map[string]any{"box": id, "name": "x"}, 409, "", api.CodeNotLaunched},
	} {
		r := e.do("POST", c.path, c.body)
		if r.status != c.status {
			t.Errorf("%s: %d %s", c.what, r.status, r.raw)
			continue
		}
		if c.pointer != "" && !hasPointer(r.fields(), c.pointer) {
			t.Errorf("%s: no error at %s: %s", c.what, c.pointer, r.raw)
		}
		if c.code != "" && r.meta()["code"] != c.code {
			t.Errorf("%s: code %v", c.what, r.meta()["code"])
		}
	}
	if got := machinesOf(e, "scratch"); !slices.Equal(got, []string{"scratch"}) {
		t.Errorf("a refused add stored a machine: %v", got)
	}
	// The reason for a Vagrantfile's environment is in words.
	r := e.do("POST", "/environments/project/:add-machine", map[string]any{"box": id, "name": "x"})
	if !strings.Contains(string(r.raw), "its machines come from its Vagrantfile") {
		t.Errorf("%s", r.raw)
	}
}

// A plugin of a list of machines is widened by the person's word, after the machine is stored and before it starts.
func TestAddMachineJoinsPluginLists(t *testing.T) {
	e, s, id := addEnv(t, "")
	s.scopes["scratch/certs"] = &api.PluginMachines{Names: []string{"scratch"}}
	s.scopes["scratch/thirdparty"] = &api.PluginMachines{Names: []string{"scratch"}}
	s.extra["thirdparty"] = true
	op := e.waitOp(e.do("POST", addPath, map[string]any{"box": id, "name": "second", "plugin_machines": []any{"certs", "thirdparty"}}))
	if op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
	want := []string{"scratch/certs=scratch,second//h1", "scratch/thirdparty=scratch,second/d1d1/h1"}
	if !slices.Equal(s.sets, want) {
		t.Fatalf("%v", s.sets)
	}
	// Without the word, no list is touched.
	s.sets = nil
	e.waitOp(e.do("POST", addPath, map[string]any{"box": id, "name": "third"}))
	if len(s.sets) != 0 {
		t.Fatalf("%v", s.sets)
	}
}

// What the person named is checked before anything is stored, naming the entry.
func TestAddMachinePluginListRefusals(t *testing.T) {
	e, s, id := addEnv(t, "")
	s.scopes["scratch/certs"] = &api.PluginMachines{All: true}
	s.scopes["scratch/gossip"] = nil // serves every machine, has no list
	s.extra["gossip"] = true
	s.scopes["scratch/review"] = &api.PluginMachines{Names: []string{"scratch"}}
	s.review["review"] = true
	s.extra["review"] = true
	for _, c := range []struct {
		what    string
		plugins []any
		pointer string
	}{
		{"a plugin nobody has", []any{"nothing"}, "/plugin_machines/0"},
		{"a plugin that is off", []any{"off"}, "/plugin_machines/0"},
		{"a plugin of all machines", []any{"certs"}, "/plugin_machines/0"},
		{"a plugin of no list", []any{"gossip"}, "/plugin_machines/0"},
		{"a plugin to review", []any{"review"}, "/plugin_machines/0"},
	} {
		r := e.do("POST", addPath, map[string]any{"box": id, "name": "x", "plugin_machines": c.plugins})
		if r.status != 400 || !hasPointer(r.fields(), c.pointer) {
			t.Errorf("%s: %d %s", c.what, r.status, r.raw)
		}
	}
	if got := machinesOf(e, "scratch"); !slices.Equal(got, []string{"scratch"}) || len(s.sets) != 0 {
		t.Errorf("a refused add did something: %v %v", got, s.sets)
	}
}

// One plugin that can't be widened puts the others back and takes the machine out again.
func TestAddMachinePluginListsAreAllOrNothing(t *testing.T) {
	e, s, id := addEnv(t, "")
	s.scopes["scratch/certs"] = &api.PluginMachines{Names: []string{"scratch"}}
	s.scopes["scratch/gossip"] = &api.PluginMachines{Names: []string{"scratch"}}
	s.extra["gossip"] = true
	s.fail["gossip"] = &plugin.Refusal{Status: 409, Code: api.CodePoolWithoutQuotas, Message: "this pool keeps no limits", Pointer: "/volumes"}
	r := e.do("POST", addPath, map[string]any{"box": id, "name": "second", "plugin_machines": []any{"certs", "gossip"}})
	if r.status != 409 || r.meta()["code"] != api.CodePoolWithoutQuotas || !hasPointer(r.fields(), "/plugin_machines/1") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := machinesOf(e, "scratch"); !slices.Equal(got, []string{"scratch"}) {
		t.Errorf("the machine stayed: %v", got)
	}
	if got := s.scopes["scratch/certs"].Names; !slices.Equal(got, []string{"scratch"}) {
		t.Errorf("the list of certs was not put back: %v", got)
	}
}

// Widening what a plugin was accepted for is a person's call: plain http at another computer's address is refused, and nothing is made.
func TestAddMachinePluginListNeedsASecureOrigin(t *testing.T) {
	e, s, id := addEnv(t, "http://192.0.2.7:8460")
	s.scopes["scratch/certs"] = &api.PluginMachines{Names: []string{"scratch"}}
	r := e.do("POST", addPath, map[string]any{"box": id, "name": "second", "plugin_machines": []any{"certs"}})
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := machinesOf(e, "scratch"); !slices.Equal(got, []string{"scratch"}) {
		t.Errorf("%v", got)
	}
	// Without the word the add is not held to it.
	e.waitOp(e.do("POST", addPath, map[string]any{"box": id, "name": "second"}))
}

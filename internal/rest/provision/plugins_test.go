package provision_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// stubPlugins is the plugin service as the handler sees it: it says what each call would answer, and what was asked of it.
type stubPlugins struct {
	mu sync.Mutex
	on map[string]bool
	// A launch's plugins (launch_plugins_test.go): more names that ship, an error that turning one on answers, what turning on was asked
	// of and what was turned off with its data, and a function that is called as a plugin is turned on.
	extra      map[string]bool
	setFail    map[string]error
	enabled    []string
	wiped      []string
	onEnable   func(env, name string)
	listed     map[string]bool
	by         []string
	removed    []string
	declined   []string
	updates    []string
	probes     int
	fetched    []string
	skillReads []string
}

func newStubPlugins() *stubPlugins {
	return &stubPlugins{on: map[string]bool{}, listed: map[string]bool{"shop/certs": true}}
}

func (s *stubPlugins) view(env, name string) api.Plugin {
	p := api.Plugin{Name: name, Environment: api.Name(env), Title: "Certs", State: api.PluginOff, Manifest: api.PluginManifest{Hash: "h1"}}
	if s.on[env+"/"+name] {
		p.Enabled, p.State = true, api.PluginRunning
	}
	return p
}
func (s *stubPlugins) viewOrUnknown(env, name string) (api.Plugin, error) {
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	return s.view(env, name), nil
}
func (s *stubPlugins) List(_ context.Context, env string) []api.Plugin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []api.Plugin{s.view(env, "certs")}
}
func (s *stubPlugins) View(_ context.Context, env, name string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	return s.view(env, name), nil
}
func (s *stubPlugins) Set(_ context.Context, env, name string, req api.PluginSetRequest, by string) (api.Plugin, error) {
	s.mu.Lock()
	if name != "certs" && !s.extra[name] {
		s.mu.Unlock()
		return api.Plugin{}, plugin.ErrUnknown
	}
	s.by = append(s.by, by)
	if req.Enabled && req.Accept != "h1" {
		s.mu.Unlock()
		return api.Plugin{}, &plugin.FieldError{Pointer: "/accept", Reason: "is not the hash of this plugin's manifest"}
	}
	if err := s.setFail[name]; err != nil && req.Enabled {
		s.mu.Unlock()
		return api.Plugin{}, err
	}
	s.on[env+"/"+name] = req.Enabled
	if req.Enabled {
		s.enabled = append(s.enabled, env+"/"+name)
	} else if req.DeleteData {
		s.wiped = append(s.wiped, env+"/"+name)
	}
	hook := s.onEnable
	v := s.view(env, name)
	s.mu.Unlock()
	if hook != nil && req.Enabled {
		hook(env, name)
	}
	return v, nil
}

// CheckEnable is Set's answer without the change.
func (s *stubPlugins) CheckEnable(_ context.Context, _, name string, req api.PluginSetRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case name != "certs" && !s.extra[name]:
		return plugin.ErrUnknown
	case req.Accept != "h1":
		return &plugin.FieldError{Pointer: "/accept", Reason: "is not the hash of this plugin's manifest"}
	case req.Machines != nil:
		return &plugin.FieldError{Pointer: "/machines", Reason: "is for a third-party plugin; " + name + " is built in"}
	}
	return nil
}
func (s *stubPlugins) Active(env, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on[env+"/"+name]
}
func (s *stubPlugins) Shipped() []api.ShippedPlugin {
	return []api.ShippedPlugin{{Name: "certs", Title: "Certs", Manifest: api.PluginManifest{Hash: "h1"}, Source: api.PluginSource{Kind: api.PluginSourceBuiltin}}}
}
func (s *stubPlugins) Call(_ context.Context, env, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.PluginCallResult{}, plugin.ErrUnknown
	}
	if !s.on[env+"/"+name] {
		return api.PluginCallResult{}, plugin.ErrNotEnabled
	}
	if in.Path == "/down" {
		return api.PluginCallResult{}, &plugin.Refusal{Status: 503, Code: api.CodePluginDown, Message: "the plugin certs is stopped"}
	}
	return api.PluginCallResult{Status: 200, Headers: map[string]string{}, Body: c.Kind + ":" + c.Person}, nil
}
func (s *stubPlugins) Probe(_ context.Context, env, name string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	if !s.on[env+"/"+name] {
		return api.Plugin{}, plugin.ErrNotEnabled
	}
	s.probes++
	return s.view(env, name), nil
}
func (s *stubPlugins) Decline(_ context.Context, env, name, by string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	if !s.listed[env+"/"+name] || s.on[env+"/"+name] {
		return api.Plugin{}, plugin.ErrNoProposal
	}
	s.by = append(s.by, by)
	s.declined = append(s.declined, env+"/"+name)
	return s.view(env, name), nil
}
func (s *stubPlugins) StagePackage(_ context.Context, r io.Reader, sha, as, by string) (api.PluginPackage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = append(s.by, by)
	b, _ := io.ReadAll(r)
	switch string(b) {
	case "again":
		return api.PluginPackage{Digest: strings.Repeat("a", 64), LocalName: as}, false, nil
	case "bad":
		return api.PluginPackage{}, false, &plugin.Refusal{Status: 400, Code: api.CodeBundleInvalid, Message: "/plugin.yaml: missing", Pointer: "/plugin.yaml"}
	}
	return api.PluginPackage{Digest: strings.Repeat("b", 64), LocalName: as, Size: int64(len(b))}, true, nil
}
func (s *stubPlugins) ListPackages(context.Context) []api.PluginPackage { return []api.PluginPackage{} }
func (s *stubPlugins) GetPackage(_ context.Context, d string) (api.PluginPackage, error) {
	if d != strings.Repeat("b", 64) {
		return api.PluginPackage{}, &plugin.Refusal{Status: 404, Code: api.CodePackageUnknown, Message: "no such package"}
	}
	return api.PluginPackage{Digest: d}, nil
}
func (s *stubPlugins) Uninstall(_ context.Context, d string, del bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = append(s.by, by)
	if del {
		s.removed = append(s.removed, "data")
	}
	if d == strings.Repeat("c", 64) {
		return &plugin.Refusal{Status: 409, Code: api.CodePluginInUse, Message: "on in shop"}
	}
	return nil
}
func (s *stubPlugins) Policy(context.Context) api.PluginPolicy {
	return api.PluginPolicy{Mode: "any", Sources: []string{"file"}, DiskLimit: api.PluginDiskNotEnforced}
}
func (s *stubPlugins) FetchPackage(_ context.Context, req api.PluginFetchRequest, by string) (api.PluginPackage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = append(s.by, by)
	s.fetched = append(s.fetched, req.URL)
	switch {
	case strings.Contains(req.URL, "private"):
		return api.PluginPackage{}, false, &plugin.Refusal{Status: 403, Code: api.CodeAddressRefused, Message: "the daemon does not connect to private", Pointer: "/url"}
	case strings.Contains(req.URL, "again"):
		return api.PluginPackage{Digest: req.SHA256}, false, nil
	}
	return api.PluginPackage{Digest: req.SHA256, LocalName: req.As}, true, nil
}
func (s *stubPlugins) TrustList() []api.PluginTrustKey { return []api.PluginTrustKey{} }
func (s *stubPlugins) TrustAdd(_ context.Context, req api.PluginTrustRequest, by string) (api.PluginTrustKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = append(s.by, by)
	if req.Name == "twice" {
		return api.PluginTrustKey{}, &plugin.Refusal{Status: 409, Code: api.CodeTrustKeyExists, Message: "listed", Pointer: "/key"}
	}
	return api.PluginTrustKey{ID: strings.Repeat("d", 64), Name: req.Name, Key: req.Key}, nil
}
func (s *stubPlugins) TrustRemove(_ context.Context, id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by = append(s.by, by)
	if id == strings.Repeat("e", 64) {
		return &plugin.Refusal{Status: 404, Code: api.CodeTrustKeyUnknown, Message: "no such key"}
	}
	return nil
}
func (s *stubPlugins) Update(_ context.Context, env, name string, req api.PluginUpdateRequest, by string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	s.by = append(s.by, by)
	s.updates = append(s.updates, env+"/"+name+":"+req.Package)
	return s.view(env, name), nil
}
func (s *stubPlugins) DiscardUpdate(_ context.Context, env, name, by string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	s.by = append(s.by, by)
	return s.view(env, name), nil
}
func (s *stubPlugins) Rollback(_ context.Context, env, name, by string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	s.by = append(s.by, by)
	return s.view(env, name), nil
}
func (s *stubPlugins) SetSettings(_ context.Context, env, name string, _ api.PluginSettingsRequest, by string) (api.Plugin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "certs" {
		return api.Plugin{}, plugin.ErrUnknown
	}
	s.by = append(s.by, by)
	return s.view(env, name), nil
}
func (s *stubPlugins) CheckProposal(ref api.PluginRef) *api.FieldError {
	if ref.SHA256 != "" {
		return &api.FieldError{Pointer: "/sha256", Reason: "this stub has no third-party plugins"}
	}
	if !s.Known(ref.Name) {
		return &api.FieldError{Reason: fmt.Sprintf("no plugin named %q ships with this daemon", ref.Name)}
	}
	return nil
}
func (s *stubPlugins) Known(name string) bool        { return name == "certs" }
func (s *stubPlugins) Overview() api.PluginsOverview { return api.PluginsOverview{} }
func (s *stubPlugins) Subscribe() (<-chan struct{}, func()) {
	return make(chan struct{}), func() {}
}
func (s *stubPlugins) RemoveEnvironment(_ context.Context, env string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, env)
}

func pluginEnv(t *testing.T, origin string) (*env, *stubPlugins) {
	t.Helper()
	s := newStubPlugins()
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) { d.Plugins = s })
	e.put("shop")
	return e, s
}

func TestPluginsOffAnswerAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	for _, p := range []struct{ method, path string }{{"GET", "/environments/shop/plugins"}, {"GET", "/environments/shop/plugins/certs"}, {"GET", "/plugins"}} {
		if r := e.do(p.method, p.path, nil); r.status != 409 || r.meta()["code"] != api.CodePluginsUnavailable {
			t.Errorf("%s %s: %d %s", p.method, p.path, r.status, r.raw)
		}
	}
}

// A person turns a plugin on with the hash of the manifest they saw; the refusals name the field and carry a code.
func TestPluginsThroughTheAPI(t *testing.T) {
	e, s := pluginEnv(t, "")
	if r := e.do("GET", "/environments/shop/plugins", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/nowhere/plugins", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/plugins/nothing", nil); r.status != 404 || r.meta()["code"] != api.CodePluginUnknown {
		t.Errorf("a plugin that doesn't ship: %d %s", r.status, r.raw)
	}
	// What is wrong is refused, naming the field.
	for body, pointer := range map[string]string{
		`{"enabled":true,"accept":"other"}`:                 "/accept",
		`{"enabled":true,"accept":"h1","delete_data":true}`: "/delete_data",
		`{"enabled":false,"accept":"h1"}`:                   "/accept",
		`{"enabled":true,"accept":"h1","config":{"":"x"}}`:  "/config/",
	} {
		r := e.do("PUT", "/environments/shop/plugins/certs", body)
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != pointer {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("PUT", "/environments/shop/plugins/certs", `{"enabled":true,"accept":"h1"}`); r.status != 200 || r.meta()["state"] != api.PluginRunning {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if len(s.by) == 0 || s.by[len(s.by)-1] != "person" {
		t.Errorf("who turned it on: %v", s.by)
	}
	// A person's call is the plugin's answer; what refuses it says which refusal it is.
	r := e.do("POST", "/environments/shop/plugins/certs/:call", `{"method":"GET","path":"/v1/status"}`)
	if r.status != 200 || !strings.HasPrefix(r.meta()["body"].(string), "person:") {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/plugins/certs/:call", `{"method":"GET","path":"/down"}`); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// A Wei- header is the daemon's to set: the request is refused, naming it.
	r = e.do("POST", "/environments/shop/plugins/certs/:call", `{"method":"GET","path":"/v1/status","headers":{"Wei-Caller":"daemon"}}`)
	if fs := r.fields(); r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != "/headers/Wei-Caller" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	for _, body := range []string{`{"method":"FETCH","path":"/x"}`, `{"method":"GET","path":"x"}`, `{"method":"GET","path":"/x","body":"a","body_base64":"YQ=="}`} {
		if r := e.do("POST", "/environments/shop/plugins/certs/:call", body); r.status != 400 {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("PUT", "/environments/shop/plugins/certs", `{"enabled":false}`); r.status != 200 || r.meta()["state"] != api.PluginOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/plugins/certs/:call", `{"method":"GET","path":"/v1/status"}`); r.status != 409 || r.meta()["code"] != api.CodePluginOff {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// Whether a plugin runs is a person's decision, and not one over plain http from another computer; looking is fine.
func TestPluginDecisionsNeedASecureOrigin(t *testing.T) {
	e, s := pluginEnv(t, "http://192.0.2.7:8460")
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/environments/shop/plugins/certs", `{"enabled":true,"accept":"h1"}`},
		{"POST", "/environments/shop/plugins/certs/:call", `{"method":"GET","path":"/v1/status"}`},
	} {
		if r := e.do(c.method, c.path, c.body); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if len(s.by) != 0 {
		t.Errorf("the service was asked: %v", s.by)
	}
	if r := e.do("GET", "/environments/shop/plugins/certs", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// Removing an environment removes its plugins' containers first, so that the choice about its volumes (the plugins' data too) can be made.
func TestRemovingAnEnvironmentRemovesItsPlugins(t *testing.T) {
	e, s := pluginEnv(t, "")
	if r := e.do("DELETE", "/environments/shop", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if len(s.removed) != 1 || s.removed[0] != "shop" {
		t.Errorf("removed: %v", s.removed)
	}
}

// A Vagrantfile's proposal is answered by a person: declined through the API (a person only), refused when nothing proposes it; a person asks a
// running plugin for its health now.
func TestPluginsDeclineAndProbe(t *testing.T) {
	e, s := pluginEnv(t, "")
	if r := e.do("POST", "/environments/shop/plugins/certs/:decline", nil); r.status != 200 || len(s.declined) != 1 || s.by[len(s.by)-1] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/plugins/nothing/:decline", nil); r.status != 404 || r.meta()["code"] != api.CodePluginUnknown {
		t.Errorf("%d %s", r.status, r.raw)
	}
	s.listed["shop/certs"] = false
	if r := e.do("POST", "/environments/shop/plugins/certs/:decline", nil); r.status != 409 || r.meta()["code"] != api.CodeAlreadyDecided {
		t.Errorf("a plugin no Vagrantfile lists: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/plugins/certs/:probe", nil); r.status != 409 || r.meta()["code"] != api.CodePluginOff {
		t.Errorf("probing a plugin that is off: %d %s", r.status, r.raw)
	}
	e.do("PUT", "/environments/shop/plugins/certs", `{"enabled":true,"accept":"h1"}`)
	if r := e.do("POST", "/environments/shop/plugins/certs/:probe", nil); r.status != 200 || s.probes != 1 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// A spec that lists a plugin this daemon does not ship is refused, naming the field.
func TestASpecThatListsAnUnknownPluginIsRefused(t *testing.T) {
	e, _ := pluginEnv(t, "")
	r := e.do("PUT", "/environments/shop", `{"machines":[{"name":"web","box":"b"}],"plugins":["certs","gossip"]}`)
	fs := r.fields()
	if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != "/plugins/1" || !strings.Contains(fs[0]["reason"].(string), "gossip") {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/environments/shop", `{"machines":[{"name":"web","box":"b"}],"plugins":["Certs"]}`); r.status != 400 || r.fields()[0]["pointer"] != "/plugins/0" {
		t.Errorf("a name that is not one: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/environments/shop", `{"machines":[{"name":"web","box":"b"}],"plugins":["certs"]}`); r.status != 200 {
		t.Errorf("a plugin it ships: %d %s", r.status, r.raw)
	}
}

// A package is uploaded by a person, with the digest they expect; what the service refuses comes back with its code and the field.
func TestPluginPackagesThroughTheAPI(t *testing.T) {
	e, s := pluginEnv(t, "")
	d := strings.Repeat("b", 64)
	hdr := []string{"Content-Type", "application/octet-stream"}
	if r := e.do("POST", "/plugin-packages?as=mine&sha256="+d, []byte("pkg"), hdr...); r.status != 201 || r.meta()["local_name"] != "mine" {
		t.Errorf("stage: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages?as=mine", []byte("again"), hdr...); r.status != 200 {
		t.Errorf("the same package again: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages", []byte("bad"), hdr...); r.status != 400 || r.meta()["code"] != api.CodeBundleInvalid || len(r.fields()) != 1 || r.fields()[0]["pointer"] != "/plugin.yaml" {
		t.Errorf("a bad package: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages?sha256=XYZ", []byte("pkg"), hdr...); r.status != 400 || r.fields()[0]["pointer"] != "/sha256" {
		t.Errorf("a bad digest: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages", []byte("pkg"), "Content-Type", "application/json"); r.status != 415 {
		t.Errorf("a wrong type: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/plugin-packages/"+d, nil); r.status != 200 {
		t.Errorf("get: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/plugin-packages/"+strings.Repeat("e", 64), nil); r.status != 404 || r.meta()["code"] != api.CodePackageUnknown {
		t.Errorf("get unknown: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-packages/"+strings.Repeat("c", 64), nil); r.status != 409 || r.meta()["code"] != api.CodePluginInUse {
		t.Errorf("in use: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-packages/"+d+"?delete_data=true", nil); r.status != 200 {
		t.Errorf("uninstall: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-packages/"+d+"?delete_data=maybe", nil); r.status != 400 {
		t.Errorf("delete_data: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/config/plugins", nil); r.status != 200 || r.meta()["disk_limit"] != api.PluginDiskNotEnforced {
		t.Errorf("policy: %d %s", r.status, r.raw)
	}
	if len(s.removed) != 1 {
		t.Errorf("data removals: %v", s.removed)
	}
}

// Over plain http at an address that is not loopback, nothing of the packages is done: they are decisions, as turning a plugin on is.
func TestPluginPackagesNeedASecureOrigin(t *testing.T) {
	e, s := pluginEnv(t, "http://192.0.2.7:8460")
	d := strings.Repeat("b", 64)
	for _, c := range []struct{ method, path string }{{"POST", "/plugin-packages"}, {"GET", "/plugin-packages"}, {"GET", "/plugin-packages/" + d}, {"DELETE", "/plugin-packages/" + d}} {
		if r := e.do(c.method, c.path, []byte("x"), "Content-Type", "application/octet-stream"); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if len(s.by) != 0 {
		t.Errorf("the service was asked: %v", s.by)
	}
}

// An update, its discarding, a rollback and the settings are a person's calls on the same service as the rest; a person only, over a secure origin.
func TestPluginUpdateCallsReachTheService(t *testing.T) {
	e, s := pluginEnv(t, "")
	d := strings.Repeat("b", 64)
	if r := e.do("POST", "/environments/shop/plugins/certs/:update", `{"package":"`+d+`"}`); r.status != 200 || len(s.updates) != 1 || s.updates[0] != "shop/certs:"+d {
		t.Fatalf("%d %s %v", r.status, r.raw, s.updates)
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/environments/shop/plugins/certs/:discard-update", ""},
		{"POST", "/environments/shop/plugins/certs/:rollback", ""},
		{"PUT", "/environments/shop/plugins/certs/settings", `{"config":{}}`},
	} {
		if r := e.do(c.method, c.path, c.body); r.status != 200 {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if r := e.do("POST", "/environments/shop/plugins/nothing/:rollback", nil); r.status != 404 || r.meta()["code"] != api.CodePluginUnknown {
		t.Errorf("%d %s", r.status, r.raw)
	}
	e2, s2 := pluginEnv(t, "http://192.0.2.7:8460")
	if r := e2.do("POST", "/environments/shop/plugins/certs/:rollback", nil); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin || len(s2.by) != 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// The daemon's own fetch and the trust list are a person's: the shape is checked before the service is asked, the refusals carry their codes, and a plain
// http origin of another computer is refused.
func TestPluginFetchAndTrustThroughTheAPI(t *testing.T) {
	e, s := pluginEnv(t, "")
	good := strings.Repeat("a", 64)
	for body, pointer := range map[string]string{
		`{"url":"http://plugins.example.com/x","sha256":"` + good + `"}`:                  "/url",
		`{"url":"https://plugins.example.com/x"}`:                                         "/sha256",
		`{"url":"https://plugins.example.com/x","sha256":"` + good[:10] + `"}`:            "/sha256",
		`{"url":"https://u:p@plugins.example.com/x","sha256":"` + good + `"}`:             "/url",
		`{"url":"https://plugins.example.com/x","sha256":"` + good + `","as":"Bad Name"}`: "/as",
		`{"url":"https://plugins.example.com/x","sha256":"` + good + `","extra":1}`:       "",
	} {
		r := e.do("POST", "/plugin-packages/:fetch", body)
		fs := r.fields()
		if r.status != 400 || (pointer != "" && (len(fs) == 0 || fs[0]["pointer"] != pointer)) {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if len(s.fetched) != 0 {
		t.Fatalf("the service fetched what the shape refused: %v", s.fetched)
	}
	if r := e.do("POST", "/plugin-packages/:fetch", `{"url":"https://plugins.example.com/x","sha256":"`+good+`","as":"mine"}`); r.status != 201 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages/:fetch", `{"url":"https://plugins.example.com/again","sha256":"`+good+`"}`); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-packages/:fetch", `{"url":"https://private.example.com/x","sha256":"`+good+`"}`); r.status != 403 || r.meta()["code"] != api.CodeAddressRefused {
		t.Errorf("%d %s", r.status, r.raw)
	}
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8LoM8XJFg9tGijWN6yEmwDQaB/8Eoh1Bid5PdxLCn9 c"
	for body, pointer := range map[string]string{
		`{"name":"","key":"` + key + `"}`:                                "/name",
		`{"name":"acme","key":""}`:                                       "/key",
		`{"name":"` + strings.Repeat("n", 41) + `","key":"` + key + `"}`: "/name",
		`{"name":"a\u202eb","key":"` + key + `"}`:                        "/name",
	} {
		r := e.do("POST", "/plugin-trust", body)
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != pointer {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("POST", "/plugin-trust", `{"name":"acme","key":"`+key+`"}`); r.status != 201 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/plugin-trust", `{"name":"twice","key":"`+key+`"}`); r.status != 409 || r.meta()["code"] != api.CodeTrustKeyExists {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/plugin-trust", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-trust/"+strings.Repeat("d", 64), nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-trust/"+strings.Repeat("e", 64), nil); r.status != 404 || r.meta()["code"] != api.CodeTrustKeyUnknown {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/plugin-trust/not-an-id", nil); r.status != 400 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestPluginFetchAndTrustNeedASecureOrigin(t *testing.T) {
	e, s := pluginEnv(t, "http://192.0.2.7:8460")
	good := strings.Repeat("a", 64)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/plugin-packages/:fetch", `{"url":"https://plugins.example.com/x","sha256":"` + good + `"}`},
		{"POST", "/plugin-trust", `{"name":"acme","key":"ssh-ed25519 AAAA"}`},
		{"DELETE", "/plugin-trust/" + good, ""},
		{"GET", "/plugin-trust", ""},
	} {
		if r := e.do(c.method, c.path, c.body); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if len(s.by) != 0 {
		t.Errorf("the service was asked: %v", s.by)
	}
}

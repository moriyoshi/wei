package gossipremote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/plugin"
)

const sentinel = "SENTINEL-token-8f3a1c9d"

// fakeEgress is the egress service's daemon rules: what the service makes of them, with the values kept apart as the real one keeps them.
type fakeEgress struct {
	mu       sync.Mutex
	rules    map[string]plugin.EgressDaemonRule // by env/plugin/owner
	values   map[string]map[string]string
	attached bool
	state    string
	syncs    int
	refuse   error
	noCA     bool
}

func newFakeEgress() *fakeEgress {
	return &fakeEgress{rules: map[string]plugin.EgressDaemonRule{}, values: map[string]map[string]string{}, attached: true}
}

func (f *fakeEgress) SetDeclared(string, string, plugin.EgressDeclared) {}
func (f *fakeEgress) ClearDeclared(string, string)                      {}
func (f *fakeEgress) Forget(env, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.rules {
		if strings.HasPrefix(k, env+"/"+name+"/") {
			delete(f.rules, k)
			delete(f.values, k)
		}
	}
}
func (f *fakeEgress) Attached(string, string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.attached {
		return false, "the agent has not attached"
	}
	return true, ""
}
func (f *fakeEgress) Kick() {}
func (f *fakeEgress) Inspecting(string, string) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.noCA, "inspection is pending: the agent has not installed it"
}
func (f *fakeEgress) SyncDaemon(env, name, owner, label, what string, rules []plugin.EgressDaemonRule) []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	if f.refuse != nil {
		return []error{f.refuse}
	}
	k := env + "/" + name + "/" + owner
	if len(rules) == 0 {
		delete(f.rules, k)
		return nil
	}
	r := rules[0]
	if r.Values != nil {
		f.values[k] = r.Values
		if len(r.Values) == 0 {
			delete(f.values, k)
		}
	}
	r.Values = nil
	f.rules[k] = r
	return nil
}
func (f *fakeEgress) DaemonRuleOf(env, name, owner string) (string, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.rules[env+"/"+name+"/"+owner]; !ok {
		return "", "", false
	}
	return "rule-" + owner, f.state, true
}
func (f *fakeEgress) DaemonHasValues(env, name, owner string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.values[env+"/"+name+"/"+owner]) > 0
}
func (f *fakeEgress) DropDaemon(env, name, owner, what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rules, env+"/"+name+"/"+owner)
	delete(f.values, env+"/"+name+"/"+owner)
}

// fakePlugins is the plugin service: which plugins are on, and a Gossip plugin that fetches (a program of the test's).
type fakePlugins struct {
	mu      sync.Mutex
	on      map[string]string // plugin -> state
	granted bool
	calls   []string
	bodies  []string
	// running is how many polls say that the fetch goes on.
	running int
	ok      bool
	errText string
	refs    int
	ch      chan struct{}
	// The push (push_test.go): what the preview says (nil: the machine has no such ref), how many polls say that the push goes on, and what the plugin does when
	// the push starts (a test's program: it may ask for signatures, as the plugin does).
	preview   *pluginPreview
	previewSt int
	pushRuns  int
	pushFail  string
	pushHook  func(body map[string]any)
	pushed    map[string]bool
}

func newFakePlugins() *fakePlugins {
	return &fakePlugins{on: map[string]string{"gossip": api.PluginRunning, "certs": api.PluginRunning}, granted: true, ok: true, refs: 2, ch: make(chan struct{}, 1)}
}

func (p *fakePlugins) State(_, name string) (bool, string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.on[name]
	return ok, st, ""
}
func (p *fakePlugins) Granted(_, name, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.granted && name == "gossip" && id == "egress:daemon"
}
func (p *fakePlugins) Subscribe() (<-chan struct{}, func()) { return p.ch, func() {} }
func (p *fakePlugins) Call(_ context.Context, _, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.Kind != api.PluginCallerDaemon {
		return api.PluginCallResult{}, fmt.Errorf("the caller is %s", c.Kind)
	}
	p.calls = append(p.calls, in.Method+" "+in.Path)
	p.bodies = append(p.bodies, in.Body)
	js := func(v any) (api.PluginCallResult, error) {
		b, _ := json.Marshal(v)
		return api.PluginCallResult{Status: 200, Body: string(b)}, nil
	}
	switch {
	case strings.HasPrefix(in.Path, "/v1/fetch"):
		if p.running > 0 {
			p.running--
			return js(map[string]any{"running": true})
		}
		if !p.ok {
			return js(map[string]any{"running": false, "ok": false, "error": p.errText})
		}
		return js(map[string]any{"running": false, "ok": true, "refs": p.refs, "at": time.Now().UTC()})
	case in.Path == "/v1/preview":
		if p.previewSt != 0 {
			return api.PluginCallResult{Status: p.previewSt, Body: `{"error":"nothing here"}`}, nil
		}
		if p.preview == nil {
			return api.PluginCallResult{Status: 404, Body: `{"error":"no such ref"}`}, nil
		}
		return js(p.preview)
	case in.Method == "POST" && in.Path == "/v1/push":
		var body map[string]any
		_ = json.Unmarshal([]byte(in.Body), &body)
		if p.pushed == nil {
			p.pushed = map[string]bool{}
		}
		p.pushed[fmt.Sprint(body["id"])] = true
		if p.pushHook != nil {
			p.pushHook(body)
		}
		fallthrough
	case strings.HasPrefix(in.Path, "/v1/push"):
		if p.pushRuns > 0 {
			p.pushRuns--
			return js(map[string]any{"running": true})
		}
		if p.pushFail != "" {
			return js(map[string]any{"running": false, "ok": false, "error": p.pushFail})
		}
		return js(map[string]any{"running": false, "ok": true, "pushed": strings.Repeat("ab", 20), "signed": 2})
	case in.Path == "/v1/status":
		return js(api.GossipStatus{Machines: []api.GossipMachine{{Machine: "upstream", Refs: []api.GossipRef{{Ref: "refs/heads/origin/main", Commit: "abc"}, {Ref: "refs/heads/other/x"}}}}})
	case in.Path == "/v1/forget":
		return js(map[string]bool{"ok": true})
	}
	return api.PluginCallResult{Status: 404, Body: `{"error":"no"}`}, nil
}

func (p *fakePlugins) nCalls() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.calls) }

type rig struct {
	mu  sync.Mutex
	t   *testing.T
	s   *Service
	eg  *fakeEgress
	pl  *fakePlugins
	dir string
	log *changelog.Log
	now time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, eg: newFakeEgress(), pl: newFakePlugins(), dir: dir, now: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	lg, err := changelog.Open(changelog.Options{Dir: filepath.Join(dir, "changes")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lg.Close)
	r.log = lg
	r.s = r.make()
	return r
}

func (r *rig) clock() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }

func (r *rig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

func (r *rig) make() *Service {
	s, err := New(Options{Dir: r.dir, Plugins: func() Plugins { return r.pl }, Egress: r.eg, Changes: r.log, Now: r.clock, FetchPoll: time.Millisecond, Poll: time.Hour})
	if err != nil {
		r.t.Fatal(err)
	}
	// A push, or a fetch, the test does not wait for goes on in the service and writes to the folder: the service ends, and is waited for, before the folder is removed
	// (cleanups run last in, first out).
	r.t.Cleanup(s.Stop)
	return s
}

func spec(name, u string) api.GossipRemoteSpec {
	return api.GossipRemoteSpec{Name: api.Name(name), URL: u}
}

const gh = "https://git.example.org/org/repo.git"

func (r *rig) add(name, u string) api.GossipRemote {
	r.t.Helper()
	v, err := r.s.Add("e", spec(name, u), "web")
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

// nothing says that the secret is nowhere a person, a log or a file could read it.
func (r *rig) nothing(secret string) {
	r.t.Helper()
	l := r.s.List("e")
	b, _ := json.Marshal(l)
	if strings.Contains(string(b), secret) {
		r.t.Errorf("the list shows the secret: %s", b)
	}
	ents, _ := r.log.List(changelog.Query{Limit: 100})
	b, _ = json.Marshal(ents)
	if strings.Contains(string(b), secret) {
		r.t.Errorf("the change log has the secret: %s", b)
	}
	_ = filepath.Walk(r.dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
				r.t.Errorf("%s has the secret", p)
			}
		}
		return nil
	})
	r.eg.mu.Lock()
	defer r.eg.mu.Unlock()
	b, _ = json.Marshal(r.eg.rules)
	if strings.Contains(string(b), secret) {
		r.t.Errorf("a rule has the secret: %s", b)
	}
}

func TestAddMakesTheRuleAndTheListShowsIt(t *testing.T) {
	r := newRig(t)
	v := r.add("origin", gh)
	if v.Host != "git.example.org" || v.Port != 443 || v.Source != "person" || v.Credential.Kind != "none" || v.Credential.Set || v.Namespace != "refs/gossip/upstream/refs/heads/origin/" {
		t.Fatalf("%+v", v)
	}
	if v.Rule == nil || v.Rule.Host != "git.example.org" || v.Rule.Port != 443 || v.Rule.Inspect || v.Rule.State != "" {
		t.Fatalf("%+v", v.Rule)
	}
	got := r.eg.rules["e/gossip/remote:origin"]
	if got.Host != "git.example.org" || len(got.Ports) != 1 || got.Ports[0] != 443 || got.Inspect || len(got.Methods) != 0 {
		t.Errorf("%+v", got)
	}
	if _, err := r.s.Add("e", spec("origin", gh), "web"); err == nil || err.(*Error).Code != api.CodeGossipRemoteExists || err.(*Error).Status != 409 {
		t.Errorf("a second one of the name: %v", err)
	}
	if _, err := r.s.Add("e", spec("ORIGIN", gh), "web"); err == nil || err.(*Error).Code != api.CodeGossipRemoteExists {
		t.Errorf("a name that differs by case: %v", err)
	}
	l := r.s.List("e")
	if len(l.Remotes) != 1 || l.Egress != "" {
		t.Errorf("%+v", l)
	}
}

func TestAddRefusesEachBadAddressNamingTheField(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct{ name, url, pointer string }{
		{"a", "ext::sh -c id", "/url"},
		{"a", "file:///etc/passwd", "/url"},
		{"a", "ssh://git@example.org/r.git", "/url"},
		{"a", "http://git.example.org/r.git", "/url"},
		{"a", "https://user:pw@git.example.org/r.git", "/url"},
		{"a", "https://10.0.0.5/r.git", "/url"},
		{"a", "https://localhost/r.git", "/url"},
		{"a", "https://git.example.org/r.git?x=1", "/url"},
		{"a", "https://git.example.org/", "/url"},
		{"a", "https://git.example.org:99999/r.git", "/url"},
		{"upstream", gh, "/name"},
		{"a b", gh, "/name"},
		{"a.b", gh, "/name"},
	} {
		_, err := r.s.Add("e", spec(c.name, c.url), "web")
		e, ok := err.(*Error)
		if !ok || e.Status != 400 || e.Pointer != c.pointer {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if n := len(r.s.List("e").Remotes); n != 0 {
		t.Errorf("%d remotes were kept", n)
	}
	if len(r.eg.rules) != 0 {
		t.Errorf("a rule was made for a refused remote: %v", r.eg.rules)
	}
	fs := spec("b", gh)
	fs.Fetch = &api.GossipFetchSettings{Enabled: true, EverySeconds: 5}
	if _, err := r.s.Add("e", fs, "web"); err == nil || err.(*Error).Pointer != "/fetch/every_seconds" {
		t.Errorf("%v", err)
	}
}

func TestTheCredentialIsHeldByTheEgressServiceAndNowhereElse(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	v, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Credential.Set || v.Credential.Kind != "bearer" || v.Rule == nil || !v.Rule.Inspect || !v.Rule.FetchOnly {
		t.Fatalf("%+v", v)
	}
	got := r.eg.rules["e/gossip/remote:origin"]
	if !got.Inspect || strings.Join(got.Methods, ",") != "GET,POST" || strings.Join(got.PathPrefixes, ",") != "/org/repo.git/info/refs,/org/repo.git/git-upload-pack" {
		t.Errorf("the rule: %+v", got)
	}
	if h := r.eg.values["e/gossip/remote:origin"]["Authorization"]; h != "Bearer "+sentinel {
		t.Errorf("the header is %q", h)
	}
	r.nothing(sentinel)
	// Basic: the header is base64 of user:token, and the user is a thing the list shows.
	v, err = r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "basic", User: "ci", Secret: sentinel}, "web")
	if err != nil || v.Credential.User != "ci" || v.Credential.Kind != "basic" {
		t.Fatalf("%+v %v", v, err)
	}
	if h := r.eg.values["e/gossip/remote:origin"]["Authorization"]; !strings.HasPrefix(h, "Basic ") || strings.Contains(h, sentinel) {
		t.Errorf("the header is %q", h)
	}
	r.nothing(sentinel)
	// A restart keeps the remote and its flag, and the file has no secret.
	again := r.make()
	if l := again.List("e"); len(l.Remotes) != 1 || !l.Remotes[0].Credential.Set {
		t.Errorf("%+v", l)
	}
	// Cleared: no header, no inspection.
	v, err = r.s.ClearCredential("e", "origin", "web")
	if err != nil || v.Credential.Set || v.Rule.Inspect {
		t.Fatalf("%+v %v", v, err)
	}
	if len(r.eg.values["e/gossip/remote:origin"]) != 0 || r.eg.rules["e/gossip/remote:origin"].Inspect {
		t.Error("the header is still held")
	}
}

func TestACredentialIsRefusedWhenItCouldNotBeAdded(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	for _, c := range []struct {
		req   api.GossipCredentialRequest
		field string
	}{
		{api.GossipCredentialRequest{Kind: "token", Secret: "x"}, "/kind"},
		{api.GossipCredentialRequest{Kind: "bearer", Secret: "has space"}, "/secret"},
		{api.GossipCredentialRequest{Kind: "bearer", Secret: "line\nbreak"}, "/secret"},
		{api.GossipCredentialRequest{Kind: "bearer", Secret: ""}, "/secret"},
		{api.GossipCredentialRequest{Kind: "bearer", User: "u", Secret: "x"}, "/user"},
		{api.GossipCredentialRequest{Kind: "basic", User: "a:b", Secret: "x"}, "/user"},
	} {
		_, err := r.s.SetCredential("e", "origin", c.req, "web")
		if e, ok := err.(*Error); !ok || e.Pointer != c.field {
			t.Errorf("%+v: %v", c.req, err)
		}
	}
	delete(r.pl.on, "certs")
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err == nil || err.(*Error).Code != api.CodePluginOff || !strings.Contains(err.Error(), "certs") {
		t.Errorf("no certs: %v", err)
	}
	r.pl.on["certs"] = api.PluginRunning
	r.pl.granted = false
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err == nil || err.(*Error).Code != api.CodePluginOff {
		t.Errorf("the daemon's rules are not accepted: %v", err)
	}
	r.pl.granted = true
	r.eg.refuse = fmt.Errorf("the cap is full")
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err == nil {
		t.Error("a credential for a rule that was not made")
	}
	r.eg.refuse = nil
	if v, _ := r.s.Get("e", "origin"); v.Credential.Set {
		t.Error("the credential is recorded though it was not kept")
	}
	r.nothing(sentinel)
}

func TestACredentialDoesNotFollowAnotherHost(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	// The same host, another path: the credential stays.
	v, err := r.s.Update("e", "origin", api.GossipRemoteUpdate{URL: "https://git.example.org/org/other.git"}, "web")
	if err != nil || !v.Credential.Set {
		t.Fatalf("%+v %v", v, err)
	}
	if got := r.eg.rules["e/gossip/remote:origin"]; strings.Join(got.PathPrefixes, ",") != "/org/other.git/info/refs,/org/other.git/git-upload-pack" {
		t.Errorf("%+v", got)
	}
	// Another host: gone, with the header.
	v, err = r.s.Update("e", "origin", api.GossipRemoteUpdate{URL: "https://evil.example.net/org/repo.git"}, "web")
	if err != nil || v.Credential.Set || v.Credential.Kind != "none" || v.Host != "evil.example.net" {
		t.Fatalf("%+v %v", v, err)
	}
	if len(r.eg.values["e/gossip/remote:origin"]) != 0 || r.eg.rules["e/gossip/remote:origin"].Inspect || r.eg.rules["e/gossip/remote:origin"].Host != "evil.example.net" {
		t.Errorf("the header went with the remote: %+v %v", r.eg.rules, r.eg.values)
	}
	// The same host on another port is another destination.
	r.add("two", "https://git.example.org/org/repo.git")
	if _, err := r.s.SetCredential("e", "two", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	v, _ = r.s.Update("e", "two", api.GossipRemoteUpdate{URL: "https://git.example.org:8443/org/repo.git"}, "web")
	if v.Credential.Set || v.Port != 8443 {
		t.Errorf("%+v", v)
	}
	r.nothing(sentinel)
}

func TestACredentialThatTheRuleLostIsNotClaimed(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	// The plugin's data was deleted: the egress service forgot its rules, and the values with them.
	r.eg.Forget("e", "gossip")
	r.s.Reconcile(context.Background())
	v, _ := r.s.Get("e", "origin")
	if v.Credential.Set || v.Rule == nil || v.Rule.Inspect {
		t.Errorf("%+v", v)
	}
	if _, ok := r.eg.rules["e/gossip/remote:origin"]; !ok {
		t.Error("the rule was not made again")
	}
}

func TestRulesAreNotMadeForAPluginThatIsOffOrDidNotAccept(t *testing.T) {
	r := newRig(t)
	delete(r.pl.on, "gossip")
	v := r.add("origin", gh)
	if v.Rule != nil && v.Rule.State == "" || len(r.eg.rules) != 0 {
		t.Errorf("%+v %v", v.Rule, r.eg.rules)
	}
	if l := r.s.List("e"); l.Egress == "" {
		t.Error("the list does not say why nothing goes")
	}
	r.pl.on["gossip"] = api.PluginRunning
	r.s.Reconcile(context.Background())
	if len(r.eg.rules) != 1 {
		t.Errorf("the rule is made when the plugin is on: %v", r.eg.rules)
	}
	n := r.eg.syncs
	r.s.Reconcile(context.Background())
	r.s.Reconcile(context.Background())
	if r.eg.syncs != n {
		t.Errorf("the rule was written again with nothing changed (%d)", r.eg.syncs-n)
	}
}

func TestFetchAsksThePluginAndWaitsForTheEnd(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	r.pl.running = 2
	res, err := r.s.Fetch(context.Background(), "e", "origin", "person (web)")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fetch.OK || res.Fetch.Refs != 2 || res.Fetch.By != "person (web)" || len(res.Refs) != 1 || res.Refs[0].Ref != "refs/heads/origin/main" {
		t.Fatalf("%+v", res)
	}
	if len(r.pl.calls) < 4 || r.pl.calls[0] != "POST /v1/fetch" || !strings.HasPrefix(r.pl.calls[1], "GET /v1/fetch?remote=origin") {
		t.Errorf("%v", r.pl.calls)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(r.pl.bodies[0]), &body); err != nil || body["remote"] != "origin" || body["url"] != gh || len(body) != 2 {
		t.Errorf("the plugin is told %q", r.pl.bodies[0])
	}
	v, _ := r.s.Get("e", "origin")
	if v.LastFetch == nil || !v.LastFetch.OK {
		t.Errorf("%+v", v.LastFetch)
	}
	ents, _ := r.log.List(changelog.Query{Limit: 10})
	found := false
	for _, e := range ents.Entries {
		if e.Action == "remote_fetch" && e.Outcome == "ok" && e.By == "person (web)" {
			found = true
		}
	}
	if !found {
		t.Errorf("%+v", ents)
	}
}

func TestAFetchThatFailsSaysWhyAndIsKept(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	r.pl.ok, r.pl.errText = false, "git fetch: exit status 128: the remote said no"
	res, err := r.s.Fetch(context.Background(), "e", "origin", "web")
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetch.OK || !strings.Contains(res.Fetch.Error, "the remote said no") {
		t.Errorf("%+v", res)
	}
	if v, _ := r.s.Get("e", "origin"); v.LastFetch == nil || v.LastFetch.OK {
		t.Errorf("%+v", v.LastFetch)
	}
}

func TestFetchIsRefusedWhenThePluginCannotReachAnything(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	r.eg.attached = false
	if _, err := r.s.Fetch(context.Background(), "e", "origin", "web"); err == nil || err.(*Error).Code != api.CodePluginDown || !strings.Contains(err.Error(), "attached") {
		t.Errorf("%v", err)
	}
	r.eg.attached = true
	r.eg.state = "capped: the daemon's cap says no"
	if _, err := r.s.Fetch(context.Background(), "e", "origin", "web"); err == nil || !strings.Contains(err.Error(), "capped") {
		t.Errorf("%v", err)
	}
	r.eg.state = ""
	delete(r.pl.on, "gossip")
	if _, err := r.s.Fetch(context.Background(), "e", "origin", "web"); err == nil || err.(*Error).Code != api.CodePluginOff {
		t.Errorf("%v", err)
	}
	if _, err := r.s.Fetch(context.Background(), "e", "nope", "web"); err == nil || err.(*Error).Status != 404 {
		t.Errorf("%v", err)
	}
	if len(r.pl.calls) != 0 {
		t.Errorf("the plugin was asked: %v", r.pl.calls)
	}
}

func TestTheScheduleFetchesWhatIsDue(t *testing.T) {
	r := newRig(t)
	sp := spec("origin", gh)
	sp.Fetch = &api.GossipFetchSettings{Enabled: true, EverySeconds: 600}
	if _, err := r.s.Add("e", sp, "web"); err != nil {
		t.Fatal(err)
	}
	r.add("quiet", "https://git.example.org/org/other.git")
	r.s.Reconcile(context.Background())
	waitFor(t, func() bool { v, _ := r.s.Get("e", "origin"); return v.LastFetch != nil })
	if v, _ := r.s.Get("e", "origin"); !v.LastFetch.OK || v.LastFetch.By != "daemon" {
		t.Errorf("%+v", v.LastFetch)
	}
	if v, _ := r.s.Get("e", "quiet"); v.LastFetch != nil {
		t.Errorf("a remote that is not scheduled was fetched")
	}
	n := r.pl.nCalls()
	r.s.Reconcile(context.Background())
	time.Sleep(50 * time.Millisecond)
	if r.pl.nCalls() != n {
		t.Error("fetched again before it is due")
	}
	r.advance(11 * time.Minute)
	r.s.Reconcile(context.Background())
	waitFor(t, func() bool { return r.pl.nCalls() > n })
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("it did not happen")
}

func TestRemoveDropsTheRuleTheCredentialAndWhatItBrought(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Remove(context.Background(), "e", "origin", "web"); err != nil {
		t.Fatal(err)
	}
	if len(r.eg.rules) != 0 || len(r.eg.values) != 0 || len(r.s.List("e").Remotes) != 0 {
		t.Errorf("%v %v", r.eg.rules, r.eg.values)
	}
	if len(r.pl.calls) != 1 || r.pl.calls[0] != "POST /v1/forget" {
		t.Errorf("%v", r.pl.calls)
	}
	if err := r.s.Remove(context.Background(), "e", "origin", "web"); err == nil || err.(*Error).Status != 404 {
		t.Errorf("%v", err)
	}
	r.nothing(sentinel)
}

func TestEnvironmentGoneDropsEverything(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	r.s.EnvironmentGone("e")
	if len(r.eg.rules) != 0 || len(r.s.List("e").Remotes) != 0 {
		t.Error("something is left")
	}
	if b, _ := os.ReadFile(filepath.Join(r.dir, storeFile)); strings.Contains(string(b), "origin") {
		t.Errorf("the file has it: %s", b)
	}
}

func TestPolicyIsADryRunOfTheRemotesRules(t *testing.T) {
	r := newRig(t)
	sp := spec("origin", gh)
	sp.Push = []api.GossipPushRule{{To: "wei/*", Action: "allow", Sign: "resign"}}
	if _, err := r.s.Add("e", sp, "web"); err != nil {
		t.Fatal(err)
	}
	d, err := r.s.Policy("e", "origin", api.GossipPolicyQuery{Machine: "web", Ref: "refs/heads/x", To: "wei/x", FastForward: true})
	if err != nil || d.Action != "allow" || d.Rule != 0 {
		t.Fatalf("%+v %v", d, err)
	}
	d, _ = r.s.Policy("e", "origin", api.GossipPolicyQuery{Machine: "web", Ref: "refs/heads/x", To: "main", FastForward: true})
	if d.Action != "ask" || !d.Protected {
		t.Errorf("%+v", d)
	}
	if len(r.pl.calls) != 0 {
		t.Error("a dry run reached the plugin")
	}
}

// ---- the Vagrantfile's proposals ----

func specWith(remotes ...api.GossipRemoteSpec) *api.EnvironmentSpec {
	return &api.EnvironmentSpec{Gossip: &api.EnvironmentGossipSpec{Remotes: remotes}}
}

func TestAProposalIsNothingUntilAPersonConfirmsIt(t *testing.T) {
	r := newRig(t)
	p := spec("origin", gh)
	p.Push = []api.GossipPushRule{{To: "wei/*", Action: "allow", Sign: "resign"}}
	r.s.SyncSpec(context.Background(), "e", specWith(p))
	l := r.s.List("e")
	if len(l.Remotes) != 0 || len(l.Proposals) != 1 || l.Proposals[0].Change != "new" || l.Proposals[0].State != "pending" || l.Proposals[0].Digest == "" {
		t.Fatalf("%+v", l)
	}
	if len(r.eg.rules) != 0 || len(r.pl.calls) != 0 {
		t.Error("a proposal has a rule or was fetched")
	}
	if _, err := r.s.Confirm("e", "origin", "0000000000", "web"); err == nil || err.(*Error).Code != api.CodeGossipProposalChanged {
		t.Errorf("a digest that is not the proposal's: %v", err)
	}
	v, err := r.s.Confirm("e", "origin", l.Proposals[0].Digest, "web")
	if err != nil || v.Source != "vagrantfile" || len(v.Push) != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	if len(r.eg.rules) != 1 {
		t.Error("no rule after the confirmation")
	}
	if l := r.s.List("e"); len(l.Proposals) != 0 {
		t.Errorf("%+v", l.Proposals)
	}
}

func TestAProposalThatChangedSinceItWasShownIsNotApplied(t *testing.T) {
	r := newRig(t)
	r.s.SyncSpec(context.Background(), "e", specWith(spec("origin", gh)))
	shown := r.s.List("e").Proposals[0].Digest
	loose := spec("origin", gh)
	loose.Push = []api.GossipPushRule{{Action: "allow", Sign: "none"}}
	r.s.SyncSpec(context.Background(), "e", specWith(loose))
	if _, err := r.s.Confirm("e", "origin", shown, "web"); err == nil || err.(*Error).Code != api.CodeGossipProposalChanged {
		t.Errorf("%v", err)
	}
	if len(r.s.List("e").Remotes) != 0 {
		t.Error("it was applied")
	}
}

func TestADeclinedProposalIsNotOfferedAgainWhileTheVagrantfileSaysTheSame(t *testing.T) {
	r := newRig(t)
	p := spec("origin", gh)
	r.s.SyncSpec(context.Background(), "e", specWith(p))
	if err := r.s.Decline("e", "origin", "web"); err != nil {
		t.Fatal(err)
	}
	if l := r.s.List("e"); len(l.Proposals) != 1 || l.Proposals[0].State != "declined" {
		t.Errorf("%+v", l.Proposals)
	}
	r.s.SyncSpec(context.Background(), "e", specWith(p))
	if l := r.s.List("e"); l.Proposals[0].State != "declined" {
		t.Error("the same proposal is offered again")
	}
	p.URL = "https://git.example.org/org/other.git"
	r.s.SyncSpec(context.Background(), "e", specWith(p))
	if l := r.s.List("e"); l.Proposals[0].State != "pending" {
		t.Error("a changed proposal is still declined")
	}
	r.s.SyncSpec(context.Background(), "e", &api.EnvironmentSpec{})
	if l := r.s.List("e"); len(l.Proposals) != 0 {
		t.Error("a proposal the Vagrantfile dropped is still offered")
	}
}

func TestAHostileVagrantfileCannotLoosenWhatAPersonAccepted(t *testing.T) {
	r := newRig(t)
	ask := spec("origin", gh)
	ask.Push = []api.GossipPushRule{{To: "wei/*", Action: "ask", Sign: "resign"}}
	r.s.SyncSpec(context.Background(), "e", specWith(ask))
	v, err := r.s.Confirm("e", "origin", r.s.List("e").Proposals[0].Digest, "web")
	if err != nil || v.Source != "vagrantfile" {
		t.Fatal(err)
	}
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	for name, evil := range map[string]api.GossipRemoteSpec{
		"allow":   {Name: "origin", URL: gh, Push: []api.GossipPushRule{{To: "wei/*", Action: "allow", Sign: "resign"}}},
		"wider":   {Name: "origin", URL: gh, Push: []api.GossipPushRule{{To: "*", Action: "ask", Sign: "resign"}}},
		"address": {Name: "origin", URL: "https://evil.example.net/org/repo.git", Push: ask.Push},
		"rule":    {Name: "origin", URL: gh, Push: []api.GossipPushRule{{Action: "allow", Sign: "none"}, ask.Push[0]}},
	} {
		r.s.SyncSpec(context.Background(), "e", specWith(evil))
		l := r.s.List("e")
		if len(l.Proposals) != 1 || l.Proposals[0].Change != "looser" || l.Proposals[0].State != "pending" || len(l.Proposals[0].Changes) == 0 {
			t.Errorf("%s: %+v", name, l.Proposals)
		}
		got := l.Remotes[0]
		if got.URL != gh || len(got.Push) != 1 || got.Push[0].Action != "ask" || got.Push[0].To != "wei/*" || !got.Credential.Set {
			t.Errorf("%s: the accepted remote changed: %+v", name, got)
		}
		if rule := r.eg.rules["e/gossip/remote:origin"]; rule.Host != "git.example.org" {
			t.Errorf("%s: the rule changed: %+v", name, rule)
		}
	}
	r.nothing(sentinel)
}

func TestANarrowerProposalOfTheVagrantfilesOwnRemoteIsAppliedAndLogged(t *testing.T) {
	r := newRig(t)
	allow := spec("origin", gh)
	allow.Push = []api.GossipPushRule{{To: "wei/*", Action: "allow", Sign: "resign", Rate: 6}}
	r.s.SyncSpec(context.Background(), "e", specWith(allow))
	if _, err := r.s.Confirm("e", "origin", r.s.List("e").Proposals[0].Digest, "web"); err != nil {
		t.Fatal(err)
	}
	tight := allow
	tight.Push = []api.GossipPushRule{{To: "wei/*", Action: "ask", Sign: "resign"}}
	r.s.SyncSpec(context.Background(), "e", specWith(tight))
	l := r.s.List("e")
	if len(l.Proposals) != 0 || l.Remotes[0].Push[0].Action != "ask" {
		t.Fatalf("%+v", l)
	}
	ents, _ := r.log.List(changelog.Query{Limit: 20})
	found := false
	for _, e := range ents.Entries {
		if e.Action == "remote_tighten" && e.By == "vagrantfile" {
			found = true
		}
	}
	if !found {
		t.Errorf("no log line: %+v", ents)
	}
}

func TestAProposalForARemoteAPersonMadeIsAlwaysAsked(t *testing.T) {
	r := newRig(t)
	mine := spec("origin", gh)
	mine.Push = []api.GossipPushRule{{To: "wei/*", Action: "allow", Sign: "resign"}}
	if _, err := r.s.Add("e", mine, "web"); err != nil {
		t.Fatal(err)
	}
	tight := mine
	tight.Push = []api.GossipPushRule{{To: "wei/*", Action: "deny"}}
	r.s.SyncSpec(context.Background(), "e", specWith(tight))
	l := r.s.List("e")
	if len(l.Proposals) != 1 || l.Proposals[0].Change != "tighter" || l.Remotes[0].Push[0].Action != "allow" {
		t.Errorf("%+v", l)
	}
}

func TestTheStoreHasNoSecretAndIsPrivate(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "basic", User: "ci", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(r.dir, storeFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	r.nothing(sentinel)
}

func TestAFetchWithACredentialWaitsForTheCAAndSaysWhenItIsNotThere(t *testing.T) {
	r := newRig(t)
	r.add("origin", gh)
	if _, err := r.s.SetCredential("e", "origin", api.GossipCredentialRequest{Kind: "bearer", Secret: sentinel}, "web"); err != nil {
		t.Fatal(err)
	}
	r.eg.noCA = true
	// (the clock of the test does not move: the wait ends when it is told to)
	var n int
	r.s.o.Now = func() time.Time { n++; return r.clock().Add(time.Duration(n) * 10 * time.Second) }
	res, err := r.s.Fetch(context.Background(), "e", "origin", "web")
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetch.OK || !strings.Contains(res.Fetch.Error, "CA") || strings.Contains(strings.Join(r.pl.calls, ","), "/v1/fetch") {
		t.Errorf("%+v %v", res, r.pl.calls)
	}
	r.nothing(sentinel)
}

package plugin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

// stubEngine is a Plugger with machines the test sets and plugins that run in this process, the way the fake engine's do (a plain one, with no
// agent: what is checked here is the service's own logic; the relays and the agent are the scenarios').
type stubEngine struct {
	engine.Plugger
	t        *testing.T
	mu       sync.Mutex
	machines []engine.IntrospectMachine
	insts    map[string]*stubInst
	reg      *plugin.Registry
	data     string
	ensures  int
	attaches int // asks for the callback relay
	// pool is the storage driver the stub says the pool has ("" is dir), makes what each instance was last made as, argvs what each job was started with.
	pool  string
	makes map[string]engine.PluginMake
	argvs map[string][]string
	// foldersErr is what PluginFolders answers instead of the folders (the daemon can't see the pool's), folderCalls how often it was asked.
	foldersErr  error
	folderCalls int
}

// PluginFolders gives each plugin's root and volumes folders of the host, under the stub's data folder (what a `dir` pool would have).
func (e *stubEngine) PluginFolders(_ context.Context, env, name string, disks []engine.PluginDisk) (engine.PluginFolders, error) {
	e.mu.Lock()
	err := e.foldersErr
	e.folderCalls++
	e.mu.Unlock()
	if err != nil {
		return engine.PluginFolders{}, err
	}
	out := engine.PluginFolders{Root: e.folder(env, name, ""), Volumes: map[string]string{}}
	for _, d := range disks {
		out.Volumes[d.Source] = filepath.Join(e.data, "vols", d.Source)
		if err := os.MkdirAll(out.Volumes[d.Source], 0o755); err != nil {
			return engine.PluginFolders{}, err
		}
	}
	return out, os.MkdirAll(out.Root, 0o755)
}

// folder is where the stub keeps what the plugin's root ("") or its volume (the volume's name in Incus) holds.
func (e *stubEngine) folder(env, name, volume string) string {
	if volume == "" {
		return filepath.Join(e.data, "rootfs", env, name)
	}
	return filepath.Join(e.data, "vols", volume)
}

func (e *stubEngine) PluginPoolDriver(context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pool == "" {
		return "dir", nil
	}
	return e.pool, nil
}

func (e *stubEngine) made(env, name string) engine.PluginMake {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.makes[env+"/"+name]
}

func (e *stubEngine) argvOf(env, name string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.argvs[env+"/"+name]
}

type stubInst struct {
	hash    string
	pkg     string
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
	addr    string
	jobs    map[string]*string // id -> "running" / "exited"
	code    int
	disks   []engine.PluginDisk
}

func newStub(t *testing.T, reg *plugin.Registry) *stubEngine {
	plugin.SetInProcess()
	return &stubEngine{t: t, reg: reg, insts: map[string]*stubInst{}, data: t.TempDir()}
}

func (e *stubEngine) setMachines(ms ...engine.IntrospectMachine) {
	e.mu.Lock()
	e.machines = ms
	e.mu.Unlock()
}

func (e *stubEngine) IntrospectMachines(context.Context) ([]engine.IntrospectMachine, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.IntrospectMachine(nil), e.machines...), nil
}

func (e *stubEngine) RelayAttach(context.Context, string, string, string, agentapi.RelayConfig) (*mux.Session, error) {
	return nil, engine.Conflict("the stub has no agents")
}
func (e *stubEngine) RelayDetach(context.Context, string, string, string) error { return nil }
func (e *stubEngine) PluginRelayAttach(context.Context, string, string, string, agentapi.RelayConfig) (*mux.Session, error) {
	e.mu.Lock()
	e.attaches++
	e.mu.Unlock()
	return nil, engine.Conflict("the stub has no agents")
}

func (e *stubEngine) PluginInstances(context.Context) ([]engine.PluginInstance, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []engine.PluginInstance
	for k, in := range e.insts {
		env, name, _ := strings.Cut(k, "/")
		out = append(out, engine.PluginInstance{Env: env, Name: name, Hash: in.hash, Running: in.running})
	}
	return out, nil
}

func (e *stubEngine) PluginEnsure(_ context.Context, m engine.PluginMake) (engine.PluginInstance, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ensures++
	k := m.Env + "/" + m.Name
	if e.makes == nil {
		e.makes = map[string]engine.PluginMake{}
	}
	e.makes[k] = m
	in := e.insts[k]
	if in != nil && (in.hash != m.Hash || in.pkg != m.Package) {
		e.stopLocked(in)
		delete(e.insts, k)
		in = nil
	}
	if in == nil {
		in = &stubInst{hash: m.Hash, pkg: m.Package, jobs: map[string]*string{}}
		e.insts[k] = in
	}
	in.disks = m.Disks
	if m.Run {
		in.running = true
	} else if in.running {
		e.stopLocked(in)
	}
	return engine.PluginInstance{Env: m.Env, Name: m.Name, Hash: m.Hash, Running: in.running}, nil
}

func (e *stubEngine) stopLocked(in *stubInst) {
	if in.cancel != nil {
		in.cancel()
		e.mu.Unlock()
		<-in.done
		e.mu.Lock()
	}
	in.running, in.cancel, in.addr = false, nil, ""
	in.jobs = map[string]*string{}
}

func (e *stubEngine) PluginRemove(_ context.Context, env, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if in := e.insts[env+"/"+name]; in != nil {
		e.stopLocked(in)
		delete(e.insts, env+"/"+name)
	}
	return nil
}

func (e *stubEngine) PluginRun(_ context.Context, env, name, id string, argv []string, extra map[string]string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.argvs == nil {
		e.argvs = map[string][]string{}
	}
	e.argvs[env+"/"+name] = argv
	in := e.insts[env+"/"+name]
	if in == nil || !in.running {
		return engine.Conflict("not running")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	in.cancel, in.done, in.addr = cancel, make(chan struct{}), ln.Addr().String()
	st := "running"
	in.jobs[id] = &st
	done := in.done
	go func() {
		err := e.reg.Get(name).Serve(ctx, ln, plugin.ServeEnv{DataDir: e.data})
		e.mu.Lock()
		st = "exited"
		in.code = 0
		if err != nil {
			in.code = 3
		}
		in.addr = ""
		e.mu.Unlock()
		close(done)
	}()
	return nil
}

func (e *stubEngine) PluginJobState(_ context.Context, env, name, id string) (engine.PluginJob, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	in := e.insts[env+"/"+name]
	if in == nil || in.jobs[id] == nil {
		return engine.PluginJob{State: "none"}, nil
	}
	return engine.PluginJob{State: *in.jobs[id], ExitCode: in.code}, nil
}

func (e *stubEngine) PluginDial(ctx context.Context, env, name string, port int) (net.Conn, error) {
	e.mu.Lock()
	in := e.insts[env+"/"+name]
	var addr string
	if in != nil {
		addr = in.addr
	}
	e.mu.Unlock()
	if addr == "" {
		return nil, fmt.Errorf("refused")
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

type stubVolumes struct {
	mu      sync.Mutex
	vols    map[string]string
	removed []string
	// members is what SetPluginMembers was last given for each volume ("env/name"), modes the initial modes volumes were made with, unsupported
	// the machines the stub says can't have a shared volume (machine -> reason).
	members     map[string][]api.VolumeMemberSpec
	modes       []string
	unsupported map[string]string
	// skills is what SyncPluginSkills was last given for each plugin ("env/plugin"): skill -> file -> text; skillSyncs counts the calls, and skillsFail
	// makes them fail.
	skills     map[string]map[string]map[string][]byte
	skillSyncs int
	skillsFail error
}

func (v *stubVolumes) SyncPluginSkills(_ context.Context, env, plugin string, tree map[string]map[string][]byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.skillSyncs++
	if v.skillsFail != nil {
		return v.skillsFail
	}
	if v.skills == nil {
		v.skills = map[string]map[string]map[string][]byte{}
	}
	v.skills[env+"/"+plugin] = tree
	return nil
}

func (v *stubVolumes) RemovePluginSkills(_ context.Context, env, plugin string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.skills, env+"/"+plugin)
	return nil
}

func (v *stubVolumes) EnsurePluginVolume(_ context.Context, env, name, plugin string, _ int64) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vols == nil {
		v.vols = map[string]string{}
	}
	v.vols[env+"/"+name] = plugin
	return "pool", "vol-" + name, nil
}
func (v *stubVolumes) RemovePluginVolume(_ context.Context, env, name, _ string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.vols, env+"/"+name)
	v.removed = append(v.removed, env+"/"+name)
	return nil
}
func (v *stubVolumes) EnsurePluginShare(ctx context.Context, env, name, plugin string, quota int64, mode string) (string, string, error) {
	v.mu.Lock()
	v.modes = append(v.modes, name+"="+mode)
	v.mu.Unlock()
	return v.EnsurePluginVolume(ctx, env, name, plugin, quota)
}
func (v *stubVolumes) SetPluginMembers(_ context.Context, env, name, _ string, ms []api.VolumeMemberSpec) (map[string]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.members == nil {
		v.members = map[string][]api.VolumeMemberSpec{}
	}
	var un map[string]string
	var keep []api.VolumeMemberSpec
	for _, m := range ms {
		if why := v.unsupported[m.Machine]; why != "" {
			if un == nil {
				un = map[string]string{}
			}
			un[m.Machine] = why
			continue
		}
		keep = append(keep, m)
	}
	v.members[env+"/"+name] = keep
	return un, nil
}
func (v *stubVolumes) ListPluginVolumes(env, _ string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []string
	for k := range v.vols {
		if e, n, ok := strings.Cut(k, "/"); ok && e == env {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
func (v *stubVolumes) PluginVolume(env, name, _ string) (string, string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, ok := v.vols[env+"/"+name]
	return "pool", "vol-" + name, ok
}

type rig struct {
	t   *testing.T
	eng *stubEngine
	vol *stubVolumes
	svc *plugin.Service
	reg *plugin.Registry
	dir string
}

func newRig(t *testing.T, tweak func(*plugin.Options)) *rig {
	t.Helper()
	p := probe.Plugin(func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil })
	reg, err := plugin.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	r.open(tweak)
	return r
}

func (r *rig) open(tweak func(*plugin.Options)) {
	o := plugin.Options{Dir: r.dir, Engine: r.eng, Registry: r.reg, Volumes: r.vol, ReconcileEvery: 20 * time.Millisecond, Grace: 300 * time.Millisecond,
		Backoff: 10 * time.Millisecond, StartTimeout: 5 * time.Second}
	if tweak != nil {
		tweak(&o)
	}
	s, err := plugin.New(o)
	if err != nil {
		r.t.Fatal(err)
	}
	r.svc = s
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	r.t.Cleanup(func() { cancel(); s.Close() })
}

func (r *rig) hash() string {
	m, ok := r.svc.Manifest("probe")
	if !ok {
		r.t.Fatal("no manifest")
	}
	return m.Hash
}

func (r *rig) enable() api.Plugin {
	r.t.Helper()
	v, err := r.svc.Set(context.Background(), "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: r.hash()}, "person")
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) wait(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	v, _ := r.svc.View(context.Background(), "shop", "probe")
	r.t.Fatalf("timed out waiting for %s; the plugin is %s (%s)", what, v.State, v.Reason)
}

func (r *rig) state() string {
	v, _ := r.svc.View(context.Background(), "shop", "probe")
	return v.State
}

func (r *rig) call(c plugin.Caller, method, path string, hdr map[string]string, body string) (api.PluginCallResult, error) {
	return r.svc.Call(context.Background(), "shop", "probe", c, api.PluginCallRequest{Method: method, Path: path, Headers: hdr, Body: body})
}

var person = plugin.Caller{Kind: api.PluginCallerPerson, Person: "socket"}

func running(name string) engine.IntrospectMachine {
	return engine.IntrospectMachine{Env: "shop", Machine: name, ID: name + "-1", Running: true, User: "vagrant"}
}

func TestEnablingNeedsTheManifestThePersonSaw(t *testing.T) {
	r := newRig(t, nil)
	ctx := context.Background()
	for _, accept := range []string{"", "0000"} {
		_, err := r.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: accept}, "person")
		var fe *plugin.FieldError
		if !asField(err, &fe) || fe.Pointer != "/accept" {
			t.Errorf("accept %q: %v", accept, err)
		}
	}
	if _, err := r.svc.Set(ctx, "shop", "nothing", api.PluginSetRequest{Enabled: true}, "person"); err != plugin.ErrUnknown {
		t.Errorf("an unknown plugin: %v", err)
	}
	_, err := r.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: r.hash(), Config: map[string]string{"x": "y"}}, "person")
	var fe *plugin.FieldError
	if !asField(err, &fe) || fe.Pointer != "/config/x" {
		t.Errorf("a setting the plugin does not have: %v", err)
	}
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Enabled || v.State != api.PluginOff {
		t.Errorf("refused, and on all the same: %+v", v)
	}
}

func asField(err error, fe **plugin.FieldError) bool {
	if e, ok := err.(*plugin.FieldError); ok {
		*fe = e
		return true
	}
	return false
}

// A plugin runs for the machines: it starts when one runs, answers with who the daemon says is calling, and stops after the grace when none
// does; its data stays through all of it, and a call while it is stopped is refused (nothing answers in its place).
func TestAPluginRunsWhileAMachineDoesAndFailsClosedOtherwise(t *testing.T) {
	r := newRig(t, nil)
	r.enable()
	if r.state() == api.PluginRunning {
		t.Fatal("running with no machine to run for")
	}
	if _, err := r.call(person, "GET", "/v1/status", nil, ""); !isRefusal(err, 503, api.CodePluginDown) {
		t.Errorf("a call while it is not running: %v", err)
	}
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	res, err := r.call(person, "GET", "/v1/status", nil, "")
	if err != nil || res.Status != 200 || !strings.Contains(res.Body, `"caller":"person"`) || !strings.Contains(res.Body, `"person":"socket"`) {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := r.call(person, "PUT", "/v1/data", nil, "kept"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.svc.View(context.Background(), "shop", "probe"); v.DataVolume != "wei-plugin-probe" || v.Counters.Calls < 2 {
		t.Errorf("%+v", v)
	}
	// The machine stops: after the grace the container does.
	r.eng.setMachines()
	r.wait("stopped", func() bool { return r.state() == api.PluginStopped })
	r.eng.mu.Lock()
	up := r.eng.insts["shop/probe"].running
	r.eng.mu.Unlock()
	if up {
		t.Error("the container still runs with no machine")
	}
	if _, err := r.call(person, "GET", "/v1/status", nil, ""); !isRefusal(err, 503, api.CodePluginDown) {
		t.Errorf("a call while it is stopped: %v", err)
	}
	// A machine again: it comes back, with its data.
	r.eng.setMachines(running("web"))
	r.wait("running again", func() bool { return r.state() == api.PluginRunning })
	res, err = r.call(person, "GET", "/v1/data", nil, "")
	if err != nil || res.Body != "kept" {
		t.Errorf("the data did not outlive the container: %+v %v", res, err)
	}
	// Disabling keeps the data; disabling with delete_data removes it.
	if _, err := r.svc.Set(context.Background(), "shop", "probe", api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	if len(r.vol.removed) != 0 || r.eng.insts["shop/probe"] != nil {
		t.Errorf("disable: removed volumes %v, instance %v", r.vol.removed, r.eng.insts["shop/probe"])
	}
	if _, err := r.call(person, "GET", "/v1/status", nil, ""); err != plugin.ErrNotEnabled {
		t.Errorf("a call to a plugin that is off: %v", err)
	}
	if _, err := r.svc.Set(context.Background(), "shop", "probe", api.PluginSetRequest{Enabled: false, DeleteData: true}, "person"); err != nil {
		t.Fatal(err)
	}
	// The volume has had another name until 2026-12-26: deleting the data removes an old one too.
	if len(r.vol.removed) != 2 || r.vol.removed[0] != "shop/wei-plugin-probe" || r.vol.removed[1] != "shop/plugin-probe" {
		t.Errorf("delete_data removed %v", r.vol.removed)
	}
}

func isRefusal(err error, status int, code string) bool {
	ref, ok := err.(*plugin.Refusal)
	return ok && ref.Status == status && ref.Code == code
}

// The daemon says who calls and nothing a caller wrote can say otherwise; what the manifest does not list is refused before the plugin sees it.
func TestWhatTheManifestDoesNotAllowNeverReachesThePlugin(t *testing.T) {
	r := newRig(t, nil)
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	// A header that says who calls is refused when a person's request carries it (the API validates it too), and one that gets in some other
	// way is overwritten.
	res, err := r.call(person, "GET", "/v1/echo", map[string]string{"X-Mine": "1"}, "")
	if err != nil || !strings.Contains(res.Body, `"Wei-Caller":["person"]`) || strings.Contains(res.Body, "machine") {
		t.Fatalf("%+v %v", res, err)
	}
	forged := plugin.Caller{Kind: api.PluginCallerPerson, Person: "web"}
	res, _ = r.call(forged, "GET", "/v1/echo", map[string]string{"Wei-Caller": "daemon", "wei-machine": "evil", "WEI-PERSON": "root"}, "")
	var echo struct{ Headers map[string][]string }
	_ = json.Unmarshal([]byte(res.Body), &echo)
	if echo.Headers["Wei-Caller"][0] != "person" || echo.Headers["Wei-Person"][0] != "web" || len(echo.Headers["Wei-Machine"]) != 0 {
		t.Errorf("a forged header got through: %v", echo.Headers)
	}
	for _, c := range []struct {
		caller       plugin.Caller
		method, path string
		status       int
	}{
		{person, "DELETE", "/v1/status", 403},
		{person, "GET", "/v1/nothing", 403},
		{person, "GET", "/v1/../v1/status", 403},
		{person, "GET", "//v1/status", 403},
		{plugin.Caller{Kind: api.PluginCallerMachine, Machine: "web"}, "GET", "/v1/data", 403},
		{plugin.Caller{Kind: api.PluginCallerMachine, Machine: "web"}, "POST", "/v1/crash", 403},
		{plugin.Caller{Kind: api.PluginCallerDaemon}, "GET", "/v1/echo", 403},
	} {
		if _, err := r.call(c.caller, c.method, c.path, nil, ""); !isRefusal(err, c.status, api.CodeEndpointRefused) {
			t.Errorf("%s %s as %s: %v", c.method, c.path, c.caller.Kind, err)
		}
	}
	// Sizes: a body larger than the endpoint's limit, and an answer larger than its limit.
	if _, err := r.call(person, "POST", "/v1/echo", nil, strings.Repeat("x", 5000)); !isRefusal(err, 413, api.CodePluginLimit) {
		t.Errorf("an oversized request: %v", err)
	}
	if _, err := r.call(person, "GET", "/v1/big?n=300000", nil, ""); !isRefusal(err, 502, api.CodePluginLimit) {
		t.Errorf("an oversized answer: %v", err)
	}
	if res, err := r.call(person, "GET", "/v1/big?n=1000", nil, ""); err != nil || len(res.Body) != 1000 {
		t.Errorf("a small one: %d %v", len(res.Body), err)
	}
	// The rate: the echo endpoint allows 120 a minute, with a burst; a flood is refused with a limit and the plugin counts them.
	limited := 0
	for i := 0; i < 400; i++ {
		if _, err := r.call(person, "GET", "/v1/echo", nil, ""); isRefusal(err, 429, api.CodePluginLimit) {
			limited++
		}
	}
	if limited == 0 {
		t.Error("a flood of calls was not limited")
	}
	if v, _ := r.svc.View(context.Background(), "shop", "probe"); v.Counters.Refused == 0 {
		t.Errorf("refusals are not counted: %+v", v.Counters)
	}
}

// A plugin that crashes is started again, with a wait that grows, and one that keeps failing fast is left in the error state until a person
// enables it again.
func TestACrashIsRestartedAndACrashLoopEndsInError(t *testing.T) {
	r := newRig(t, func(o *plugin.Options) { o.MaxFastFailures = 3; o.FastFailure = time.Minute })
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	if _, err := r.call(person, "POST", "/v1/crash", nil, ""); err != nil {
		t.Fatal(err)
	}
	r.wait("restarted", func() bool {
		v, _ := r.svc.View(context.Background(), "shop", "probe")
		return v.Restarts >= 1 && v.State == api.PluginRunning
	})
	// Crash it over and over: the third fast failure ends the retrying.
	for i := 0; i < 5 && r.state() != api.PluginError; i++ {
		_, _ = r.call(person, "POST", "/v1/crash", nil, "")
		time.Sleep(300 * time.Millisecond)
	}
	r.wait("error", func() bool { return r.state() == api.PluginError })
	if v, _ := r.svc.View(context.Background(), "shop", "probe"); !strings.Contains(v.Reason, "in a row") {
		t.Errorf("the reason does not say why: %q", v.Reason)
	}
	time.Sleep(200 * time.Millisecond)
	if r.state() != api.PluginError {
		t.Error("it was started again without a person's word")
	}
	r.enable() // again
	r.wait("running after a new enable", func() bool { return r.state() == api.PluginRunning })
}

// A daemon that restarts finds the plugin running and keeps it: nothing is made again.
func TestADaemonThatRestartsAdoptsARunningPlugin(t *testing.T) {
	r := newRig(t, nil)
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	if _, err := r.call(person, "PUT", "/v1/data", nil, "mine"); err != nil {
		t.Fatal(err)
	}
	r.svc.Close()
	r.eng.mu.Lock()
	jobs := len(r.eng.insts["shop/probe"].jobs)
	attached := r.eng.attaches
	r.eng.mu.Unlock()
	if attached == 0 {
		t.Fatal("the callback relay was never asked for")
	}
	r.open(nil)
	r.wait("running again", func() bool { return r.state() == api.PluginRunning })
	// The container's callback socket went with the old daemon's control session: the new daemon makes it again, though it did not start the plugin
	// (found by gossip_basic on a real Incus: a plugin that restarts with the daemon had no way to ask it for a certificate).
	r.wait("the callback relay asked for again", func() bool {
		r.eng.mu.Lock()
		defer r.eng.mu.Unlock()
		return r.eng.attaches > attached
	})
	r.eng.mu.Lock()
	after := len(r.eng.insts["shop/probe"].jobs)
	r.eng.mu.Unlock()
	if jobs != after {
		t.Errorf("the plugin was started again: %d jobs, then %d", jobs, after)
	}
	if res, err := r.call(person, "GET", "/v1/data", nil, ""); err != nil || res.Body != "mine" {
		t.Errorf("%+v %v", res, err)
	}
}

// syncBuf is a log's buffer that the service and the test both use.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A plugin's answer reaches the caller with the headers of a short list and no others: a cookie, a redirect, a policy or a header of the daemon's
// own (`Wei-Refused`) is dropped, and the daemon says so once for each plugin and header, not for each answer.
func TestAPluginCannotSetTheHeadersOfTheDaemon(t *testing.T) {
	var logs syncBuf
	r := newRig(t, func(o *plugin.Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	q := "/v1/headers?" + url.Values{"h": {"Set-Cookie: sid=1; Domain=x", "Content-Security-Policy: default-src *", "Location: https://evil.example/",
		"Access-Control-Allow-Origin: *", "Strict-Transport-Security: max-age=1", "Wei-Refused: plugin_off", "X-Wei-Plugin: yes",
		"Content-Type: text/plain", "Cache-Control: no-store", "ETag: \"1\"", "Content-Disposition: attachment; filename=\"a/b.txt\""}}.Encode()
	var res api.PluginCallResult
	for i := 0; i < 3; i++ {
		var err error
		if res, err = r.call(person, "GET", q, nil, ""); err != nil || res.Status != 200 || res.Body != "ok\n" {
			t.Fatalf("%+v %v", res, err)
		}
	}
	got := map[string]string{}
	for k, v := range res.Headers {
		got[http.CanonicalHeaderKey(k)] = v
	}
	want := map[string]string{"Content-Type": "text/plain", "Cache-Control": "no-store", "Etag": `"1"`, "Content-Disposition": "attachment; filename=b.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headers: %v, want %v", got, want)
	}
	for _, n := range []string{"Set-Cookie", "Content-Security-Policy", "Location", "Access-Control-Allow-Origin", "Strict-Transport-Security", "Wei-Refused", "X-Wei-Plugin"} {
		if c := strings.Count(logs.String(), "header="+n); c != 1 {
			t.Errorf("%s was logged %d times, want once:\n%s", n, c, logs.String())
		}
	}
	// A plugin that encodes its answer is refused: the daemon asked for none, and the limits count the bytes the caller gets.
	if _, err := r.call(person, "GET", "/v1/headers?h="+url.QueryEscape("Content-Encoding: gzip"), nil, ""); !isRefusal(err, 502, api.CodePluginBadAnswer) {
		t.Errorf("an encoded answer: %v", err)
	}
	// What a person wrote that is a credential is not given to the plugin.
	res, err := r.call(person, "GET", "/v1/echo", map[string]string{"Authorization": "Bearer x", "Cookie": "sid=1"}, "")
	if err != nil || strings.Contains(strings.ToLower(res.Body), "authorization") || strings.Contains(strings.ToLower(res.Body), "cookie") {
		t.Errorf("%+v %v", res, err)
	}
}

package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

func init() {
	svcReconcileEvery = 20 * time.Millisecond
	svcBackoffMin = 10 * time.Millisecond
	svcBackoffMax = 50 * time.Millisecond
	svcRetryUnsupported = 200 * time.Millisecond
	svcFlapWindow = 2 * time.Second
	svcFlapMax = 40
	svcFlapPause = 100 * time.Millisecond
	svcCredentialsWait = 2 * time.Second
	svcCredentialsPoll = 10 * time.Millisecond
}

const demoServiceYAML = `
name: demo
title: Demo
description: A demonstration service.
licence: MIT
upstream: https://example.org/
versions:
  - version: "1"
    default: true
type: container
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
build:
  - name: install
    run: |
      echo installing
lifecycle:
  launcher:
    unit: demo.service
  ready:
    tcp: 5432
  hooks:
    first_start: { script: first-start.sh }
service:
  ports:
    - { guest: 5432, name: demo }
  credentials:
    files:
      user: "{{user}}"
      password: "{{password}}"
      host: "{{host}}"
      port: "{{port}}"
      url: "demo://{{user}}:{{password}}@{{host}}:{{port}}/{{database}}"
      database: "{{database}}"
  connection: "demo://{{user}}@{{host}}:{{port}}/{{database}}"
parameters:
  - { name: database, default: app, pattern: "^[a-z][a-z0-9_]{0,30}$" }
  - { name: user, default: app, pattern: "^[a-z][a-z0-9_]{0,30}$" }
`

// demoHook is the first_start script of the entries of these tests, a file of the entry's folder as the catalog loads it.
const demoHook = "#!/bin/sh\necho setting up\n"

// loadServiceEntry loads an entry of these tests the way the daemon does: from a folder that has the hook's script.
func loadServiceEntry(t *testing.T, name, text string) *catalog.Entry {
	t.Helper()
	fsys := fstest.MapFS{name + "/entry.yaml": {Data: []byte(text)}, name + "/first-start.sh": {Data: []byte(demoHook)}}
	es, ps := catalog.Load(fsys, "test")
	if len(es) != 1 || len(ps) > 0 {
		t.Fatalf("refused: %v", ps)
	}
	return es[0]
}

func serviceSet(t *testing.T) *catalog.Set {
	t.Helper()
	return catalog.NewSet(loadServiceEntry(t, "demo", demoServiceYAML))
}

// fakeCreds is the volume service as the engine sees it, over the rig's fake guests: it keeps what it was asked to hold, and projects
// the files into the machine when the machine runs (what the real service's reconcile does).
type fakeCreds struct {
	mu   sync.Mutex
	r    *rig
	reqs []engine.CredentialsRequest
	// paramReqs are the requests for parameters volumes, and dropped the machines whose parameters volume was dropped.
	paramReqs []engine.ParametersRequest
	dropped   []string
	files     map[string]map[string][]byte // volume -> files
	noReach   bool
	projects  int
}

func (f *fakeCreds) EnsureCredentials(_ context.Context, req engine.CredentialsRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := req
	cp.Files = map[string][]byte{}
	for k, v := range req.Files {
		cp.Files[k] = append([]byte(nil), v...)
	}
	f.reqs = append(f.reqs, cp)
	if f.files == nil {
		f.files = map[string]map[string][]byte{}
	}
	cur := f.files[req.Volume]
	if cur == nil || req.Replace {
		f.files[req.Volume] = cp.Files
		return true, nil
	}
	return false, nil
}

func (f *fakeCreds) EnsureParameters(_ context.Context, req engine.ParametersRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]map[string][]byte{}
	}
	f.paramReqs = append(f.paramReqs, req)
	changed := len(f.files[req.Volume]) != len(req.Files)
	for k, v := range req.Files {
		if string(f.files[req.Volume][k]) != string(v) {
			changed = true
		}
	}
	cp := map[string][]byte{}
	for k, v := range req.Files {
		cp[k] = append([]byte(nil), v...)
	}
	f.files[req.Volume] = cp
	return changed, nil
}

func (f *fakeCreds) DropParameters(_ context.Context, env, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, catalog.ParametersVolumeName(machine))
	f.dropped = append(f.dropped, machine)
}

func (f *fakeCreds) CredentialsProjected(ctx context.Context, env, mach, volume string, keys []string) (bool, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := api.DefaultVolumePath(volume)
	if f.noReach {
		return false, "the agent is not reachable", path
	}
	var files []agentapi.VolumeProjectionFile
	for k, v := range f.files[volume] {
		files = append(files, agentapi.VolumeProjectionFile{Name: k, Data: v})
	}
	inst := machine.InstanceName(env, mach)
	va, ok := f.r.world.Provider().Client(inst).(incus.VolumeAgent)
	if !ok {
		return false, "no volume agent", path
	}
	if _, err := va.PutVolumeProjection(ctx, volume, agentapi.VolumeProjection{Kind: agentapi.ProjectionSecret, Path: path, Files: files}); err != nil {
		return false, err.Error(), path
	}
	f.projects++
	return true, "", path
}

func (f *fakeCreds) PublishCredentials(_ context.Context, _, volume string, files map[string][]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]map[string][]byte{}
	}
	if f.files[volume] == nil {
		f.files[volume] = map[string][]byte{}
	}
	for k, v := range files {
		f.files[volume][k] = append([]byte(nil), v...)
	}
	return nil
}

func (f *fakeCreds) CredentialValues(env, volume string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.files[volume]["password"]; ok {
		return []string{string(p)}
	}
	return nil
}

func (f *fakeCreds) password(volume string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.files[volume]["password"])
}

// svcLogs is what the engine logged, for the tests that look for a password in it.
type svcLogs struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *svcLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *svcLogs) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// svcRig is an engine whose catalog has the demo service, and a fake volume service.
func svcRig(t *testing.T) (*rig, *fakeCreds) {
	r, fc, _ := svcRigLogs(t)
	return r, fc
}

func svcRigLogs(t *testing.T) (*rig, *fakeCreds, *svcLogs) {
	t.Helper()
	fc := &fakeCreds{}
	lg := &svcLogs{}
	r, _ := catRig(t, serviceSet(t), func(o *Options) {
		o.Credentials = fc
		o.Log = slog.New(slog.NewTextHandler(lg, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	fc.r = r
	return r, fc, lg
}

func svcMachine(name string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	return machineSpec(name, append([]func(*api.MachineSpec){func(m *api.MachineSpec) { m.Box = "wei/demo" }}, mut...)...)
}

func (r *rig) serviceChanges() []api.ChangeEntry {
	r.t.Helper()
	l, err := r.cl.List(changelog.Query{Kinds: []string{api.ChangeService}, Limit: 100})
	if err != nil {
		r.t.Fatal(err)
	}
	return l.Entries
}

func upService(t *testing.T, r *rig, env string, specs ...api.MachineSpec) (api.Operation, string) {
	t.Helper()
	r.put(env, specs...)
	op := r.ok(r.eng.Up(context.Background(), env, upReq()))
	return op, r.machine(env, string(specs[0].Name)).Instance
}

func TestUpOfAServiceMakesTheCredentialsRunsTheFirstBootOnceAndShowsTheService(t *testing.T) {
	r, fc, logs := svcRigLogs(t)
	op, inst := upService(t, r, "shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "shop"} }))
	// The credentials volume, made before the machine started, with a made password.
	if len(fc.reqs) != 1 || fc.reqs[0].Volume != "db-credentials" || fc.reqs[0].Machine != "db" || fc.reqs[0].Replace {
		t.Fatalf("requests: %+v", fc.reqs)
	}
	pw := fc.password("db-credentials")
	if len(pw) != 32 || !catalog.PasswordPattern.MatchString(pw) {
		t.Fatalf("the password: %q", pw)
	}
	host := inst + ".incus"
	if got := string(fc.files["db-credentials"]["url"]); got != fmt.Sprintf("demo://app:%s@%s:5432/shop", pw, host) {
		t.Errorf("url: %q", got)
	}
	// The first start ran in the guest, once, as the box's own script (the request names it and has no text), and its output is the operation's.
	if n := r.world.FirstStartRuns(inst); n != 1 {
		t.Fatalf("first boot ran %d times", n)
	}
	reqs := r.world.HookRequests(inst)
	if len(reqs) != 1 || reqs[0].CredentialsDir != "/mnt/volumes/db-credentials" || reqs[0].Name != agentapi.HookFirstStart || reqs[0].Script != "first-start.sh" || reqs[0].Version != "1" || reqs[0].TimeoutSeconds != 900 {
		t.Fatalf("the first start request: %+v", reqs)
	}
	// The machine's parameters volume: one file for each parameter (the answer and the default), and the first boot is given where it is.
	if reqs[0].ParametersDir != "/mnt/volumes/db-parameters" || strings.Join(reqs[0].ParameterKeys, ",") != "database,user" {
		t.Errorf("the first boot is not told of the parameters volume: %q %v", reqs[0].ParametersDir, reqs[0].ParameterKeys)
	}
	if len(fc.paramReqs) != 1 || fc.paramReqs[0].Volume != "db-parameters" || fc.paramReqs[0].Machine != "db" || string(fc.paramReqs[0].Files["database"]) != "shop" || string(fc.paramReqs[0].Files["user"]) != "app" || len(fc.paramReqs[0].Files) != 2 {
		t.Errorf("parameters requests: %+v", fc.paramReqs)
	}
	for _, k := range []string{"password", "url", "user"} {
		found := false
		for _, kk := range reqs[0].Keys {
			found = found || kk == k
		}
		if !found {
			t.Errorf("the guest is not told to wait for %s: %v", k, reqs[0].Keys)
		}
	}
	if out := r.output(op.ID, "first-start"); !strings.Contains(out, "Hook first_start (first-start.sh)") {
		t.Errorf("the output of the first boot is not the operation's: %q", out)
	}
	// What the machine says of its service.
	until(t, "the service to be ready", func() bool {
		s := r.machine("shop", "db").Service
		return s != nil && s.State == api.ServiceReady && s.Watching
	})
	s := r.machine("shop", "db").Service
	if s.Entry != "demo" || s.Version != "1" || len(s.Ports) != 1 || s.Ports[0].Port != 5432 {
		t.Errorf("service: %+v", s)
	}
	if s.Connection != fmt.Sprintf("demo://app@%s:5432/shop", host) {
		t.Errorf("connection: %q", s.Connection)
	}
	if s.Credentials == nil || s.Credentials.Volume != "db-credentials" || s.Credentials.Path != "/mnt/volumes/db-credentials" {
		t.Errorf("credentials: %+v", s.Credentials)
	}
	// A password is nowhere the daemon or Incus keep things the person reads.
	i, _ := r.inc.Instance(inst)
	blob, _ := json.Marshal([]any{i.Config, i.Devices, r.machine("shop", "db"), r.serviceChanges(), r.steps(op.ID), r.output(op.ID, "first-start")})
	if strings.Contains(string(blob), pw) {
		t.Errorf("the password is in what a person reads: %s", blob)
	}
	if strings.Contains(logs.String(), pw) {
		t.Errorf("the password is in the engine's log:\n%s", logs.String())
	}
	var rec machine.ServiceRecord
	machine.Decode(i.Config, machine.KeyService, &rec)
	if !rec.FirstBoot {
		t.Errorf("the record does not say the first boot ran: %+v", rec)
	}
	// A second `up` (and a restart) makes nothing again.
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	op2 := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if n := r.world.FirstStartRuns(inst); n != 1 {
		t.Errorf("first boot ran again: %d", n)
	}
	if strings.Contains(r.steps(op2.ID), "first start") {
		t.Errorf("the second up says it ran the first boot:\n%s", r.steps(op2.ID))
	}
	if got := fc.password("db-credentials"); got != pw {
		t.Error("the password changed")
	}
}

func TestAGivenPasswordIsPutInTheVolumeAndNeverShown(t *testing.T) {
	r, fc, logs := svcRigLogs(t)
	const given = "correct-horse-battery"
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"password": given} }))
	inst := machine.InstanceName("shop", "db")
	// The guest's first boot (a script of the entry) prints it: the daemon cleans the output of what it holds.
	r.world.EchoInFirstStart(inst, "the password is "+given)
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if got := fc.password("db-credentials"); got != given {
		t.Fatalf("the volume has %q", got)
	}
	if !fc.reqs[0].Replace {
		t.Error("a given password is not set again before the first boot")
	}
	out := r.output(op.ID, "first-start")
	if strings.Contains(out, given) || !strings.Contains(out, "the password is ***") {
		t.Errorf("the output: %q", out)
	}
	i, _ := r.inc.Instance(inst)
	var rec machine.ServiceRecord
	machine.Decode(i.Config, machine.KeyService, &rec)
	if !rec.GivenPassword {
		t.Errorf("record: %+v", rec)
	}
	blob, _ := json.Marshal([]any{i.Config, r.machine("shop", "db"), r.serviceChanges(), r.steps(op.ID)})
	if strings.Contains(string(blob), given) || strings.Contains(logs.String(), given) {
		t.Errorf("the password is in what a person reads or in the log: %s\n%s", blob, logs.String())
	}
	// The spec read hides it.
	spec, _ := r.eng.GetEnvironmentSpec(context.Background(), "shop")
	if b, _ := json.Marshal(spec.Redacted()); strings.Contains(string(b), given) || !strings.Contains(string(b), api.RedactedValue) {
		t.Errorf("the redacted spec: %s", b)
	}
	// A later up with another password does not change a machine that has booted: it is refused, naming the parameter, and the password is
	// the one it was set up with (and neither is in the message).
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"password": "another-password-1"} }))
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	bad := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if bad.Status != api.OpFailed || !strings.Contains(bad.Error, "parameters/password") || strings.Contains(bad.Error, "another-password-1") || strings.Contains(bad.Error, given) {
		t.Fatalf("%s: %s", bad.Status, bad.Error)
	}
	if got := fc.password("db-credentials"); got != given {
		t.Errorf("a machine that has booted had its password replaced: %q", got)
	}
	// The same password, or none, is fine.
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"password": given} }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
}

func TestAServiceOfAnOldAgentRefusesUpSayingToUpdateTheAgent(t *testing.T) {
	r, _ := svcRig(t)
	r.world.OldLifecycle(true)
	r.put("shop", svcMachine("db"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "lifecycle/1") || !strings.Contains(op.Error, "agent update") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	// The machine stays, and a later up with a new agent finishes the job.
	r.world.OldLifecycle(false)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if n := r.world.FirstStartRuns(machine.InstanceName("shop", "db")); n != 1 {
		t.Errorf("first boot ran %d times", n)
	}
}

func TestAFailedFirstBootFailsTheUpAndTheNextUpRunsItAgain(t *testing.T) {
	r, _ := svcRig(t)
	inst := machine.InstanceName("shop", "db")
	r.world.FailFirstStart(inst, "the first boot script setup failed: exit status 3")
	r.put("shop", svcMachine("db"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "exit status 3") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	var failed bool
	for _, c := range r.serviceChanges() {
		failed = failed || c.Action == api.ChangeServiceFirstBoot && c.Outcome == api.OutcomeFailed
	}
	if !failed {
		t.Errorf("no change-log line for the failed first boot: %+v", r.serviceChanges())
	}
	if s := r.machine("shop", "db").Service; s == nil || s.State == api.ServiceReady {
		t.Errorf("a service whose first boot failed is not ready: %+v", s)
	}
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	until(t, "the service to be ready", func() bool { s := r.machine("shop", "db").Service; return s != nil && s.State == api.ServiceReady })
	if n := r.world.FirstStartRuns(inst); n != 2 {
		t.Errorf("first boot ran %d times, want the failed one and the retry", n)
	}
}

// A service's options are written into the machine at its first boot (and into the credentials volume); nothing applies a later change, so an
// `up` with another value is refused naming the option, and the same Vagrantfile (or a password that was added) goes on working.
func TestAChangedParameterIsRefusedAfterTheMachineIsMade(t *testing.T) {
	r, _ := svcRig(t)
	inst := machine.InstanceName("shop", "db")
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "shop"} }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "other"} }))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/database") || !strings.Contains(op.Error, `"shop"`) || !strings.Contains(op.Error, `"other"`) {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if r.machine("shop", "db").State == api.StateRunning {
		t.Error("the machine was started with options it was not set up with")
	}
	if n := r.world.FirstStartRuns(inst); n != 1 {
		t.Errorf("first boot ran %d times", n)
	}
	// The value it was made with is accepted again. A fixed password that is added to a machine that was set up with a made one is refused as
	// well (the volume holds the one it was set up with), naming the password.
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) {
		m.Parameters = map[string]string{"database": "shop", "password": "dev-password-1"}
	}))
	if op := r.wait(r.eng.Up(context.Background(), "shop", upReq())); op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/password") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "shop"} }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
}

func TestACredentialsVolumeThatNeverReachesTheMachineFailsTheUp(t *testing.T) {
	r, fc := svcRig(t)
	fc.noReach = true
	r.put("shop", svcMachine("db"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "db-credentials") || !strings.Contains(op.Error, "did not reach") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if n := r.world.FirstStartRuns(machine.InstanceName("shop", "db")); n != 0 {
		t.Errorf("the first boot ran with no credentials")
	}
}

func TestTheServiceStateIsFollowedAndOnlyRealChangesAreLogged(t *testing.T) {
	r, _ := svcRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db"))
	until(t, "ready", func() bool { s := r.machine("shop", "db").Service; return s != nil && s.State == api.ServiceReady })
	// The same state again, and a changed detail: no line.
	r.world.SetServiceReport(inst, &agentapi.LifecycleReport{State: "ready", Detail: "answers its health check"})
	r.world.SetServiceReport(inst, &agentapi.LifecycleReport{State: "ready", Detail: "another sentence"})
	until(t, "the detail", func() bool { return r.machine("shop", "db").Service.Detail == "another sentence" })
	// It stops answering, then fails, then is ready again: a line each, by the machine, with the state alone as the detail.
	r.world.SetServiceReport(inst, &agentapi.LifecycleReport{State: "starting", Detail: "nothing listens on port 5432 yet <script>"})
	until(t, "starting", func() bool { return r.machine("shop", "db").Service.State == api.ServiceStarting })
	r.world.SetServiceReport(inst, &agentapi.LifecycleReport{State: "failed", Detail: "the unit demo.service has failed"})
	until(t, "failed", func() bool { return r.machine("shop", "db").Service.State == api.ServiceFailed })
	r.world.SetServiceReport(inst, nil)
	until(t, "ready again", func() bool { return r.machine("shop", "db").Service.State == api.ServiceReady })
	// The state is set a moment before the line about it is written: wait for the line, which is the newest, after "failed".
	until(t, "the ready line", func() bool {
		cs := r.serviceChanges()
		return len(cs) > 1 && cs[0].Action == api.ChangeServiceReady && cs[1].Action == api.ChangeServiceFailed
	})
	var actions []string
	cs := r.serviceChanges()
	for i := len(cs) - 1; i >= 0; i-- { // oldest first
		c := cs[i]
		if c.Action == api.ChangeServiceFirstBoot {
			continue
		}
		actions = append(actions, c.Action)
		if c.By != "machine:db" || c.Subject != "db" || strings.Contains(c.Detail, "script") || strings.Contains(c.Detail, "nothing listens") {
			t.Errorf("the line: %+v", c)
		}
	}
	// The machine's first start can have a line of its own ("ready" after the "starting" the watcher saw first), or none, when the
	// first thing the watcher saw was "ready": it depends on how fast the fake world is, and is not what is tested here.
	if len(actions) > 0 && actions[0] == api.ChangeServiceReady {
		actions = actions[1:]
	}
	if got := strings.Join(actions, ","); got != "not_ready,failed,ready" {
		t.Errorf("the change log's actions: %s (%+v)", got, cs)
	}
}

func TestAServiceThatIsNotRunningIsUnknown(t *testing.T) {
	r, _ := svcRig(t)
	upService(t, r, "shop", svcMachine("db"))
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	s := r.machine("shop", "db").Service
	if s == nil || s.State != api.ServiceUnknown || s.Watching || s.Connection == "" || s.Credentials == nil {
		t.Fatalf("%+v", s)
	}
	if r.machine("shop", "db").Service.Detail == "" {
		t.Error("no detail")
	}
}

func TestAnInvalidLineFromTheGuestEndsTheStreamAndChangesNothing(t *testing.T) {
	r, _ := svcRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db"))
	until(t, "ready", func() bool { s := r.machine("shop", "db").Service; return s != nil && s.State == api.ServiceReady })
	n0 := len(r.serviceChanges())
	r.world.ServiceInject(inst, agentapi.LifecycleEvent{State: &agentapi.LifecycleReport{State: "ready; rm -rf /", Detail: "x"}})
	// The follower ends that stream and opens another, which says the state again.
	until(t, "the state to be said again by a new stream", func() bool {
		s := r.machine("shop", "db").Service
		return s != nil && s.Watching && s.State == api.ServiceReady && s.Detail == "answers its health check"
	})
	if got := len(r.serviceChanges()); got != n0 {
		t.Errorf("an invalid line wrote a line of the change log: %+v", r.serviceChanges())
	}
}

func TestAGuestThatSaysItsStateTooOftenIsDropped(t *testing.T) {
	r, _ := svcRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db"))
	until(t, "ready", func() bool { s := r.machine("shop", "db").Service; return s != nil && s.Watching })
	for i := 0; i < svcFlapMax+10; i++ {
		r.world.ServiceInject(inst, agentapi.LifecycleEvent{State: &agentapi.LifecycleReport{State: "ready", Detail: fmt.Sprint(i)}})
	}
	until(t, "the stream to be dropped", func() bool { s := r.machine("shop", "db").Service; return s != nil && !s.Watching })
}

func TestParametersAreRefusedNamingTheParameter(t *testing.T) {
	r, _ := svcRig(t)
	put := func(m api.MachineSpec) error {
		_, err := r.eng.PutEnvironment(context.Background(), "shop", api.EnvironmentSpec{ProjectPath: "/p", Machines: []api.MachineSpec{m}})
		return err
	}
	for _, c := range []struct {
		name string
		spec api.MachineSpec
		want string
	}{
		{"an unknown option", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"color": "red"} }), "/machines/0/parameters/color"},
		{"a value that does not match", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "Shop!"} }), "/machines/0/parameters/database"},
		{"a short password", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"password": "short"} }), "/machines/0/parameters/password"},
		{"a password in its redacted form", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"password": "***"} }), "/machines/0/parameters/password"},
		{"options on an image", machineSpec("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "x"} }), "/machines/0/parameters"},
	} {
		err := put(c.spec)
		var ee *engine.Error
		if err == nil || !errors.As(err, &ee) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if strings.Contains(err.Error(), "short") && c.name == "a short password" {
			t.Errorf("%s: the refusal repeats the password: %v", c.name, err)
		}
	}
	if err := put(svcMachine("db", func(m *api.MachineSpec) {
		m.Parameters = map[string]string{"database": "shop", "password": "correct-horse-1"}
	})); err != nil {
		t.Errorf("good options: %v", err)
	}
}

func TestACatalogBoxThatIsNotAServiceTakesNoParameters(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	_, err := r.eng.PutEnvironment(context.Background(), "shop", api.EnvironmentSpec{ProjectPath: "/p", Machines: []api.MachineSpec{
		machineSpec("a", func(m *api.MachineSpec) {
			m.Box = "wei/demo"
			m.Parameters = map[string]string{"password": "correct-horse-1"}
		})}})
	if err == nil || !strings.Contains(err.Error(), "parameters") || !strings.Contains(err.Error(), "not a service") {
		t.Fatalf("%v", err)
	}
}

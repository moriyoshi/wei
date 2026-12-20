package incusengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/machine"
)

// demoApply is the demo service with parameters of every `apply`: database (refuse), level (configure), workers (restart) and note (none), and a
// configure hook.
var demoApply = strings.Replace(strings.Replace(demoServiceYAML, "    first_start: { script: first-start.sh }\n", "    first_start: { script: first-start.sh }\n    configure: { script: configure.sh }\n", 1),
	"parameters:\n", `parameters:
  - { name: level, default: info, pattern: "^[a-z]{1,10}$", apply: configure }
  - { name: workers, default: "2", pattern: "^[0-9]{1,3}$", apply: restart }
  - { name: note, default: "", pattern: "^[a-z ]{0,30}$", apply: none }
`, 1)

func loadApplyEntry(t *testing.T, text string) *catalog.Entry {
	t.Helper()
	fsys := fstest.MapFS{"demo/entry.yaml": {Data: []byte(text)}, "demo/first-start.sh": {Data: []byte(demoHook)}, "demo/configure.sh": {Data: []byte("#!/bin/sh\necho configuring\n")}}
	es, ps := catalog.Load(fsys, "test")
	if len(es) != 1 || len(ps) > 0 {
		t.Fatalf("refused: %v", ps)
	}
	return es[0]
}

func applyRig(t *testing.T) (*rig, *fakeCreds) {
	t.Helper()
	fc := &fakeCreds{}
	r, _ := catRig(t, catalog.NewSet(loadApplyEntry(t, demoApply)), func(o *Options) { o.Credentials = fc })
	fc.r = r
	return r, fc
}

func withParams(kv ...string) func(*api.MachineSpec) {
	return func(m *api.MachineSpec) {
		m.Parameters = map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m.Parameters[kv[i]] = kv[i+1]
		}
	}
}

func (r *rig) lifecycleChanges() []api.ChangeEntry {
	r.t.Helper()
	l, err := r.cl.List(changelog.Query{Kinds: []string{api.ChangeLifecycle}, Limit: 100})
	if err != nil {
		r.t.Fatal(err)
	}
	return l.Entries
}

func (r *rig) hooks(inst string, name string) []agentapi.LifecycleHook {
	var out []agentapi.LifecycleHook
	for _, h := range r.world.HookRequests(inst) {
		if h.Name == name {
			out = append(out, h)
		}
	}
	return out
}

// The first start runs the configure hook before first_start, once, with every answer as changed (names only), and leaves nothing pending.
func TestTheFirstStartConfiguresBeforeItStartsWithEveryAnswerChanged(t *testing.T) {
	r, fc := applyRig(t)
	op, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "debug", "workers", "4")))
	reqs := r.world.HookRequests(inst)
	if len(reqs) != 2 || reqs[0].Name != agentapi.HookConfigure || reqs[1].Name != agentapi.HookFirstStart {
		t.Fatalf("hooks: %+v", reqs)
	}
	if got := strings.Join(reqs[0].Changed, ","); got != "database,level,note,user,workers" && got != "level,note,workers,database,user" {
		// the order of the box's parameters
		if len(reqs[0].Changed) != 5 {
			t.Errorf("changed: %v", reqs[0].Changed)
		}
	}
	if reqs[0].Unit != "demo.service" || strings.Join(reqs[0].Restart, ",") != "workers" || reqs[0].ParametersDir != "/mnt/volumes/db-parameters" {
		t.Errorf("the configure request: %+v", reqs[0])
	}
	if out := r.output(op.ID, "configure"); !strings.Contains(out, "Hook configure (configure.sh)") {
		t.Errorf("the output of the configure step: %q", out)
	}
	if string(fc.files["db-parameters"]["workers"]) != "4" {
		t.Errorf("files: %v", fc.files["db-parameters"])
	}
	if lc := r.machine("shop", "db").Lifecycle; lc == nil || !lc.Supported || len(lc.Pending) != 0 || lc.Launcher == nil || lc.Launcher.RestartTimeout != 300 {
		t.Errorf("lifecycle: %+v", lc)
	}
	// What the machine says of its parameters: every answer in the box's order, with what a change needs, and the service's password never.
	ps := r.machine("shop", "db").Parameters
	if len(ps) != 5 {
		t.Fatalf("parameters: %+v", ps)
	}
	for _, p := range ps {
		if p.Name == "password" {
			t.Error("the password is a parameter of the view")
		}
		if p.Name == "workers" && (p.Value != "4" || p.Apply != "restart") {
			t.Errorf("workers: %+v", p)
		}
	}
}

// A `configure` answer runs the hook for that name, a `restart` answer leaves the application waiting and never restarts it unasked, and a
// `none` answer changes the file and runs nothing.
func TestAChangedAnswerIsAppliedAsItsApplySaysAndNeverRestartsUnasked(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "info", "workers", "2")))
	before := len(r.world.HookRequests(inst))
	restarts := r.world.Restarts(inst)

	// none
	r.put("shop", svcMachine("db", withParams("level", "info", "workers", "2", "note", "hello")))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if string(fc.files["db-parameters"]["note"]) != "hello" || len(r.world.HookRequests(inst)) != before {
		t.Errorf("a `none` answer ran a hook or was not written: %d %q", len(r.world.HookRequests(inst))-before, fc.files["db-parameters"]["note"])
	}
	// configure
	r.put("shop", svcMachine("db", withParams("level", "debug", "workers", "2", "note", "hello")))
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	cfg := r.hooks(inst, agentapi.HookConfigure)
	if len(cfg) != 2 || strings.Join(cfg[1].Changed, ",") != "level" || string(fc.files["db-parameters"]["level"]) != "debug" {
		t.Fatalf("configure runs: %+v", cfg)
	}
	if !strings.Contains(r.output(op.ID, "configure"), "Hook configure") {
		t.Errorf("no output: %q", r.output(op.ID, "configure"))
	}
	if lc := r.machine("shop", "db").Lifecycle; len(lc.Pending) != 0 {
		t.Errorf("a configure answer left something pending: %+v", lc)
	}
	// restart: waits, and the application is not restarted by the `up`
	r.put("shop", svcMachine("db", withParams("level", "debug", "workers", "8", "note", "hello")))
	op = r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	cfg = r.hooks(inst, agentapi.HookConfigure)
	if len(cfg) != 3 || strings.Join(cfg[2].Changed, ",") != "workers" {
		t.Fatalf("configure runs: %+v", cfg)
	}
	if r.world.Restarts(inst) != restarts || len(r.world.RestartRequests(inst)) != 0 {
		t.Errorf("the application was restarted by an `up` that did not ask")
	}
	until(t, "the machine to say what waits", func() bool {
		lc := r.machine("shop", "db").Lifecycle
		return lc != nil && len(lc.Pending) == 1 && lc.Pending[0].Name == "workers" && lc.Pending[0].Apply == "restart"
	})
	// A second `up` with the same files configures nothing and keeps the pending name.
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if len(r.hooks(inst, agentapi.HookConfigure)) != 3 {
		t.Error("a second up configured again")
	}
	if lc := r.machine("shop", "db").Lifecycle; len(lc.Pending) != 1 {
		t.Errorf("pending: %+v", lc)
	}
	// Somebody restarts it by hand: no longer pending, and the log says so.
	r.world.SimulateRestart(inst)
	until(t, "pending to clear after a manual restart", func() bool { return len(r.machine("shop", "db").Lifecycle.Pending) == 0 })
	var actions []string
	for _, c := range r.lifecycleChanges() {
		actions = append(actions, c.Action+":"+c.Outcome+":"+c.Detail)
	}
	got := strings.Join(actions, " | ")
	for _, want := range []string{"configure:ok:level", "configure:ok:workers", "pending:ok:workers", "settled:ok:workers"} {
		if !strings.Contains(got, want) {
			t.Errorf("the change log lacks %q: %s", want, got)
		}
	}
	_ = op
}

// `restart_app` on an `up` restarts a pending application; the operation `app_restart` does too; both leave nothing pending.
func TestTheApplicationIsRestartedWhenAskedAndOnlyThen(t *testing.T) {
	r, _ := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("workers", "2")))
	r.put("shop", svcMachine("db", withParams("workers", "3")))
	req := upReq()
	req.RestartApp = true
	r.ok(r.eng.Up(context.Background(), "shop", req))
	rr := r.world.RestartRequests(inst)
	if len(rr) != 1 || rr[0].Unit != "demo.service" || rr[0].TimeoutSeconds != 300 || rr[0].Ready.TCP != 5432 || strings.Join(rr[0].Restart, ",") != "workers" {
		t.Fatalf("restart requests: %+v", rr)
	}
	if lc := r.machine("shop", "db").Lifecycle; len(lc.Pending) != 0 {
		t.Errorf("pending after the restart: %+v", lc)
	}
	// A restart on its own.
	op := r.ok(r.eng.RestartApp(context.Background(), "shop", "db", api.RestartAppRequest{}))
	if op.Action != api.ActionAppRestart || len(r.world.RestartRequests(inst)) != 2 {
		t.Errorf("%+v %d", op, len(r.world.RestartRequests(inst)))
	}
	// A restart with a value that makes it fail is not rolled back: the operation fails, the answers stay.
	r.world.FailNextRestart(inst, "the unit did not start")
	op = r.wait(r.eng.RestartApp(context.Background(), "shop", "db", api.RestartAppRequest{}))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "the unit did not start") || !strings.Contains(op.Error, "rolled back") {
		t.Errorf("%s: %s", op.Status, op.Error)
	}
	// The restart fails when the machine is not running, or its box launches nothing.
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	_, err := r.eng.RestartApp(context.Background(), "shop", "db", api.RestartAppRequest{})
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("%v", err)
	}
}

// A machine that was halted takes its configure step and its restart at the next `up`, without being asked: it was just started.
func TestAHaltedMachineAppliesAndRestartsAtTheNextUp(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("workers", "2")))
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	r.put("shop", svcMachine("db", withParams("workers", "6", "level", "warn")))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	cfg := r.hooks(inst, agentapi.HookConfigure)
	if len(cfg) != 2 || strings.Join(cfg[1].Changed, ",") != "level,workers" {
		t.Fatalf("configure runs: %+v", cfg)
	}
	if string(fc.files["db-parameters"]["workers"]) != "6" || len(r.world.RestartRequests(inst)) != 1 {
		t.Errorf("files %q, restarts %d", fc.files["db-parameters"]["workers"], len(r.world.RestartRequests(inst)))
	}
	if lc := r.machine("shop", "db").Lifecycle; len(lc.Pending) != 0 {
		t.Errorf("%+v", lc)
	}
}

// A parameter that is `refuse` (database) refuses the whole `up` naming every one, before anything is written, even when others could be applied.
func TestARefusedAnswerRefusesTheWholeUpBeforeAnythingIsWritten(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("database", "shop", "level", "info")))
	hooks := len(r.world.HookRequests(inst))
	r.put("shop", svcMachine("db", withParams("database", "other", "level", "debug")))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/database") || strings.Contains(op.Error, "parameters/level") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if string(fc.files["db-parameters"]["level"]) != "info" || len(r.world.HookRequests(inst)) != hooks {
		t.Errorf("something was applied: %q %d", fc.files["db-parameters"]["level"], len(r.world.HookRequests(inst))-hooks)
	}
	var rec machine.ServiceRecord
	i, _ := r.inc.Instance(inst)
	machine.Decode(i.Config, machine.KeyService, &rec)
	if rec.Parameters["level"] != "info" || len(rec.PendingConfigure) != 0 {
		t.Errorf("the record changed: %+v", rec)
	}
}

// A hook that refuses (exit status 3) puts the old answers back, in the files and in the record, and the same Vagrantfile is a change again.
func TestAConfigureStepThatRefusesPutsTheOldAnswersBack(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "info")))
	r.world.RefuseFirstStart(inst, "level is not one this box knows")
	r.put("shop", svcMachine("db", withParams("level", "loud")))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/level") || !strings.Contains(op.Error, "refused") || !strings.Contains(op.Error, "old answers are back") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if string(fc.files["db-parameters"]["level"]) != "info" {
		t.Errorf("the file was not put back: %q", fc.files["db-parameters"]["level"])
	}
	var rec machine.ServiceRecord
	i, _ := r.inc.Instance(inst)
	machine.Decode(i.Config, machine.KeyService, &rec)
	if rec.Parameters["level"] != "info" || len(rec.PendingConfigure) != 0 {
		t.Errorf("the record: %+v", rec)
	}
	// The last result is the refusal, with no text.
	until(t, "the refusal in the view", func() bool {
		lc := r.machine("shop", "db").Lifecycle
		return lc != nil && lc.Last != nil && lc.Last.Refused && lc.Last.Hook == "configure"
	})
	// The same Vagrantfile again is a change again, and goes through once the hook agrees.
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if string(fc.files["db-parameters"]["level"]) != "loud" {
		t.Errorf("%q", fc.files["db-parameters"]["level"])
	}
}

// A hook that fails leaves the new answers (the volume holds them) and the name in the record, so that the next `up` runs it again.
func TestAConfigureStepThatFailsIsRunAgainAtTheNextUp(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "info")))
	r.world.FailFirstStart(inst, "the hook broke")
	r.put("shop", svcMachine("db", withParams("level", "debug")))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "the hook broke") || !strings.Contains(op.Error, "saved") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if string(fc.files["db-parameters"]["level"]) != "debug" {
		t.Errorf("%q", fc.files["db-parameters"]["level"])
	}
	n := len(r.hooks(inst, agentapi.HookConfigure))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	cfg := r.hooks(inst, agentapi.HookConfigure)
	if len(cfg) != n+1 || strings.Join(cfg[n].Changed, ",") != "level" {
		t.Errorf("the next up did not run the configure step again: %+v", cfg)
	}
	i, _ := r.inc.Instance(inst)
	var rec machine.ServiceRecord
	machine.Decode(i.Config, machine.KeyService, &rec)
	if len(rec.PendingConfigure) != 0 {
		t.Errorf("%+v", rec)
	}
}

// A guest agent that is older than this change needs refuses the `up` naming the parameter, with nothing changed.
func TestAnOldAgentRefusesAChangeThatNeedsItNamingTheParameter(t *testing.T) {
	r, fc := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "info")))
	r.world.OldLifecycleApply(true)
	r.put("shop", svcMachine("db", withParams("level", "debug", "note", "x")))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/level") || !strings.Contains(op.Error, "agent update") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if string(fc.files["db-parameters"]["level"]) != "info" || string(fc.files["db-parameters"]["note"]) != "" {
		t.Errorf("something was written: %v", fc.files["db-parameters"])
	}
	_ = inst
	// A `none` change needs no agent.
	r.put("shop", svcMachine("db", withParams("level", "info", "note", "x")))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if string(fc.files["db-parameters"]["note"]) != "x" {
		t.Errorf("%v", fc.files["db-parameters"])
	}
	// The machine says it can't tell, and a restart is refused with the field.
	until(t, "the view to say the agent can't", func() bool { lc := r.machine("shop", "db").Lifecycle; return lc != nil && !lc.Supported })
	_, err := r.eng.RestartApp(context.Background(), "shop", "db", api.RestartAppRequest{})
	if err == nil || !strings.Contains(err.Error(), "lifecycle-apply/1") {
		t.Errorf("%v", err)
	}
}

// What reaches the guest, the change log and the views is names and numbers: never an answer.
func TestNoAnswerReachesTheGuestRequestsTheChangeLogOrTheOperationsSteps(t *testing.T) {
	r, _ := applyRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", withParams("level", "info")))
	const marker = "zzmarkerzz"
	r.put("shop", svcMachine("db", withParams("level", marker, "workers", "9")))
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	blob, _ := json.Marshal([]any{r.world.HookRequests(inst), r.world.RestartRequests(inst), r.world.StateRequests(inst), r.lifecycleChanges(), r.steps(op.ID), r.machine("shop", "db").Lifecycle})
	if strings.Contains(string(blob), marker) {
		t.Errorf("an answer is in a request, a log line or a view: %s", blob)
	}
}

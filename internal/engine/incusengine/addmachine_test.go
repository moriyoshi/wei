package incusengine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/state"
)

func addReq(boxID, name string) api.MachineAdd {
	return api.MachineAdd{Box: boxID, Name: api.Name(name)}
}

func errKind(err error) (engine.ErrorKind, string) {
	var ee *engine.Error
	if errors.As(err, &ee) {
		return ee.Kind, ee.Code
	}
	return 0, ""
}

func (r *rig) specMachines(env string) []string {
	r.t.Helper()
	spec, err := r.eng.GetEnvironmentSpec(context.Background(), env)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, m := range spec.Machines {
		out = append(out, string(m.Name))
	}
	return out
}

// `up` runs for the new machine alone: a halted first machine stays halted (an `up` of the environment would start it), the spec has both, and
// the environment is still a launched one.
func TestAddMachineMakesOnlyTheNewMachine(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.Halt(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if m := r.machine("scratch", "scratch"); m.State != api.StatePoweroff {
		t.Fatalf("%+v", m)
	}

	fp := api.NewForwardedPort(80, 18081)
	req := addReq(b.ID, "second")
	req.CPUs, req.MemoryMiB, req.ForwardedPorts = 2, 512, []api.ForwardedPort{fp}
	op := r.ok(r.eng.AddMachine(ctx, "scratch", req))
	if op.Action != api.ActionUp || op.Environment != "scratch" || len(op.Machines) != 1 || op.Machines[0] != "second" {
		t.Fatalf("%+v", op)
	}
	if m := r.machine("scratch", "second"); m.State != api.StateRunning || m.Box != b.Name || len(m.Ports) != 1 {
		t.Fatalf("%+v", m)
	}
	if m := r.machine("scratch", "scratch"); m.State != api.StatePoweroff {
		t.Fatalf("the first machine was touched: %+v", m)
	}
	env, _ := r.eng.GetEnvironment(ctx, "scratch")
	if env.LaunchedFrom != b.Name || env.ProjectPath != "" || len(env.Machines) != 2 {
		t.Fatalf("%+v", env)
	}
	spec, _ := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if got := spec.Machines[1]; got.Name != "second" || got.CPUs != 2 || got.MemoryMiB != 512 || spec.Owner != api.DefaultOwner {
		t.Fatalf("%+v", spec)
	}
	inst, _ := r.inc.Instance(r.machine("scratch", "second").Instance)
	if inst.Config["limits.cpu"] != "2" || inst.Config["limits.memory"] != "512MiB" {
		t.Fatalf("limits: %v", inst.Config)
	}
}

// The machine is made from the image of the box that was clicked, not from what its name resolves to now, and from its own box, not the launch's.
func TestAddMachineUsesTheImageOfItsOwnBox(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	deb := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.SetRemoteImage(box.Remotes["images"].URL, "ubuntu/24.04/cloud", "container", strings.Repeat("a", 64))
	ubu := r.addedBox("images:ubuntu/24.04/cloud", api.MachineContainer)
	shown := r.fullFingerprint(ubu)
	r.inc.SetRemoteImage(box.Remotes["images"].URL, "ubuntu/24.04/cloud", "container", strings.Repeat("f", 64))
	r.ok(r.eng.LaunchBox(ctx, deb.ID, launchReq("scratch")))
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(ubu.ID, "other")))
	if got := r.baseImage2("scratch", "other"); got != shown {
		t.Fatalf("made from %s, the box shows %s", got, shown)
	}
	if got := r.baseImage("scratch"); got == shown {
		t.Fatal("the first machine took the other box's image")
	}
	if m := r.machine("scratch", "other"); m.Box != ubu.Name {
		t.Fatalf("%+v", m)
	}
}

// Each refusal is made before anything is stored, and says why.
func TestAddMachineRefusals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.put("project", machineSpec("web"))
	if _, err := r.eng.PutEnvironment(ctx, "ordinary", api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{machineSpec("web")}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what string
		env  string
		req  api.MachineAdd
		kind engine.ErrorKind
		code string
		text string
	}{
		{"unknown environment", "nothing", addReq(b.ID, "x"), engine.KindNotFound, "", "no environment"},
		{"unknown box", "scratch", addReq("feedfeedfeed", "x"), engine.KindNotFound, "", "no box"},
		{"name of the first machine", "scratch", addReq(b.ID, "scratch"), engine.KindInvalid, "", "has a machine named scratch"},
		{"a project's environment", "project", addReq(b.ID, "x"), engine.KindConflict, api.CodeMachinesFromVagrantfile, "Vagrantfile"},
		{"an environment that was put", "ordinary", addReq(b.ID, "x"), engine.KindConflict, api.CodeNotLaunched, "spec that was put"},
	} {
		var before []string
		if c.env != "nothing" {
			before = r.specMachines(c.env)
		}
		_, err := r.eng.AddMachine(ctx, c.env, c.req)
		kind, code := errKind(err)
		if err == nil || kind != c.kind || code != c.code || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: kind %v code %q err %v", c.what, kind, code, err)
			continue
		}
		if c.env != "nothing" && strings.Join(r.specMachines(c.env), ",") != strings.Join(before, ",") {
			t.Errorf("%s: the spec changed: %v", c.what, r.specMachines(c.env))
		}
	}
	// A request the launch would refuse is refused at the launch's own field.
	req := addReq(b.ID, "bad")
	req.ForwardedPorts = []api.ForwardedPort{api.NewForwardedPort(80, 0)}
	req.ForwardedPorts[0].Host = 22
	r.eng.o.Reserved = func(ip string, port int, proto string) bool { return port == 22 }
	_, err := r.eng.AddMachine(ctx, "scratch", req)
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || len(ee.Fields) == 0 || !strings.HasPrefix(ee.Fields[0].Pointer, "/forwarded_ports/0") {
		t.Fatalf("%v %+v", err, ee)
	}
	if got := r.specMachines("scratch"); len(got) != 1 {
		t.Fatalf("a refused machine was stored: %v", got)
	}
}

// A machine whose `up` failed stays in the spec, its operation's log is readable, and `up` for it can be repeated.
func TestAddMachineThatFailsToStartStaysAndCanBeUpAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.inc.FailNext("CreateInstance", "", errors.New("no space"), 1)
	op := r.wait(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "second")))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "no space") {
		t.Fatalf("%+v", op)
	}
	if got := r.specMachines("scratch"); len(got) != 2 {
		t.Fatalf("the machine is not in the spec: %v", got)
	}
	if m := r.machine("scratch", "second"); m.State != api.StateNotCreated {
		t.Fatalf("%+v", m)
	}
	if got, err := r.ops.Get(op.ID); err != nil || got.Status != api.OpFailed {
		t.Fatalf("%+v %v", got, err)
	}
	r.ok(r.eng.Up(ctx, "scratch", api.ProvisioningRequest{Machines: []api.Name{"second"}, Provision: api.ProvisionAuto, Parallel: true}))
	if m := r.machine("scratch", "second"); m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
	// ... and it can be destroyed instead: the environment stays for the machine that is left.
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Machines: []api.Name{"second"}, Parallel: true}))
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten with one of two machines")
	}
}

// The hook runs after the machine is stored and before it is made; its refusal takes the machine out of the spec again and starts nothing.
func TestAddMachineHookRunsBetweenStoreAndUpAndUndoes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))

	var inSpec atomic.Bool
	var state2 atomic.Value
	hookCtx := engine.WithAddMachineHook(ctx, func(ctx context.Context, env, machine string) error {
		inSpec.Store(len(r.specMachines(env)) == 2 && machine == "second")
		m, _ := r.eng.GetMachine(ctx, env, machine)
		state2.Store(m.State)
		return nil
	})
	r.ok(r.eng.AddMachine(hookCtx, "scratch", addReq(b.ID, "second")))
	if !inSpec.Load() || state2.Load() != api.StateNotCreated {
		t.Fatalf("the hook ran at the wrong time: in spec %v, state %v", inSpec.Load(), state2.Load())
	}

	refuse := engine.WithAddMachineHook(ctx, func(context.Context, string, string) error { return errors.New("the plugin said no") })
	_, err := r.eng.AddMachine(refuse, "scratch", addReq(b.ID, "third"))
	if err == nil || !strings.Contains(err.Error(), "the plugin said no") {
		t.Fatalf("%v", err)
	}
	if got := r.specMachines("scratch"); len(got) != 2 {
		t.Fatalf("the refused machine stayed: %v", got)
	}
	rec, _ := r.st.GetSpec("scratch")
	if _, ok := rec.AddedBoxes["third"]; ok || rec.LaunchedFrom == "" {
		t.Fatalf("%+v", rec)
	}
	// The name is free again.
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "third")))
}

// A launched environment is forgotten when its last machine is destroyed, however many it had, and not before; KeepsLaunched keeps it.
func TestAddedMachinesCountForForgettingALaunchedEnvironment(t *testing.T) {
	var kept atomic.Bool
	r := newRig(t, func(o *Options) { o.KeepsLaunched = func(env string) bool { return kept.Load() } })
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	destroy := func(env string, machines ...api.Name) {
		r.ok(r.eng.Destroy(ctx, env, api.StoppingRequest{Machines: machines, Parallel: true}))
	}

	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "second")))
	destroy("scratch", "scratch")
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten with a machine still running")
	}
	if m := r.machine("scratch", "second"); m.State != api.StateRunning {
		t.Fatalf("%+v", m)
	}
	op := r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Machines: []api.Name{"second"}, Parallel: true}))
	if r.envExists("scratch") || !strings.Contains(r.steps(op.ID), "Forgot the environment") {
		t.Fatalf("the environment survived its last machine: %s", r.steps(op.ID))
	}
	if _, err := r.st.GetSpec("scratch"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("spec: %v", err)
	}

	// The other way round: the added machine goes first.
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "second")))
	destroy("scratch", "second")
	if !r.envExists("scratch") {
		t.Fatal("the environment was forgotten with its first machine running")
	}
	destroy("scratch", "scratch")
	if r.envExists("scratch") {
		t.Fatal("the environment survived its last machine")
	}

	// A plugin that is on keeps it, with both machines gone.
	kept.Store(true)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "second")))
	r.ok(r.eng.Destroy(ctx, "scratch", api.StoppingRequest{Parallel: true}))
	if !r.envExists("scratch") {
		t.Fatal("KeepsLaunched did not keep the environment")
	}
	for _, m := range []string{"scratch", "second"} {
		if got := r.machine("scratch", m); got.State != api.StateNotCreated {
			t.Fatalf("%+v", got)
		}
	}
}

// A PUT makes the environment ordinary: it takes no more machines this way, and what was pinned for the added ones is gone with the record.
func TestAddMachineToAPutEnvironmentIsRefused(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.ok(r.eng.LaunchBox(ctx, b.ID, launchReq("scratch")))
	r.ok(r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "second")))
	spec, _ := r.eng.GetEnvironmentSpec(ctx, "scratch")
	if _, err := r.eng.PutEnvironment(ctx, "scratch", spec); err != nil {
		t.Fatal(err)
	}
	rec, _ := r.st.GetSpec("scratch")
	if rec.LaunchedFrom != "" || len(rec.AddedBoxes) != 0 {
		t.Fatalf("%+v", rec)
	}
	_, err := r.eng.AddMachine(ctx, "scratch", addReq(b.ID, "third"))
	if kind, code := errKind(err); kind != engine.KindConflict || code != api.CodeNotLaunched {
		t.Fatalf("%v", err)
	}
}

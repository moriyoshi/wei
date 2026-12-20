package enginetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

func addBox(t *testing.T, f *Fake, mgr interface {
	Get(string) (api.Operation, error)
}, req api.BoxAdd) api.Box {
	t.Helper()
	op, err := f.AddBox(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for range 5000 {
		if got, _ := mgr.Get(op.ID); got.Status != api.OpRunning {
			break
		}
		time.Sleep(time.Millisecond)
	}
	boxes, _ := f.ListBoxes(context.Background())
	for _, b := range boxes {
		if b.Name == req.Name && (req.Type == "" || b.Type == req.Type) && b.Version == req.Version {
			return b
		}
	}
	t.Fatalf("box not listed: %+v", boxes)
	return api.Box{}
}

func TestLaunchBox(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "2"})

	fp := api.NewForwardedPort(80, 8080)
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch", CPUs: 2, ForwardedPorts: []api.ForwardedPort{fp}})
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded || got.Action != api.ActionUp {
		t.Fatalf("%+v", got)
	}
	env, err := f.GetEnvironment(ctx, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	m := env.Machines[0]
	if env.LaunchedFrom != "team/web" || env.ProjectPath != "" || m.Name != "scratch" || m.State != api.StateRunning ||
		m.Box != b.Name || m.Type != b.Type || len(m.Ports) != 1 {
		t.Fatalf("%+v", env)
	}
	spec, _ := f.GetEnvironmentSpec(ctx, "scratch")
	if spec.Machines[0].BoxVersion != "2" || spec.Owner != api.DefaultOwner {
		t.Fatalf("%+v", spec)
	}
}

func TestLaunchBoxErrors(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	kind := func(err error) engine.ErrorKind {
		var ee *engine.Error
		if errors.As(err, &ee) {
			return ee.Kind
		}
		return 0
	}
	if _, err := f.LaunchBox(ctx, "feedfeedfeed", api.BoxLaunch{Name: "x"}); kind(err) != engine.KindNotFound {
		t.Fatalf("unknown box: %v", err)
	}
	if envs, _ := f.ListEnvironments(ctx); len(envs) != 0 {
		t.Fatalf("an environment was left behind: %+v", envs)
	}
	f.PutEnvironment(ctx, "taken", spec(t))
	if _, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "taken"}); kind(err) != engine.KindConflict {
		t.Fatalf("name taken: %v", err)
	}
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	if _, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"}); kind(err) != engine.KindConflict {
		t.Fatalf("second launch: %v", err)
	}
}

func TestLaunchedEnvironmentIsForgottenWhenDestroyed(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)

	sub, _ := f.WatchState(ctx)
	defer sub.Close()
	sub.Next(ctx) // snapshot

	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	done := wait(t, mgr, op, err)
	if done.Status != api.OpSucceeded {
		t.Fatalf("%+v", done)
	}
	if _, err := f.GetEnvironment(ctx, "scratch"); err == nil {
		t.Fatal("still there")
	}
	if len(events(t, mgr, op.ID)) == 0 {
		t.Fatal("the log is gone")
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		ev, err := sub.Next(tctx)
		if err != nil {
			t.Fatalf("no environment_removed event: %v", err)
		}
		if ev.Kind == api.StateKindEnvironmentRemoved && ev.Name == "scratch" {
			break
		}
	}
	// The name is free again.
	op, err = f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
}

// The fake keeps a launched environment that has a plugin on or a plugin's data when its last machine is destroyed, as the real engine does
// (KeepsLaunched): a scenario on the fake would otherwise forget what the real daemon keeps.
func TestLaunchedEnvironmentWithAPluginIsKeptWhenDestroyed(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	f.SetKeepsLaunched(func(env string) bool { return env == "scratch" })

	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	if done := wait(t, mgr, op, err); done.Status != api.OpSucceeded {
		t.Fatalf("%+v", done)
	}
	env, err := f.GetEnvironment(ctx, "scratch")
	if err != nil || env.LaunchedFrom == "" || env.Machines[0].State != api.StateNotCreated {
		t.Fatalf("the environment was not kept as it was: %+v %v", env, err)
	}
	// Without the plugin it goes with its last machine.
	f.SetKeepsLaunched(func(string) bool { return false })
	op, err = f.Up(ctx, "scratch", api.NewProvisioningRequest())
	wait(t, mgr, op, err)
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	wait(t, mgr, op, err)
	if _, err := f.GetEnvironment(ctx, "scratch"); err == nil {
		t.Fatal("an environment without a plugin was kept")
	}
}

func TestFailedDestroyOrFirstUpKeepsALaunchedEnvironment(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})

	f.FailOn(api.ActionUp, "scratch", errors.New("no space"))
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	if got := wait(t, mgr, op, err); got.Status != api.OpFailed {
		t.Fatalf("%+v", got)
	}
	if env, err := f.GetEnvironment(ctx, "scratch"); err != nil || env.LaunchedFrom == "" {
		t.Fatalf("a failed first up must keep the environment: %+v %v", env, err)
	}
	op, err = f.Up(ctx, "scratch", api.NewProvisioningRequest())
	wait(t, mgr, op, err)

	f.FailOn(api.ActionDestroy, "scratch", errors.New("storage error"))
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	if got := wait(t, mgr, op, err); got.Status != api.OpFailed {
		t.Fatalf("%+v", got)
	}
	env, err := f.GetEnvironment(ctx, "scratch")
	if err != nil || env.Machines[0].State != api.StateRunning {
		t.Fatalf("a failed destroy must forget nothing: %+v %v", env, err)
	}
}

func TestPutMakesALaunchedEnvironmentOrdinary(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	s, _ := f.GetEnvironmentSpec(ctx, "scratch")
	env, err := f.PutEnvironment(ctx, "scratch", s)
	if err != nil || env.LaunchedFrom != "" {
		t.Fatalf("%+v %v", env, err)
	}
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	wait(t, mgr, op, err)
	if _, err := f.GetEnvironment(ctx, "scratch"); err != nil {
		t.Fatalf("an ordinary environment was forgotten: %v", err)
	}
}

// Boxes that share a name are told apart by type, however they came to exist.
func TestBoxesSharingANameAreMatchedByType(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	addBox(t, f, mgr, api.BoxAdd{Name: "images:debian/13/cloud", Type: api.MachineContainer})
	addBox(t, f, mgr, api.BoxAdd{Name: "images:debian/13/cloud", Type: api.MachineVM})
	if _, err := f.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Type: api.MachineVM}); err == nil {
		t.Fatal("added the same VM box twice")
	}

	// A first `up` of a VM adds its own box: a VM one, with the spec's version.
	vm := api.NewMachineSpec("vm", "other/box")
	vm.Type, vm.BoxVersion = api.MachineVM, "3"
	ct := api.NewMachineSpec("ct", "other/box")
	_, err := f.PutEnvironment(ctx, "mix", api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{vm, ct}})
	if err != nil {
		t.Fatal(err)
	}
	op, err := f.Up(ctx, "mix", api.NewProvisioningRequest())
	wait(t, mgr, op, err)

	boxes, _ := f.ListBoxes(ctx)
	envs, _ := f.ListEnvironments(ctx)
	for _, e := range envs {
		for _, m := range e.Machines {
			n := 0
			for _, b := range boxes {
				if b.Name == m.Box && b.Type == m.Type {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%s (%s, %s) matches %d of %+v", m.Name, m.Box, m.Type, n, boxes)
			}
		}
	}
	for _, b := range boxes {
		if b.Name == "other/box" && b.Type == api.MachineVM && b.Version != "3" {
			t.Fatalf("version lost: %+v", b)
		}
	}
}

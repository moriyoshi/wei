package enginetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

func addAs(boxID, name string) api.MachineAdd {
	return api.MachineAdd{Box: boxID, Name: api.Name(name)}
}

// The fake adds a machine as the real engine does: to the spec of a launched environment, up for that machine only, the environment forgotten
// when the last machine is destroyed and not before (and not at all while KeepsLaunched says so).
func TestAddMachine(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	op, err = f.Halt(ctx, "scratch", api.StoppingRequest{Parallel: true})
	wait(t, mgr, op, err)

	req := addAs(b.ID, "second")
	req.CPUs = 2
	op, err = f.AddMachine(ctx, "scratch", req)
	if got := wait(t, mgr, op, err); got.Status != api.OpSucceeded || got.Action != api.ActionUp || len(got.Machines) != 1 || got.Machines[0] != "second" {
		t.Fatalf("%+v", got)
	}
	env, _ := f.GetEnvironment(ctx, "scratch")
	if env.LaunchedFrom != "team/web" || len(env.Machines) != 2 {
		t.Fatalf("%+v", env)
	}
	states := map[api.Name]api.MachineState{}
	for _, m := range env.Machines {
		states[m.Name] = m.State
	}
	if states["second"] != api.StateRunning || states["scratch"] == api.StateRunning {
		t.Fatalf("the first machine was started with it: %v", states)
	}
	spec, _ := f.GetEnvironmentSpec(ctx, "scratch")
	if len(spec.Machines) != 2 || spec.Machines[1].CPUs != 2 {
		t.Fatalf("%+v", spec)
	}

	// Destroying the first leaves the environment with the second; destroying that forgets it.
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{Machines: []api.Name{"scratch"}})
	wait(t, mgr, op, err)
	if _, err := f.GetEnvironment(ctx, "scratch"); err != nil {
		t.Fatalf("forgotten with a machine left: %v", err)
	}
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{Machines: []api.Name{"second"}})
	wait(t, mgr, op, err)
	if _, err := f.GetEnvironment(ctx, "scratch"); err == nil {
		t.Fatal("still there after its last machine")
	}
}

func TestAddMachineKeptWhenAPluginIsOn(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	op, err = f.AddMachine(ctx, "scratch", addAs(b.ID, "second"))
	wait(t, mgr, op, err)
	f.SetKeepsLaunched(func(env string) bool { return true })
	op, err = f.Destroy(ctx, "scratch", api.StoppingRequest{})
	wait(t, mgr, op, err)
	if _, err := f.GetEnvironment(ctx, "scratch"); err != nil {
		t.Fatalf("the environment was forgotten: %v", err)
	}
}

func TestAddMachineRefusals(t *testing.T) {
	f, mgr := newFake(t)
	ctx := context.Background()
	b := addBox(t, f, mgr, api.BoxAdd{Name: "team/web"})
	op, err := f.LaunchBox(ctx, b.ID, api.BoxLaunch{Name: "scratch"})
	wait(t, mgr, op, err)
	f.PutEnvironment(ctx, "project", api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("web", "x")}})
	f.PutEnvironment(ctx, "ordinary", api.EnvironmentSpec{Owner: api.DefaultOwner, Machines: []api.MachineSpec{api.NewMachineSpec("web", "x")}})
	for _, c := range []struct {
		env  string
		req  api.MachineAdd
		kind engine.ErrorKind
		code string
	}{
		{"nothing", addAs(b.ID, "x"), engine.KindNotFound, ""},
		{"scratch", addAs("feedfeedfeed", "x"), engine.KindNotFound, ""},
		{"scratch", addAs(b.ID, "scratch"), engine.KindInvalid, ""},
		{"project", addAs(b.ID, "x"), engine.KindConflict, api.CodeMachinesFromVagrantfile},
		{"ordinary", addAs(b.ID, "x"), engine.KindConflict, api.CodeNotLaunched},
	} {
		_, err := f.AddMachine(ctx, c.env, c.req)
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != c.kind || ee.Code != c.code {
			t.Errorf("%s/%s: %v", c.env, c.req.Name, err)
		}
	}
	// A hook that refuses takes the machine out again.
	hook := engine.WithAddMachineHook(ctx, func(context.Context, string, string) error { return errors.New("no") })
	if _, err := f.AddMachine(hook, "scratch", addAs(b.ID, "second")); err == nil || !strings.Contains(err.Error(), "no") {
		t.Fatalf("%v", err)
	}
	spec, _ := f.GetEnvironmentSpec(ctx, "scratch")
	if len(spec.Machines) != 1 {
		t.Fatalf("%+v", spec)
	}
}

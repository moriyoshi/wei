package vagrantcli

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// `env add-machine` adds a machine to an environment that was made by launching a box, and refuses, naming the flag or the reason, what the
// daemon would.
func TestEnvAddMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	ctx := context.Background()
	add, err := r.cl.AddBox(ctx, api.BoxAdd{Name: "team/web", Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	add.Wait(ctx)
	boxes, _ := r.cl.ListBoxes(ctx)
	op, err := r.cl.LaunchBox(ctx, boxes[0].ID, api.BoxLaunch{Name: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")

	res := p.must("env", "add-machine", "scratch", "second", "--box", "team/web", "--cpus", "2", "--port", "80:18083")
	contains(t, "add-machine", res.out, "Machine second is added to the environment scratch")
	env, err := r.cl.GetEnvironment(ctx, "scratch")
	if err != nil || len(env.Machines) != 2 || env.LaunchedFrom != "team/web" {
		t.Fatalf("%+v %v", env, err)
	}
	for _, m := range env.Machines {
		if m.State != api.StateRunning {
			t.Errorf("%s is %s", m.Name, m.State)
		}
	}
	spec, _ := r.cl.GetEnvironmentSpec(ctx, "scratch")
	if len(spec.Machines) != 2 || spec.Machines[1].CPUs != 2 || len(spec.Machines[1].Networks) != 1 {
		t.Fatalf("%+v", spec)
	}
	// The box may be given by its id.
	p.must("env", "add-machine", "scratch", "third", "--box", boxes[0].ID)

	var projectEnv string
	envs, _ := r.cl.ListEnvironments(ctx)
	for _, e := range envs {
		if string(e.ProjectPath) == p.dir {
			projectEnv = string(e.Name)
		}
	}
	if projectEnv == "" {
		t.Fatalf("no environment for the project %s: %+v", p.dir, envs)
	}
	proj := p.do("env", "add-machine", projectEnv, "x", "--box", "team/web")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"env", "add-machine", "nothing", "x", "--box", "team/web"}, "No environment named nothing"},
		{[]string{"env", "add-machine", "scratch", "x", "--box", "no/such"}, "No box named"},
		{[]string{"env", "add-machine", "scratch", "second", "--box", "team/web"}, "/name: the environment scratch has a machine of that name"},
		{[]string{"env", "add-machine", "scratch", "bad name", "--box", "team/web"}, "/name"},
		{[]string{"env", "add-machine", "scratch", "x", "--box", "team/web", "--port", "eighty"}, "--port wants HOST:GUEST"},
		{[]string{"env", "add-machine", "scratch", "x", "--box", "team/web", "-P", "nokey"}, "-P wants NAME=VALUE"},
		{[]string{"env", "add-machine", "scratch", "x", "--box", "team/web", "--plugin-machines", "nothing"}, "/plugin_machines/0"},
		{[]string{"env", "add-machine", "scratch", "x"}, "--box"},
	} {
		res := p.do(c.args...)
		if res.code == 0 || !strings.Contains(res.errOut+res.out, c.want) {
			t.Errorf("%v: %d %s%s (want %q)", c.args, res.code, res.out, res.errOut, c.want)
		}
	}
	if env, _ := r.cl.GetEnvironment(ctx, "scratch"); len(env.Machines) != 3 {
		t.Errorf("a refused add stored a machine: %+v", env.Machines)
	}
	if proj.code == 0 || !strings.Contains(proj.errOut+proj.out, "its machines come from its Vagrantfile") {
		t.Errorf("a Vagrantfile's environment: %d %s%s", proj.code, proj.out, proj.errOut)
	}
}

package vagrantcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestEnvironmentsLaunchedFromABox(t *testing.T) {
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
	// a project in a folder, so that there is something to compare with
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")

	gs := p.must("global-status")
	contains(t, "global-status", gs.out, "scratch", "launched from team/web", p.dir)
	mr := p.must("global-status", "--machine-readable")
	contains(t, "global-status MR", mr.out, "launched from team/web")

	// --prune must never forget it, whatever its (missing) folder looks like
	pr := p.must("global-status", "--prune")
	lacks(t, "prune", pr.out+pr.errOut, "Forgot")
	if _, err := r.cl.GetEnvironment(ctx, "scratch"); err != nil {
		t.Fatalf("the launched environment was forgotten: %v", err)
	}
	// ...even when its machine is gone and a folder that doesn't exist is what the prune looks for
	var id string
	for _, l := range strings.Split(mr.out, "\n") {
		f := strings.Split(l, ",")
		if len(f) >= 5 && strings.HasPrefix(f[3], "machine-id-") && machineID("scratch", "scratch") == f[4] {
			id = f[4]
		}
	}
	if id == "" {
		t.Fatalf("no ID for the launched machine in:\n%s", mr.out)
	}

	// the commands that take an ID work on it, from a folder with no Vagrantfile
	elsewhere := r.project(nil)
	os.Remove(filepath.Join(elsewhere.dir, "Vagrantfile"))
	contains(t, "ssh-config by ID", elsewhere.must("ssh-config", id).out, "Host scratch")
	elsewhere.must("halt", id)
	if st, _ := r.cl.GetEnvironment(ctx, "scratch"); st.Machines[0].State != api.StatePoweroff {
		t.Errorf("state %v", st.Machines[0].State)
	}
	elsewhere.must("destroy", "-f", id)
	// it disappears with its machine, or at least is no longer listed as having one
	if after := p.must("global-status"); strings.Contains(after.out, "scratch  incus  running") {
		t.Errorf("still listed as running:\n%s", after.out)
	}
	if _, err := r.cl.GetEnvironment(ctx, "scratch"); err != nil && !client.IsNotFound(err) {
		t.Fatal(err)
	}
}

func TestCopiedAndMovedProjectFolders(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	ctx := context.Background()
	cfg := &vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}}
	orig := r.project(cfg)
	orig.must("up")
	origEnv := envNameOf(t, orig)

	// A copy of the folder, with its state folder and its record.
	cp := r.project(cfg)
	if err := os.CopyFS(filepath.Join(cp.dir, "x"), os.DirFS(filepath.Join(orig.dir, ".wei"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(cp.dir, "x"), filepath.Join(cp.dir, ".wei")); err != nil {
		t.Fatal(err)
	}
	st := cp.must("status")
	contains(t, "copy's status", st.out, "not created")
	contains(t, "copy's note", st.errOut, "copy")
	cp.must("up")
	copyEnv := envNameOf(t, cp)
	if copyEnv == origEnv {
		t.Fatalf("the copy took over the original's environment %q", origEnv)
	}
	// the original is untouched
	e, err := r.cl.GetEnvironment(ctx, origEnv)
	if err != nil || string(e.ProjectPath) != orig.dir || e.Machines[0].State != api.StateRunning {
		t.Fatalf("original: %+v %v", e, err)
	}
	c, err := r.cl.GetEnvironment(ctx, copyEnv)
	if err != nil || string(c.ProjectPath) != cp.dir {
		t.Fatalf("copy: %+v %v", c, err)
	}

	// A moved folder keeps its environment, and the daemon learns the new place.
	moved := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(orig.dir, moved); err != nil {
		t.Fatal(err)
	}
	orig.dir = moved
	mv := orig.must("status")
	contains(t, "moved status", mv.out, "running")
	contains(t, "moved note", mv.errOut, "moved")
	orig.must("provision")
	e, _ = r.cl.GetEnvironment(ctx, origEnv)
	real, _ := filepath.EvalSymlinks(moved)
	if string(e.ProjectPath) != real {
		t.Errorf("project path %q, want %q", e.ProjectPath, real)
	}
	if envNameOf(t, orig) != origEnv {
		t.Error("the moved folder changed environment")
	}
}

func TestLostRecordFindsTheEnvironmentByPath(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	if err := os.RemoveAll(filepath.Join(p.dir, ".wei")); err != nil {
		t.Fatal(err)
	}
	contains(t, "status", p.must("status").out, "running")
	p.must("provision")
	if envNameOf(t, p) != env {
		t.Error("the record was made again under another name")
	}
}

func TestTriggers(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	outer := vagrantfile.Trigger{When: "before", Actions: []string{"up"}, Name: "outer", Line: 2, Run: map[string]any{"inline": "echo OUTER >> order.txt; echo outer-says-hi"}}
	own := vagrantfile.Trigger{When: "after", Actions: []string{"up"}, Name: "own", Line: 5, Run: map[string]any{"inline": "echo AFTERUP >> order.txt"}}
	web.Triggers = []vagrantfile.Trigger{own, {When: "before", Actions: []string{"up"}, Name: "second", Line: 4, Run: map[string]any{"inline": "echo SECOND >> order.txt"}}}
	cfg := &vagrantfile.Config{Machines: []vagrantfile.Machine{web, machine("db")}, Triggers: []vagrantfile.Trigger{outer}}
	cfg.Machines[1].Triggers = nil
	p := r.project(cfg)
	up := p.must("up", "web")
	contains(t, "up", up.out, "Running trigger: outer", "outer-says-hi")
	order := string(mustRead(t, filepath.Join(p.dir, "order.txt")))
	if order != "OUTER\nSECOND\nAFTERUP\n" {
		t.Errorf("order of triggers: %q (the outer one first, then the machine's own, each once)", order)
	}
	// the outer trigger doesn't fire on a machine for which only_on says no
	outer.OnlyOn = []string{"db"}
	cfg.Triggers = []vagrantfile.Trigger{outer}
	os.Remove(filepath.Join(p.dir, "order.txt"))
	p.must("provision", "web")
	if _, err := os.Stat(filepath.Join(p.dir, "order.txt")); err == nil {
		t.Error("a trigger for another action ran")
	}
}

func hostRun(inline string) map[string]any { return map[string]any{"inline": inline} }

func TestTriggerOptions(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Triggers = []vagrantfile.Trigger{
		{When: "before", Actions: []string{"halt"}, Name: "fails", Line: 3, OnError: "continue", Run: hostRun("echo failing-trigger; exit 3")},
		{When: "before", Actions: []string{"halt"}, Name: "allowed", Line: 4, ExitCodes: []int{0, 5}, Run: hostRun("exit 5")},
		{When: "before", Actions: []string{"all"}, Ignore: []string{"halt"}, Name: "all-but-halt", Line: 5, Run: hostRun("echo ran >> all.txt")},
		{When: "after", Actions: []string{"halt"}, Name: "stopper", Line: 6, Abort: new(int), Run: hostRun("true")},
	}
	*web.Triggers[3].Abort = 4
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	if _, err := os.Stat(filepath.Join(p.dir, "all.txt")); err != nil {
		t.Error("a trigger on all actions didn't run for up")
	}
	os.Remove(filepath.Join(p.dir, "all.txt"))
	res := p.do("halt")
	if res.code != 4 {
		t.Errorf("exit status %d, want 4 (abort)\n%s", res.code, res.errOut)
	}
	contains(t, "on_error continue", res.out+res.errOut, "failing-trigger", "on_error")
	if _, err := os.Stat(filepath.Join(p.dir, "all.txt")); err == nil {
		t.Error("a trigger ran for an action it ignores")
	}
	// the machine was stopped before the abort
	contains(t, "status", p.must("status").out, "poweroff")
}

func TestTriggerFailureStopsTheCommand(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Triggers = []vagrantfile.Trigger{{When: "before", Actions: []string{"up"}, Name: "gate", Line: 3, Run: hostRun("echo no >&2; exit 2")}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	res := p.do("up")
	if res.code != 1 {
		t.Errorf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, `"gate"`, "status 2")
	contains(t, "its output", res.out+res.errOut, "web: no")
	contains(t, "nothing was started", p.must("status").out, "not created")
}

func TestRemoteTriggerRunsInTheMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Triggers = []vagrantfile.Trigger{{When: "after", Actions: []string{"up"}, Name: "remote", Line: 3,
		RunRemote: map[string]any{"inline": "echo from-guest"}}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	logf := filepath.Join(t.TempDir(), "stdin")
	p.tweak = fakeBin(t, map[string]string{"ssh": `cat > ` + logf + `; echo "guest said hi"`})
	up := p.must("up")
	contains(t, "up", up.out, "Running trigger: remote", "web: guest said hi")
	contains(t, "the script was sent", string(mustRead(t, logf)), "echo from-guest")
}

func TestHostStepsAreListedInTheSpec(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Triggers = []vagrantfile.Trigger{{When: "before", Actions: []string{"up"}, Line: 3, Run: hostRun("true")}}
	web.Provisioners = []vagrantfile.Provisioner{ansibleProv("site", "site.yml")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	_ = os.WriteFile(filepath.Join(p.dir, "site.yml"), []byte("x"), 0o644)
	p.must("validate")
	p.tweak = fakeBin(t, map[string]string{"ansible-playbook": "true"})
	p.must("up")
	env, err := r.cl.GetEnvironment(context.Background(), envNameOf(t, p))
	if err != nil || !env.HostSteps {
		t.Fatalf("host_steps not set: %+v %v", env, err)
	}
	spec, _ := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if len(spec.HostSteps) < 2 {
		t.Errorf("host steps: %+v", spec.HostSteps)
	}
}

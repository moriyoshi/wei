package vagrantcli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestUpStatusHaltDestroy(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("hello", "echo hi")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})

	st := p.must("status")
	contains(t, "status before up", st.out, "web", "not created")

	up := p.must("up")
	contains(t, "up", up.out, "Bringing machine 'web' up", "==> web:")
	if up.errOut != "" {
		t.Errorf("stderr: %s", up.errOut)
	}
	contains(t, "status", p.must("status").out, "running")
	contains(t, "global-status", p.must("global-status").out, "web", "running", p.dir)

	p.must("halt")
	contains(t, "status after halt", p.must("status").out, "poweroff")

	d := p.do("destroy")
	if d.code == 0 {
		t.Fatalf("destroy without a terminal must refuse: %s", d.out)
	}
	contains(t, "refusal", d.errOut, "-f")
	p.must("destroy", "-f")
	contains(t, "status after destroy", p.must("status").out, "not created")
}

func twoMachines() *vagrantfile.Config {
	web, db := machine("web"), machine("db")
	web.Primary = true
	return &vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}}
}

func TestProblemsStopEveryCommandThatSendsTheSpec(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	cfg := &vagrantfile.Config{
		Machines: []vagrantfile.Machine{web},
		Problems: []vagrantfile.Problem{
			{File: "", Line: 7, Setting: `config.vm.network "public_network"`, Message: "isn't supported"},
			{File: "extra.rb", Line: 2, Setting: "config.vm.communicator", Message: "winrm isn't supported"},
		},
		Warnings: []vagrantfile.Problem{{Line: 3, Setting: "config.vm.box_check_update", Message: "has no effect"}},
	}
	p := r.project(cfg)
	for _, cmd := range []string{"up", "reload", "provision", "validate"} {
		res := p.do(cmd)
		if res.code != 1 {
			t.Errorf("%s: exit %d, want 1", cmd, res.code)
		}
		contains(t, cmd+" stderr", res.errOut, "Vagrantfile:7", `public_network`, "extra.rb:2", "winrm", "2 problems")
		lacks(t, cmd+" stdout", res.out, "Bringing machine")
	}
	envs, _ := r.cl.ListEnvironments(context.Background())
	if len(envs) != 0 {
		t.Errorf("something was sent to the daemon: %+v", envs)
	}
	// A command that needs nothing from the Vagrantfile still works, with a warning.
	res := p.must("status")
	contains(t, "status", res.out, "No machine is known")
	contains(t, "status warning", res.errOut, "Going on with what the daemon knows")
	if strings.Count(res.errOut, "has no effect") != 1 {
		t.Errorf("a warning must appear once:\n%s", res.errOut)
	}
}

func TestBrokenVagrantfileStillAllowsHaltAndDestroyOfWhatExists(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	p.loadFn = func(ctx context.Context, o vagrantfile.Options) (*vagrantfile.Config, error) {
		return nil, &vagrantfile.Error{Kind: "syntax", File: o.Path, Line: 4, Message: "unexpected end-of-input"}
	}
	st := p.must("status")
	contains(t, "status", st.out, "running")
	contains(t, "warning", st.errOut, "Vagrantfile:4", "unexpected end-of-input")
	p.must("halt")
	p.must("destroy", "-f")
	bad := p.do("up")
	if bad.code != 1 {
		t.Errorf("up with a broken Vagrantfile: exit %d", bad.code)
	}
	contains(t, "up", bad.errOut, "syntax error", "Vagrantfile:4")
}

func TestNoRubyMessage(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	p.loadFn = func(context.Context, vagrantfile.Options) (*vagrantfile.Config, error) {
		return nil, fmt.Errorf("%w: ruby: not found", vagrantfile.ErrNoRuby)
	}
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "Ruby", "2.7", "sudo apt install ruby")
}

func TestBuiltinRubyMissesSomething(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	p.loadFn = func(context.Context, vagrantfile.Options) (*vagrantfile.Config, error) {
		return nil, &vagrantfile.Error{Kind: "builtin", Class: "NotImplementedError", File: "Vagrantfile",
			Message: "the Vagrantfile needs more than the built-in Ruby has: Marshal. Set WEI_RUBY=host to use the computer's Ruby."}
	}
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "built-in Ruby", "Marshal", "WEI_RUBY=host")
}

func TestSensitiveValuesAreNeverPrinted(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	sh := shell("deploy", "echo token=hunter2-from-config\necho $PASS")
	sh.Options["env"] = map[string]any{"PASS": "env-secret-9", "OPEN": "visible"}
	sh.Options["sensitive"] = true
	sh.Options["args"] = []any{"--password", "arg-secret-3"}
	web.Provisioners = []vagrantfile.Provisioner{sh}
	cfg := &vagrantfile.Config{Machines: []vagrantfile.Machine{web}, Sensitive: []string{"hunter2-from-config"}}
	p := r.project(cfg)
	up := p.must("up")
	all := up.out + up.errOut
	lacks(t, "output", all, "hunter2-from-config", "env-secret-9", "arg-secret-3")
	contains(t, "output", all, api.RedactedValue)
	// The daemon's spec carries the values (it needs them), but never shows them.
	for _, cmd := range [][]string{{"provision"}, {"status"}, {"validate"}} {
		res := p.must(cmd...)
		lacks(t, cmd[0], res.out+res.errOut, "hunter2-from-config", "env-secret-9", "arg-secret-3")
	}
}

func TestMachineNames(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(twoMachines())
	up := p.must("up", "db")
	contains(t, "up db", up.out, "'db'")
	lacks(t, "up db", up.out, "'web'")
	st := p.must("status").out
	if !regexp.MustCompile(`db\s+running`).MatchString(st) || !regexp.MustCompile(`web\s+not created`).MatchString(st) {
		t.Errorf("status:\n%s", st)
	}
	bad := p.do("up", "nope")
	if bad.code != 1 {
		t.Errorf("exit %d", bad.code)
	}
	contains(t, "unknown name", bad.errOut, "nope", "web", "db")
	// a regular expression names machines
	p.must("up", "/^w/")
	contains(t, "status", p.must("status").out, "web")
	if res := p.must("halt", "/^[wd]/"); strings.Count(res.out, "==>") < 2 {
		t.Errorf("halt by pattern:\n%s", res.out)
	}
	if res := p.do("halt", "/zzz/"); res.code != 1 {
		t.Errorf("a pattern that matches nothing: exit %d\n%s", res.code, res.errOut)
	}
}

func TestMachineIDsReachMachinesFromAnyFolder(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(twoMachines())
	p.must("up")
	gs := p.must("global-status", "--machine-readable").out
	id := ""
	for _, l := range strings.Split(gs, "\n") {
		f := strings.Split(l, ",")
		if len(f) >= 5 && f[3] == "machine-id-1" {
			id = f[4]
		}
	}
	if len(id) != 7 {
		t.Fatalf("no ID in %q", gs)
	}
	elsewhere := r.project(nil)
	elsewhere.loadFn = func(context.Context, vagrantfile.Options) (*vagrantfile.Config, error) {
		t.Error("the Vagrantfile of another folder was read for a machine ID")
		return nil, nil
	}
	os.Remove(filepath.Join(elsewhere.dir, "Vagrantfile"))
	res := elsewhere.must("halt", id[:4])
	contains(t, "halt by ID", res.out, "==>")
	if res := elsewhere.do("halt", "zz"); res.code != 1 {
		t.Errorf("an unknown ID: exit %d", res.code)
	}
	contains(t, "without a project", elsewhere.do("status").errOut, "Vagrantfile")
}

func TestAutostartAndPrimary(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web, db := machine("web"), machine("db")
	db.Autostart = false
	cfg := &vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}}
	p := r.project(cfg)
	p.must("up")
	st := p.must("status").out
	if !regexp.MustCompile(`db\s+not created`).MatchString(st) {
		t.Errorf("a machine with autostart: false was started:\n%s", st)
	}
	p.must("up", "db")
	// ssh needs a name unless there is a primary or only one machine
	res := p.do("ssh", "-c", "true")
	if res.code != 1 {
		t.Errorf("ssh with two machines and no primary: exit %d", res.code)
	}
	contains(t, "ssh", res.errOut, "web", "db", "primary")
	web.Primary = true
	cfg.Machines[0] = web
	p.cfg = cfg
	p.tweak = func(a *App) { a.LookPath = func(string) (string, error) { return "", exec.ErrNotFound } }
	if res := p.do("port"); res.code != 0 {
		t.Errorf("port with a primary: %s", res.errOut)
	}
}

func TestDestroyConfirmation(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")

	p.tty, p.stdin = true, "n\n"
	no := p.do("destroy")
	if no.code != 1 {
		t.Errorf("declined: exit %d", no.code)
	}
	contains(t, "declined", no.out+no.errOut, "Are you sure you want to destroy the 'web' machine?", "not be destroyed")
	contains(t, "still there", p.must("status").out, "running")

	p.stdin = "\n"
	if p.do("destroy").code != 1 {
		t.Error("an empty answer must decline")
	}
	p.stdin = "yes\n"
	yes := p.must("destroy")
	contains(t, "destroyed", yes.out, "==> web:")
	contains(t, "gone", p.must("status").out, "not created")

	// no terminal: refused unless forced
	p.tty, p.stdin = false, "y\n"
	p.must("up")
	if res := p.do("destroy"); res.code != 1 || !strings.Contains(res.errOut, "-f") {
		t.Errorf("without a terminal: %d %s", res.code, res.errOut)
	}
	contains(t, "still there", p.must("status").out, "running")
	p.must("destroy", "--force")
}

// Destroying the last machine of an environment deletes its volumes (docs/volumes.md), so the question says so first: not when a machine
// stays, not when the volume is a plugin's data, and not when there is nothing to lose.
func TestDestroyConfirmationWarnsOfVolumes(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(twoMachines())
	p.must("up")
	env := envNameOf(t, p)
	p.tty, p.stdin = true, "n\nn\n"

	nothing := p.do("destroy")
	lacks(t, "no volume", nothing.out+nothing.errOut, "volume")

	for _, n := range []string{"data", "cache"} {
		if _, err := r.cl.CreateVolume(t.Context(), env, api.VolumeRequest{Name: api.Name(n), SizeBytes: 1 << 30}); err != nil {
			t.Fatal(err)
		}
	}
	// one of two machines: the other stays, and so do the volumes
	p.stdin = "n\n"
	one := p.do("destroy", "web")
	contains(t, "the question", one.out+one.errOut, "Are you sure you want to destroy the 'web' machine")
	lacks(t, "a machine stays", one.out+one.errOut, "volume")

	// both: the volumes go with the last, and the question says which, before it asks
	p.stdin = "n\nn\n"
	all := p.do("destroy")
	if all.code != 1 {
		t.Errorf("declined: exit %d", all.code)
	}
	contains(t, "the warning", all.errOut, "its volumes cache, data are deleted too", "leave at least one machine")
	contains(t, "the question", all.out, "Are you sure you want to destroy the 'web' machine")
	contains(t, "still there", p.must("status").out, "running")

	// one volume is said in the singular
	if err := r.cl.DeleteVolume(t.Context(), env, "cache"); err != nil {
		t.Fatal(err)
	}
	p.stdin = "n\nn\n"
	contains(t, "singular", p.do("destroy").errOut, "its volume data is deleted too, with the files in it")

	// -f asks nothing, and so says nothing
	forced := p.must("destroy", "-f")
	lacks(t, "forced", forced.out+forced.errOut, "volume")
}

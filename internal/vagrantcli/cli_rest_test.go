package vagrantcli

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestSuspendResumeReload(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("p", "echo provisioned")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, machine("db")}})
	p.must("up")
	p.must("suspend", "web")
	st := p.must("status").out
	if !strings.Contains(st, "saved") {
		t.Errorf("status after suspend:\n%s", st)
	}
	res := p.must("resume")
	contains(t, "resume", res.out, "db: The machine isn't suspended")
	lacks(t, "resume", res.out, "provisioned")
	contains(t, "running", p.must("status").out, "running")
	p.must("suspend")
	withProv := p.must("resume", "--provision")
	contains(t, "resume --provision", withProv.out, "provisioned")
	p.must("reload")
	contains(t, "reload", p.must("reload", "--provision").out, "provisioned")
	// a machine that doesn't exist is named and left alone, not an error
	d := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("x")}})
	for _, cmd := range []string{"reload", "provision", "resume", "halt", "suspend"} {
		res := d.do(cmd)
		if res.code != 0 || !strings.Contains(res.out+res.errOut, "x: The machine isn't created. Moving on...") {
			t.Errorf("%s of a machine that doesn't exist: %d\n%s%s", cmd, res.code, res.out, res.errOut)
		}
	}
	// halt twice is not an error
	p.must("halt")
	p.must("halt")
	res = p.do("provision")
	if res.code != 1 || !strings.Contains(res.errOut, "isn't running") {
		t.Errorf("provision of a stopped machine: %d %s", res.code, res.errOut)
	}
}

func TestReloadAppliesChangesOfTheVagrantfile(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	cpus := 3
	web.CPUs = &cpus
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{web}}
	p.must("reload")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil || spec.Machines[0].CPUs != 3 {
		t.Fatalf("%+v %v", spec.Machines[0], err)
	}
}

func TestUpload(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	_ = os.WriteFile(filepath.Join(p.dir, "hello.txt"), []byte("hello"), 0o644)
	res := p.must("upload", "hello.txt", "/tmp/hello.txt")
	contains(t, "upload", res.out, "Uploading hello.txt to /tmp/hello.txt")
	p.must("upload", "hello.txt", "/tmp/h2.txt", "web")
	if res := p.do("upload", "nothere.txt"); res.code != 1 {
		t.Errorf("a file that isn't there: %d", res.code)
	}
	if res := p.do("upload"); res.code != 1 {
		t.Errorf("no arguments: %d", res.code)
	}
	if res := p.do("upload", "-t", "hello.txt"); res.code != 1 {
		t.Errorf("--temporary: %d", res.code)
	}
	p.must("halt")
	if res := p.do("upload", "hello.txt", "/tmp/x"); res.code != 1 {
		t.Errorf("upload to a stopped machine: %d", res.code)
	}
}

func TestOperationCommand(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	list := p.must("operation")
	contains(t, "operation list", list.out, "up")
	id := strings.Fields(list.out)[0]
	show := p.must("operation", id)
	contains(t, "operation replay", show.out, "==> web:")
	if res := p.do("operation", "nonexistent"); res.code != 1 {
		t.Errorf("an unknown operation: %d", res.code)
	}
}

func TestGlobalStatusPruneForgetsOnlyProjectsWithoutFolderAndMachines(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	ctx := context.Background()
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	gone := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("db")}})
	gone.must("up")
	gone.must("destroy", "-f")
	goneEnv := envNameOf(t, gone)
	_ = os.RemoveAll(gone.dir)

	listing := p.must("global-status")
	contains(t, "global-status", listing.out, "--prune")
	p.must("global-status", "--prune")
	if _, err := r.cl.GetEnvironment(ctx, goneEnv); err == nil {
		t.Error("a project with no folder and no machines was not forgotten")
	}
	if _, err := r.cl.GetEnvironment(ctx, envNameOf(t, p)); err != nil {
		t.Errorf("a live project was forgotten: %v", err)
	}
	// A project whose folder is gone but whose machine exists stays.
	keep := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("keep")}})
	keep.must("up")
	keepEnv := envNameOf(t, keep)
	_ = os.RemoveAll(keep.dir)
	p.must("global-status", "--prune")
	if _, err := r.cl.GetEnvironment(ctx, keepEnv); err != nil {
		t.Errorf("an environment with a running machine was forgotten: %v", err)
	}
}

func TestEnvironmentVariables(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.env = map[string]string{"VAGRANT_DEFAULT_PROVIDER": "virtualbox", "VAGRANT_LOG": "debug"}
	res := p.must("status")
	contains(t, "provider warning", res.errOut, "VAGRANT_DEFAULT_PROVIDER", "incus")
	lacks(t, "VAGRANT_LOG", res.out+res.errOut, "VAGRANT_LOG")
	p.env = map[string]string{"VAGRANT_DEFAULT_PROVIDER": "incus"}
	if res := p.must("status"); strings.Contains(res.errOut, "VAGRANT_DEFAULT_PROVIDER") {
		t.Errorf("a warning about the right provider:\n%s", res.errOut)
	}
	if res := p.do("up", "--provider", "virtualbox"); res.code != 1 {
		t.Errorf("--provider virtualbox: exit %d", res.code)
	}
	// VAGRANT_CWD, VAGRANT_VAGRANTFILE and a Vagrantfile in a parent folder
	sub := filepath.Join(p.dir, "a", "b")
	_ = os.MkdirAll(sub, 0o755)
	q := *p
	q.dir = sub
	q.env = nil
	contains(t, "parent folder", q.must("status").out, "web")
	q.dir = t.TempDir()
	q.env = map[string]string{"VAGRANT_CWD": p.dir}
	contains(t, "VAGRANT_CWD", q.must("status").out, "web")
	other := filepath.Join(p.dir, "Other.rb")
	_ = os.WriteFile(other, []byte("#"), 0o644)
	q.env = map[string]string{"VAGRANT_CWD": p.dir, "VAGRANT_VAGRANTFILE": "Other.rb"}
	var seen string
	q.loadFn = func(_ context.Context, o vagrantfile.Options) (*vagrantfile.Config, error) {
		seen = o.Path
		return p.cfg, nil
	}
	q.must("validate")
	if seen != other {
		t.Errorf("the Vagrantfile read was %q", seen)
	}
}

func TestMachineReadableAndColor(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	mr := p.must("up", "--machine-readable")
	for _, l := range strings.Split(strings.TrimSpace(mr.out), "\n") {
		if len(strings.Split(l, ",")) < 4 {
			t.Errorf("a line of machine-readable output is not a record: %q", l)
		}
	}
	lacks(t, "MR", mr.out, "\x1b[")
	// colour: on a terminal yes, NO_COLOR no, --no-color no, --color yes without one
	p.tweak = func(a *App) { a.IsTerminal = func(any) bool { return true } }
	p.env = map[string]string{"TERM": "xterm", "NO_COLOR": ""}
	if !strings.Contains(p.must("halt").out, "\x1b[") {
		t.Error("no colour on a terminal")
	}
	p.env = map[string]string{"TERM": "xterm", "NO_COLOR": "1"}
	if strings.Contains(p.must("up").out, "\x1b[") {
		t.Error("colour with NO_COLOR")
	}
	p.env = map[string]string{"TERM": "xterm", "NO_COLOR": ""}
	if strings.Contains(p.must("halt", "--no-color").out, "\x1b[") {
		t.Error("colour with --no-color")
	}
	p.tweak = nil
	p.env = map[string]string{"NO_COLOR": ""}
	if !strings.Contains(p.must("up", "--color").out, "\x1b[") {
		t.Error("no colour with --color")
	}
	p.env = nil
	p.must("halt")
}

var _ = api.Version

func TestDaemonFieldErrorsBecomeVagrantfileSettings(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/wei/1.0/environments/") && !strings.Contains(req.URL.Path, "/machines/") {
			response.Invalid(w, api.FieldErrors{
				{Pointer: "/machines/1/networks/0/host", Reason: "port 80 is privileged"},
				{Pointer: "/machines/0/provisioners/1/script", Reason: "too large"},
				{Pointer: "/machines/0/cpus", Reason: "must be at least 1"},
				{Pointer: "/machines/1/synced_folders/0/guest", Reason: "must be absolute"},
			})
			return true
		}
		return false
	})
	a, b := machine("a"), machine("b")
	a.Provisioners = []vagrantfile.Provisioner{shell("one", "x"), shell("two", "y")}
	b.Networks = []vagrantfile.Network{{Kind: "forwarded_port", Guest: 80, Host: 80, Line: 17, Protocol: "tcp"}}
	b.Folders = []vagrantfile.Folder{{Host: ".", Guest: "/ok", Line: 21}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{a, b}})
	p.env = map[string]string{"WEI_SOCKET": sock}
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "translated", res.errOut, "Vagrantfile:17", `config.vm.network "forwarded_port"`, "port 80 is privileged",
		"Vagrantfile:3", `config.vm.provision "shell"`, "(machine a)", "the provider's cpus", "Vagrantfile:21", "config.vm.synced_folder")
	lacks(t, "pointers", res.errOut, "/machines/")
}

// A Vagrantfile with a machine that doesn't start by itself (autostart: false)
// is the usual case where `reload`, `provision` and the others meet a machine
// that doesn't exist. They go on with the others, as Vagrant does ("VM not
// created. Moving on..."); found by the scenario cli_realistic on a real Incus.
func TestCommandsGoOnPastAMachineThatDoesNotExist(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("p", "echo provisioned-here")}
	db := machine("db")
	db.Autostart = false
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	for _, cmd := range [][]string{{"reload"}, {"reload", "--provision"}, {"provision"}, {"resume"}, {"halt"}, {"up", "web"}, {"suspend"}} {
		res := p.do(cmd...)
		if cmd[0] == "provision" {
			contains(t, "provision ran on web", res.out, "provisioned-here")
		}
		if res.code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", cmd, res.code, res.out, res.errOut)
		}
		if cmd[0] != "up" && cmd[0] != "resume" && !strings.Contains(res.out+res.errOut, "db: The machine isn't created. Moving on...") {
			t.Errorf("%v doesn't say that db isn't created:\n%s%s", cmd, res.out, res.errOut)
		}
	}
}

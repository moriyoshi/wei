package vagrantcli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestSnapshots(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(twoMachines())
	p.must("up")
	// without a machine name: the environment's snapshots, every machine at one moment
	p.must("snapshot", "save", "clean")
	envs, _ := r.cl.ListEnvironmentSnapshots(context.Background(), envNameOf(t, p))
	if len(envs) != 1 || envs[0].Name != "clean" {
		t.Fatalf("environment snapshots: %+v", envs)
	}
	contains(t, "list", p.must("snapshot", "list").out, "clean")
	p.must("snapshot", "restore", "clean")
	// with a machine name: that machine only
	p.must("snapshot", "save", "web", "just-web")
	contains(t, "machine list", p.must("snapshot", "list", "web").out, "just-web")
	lacks(t, "other machine", p.must("snapshot", "list", "db").out, "just-web")
	if res := p.do("snapshot", "save", "web", "just-web"); res.code != 1 {
		t.Errorf("saving a name that exists: exit %d", res.code)
	}
	p.must("snapshot", "save", "--force", "web", "just-web")
	p.must("snapshot", "delete", "web", "just-web")
	p.must("snapshot", "delete", "clean")
	// push and pop
	p.must("snapshot", "push")
	list := p.must("snapshot", "list").out
	contains(t, "pushed", list, "push_")
	p.must("snapshot", "pop")
	lacks(t, "popped", p.must("snapshot", "list").out, "push_")
	if res := p.do("snapshot", "pop"); res.code != 1 {
		t.Errorf("pop with nothing pushed: exit %d", res.code)
	}
	// mistakes
	for _, args := range [][]string{{"snapshot"}, {"snapshot", "frob"}, {"snapshot", "save"}, {"snapshot", "save", "bad name"}} {
		if res := p.do(args...); res.code != 1 {
			t.Errorf("%v: exit %d", args, res.code)
		}
	}
}

func TestBoxCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	if res := p.must("box", "list"); !strings.Contains(res.out, "no installed boxes") {
		t.Errorf("empty list: %s", res.out)
	}
	p.must("box", "add", "images:debian/13/cloud")
	p.must("box", "add", "images:debian/12/cloud", "--box-version", "2")
	contains(t, "list", p.must("box", "list").out, "images:debian/13/cloud (incus, 0)", "images:debian/12/cloud (incus, 2)")
	mr := p.must("box", "list", "--machine-readable").out
	contains(t, "list MR", mr, ",box-name,images:debian/13/cloud", ",box-provider,incus", ",box-version,2")
	if res := p.do("box", "add", "images:debian/13/cloud"); res.code != 1 || !strings.Contains(res.errOut, "already") {
		t.Errorf("adding twice: %d %s", res.code, res.errOut)
	}
	p.must("box", "add", "--force", "images:debian/13/cloud")
	// a name that is no image and has no address: the message suggests the Incus image
	bad := p.do("box", "add", "debian/bookworm64")
	if bad.code != 1 {
		t.Errorf("exit %d", bad.code)
	}
	contains(t, "suggestion", bad.errOut, "images:debian/12/cloud", "debian/bookworm64")
	if res := p.do("box", "add", "https://example.com/x.box"); res.code != 1 {
		t.Errorf("an address without a name: exit %d", res.code)
	}
	if res := p.do("box", "add", "--insecure", "x/y", "https://example.com/x.box"); res.code != 1 {
		t.Errorf("--insecure must be refused, exit %d", res.code)
	}
	if res := p.do("box", "add", "x/y", "http://example.com/x.box"); res.code != 1 || !strings.Contains(res.errOut, "https") {
		t.Errorf("http must be refused: %d %s", res.code, res.errOut)
	}
	// a box from a file
	file := filepath.Join(t.TempDir(), "my.box")
	_ = os.WriteFile(file, []byte("not really a box"), 0o644)
	p.must("box", "add", "--name", "mine/box", file)
	contains(t, "file box", p.must("box", "list").out, "mine/box")

	outd := p.must("box", "outdated")
	contains(t, "outdated", outd.out, "images:debian/13/cloud", "wasn't checked")
	up := p.must("box", "update")
	contains(t, "update", up.out, "Updating 'images:debian/13/cloud'", "mine/box")
	// prune: the older of several versions of one name
	_ = r.addBox(t, "old/box", "1")
	time.Sleep(10 * time.Millisecond)
	_ = r.addBox(t, "old/box", "2")
	dry := p.must("box", "prune", "--dry-run")
	contains(t, "prune dry run", dry.out, "old/box (v1)")
	lacks(t, "prune dry run", dry.out, "(v2)")
	if res := p.do("box", "prune"); res.code != 1 || !strings.Contains(res.errOut, "-f") {
		t.Errorf("prune needs a terminal or -f: %d %s", res.code, res.errOut)
	}
	p.must("box", "prune", "-f")
	l := p.must("box", "list").out
	lacks(t, "after prune", l, "old/box (incus, 1)")
	contains(t, "after prune", l, "old/box (incus, 2)")
	// remove
	if res := p.do("box", "remove", "nope"); res.code != 1 {
		t.Errorf("removing a box that isn't there: %d", res.code)
	}
	p.must("box", "remove", "mine/box")
	lacks(t, "removed", p.must("box", "list").out, "mine/box")
	if res := p.do("box", "frob"); res.code != 1 {
		t.Errorf("unknown subcommand: %d", res.code)
	}
}

func (r *rig) addBox(t *testing.T, name, version string) api.Box {
	t.Helper()
	op, err := r.cl.AddBox(context.Background(), api.BoxAdd{Name: api.BoxName(name), Version: version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	return api.Box{}
}

func TestUpNamesTheMissingBoxAndSuggestsAnImage(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	for box, want := range map[string]string{
		"debian/bookworm64":   "images:debian/12/cloud",
		"ubuntu/jammy64":      "images:ubuntu/22.04/cloud",
		"generic/debian12":    "images:debian/12/cloud",
		"bento/ubuntu-24.04":  "images:ubuntu/24.04/cloud",
		"hashicorp/bionic64":  "images:ubuntu/18.04/cloud",
		"generic/alpine319":   "images:alpine/3.19/cloud",
		"rockylinux/9":        "images:rockylinux/9/cloud",
		"totally/unknown-box": "images:",
	} {
		m := machine("web")
		m.Box = box
		m.Line = 0
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{m}})
		res := p.do("up")
		if res.code != 1 {
			t.Errorf("%s: exit %d", box, res.code)
		}
		contains(t, box, res.errOut, box, want)
		lacks(t, box, res.out, "Creating machine")
		if got := suggestImages(box); box != "totally/unknown-box" && (len(got) == 0 || got[0] != want) {
			t.Errorf("suggestImages(%q) = %v, want %s", box, got, want)
		}
	}
	// nothing is sent when the box is missing
	envs, _ := r.cl.ListEnvironments(context.Background())
	for _, e := range envs {
		for _, m := range e.Machines {
			if m.State != api.StateNotCreated {
				t.Errorf("a machine was made: %+v", m)
			}
		}
	}
}

func TestAnAddedBoxIsUsedByName(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	r.addBox(t, "team/web", "1.0")
	m := machine("web")
	m.Box = "team/web"
	m.BoxVersion = "1.0"
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{m}})
	p.must("up")
	m.BoxVersion = "9.9"
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{m}}
	p.must("destroy", "-f")
	if res := p.do("up"); res.code != 1 || !strings.Contains(res.errOut, "9.9") {
		t.Errorf("a version that isn't added: %d %s", res.code, res.errOut)
	}
}

func TestBoxURLIsAddedFirst(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	file := filepath.Join(t.TempDir(), "w.box")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	m := machine("web")
	m.Box = "from/file"
	m.BoxURL = []string{file}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{m}})
	up := p.must("up")
	contains(t, "up", up.out, "could not be found. Adding it")
	contains(t, "box list", p.must("box", "list").out, "from/file")
}

func TestPackage(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	if res := p.do("package"); res.code != 1 {
		t.Errorf("package of a running machine: exit %d", res.code)
	}
	p.must("halt")
	for _, bad := range []string{"out.box", "./out", "/tmp/x", "x.box"} {
		res := p.do("package", "--output", bad)
		if res.code != 1 || !strings.Contains(res.errOut, "looks like a file") {
			t.Errorf("--output %s: %d %s", bad, res.code, res.errOut)
		}
	}
	if res := p.do("package", "--base", "x"); res.code != 1 {
		t.Errorf("--base: exit %d", res.code)
	}
	res := p.must("package", "--output", "mine/web")
	contains(t, "package", res.out, "no file was made", "mine/web")
	contains(t, "box list", p.must("box", "list").out, "mine/web")
}

// A running machine is packaged with --live (a snapshot of it; it keeps running) or --stop (halted first, and it stays halted); without one the
// refusal says which, and the two together are refused.
func TestPackageARunningMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	res := p.do("package", "--output", "mine/none")
	if res.code != 1 || !strings.Contains(res.errOut, "live") || !strings.Contains(res.errOut, "stop") {
		t.Errorf("a running machine, no flag: %d %s", res.code, res.errOut)
	}
	if res := p.do("package", "--live", "--stop"); res.code == 0 || !strings.Contains(res.errOut, "opposite") {
		t.Errorf("--live and --stop: %d %s", res.code, res.errOut)
	}
	if res := p.do("package", "--suggest-plugin", "x", "--no-suggest-plugins"); res.code == 0 || !strings.Contains(res.errOut, "opposite") {
		t.Errorf("--suggest-plugin and --no-suggest-plugins: %d %s", res.code, res.errOut)
	}
	if res := p.do("package", "--suggest-plugin", "Not A Plugin"); res.code == 0 || !strings.Contains(res.errOut, "--suggest-plugin") {
		t.Errorf("a bad plugin name: %d %s", res.code, res.errOut)
	}
	live := p.must("package", "--live", "--output", "mine/live", "--suggest-plugin", "certs")
	contains(t, "package --live", live.out, "crash-consistent", "mine/live", "certs")
	contains(t, "status", p.must("status").out, "running")
	stopped := p.must("package", "--stop", "--output", "mine/clean", "--no-suggest-plugins")
	contains(t, "package --stop", stopped.out, "halted first", "mine/clean")
	contains(t, "status", p.must("status").out, "poweroff")
	list := p.must("box", "list").out
	contains(t, "box list", list, "mine/live", "mine/clean")
}

func TestInit(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	dir := t.TempDir()
	p.dir = dir
	os.Remove(filepath.Join(dir, "Vagrantfile"))
	p.must("init")
	text := string(mustRead(t, filepath.Join(dir, "Vagrantfile")))
	contains(t, "Vagrantfile", text, `config.vm.box = "images:debian/13/cloud"`, `config.vm.provider "incus"`, "memory is in MiB")
	if res := p.do("init"); res.code != 1 || !strings.Contains(res.errOut, "already exists") {
		t.Errorf("init over a Vagrantfile: %d %s", res.code, res.errOut)
	}
	p.must("init", "-f", "-m", "images:alpine/3.20/cloud", "--box-version", "1.2", "-o", "Other")
	other := string(mustRead(t, filepath.Join(dir, "Other")))
	contains(t, "minimal", other, `"images:alpine/3.20/cloud"`, `box_version = "1.2"`)
	lacks(t, "minimal", other, "#")
	p.must("init", "--force", "web/box", "https://example.com/a.box")
	contains(t, "with an address", string(mustRead(t, filepath.Join(dir, "Vagrantfile"))), `box_url = "https://example.com/a.box"`)
	out := p.must("init", "-o", "-", `we"ird#{x}`)
	contains(t, "stdout", out.out, `config.vm.box = "we\"ird\#{x}"`)
}

func TestRubyStringsInTheTemplateAreSafe(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{`a"b`: `"a\"b"`, `a\b`: `"a\\b"`, "a#{b}": `"a\#{b}"`, "a\nb": `"a\nb"`} {
		if got := rubyString(in); got != want {
			t.Errorf("rubyString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestHelpVersionAndUnsupportedCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"up", "-h"}, {"help", "destroy"}, {"snapshot", "-h"}} {
		res := p.do(args...)
		if res.code != 0 || !strings.Contains(res.out, "Usage: vagrant") {
			t.Errorf("%v: exit %d\n%s%s", args, res.code, res.out, res.errOut)
		}
	}
	none := p.do()
	if none.code != 1 || !strings.Contains(none.out+none.errOut, "Usage: vagrant") {
		t.Errorf("no command: %d", none.code)
	}
	bad := p.do("frobnicate")
	if bad.code != 1 {
		t.Errorf("unknown command: %d", bad.code)
	}
	contains(t, "unknown command", bad.errOut, "frobnicate", "vagrant --help")
	opt := p.do("up", "--frob")
	if opt.code != 1 || !strings.Contains(opt.errOut, "--frob") || !strings.Contains(opt.errOut, "Usage: vagrant up") {
		t.Errorf("unknown option: %d %s", opt.code, opt.errOut)
	}
	for _, c := range []string{"cloud", "login", "share", "rdp", "winrm", "powershell", "serve"} {
		res := p.do(c, "whatever", "--flag")
		if res.code != 1 || strings.Count(strings.TrimSpace(res.errOut), "\n") != 0 || !strings.Contains(res.errOut, c) {
			t.Errorf("%s: exit %d, stderr %q (one sentence expected)", c, res.code, res.errOut)
		}
	}
	v := p.must("version")
	contains(t, "version", v.out, "Installed Version: test")
	contains(t, "version MR", p.must("version", "--machine-readable").out, ",version-installed,test")
	contains(t, "-v", p.must("-v").out, "test")
	comp := p.must("completion", "bash")
	contains(t, "completion", comp.out, "complete -F _vagrant vagrant", "destroy", "--provision-with")
	if p.do("completion", "fish").code != 1 {
		t.Error("an unknown shell")
	}
	man := p.must("man")
	contains(t, "man", man.out, ".TH \"VAGRANT\" 1", "\\fBvagrant up\\fR", "\\-\\-provision\\-with")
}

func TestProgramNameInMessages(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.tweak = func(a *App) { a.Prog = "wei" }
	st := p.must("status")
	contains(t, "status", st.out, "`wei up`")
	lacks(t, "status", st.out, "vagrant")
}

func TestDaemonNotRunning(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	p.env = map[string]string{"WEI_SOCKET": filepath.Join(r.home, "nothing.socket")}
	res := p.do("status")
	if res.code != 1 {
		t.Errorf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "isn't running", "systemctl start weid")
}

func TestPermissionDenied(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	sock := filepath.Join(r.home, "locked.socket")
	if err := os.WriteFile(sock, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	p.env = map[string]string{"WEI_SOCKET": sock}
	res := p.do("status")
	if res.code != 1 {
		t.Errorf("exit %d", res.code)
	}
	if os.Geteuid() != 0 {
		contains(t, "message", res.errOut, "incus-admin")
	}
}

func TestDestroyOnError(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	boom := errors.New("simulated start failure")
	r.d.Fake().FailAt(api.ActionUp, "web", "Starting machine", boom)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web"), machine("db")}})
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "error", res.errOut, "simulated start failure")
	st := p.must("status").out
	if !strings.Contains(st, "not created") {
		t.Errorf("the machine that failed to start was kept:\n%s", st)
	}
	// with --no-destroy-on-error it stays
	r.d.Fake().FailAt(api.ActionUp, "web", "Starting machine", boom)
	res = p.do("up", "--no-destroy-on-error", "web")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	if st := p.must("status").out; strings.Contains(st, "web  ") && strings.Contains(strings.Split(st, "web")[1][:30], "not created") {
		t.Errorf("--no-destroy-on-error removed the machine:\n%s", st)
	}
}

func TestBusyMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t, time.Second)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	up := *p
	sigs := make(chan os.Signal, 4)
	up.tweak = func(a *App) { a.Signals = sigs }
	upOut := up.watchOut()
	done := make(chan result, 1)
	go func() { done <- up.do("up") }()
	upOut.wait(t, "Waiting for the network") // the machine is there, and the operation has steps to go
	res := p.do("halt")
	if res.code == 0 {
		t.Errorf("halt of a busy machine: %d\n%s", res.code, res.out)
	}
	contains(t, "busy", res.errOut, "busy", "operation")
	sigs <- syscall.SIGINT // the up has done its part
	<-done
}

// interruptedUp runs `vagrant up` of one machine, whose operation takes a long time, sends Ctrl-C presses times once the command has shown its
// first step (only then is there an operation to interrupt), and returns what the command did.
func interruptedUp(t *testing.T, presses int) (res result, r *rig) {
	t.Helper()
	r = startRig(t, 500*time.Millisecond)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("slow", "echo hi")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	out := p.watchOut()
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	out.wait(t, "Creating machine")
	for i := 0; i < presses; i++ {
		sigs <- syscall.SIGINT
	}
	select {
	case res = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("Ctrl-C did not end the command")
	}
	return res, r
}

// upEnds waits until the daemon's newest `up` is not running any more, and returns it. (A cancelled up is followed by a destroy of the
// machine it made, which is another operation.)
func upEnds(t *testing.T, r *rig) api.Operation {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		ops, err := r.cl.ListOperations(context.Background(), "", 10)
		for _, op := range ops {
			if op.Action == api.ActionUp && op.Status != api.OpRunning {
				return op
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the operation did not end: %+v %v", ops, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCtrlCCancelsAndSecondLeaves(t *testing.T) {
	t.Parallel()
	res, r := interruptedUp(t, 1)
	if res.code != 1 {
		t.Errorf("exit %d", res.code)
	}
	contains(t, "cancelled", res.out+res.errOut, "Cancelling", "cancelled")
	if op := upEnds(t, r); op.Status != api.OpCancelled {
		t.Errorf("the operation was not cancelled: %+v", op)
	}
}

// The second Ctrl-C leaves while the daemon is still asked to cancel: the cancelling request is held on its way until the command has left,
// so that the operation is certainly still there for it to name.
func TestSecondCtrlCLeavesAtOnceAndSaysHowToLookAgain(t *testing.T) {
	t.Parallel()
	r := startRig(t, 500*time.Millisecond)
	cancelSent, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodDelete && strings.Contains(req.URL.Path, "/operations/") {
			select {
			case cancelSent <- struct{}{}:
			default:
			}
			<-release
		}
		return false
	})
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("slow", "echo hi")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.env = map[string]string{"WEI_SOCKET": sock}
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	out := p.watchOut()
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	out.wait(t, "Creating machine")
	sigs <- syscall.SIGINT
	<-cancelSent // the first one asked the daemon to cancel, and the answer is not here
	sigs <- syscall.SIGINT
	select {
	case res := <-done:
		if res.code != 1 {
			t.Errorf("exit %d", res.code)
		}
		contains(t, "second Ctrl-C", res.out+res.errOut, "Stopped waiting", "operation", "operation --cancel")
	case <-time.After(60 * time.Second):
		t.Fatal("the second Ctrl-C did not leave")
	}
	once.Do(func() { close(release) })
	// What was asked is done by the daemon after the command has left.
	if op := upEnds(t, r); op.Status != api.OpCancelled {
		t.Errorf("the operation was not cancelled: %+v", op)
	}
}

// A Ctrl-C while the request that starts the operation is on its way is neither lost nor a reason to abandon the operation: the daemon makes it, and
// the command cancels it as soon as it is named. The response is held until the Ctrl-C has been taken.
func TestCtrlCBeforeTheOperationIsNamedCancelsItWhenItIs(t *testing.T) {
	t.Parallel()
	r := startRig(t, 500*time.Millisecond)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	hold := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) { pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "daemon" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", r.socket)
		}},
		FlushInterval: -1,
		ModifyResponse: func(*http.Response) error {
			close(held) // the daemon has made the operation, and the command doesn't know yet
			<-release
			return nil
		},
	}
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/:up") {
			hold.ServeHTTP(w, req)
			return true
		}
		return false
	})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.env = map[string]string{"WEI_SOCKET": sock}
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	out := p.watchOut()
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	<-held
	sigs <- syscall.SIGINT
	out.wait(t, "Cancelling") // the command took it
	once.Do(func() { close(release) })
	select {
	case res := <-done:
		if res.code != 1 {
			t.Errorf("exit %d\n%s\n%s", res.code, res.out, res.errOut)
		}
		contains(t, "cancelled", res.out+res.errOut, "cancelled")
	case <-time.After(60 * time.Second):
		t.Fatal("the command did not end")
	}
	if op := upEnds(t, r); op.Status != api.OpCancelled {
		t.Errorf("the operation was not cancelled: %+v", op)
	}
}

func TestParallelMachinesOutputIsAttributedByLine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	var machines []vagrantfile.Machine
	for _, n := range []string{"a", "b", "c", "d"} {
		m := machine(n)
		m.Provisioners = []vagrantfile.Provisioner{shell("p", strings.Repeat("echo line-from-"+n+"\n", 20))}
		machines = append(machines, m)
	}
	p := r.project(&vagrantfile.Config{Machines: machines})
	up := p.must("up", "--parallel")
	for _, l := range strings.Split(strings.TrimSpace(up.out), "\n") {
		if strings.Contains(l, "line-from-") {
			m := regexpMachine(l)
			if m == "" || !strings.HasSuffix(l, "line-from-"+m) && !strings.Contains(l, "+ echo line-from-"+m) {
				t.Errorf("a line is attributed to the wrong machine or is broken: %q", l)
			}
		}
	}
	if n := strings.Count(up.out, "+ echo line-from-"); n != 80 {
		t.Errorf("%d output lines, want 80", n)
	}
}

func regexpMachine(line string) string {
	line = strings.TrimSpace(line)
	i := strings.Index(line, ": ")
	if i < 0 {
		return ""
	}
	return line[:i]
}

func TestUIVariousOptions(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	ts := p.must("up", "--timestamp", "--no-color")
	if !strings.Contains(ts.out, "==> web:") || !timeStamped(ts.out) {
		t.Errorf("--timestamp:\n%s", ts.out)
	}
	p.tweak = func(a *App) { a.IsTerminal = func(any) bool { return true } }
	p.env = map[string]string{"WEI_SOCKET": r.socket}
	col := p.must("status")
	_ = col
}

func timeStamped(out string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "==> web:") {
			return len(l) > 10 && l[4] == '-' && l[7] == '-'
		}
	}
	return false
}

// `mcp` is the daemon's mcp command (internal/mcpcmd): the server for AI clients and the commands
// for its tokens. Its standard output is protocol, so the CLI adds nothing to it.
func TestMCPCommand(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})

	help := p.must("help")
	contains(t, "help", help.out, "mcp")

	// No Vagrantfile is read: the project may be broken.
	p.loadFn = func(context.Context, vagrantfile.Options) (*vagrantfile.Config, error) {
		return nil, errors.New("the Vagrantfile must not be read by mcp")
	}

	// The server: nothing on standard input, so it ends at once, and nothing is written.
	bridge := p.do("mcp")
	if bridge.out != "" {
		t.Errorf("mcp wrote to standard output: %q", bridge.out)
	}

	// --socket before the command and after it.
	p.env = map[string]string{"WEI_SOCKET": "/nonexistent/socket"}
	list := p.do("--socket", r.socket, "mcp", "token", "list")
	if list.code != 0 {
		t.Fatalf("token list with --socket before mcp: exit %d\n%s%s", list.code, list.out, list.errOut)
	}
	if got := p.do("mcp", "--socket", r.socket, "token", "list"); got.code != 0 {
		t.Fatalf("token list with --socket after mcp: exit %d\n%s%s", got.code, got.out, got.errOut)
	}
	if got := p.do("mcp", "token", "list"); got.code == 0 {
		t.Errorf("a wrong socket should fail:\n%s", got.out)
	}
	p.env = nil

	// Tokens: create prints the token once on standard output, list shows it, revoke removes it.
	created := p.must("mcp", "token", "create", "--environment", "shop", "--name", "laptop")
	var secret string
	for _, f := range strings.Fields(created.out) {
		if strings.HasPrefix(f, "ipm_") {
			secret = f
		}
	}
	if secret == "" {
		t.Fatalf("no token in the output of token create:\n%s", created.out)
	}
	lst := p.must("mcp", "token", "list")
	contains(t, "token list", lst.out, "laptop")
	lacks(t, "token list", lst.out, secret)
	p.must("mcp", "token", "revoke", secret)
	if after := p.must("mcp", "token", "list"); strings.Contains(after.out, "laptop") {
		t.Errorf("the token is still listed:\n%s", after.out)
	}

	// Its own usage and errors.
	contains(t, "mcp bogus", p.do("mcp", "bogus").errOut, "unknown command")
	if got := p.do("mcp", "token", "create"); got.code == 0 {
		t.Errorf("token create without --environment should fail")
	}
}

func TestMCPInCompletionAndHelp(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	contains(t, "bash completion", p.must("completion", "bash").out, "mcp")
	contains(t, "zsh completion", p.must("completion", "zsh").out, "mcp")
	contains(t, "--help", p.must("--help").out, "mcp")
}

// `box add --insecure` is refused by name before the daemon is asked anything: with no daemon, the answer is
// still the refusal, not "isn't running".
func TestBoxAddInsecureRefusedBeforeTheDaemon(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	p.env = map[string]string{"WEI_SOCKET": filepath.Join(r.home, "nothing.socket")}
	res := p.do("box", "add", "--insecure", "x/y", "https://example.com/x.box")
	if res.code != 1 {
		t.Errorf("exit %d", res.code)
	}
	contains(t, "refusal", res.errOut, "box add --insecure isn't supported")
	lacks(t, "refusal", res.errOut, "isn't running")
}

// `box create` takes no arguments, so its help has no "Arguments" section, and an argument is refused.
func TestBoxCreateHasNoArguments(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)
	h := p.do("box", "create", "--help")
	if h.code != 0 {
		t.Fatalf("exit %d", h.code)
	}
	lacks(t, "help", h.out, "Arguments:")
	if res := p.do("box", "create", "foo.iso"); res.code != 1 || !strings.Contains(res.errOut, "unexpected argument") {
		t.Errorf("an argument: %d %s", res.code, res.errOut)
	}
}

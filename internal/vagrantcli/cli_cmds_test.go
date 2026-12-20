package vagrantcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestSnapshots(t *testing.T) {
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

func TestInit(t *testing.T) {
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
	for in, want := range map[string]string{`a"b`: `"a\"b"`, `a\b`: `"a\\b"`, "a#{b}": `"a\#{b}"`, "a\nb": `"a\nb"`} {
		if got := rubyString(in); got != want {
			t.Errorf("rubyString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestHelpVersionAndUnsupportedCommands(t *testing.T) {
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
	for _, c := range []string{"plugin", "cloud", "login", "share", "rdp", "winrm", "powershell", "serve"} {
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
}

func TestProgramNameInMessages(t *testing.T) {
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.tweak = func(a *App) { a.Prog = "wei" }
	st := p.must("status")
	contains(t, "status", st.out, "`wei up`")
	lacks(t, "status", st.out, "vagrant")
}

func TestDaemonNotRunning(t *testing.T) {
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
	r := startRig(t, 300*time.Millisecond)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	var res result
	for i := 0; i < 50; i++ {
		time.Sleep(50 * time.Millisecond)
		q := *p
		res = q.do("halt")
		if res.code != 0 && strings.Contains(res.errOut, "busy") {
			break
		}
	}
	contains(t, "busy", res.errOut, "busy", "operation")
	<-done
}

func TestCtrlCCancelsAndSecondLeaves(t *testing.T) {
	r := startRig(t, 400*time.Millisecond)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("slow", "echo hi")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	time.Sleep(500 * time.Millisecond)
	sigs <- syscall.SIGINT
	select {
	case res := <-done:
		if res.code != 1 {
			t.Errorf("exit %d", res.code)
		}
		contains(t, "cancelled", res.out+res.errOut, "cancel")
	case <-time.After(20 * time.Second):
		t.Fatal("Ctrl-C did not end the command")
	}
	ops, _ := r.cl.ListOperations(context.Background(), "", 5)
	if len(ops) == 0 || ops[0].Status == api.OpRunning {
		t.Errorf("the operation was not cancelled: %+v", ops)
	}
}

func TestSecondCtrlCLeavesAtOnceAndSaysHowToLookAgain(t *testing.T) {
	r := startRig(t, 2*time.Second)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	sigs := make(chan os.Signal, 4)
	p.tweak = func(a *App) { a.Signals = sigs }
	done := make(chan result, 1)
	go func() { done <- p.do("up") }()
	time.Sleep(300 * time.Millisecond)
	sigs <- syscall.SIGINT
	sigs <- syscall.SIGINT
	select {
	case res := <-done:
		if res.code != 1 {
			t.Errorf("exit %d", res.code)
		}
		contains(t, "second Ctrl-C", res.out+res.errOut, "operation")
	case <-time.After(10 * time.Second):
		t.Fatal("the second Ctrl-C did not leave")
	}
}

func TestParallelMachinesOutputIsAttributedByLine(t *testing.T) {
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
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	contains(t, "bash completion", p.must("completion", "bash").out, "mcp")
	contains(t, "zsh completion", p.must("completion", "zsh").out, "mcp")
	contains(t, "--help", p.must("--help").out, "mcp")
}

// `box add --insecure` is refused by name before the daemon is asked anything: with no daemon, the answer is
// still the refusal, not "isn't running".
func TestBoxAddInsecureRefusedBeforeTheDaemon(t *testing.T) {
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

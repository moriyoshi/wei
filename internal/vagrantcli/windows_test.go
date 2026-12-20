package vagrantcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func windowsMachine() vagrantfile.Machine {
	m := machine("win")
	m.Box = "images:windows/server"
	m.Guest, m.Communicator = "windows", "winrm"
	// What the loader gives when the Vagrantfile doesn't mention folders: the
	// default one, not listed by a line of the user's.
	m.Folders = []vagrantfile.Folder{{Host: ".", Guest: "/vagrant"}}
	return m
}

// A Windows machine is a VM; the default folder is C:\vagrant; the
// script of a .bat file runs under cmd.exe and the rest under PowerShell.
func TestWindowsMachineMapping(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	win := windowsMachine()
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{win}})
	if err := os.WriteFile(filepath.Join(p.dir, "setup.bat"), []byte("@echo off\r\necho hi\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	win.Provisioners = []vagrantfile.Provisioner{
		{Type: "shell", Name: "bat", Options: map[string]any{"path": "setup.bat"}, Line: 5},
		shell("ps", "Get-Date"),
	}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{win}}
	res := p.must("up")
	if n := countOf(res.errOut, "Synced folders are not available"); n != 0 {
		t.Errorf("a warning that folders are not available:\n%s", res.errOut)
	}
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	ms := spec.Machines[0]
	if ms.Type != "vm" || len(ms.SyncedFolders) != 1 || ms.SyncedFolders[0].Guest != `C:\vagrant` || !ms.SyncedFolders[0].Optional {
		t.Errorf("type %q, folders %v", ms.Type, ms.SyncedFolders)
	}
	if sh := ms.Provisioners[0].Shell; sh == nil || sh.Interpreter != "cmd" {
		t.Errorf("a .bat file: %+v", ms.Provisioners[0])
	}
	if sh := ms.Provisioners[1].Shell; sh == nil || sh.Interpreter != "" {
		t.Errorf("inline: %+v", ms.Provisioners[1])
	}
}

// A folder with a drive path is kept ("C:/data" is how Vagrantfiles spell it); a
// Linux path has no place on Windows and is refused by name, never guessed at.
func TestWindowsExplicitFolders(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	win := windowsMachine()
	win.Folders = append(win.Folders, vagrantfile.Folder{Host: "data", Guest: "C:/data", Line: 9}, vagrantfile.Folder{Host: "z", Guest: `Z:\`, Line: 10})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{win}})
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range spec.Machines[0].SyncedFolders {
		got = append(got, string(f.Guest))
		// Only the default folder, which the Vagrantfile didn't ask for, can be done without.
		if f.Optional != (f.Guest == `C:\vagrant`) {
			t.Errorf("%s: optional %v", f.Guest, f.Optional)
		}
	}
	if strings.Join(got, "|") != `C:\vagrant|C:\data|Z:\` {
		t.Errorf("%q", got)
	}
}

func TestWindowsLinuxFolderPathIsRefused(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	win := windowsMachine()
	win.Folders = append(win.Folders, vagrantfile.Folder{Host: "data", Guest: "/srv/data", Line: 9})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{win}})
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, `config.vm.synced_folder "data"`, "Vagrantfile:9", "Linux path", "C:/data")
}

// A drive path on a machine that the Vagrantfile doesn't call Windows says what to add, not "must be absolute".
func TestDrivePathWithoutGuestWindowsNamesTheSetting(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Folders = append(web.Folders, vagrantfile.Folder{Host: ".", Guest: "C:/vagrant", Line: 4})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "Vagrantfile:4", `"C:/vagrant" is a Windows path`, "config.vm.guest = :windows")
	if strings.Contains(res.errOut, "must be absolute") {
		t.Errorf("the old message:\n%s", res.errOut)
	}
}

// The same file on a Linux machine does not run .bat under cmd.
func TestBatFileOnLinuxHasNoInterpreter(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	if err := os.WriteFile(filepath.Join(p.dir, "x.bat"), []byte("echo hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	web.Provisioners = []vagrantfile.Provisioner{{Type: "shell", Name: "x", Options: map[string]any{"path": "x.bat"}, Line: 5}}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{web}}
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if sh := spec.Machines[0].Provisioners[0].Shell; sh == nil || sh.Interpreter != "" {
		t.Errorf("%+v", spec.Machines[0].Provisioners[0])
	}
}

func countOf(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

// auto_sign_in reaches the spec of a Windows machine, and a machine that isn't Windows is refused it, naming the setting.
func TestAutoSignInSetting(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	off := false
	win := windowsMachine()
	win.AutoSignIn = &off
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{win}})
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if v := spec.Machines[0].AutoSignIn; v == nil || *v {
		t.Errorf("auto_sign_in %v", v)
	}
	web := machine("web")
	web.AutoSignIn = &off
	web.Line = 3
	p = r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "config.vm.provider incus auto_sign_in", "Windows machine")
}

type windowsFake interface {
	MakeWindows(env, machine string)
	WindowsPassword(env, machine string) string
	ChangeWindowsPassword(env, machine string)
}

// `password` prints the password alone when stdout is not a terminal, never with --machine-readable, and says why
// when the machine has none; --reset takes a changed one back without printing the new one.
func TestPasswordCommand(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{windowsMachine()}})
	p.must("up")
	env := envNameOf(t, p)
	f := r.d.Fake().(windowsFake)
	f.MakeWindows(env, "win")
	pw := f.WindowsPassword(env, "win")
	res := p.must("password")
	if res.out != pw+"\n" {
		t.Errorf("the output is not the password and a newline (%d bytes)", len(res.out))
	}
	if strings.Contains(res.errOut, pw) {
		t.Error("password on stderr")
	}
	res = p.do("--machine-readable", "password")
	if res.code == 0 || strings.Contains(res.out+res.errOut, pw) {
		t.Errorf("exit %d, password shown or not refused", res.code)
	}
	f.ChangeWindowsPassword(env, "win")
	res = p.do("password")
	if res.code == 0 || !strings.Contains(res.errOut, "--reset") || strings.Contains(res.out+res.errOut, pw) {
		t.Errorf("exit %d: %s", res.code, res.errOut)
	}
	res = p.must("password", "--reset")
	npw := f.WindowsPassword(env, "win")
	if npw == pw || strings.Contains(res.out+res.errOut, npw) || !strings.Contains(res.out, "password win") {
		t.Errorf("reset: %s", res.out)
	}
	if res = p.must("password"); res.out != npw+"\n" {
		t.Error("the new password is not what is shown")
	}
}

// isolation and egress of the provider block reach the spec; what cannot be combined with them is refused, naming the setting.
func TestIsolationSettingMapping(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Isolation, web.Egress = "peers", "proxy"
	rate := int64(2_000_000)
	web.EgressBytesPerSecond = &rate
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if e := spec.Machines[0].Egress; e == nil || e.Isolation != api.IsolationPeers || e.Via != api.EgressProxy || e.BytesPerSecond != rate {
		t.Errorf("egress %+v", e)
	}
	// a rate for a machine that is not isolated, or has no way out, is refused naming the field
	for name, mod := range map[string]func(*vagrantfile.Machine){
		"loose": func(m *vagrantfile.Machine) {},
		"shut":  func(m *vagrantfile.Machine) { m.Isolation, m.Egress = "alone", "none" },
	} {
		m := machine(name)
		m.Line = 4
		mod(&m)
		m.EgressBytesPerSecond = &rate
		res := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{m}}).do("up")
		if res.code != 1 {
			t.Fatalf("%s: exit %d", name, res.code)
		}
		contains(t, name, res.errOut, "egress/bytes_per_second")
	}
	// A machine that says nothing has no egress object at all (the spec is what it was before the setting existed).
	plain := machine("plain")
	p2 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{plain}})
	p2.must("up")
	spec, err = r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p2))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Machines[0].Egress != nil {
		t.Errorf("egress %+v", spec.Machines[0].Egress)
	}

	// A Windows machine can have the proxy: its agent sets WinHTTP, WinINet and the environment.
	wp := windowsMachine()
	wp.Isolation, wp.Egress = "alone", "proxy"
	wp.EgressRules = []vagrantfile.EgressRule{{Action: "allow", Host: "pypi.org", Ports: []int{443}}}
	p3 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{wp}})
	p3.must("up")
	spec, err = r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p3))
	if err != nil {
		t.Fatal(err)
	}
	if e := spec.Machines[0].Egress; e == nil || e.Isolation != api.IsolationAlone || e.Via != api.EgressProxy || len(e.Allow) != 1 || e.Allow[0].Host != "pypi.org" {
		t.Errorf("a Windows machine's proxy: %+v", e)
	}

	priv := machine("priv")
	priv.Isolation = "alone"
	priv.Line = 7
	priv.Networks = []vagrantfile.Network{{Kind: "private_network", IP: "192.168.50.4", Line: 8}}
	res := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{priv}}).do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "Vagrantfile:7", "config.vm.provider incus isolation", "private_network")

	// A Windows machine can be isolated as peers too (its agent sets the route, the resolver and the hosts file), and an
	// isolated machine with rules and no way out named has the default of its isolation.
	win := windowsMachine()
	win.Isolation = "peers"
	win.EgressRules = []vagrantfile.EgressRule{{Action: "allow", Host: "pypi.org", Ports: []int{443}}}
	p4 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{win}})
	p4.must("up")
	spec, err = r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p4))
	if err != nil {
		t.Fatal(err)
	}
	if e := spec.Machines[0].Egress; e == nil || e.Isolation != api.IsolationPeers || e.Via != "" || len(e.Allow) != 1 {
		t.Errorf("a Windows machine with peers: %+v", e)
	}
	// transparent with alone is refused by the daemon, naming the field
	bad := machine("bad")
	bad.Isolation, bad.Egress, bad.Line = "alone", "transparent", 5
	res = r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{bad}}).do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "egress/via", "needs isolation peers")

	// peer_network: open reaches the spec; said without peers it is refused naming the field; routed is taken (opt-in).
	open := machine("open")
	open.Isolation, open.PeerNetwork = "peers", "open"
	p5 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{open}})
	p5.must("up")
	spec, err = r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p5))
	if err != nil {
		t.Fatal(err)
	}
	if e := spec.Machines[0].Egress; e == nil || e.Isolation != api.IsolationPeers || e.PeerNetwork != api.PeerOpen {
		t.Errorf("open peers: %+v", e)
	}
	alone := machine("lonely")
	alone.Isolation, alone.PeerNetwork, alone.Egress = "alone", "open", "none"
	res = r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{alone}}).do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "egress/peer_network", "needs isolation peers")
	routed := machine("routed")
	routed.Isolation, routed.PeerNetwork = "peers", "routed"
	p6 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{routed}})
	p6.must("up")
	spec, err = r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p6))
	if err != nil {
		t.Fatal(err)
	}
	if e := spec.Machines[0].Egress; e == nil || e.Isolation != api.IsolationPeers || e.PeerNetwork != api.PeerRouted {
		t.Errorf("routed peers: %+v", e)
	}
}

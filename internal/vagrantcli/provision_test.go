package vagrantcli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// fakeBin makes a folder with executable shell scripts and makes the App find
// programs there only.
func fakeBin(t *testing.T, scripts map[string]string) func(*App) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return func(a *App) {
		a.LookPath = func(n string) (string, error) {
			p := filepath.Join(dir, n)
			if _, err := os.Stat(p); err != nil {
				return "", exec.ErrNotFound
			}
			return p, nil
		}
	}
}

func ansibleProv(name, playbook string) vagrantfile.Provisioner {
	return vagrantfile.Provisioner{Type: "ansible", Name: name, Options: map[string]any{"playbook": playbook}, Line: 9}
}

func indexOfAll(t *testing.T, text string, want ...string) {
	t.Helper()
	pos := 0
	for _, w := range want {
		i := strings.Index(text[pos:], w)
		if i < 0 {
			t.Fatalf("%q not found (in order) after offset %d in:\n%s", w, pos, text)
		}
		pos += i + len(w)
	}
}

func TestHostAnsibleKeepsTheOrderOfProvisioners(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{
		shell("first", "echo step-one"),
		ansibleProv("site", "site.yml"),
		shell("third", "echo step-three"),
		shell("fourth", "echo step-four"),
	}
	web.Provisioners[1].Run = "once"
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	if err := os.WriteFile(filepath.Join(p.dir, "site.yml"), []byte("- hosts: all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logf := filepath.Join(t.TempDir(), "ansible.log")
	p.tweak = fakeBin(t, map[string]string{"ansible-playbook": `echo "ANSIBLE-RAN $*"; echo run >> ` + logf + `; cat "${1#--inventory-file=}" >&2`})
	up := p.must("up")
	indexOfAll(t, up.out, `provisioner "first"`, "+ echo step-one", "ANSIBLE-RAN", `provisioner "third"`, "+ echo step-three", "+ echo step-four")
	contains(t, "ansible arguments", up.out, "--limit=web", "site.yml")
	// the inventory was made from the machine's ssh details
	contains(t, "inventory", up.errOut+up.out, "web", "ansible_host")
	lacks(t, "inventory", up.out+up.errOut, "FAKE-KEY")

	// run: once holds for the host provisioner too, on the next up and on provision with the default mode
	again := p.must("up")
	lacks(t, "second up", again.out, "ANSIBLE-RAN", "step-one")
	prov := p.must("provision")
	indexOfAll(t, prov.out, "+ echo step-one", "ANSIBLE-RAN", "+ echo step-three")
	// --provision-with names only some, even ones that already ran
	only := p.must("provision", "--provision-with", "third,ansible")
	indexOfAll(t, only.out, "ANSIBLE-RAN", "+ echo step-three")
	lacks(t, "provision-with", only.out, "step-one", "step-four")
	data, _ := os.ReadFile(logf)
	if got := strings.Count(string(data), "run"); got != 3 {
		t.Errorf("ansible ran %d times, want 3 (up, provision, provision-with)", got)
	}
}

func TestHostAnsibleNotInstalled(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("a", "echo a"), ansibleProv("site", "site.yml")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	_ = os.WriteFile(filepath.Join(p.dir, "site.yml"), []byte("x"), 0o644)
	p.tweak = fakeBin(t, nil)
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	contains(t, "message", res.errOut, "ansible-playbook", "isn't installed", "ansible_local")
	// the machine stays: its first provisioner worked and the next up carries on
	contains(t, "status", p.must("status").out, "running")
}

func TestProvisionerNamesAndModes(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	always := shell("", "echo always-run")
	always.Run = "always"
	never := shell("", "echo never-run")
	never.Run = "never"
	web.Provisioners = []vagrantfile.Provisioner{shell("", "echo one"), shell("", "echo two"), always, never}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	up := p.must("up")
	contains(t, "unnamed names", up.out, `"shell-1"`, `"shell-2"`, `"shell-3"`)
	lacks(t, "never", up.out, "never-run")
	again := p.must("up")
	contains(t, "again", again.out, "always-run")
	lacks(t, "again", again.out, "echo one", "never-run")
	// --no-provision runs nothing
	none := p.must("reload", "--no-provision")
	lacks(t, "no-provision", none.out, "+ echo")
	// a name may not be a type's name, and --provision-with takes types
	bad := vagrantfile.Machine(machine("web"))
	bad.Provisioners = []vagrantfile.Provisioner{shell("shell", "x")}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{bad}}
	res := p.do("up")
	if res.code != 1 {
		t.Errorf("a provisioner named like a type: exit %d", res.code)
	}
	contains(t, "message", res.errOut, `"shell"`, "Vagrantfile:3")
}

func TestProvisionerOrderBeforeAfter(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	a, b, c := shell("a", "echo A"), shell("b", "echo B"), shell("c", "echo C")
	late := shell("late", "echo LATE")
	late.After = "all"
	early := shell("early", "echo EARLY")
	early.Before = "all"
	beforeB := shell("beforeb", "echo BEFOREB")
	beforeB.Before = "b"
	afterA := shell("aftera", "echo AFTERA")
	afterA.After = "a"
	web.Provisioners = []vagrantfile.Provisioner{a, b, c, late, early, beforeB, afterA}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	up := p.must("up")
	indexOfAll(t, up.out, "echo EARLY", "echo A", "echo AFTERA", "echo BEFOREB", "echo B", "echo C", "echo LATE")

	web.Provisioners = []vagrantfile.Provisioner{a, func() vagrantfile.Provisioner { x := shell("x", "echo X"); x.Before = "nothere"; return x }()}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{web}}
	res := p.do("provision")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, `"nothere"`, "not the name of a provisioner", "a")
}

func TestProvisionerBeforeAfterEach(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	each := shell("each", "echo EACH")
	each.After = "each"
	web.Provisioners = []vagrantfile.Provisioner{shell("a", "echo A"), shell("b", "echo B"), each}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	up := p.must("up")
	indexOfAll(t, up.out, "echo A", "echo EACH", "echo B", "echo EACH")
}

func TestProvisionerFailureKeepsTheMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Provisioners = []vagrantfile.Provisioner{shell("boom", "echo before\nexit 3"), shell("after", "echo not-reached")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "stderr", res.errOut, "boom")
	lacks(t, "stdout", res.out, "not-reached")
	// a provisioner that failed doesn't make --destroy-on-error remove a running machine
	contains(t, "status", p.must("status").out, "running")
}

func TestShellOptions(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	good := shell("opts", "echo one")
	good.Options["privileged"] = false
	good.Options["env"] = map[string]any{"A": "1"}
	good.Options["args"] = "x 'y z'"
	good.Options["upload_path"] = "/tmp/x.sh"
	web.Provisioners = []vagrantfile.Provisioner{good}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	res := p.must("up")
	contains(t, "warning", res.errOut, "upload_path")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	sh := spec.Machines[0].Provisioners[0].Shell
	if sh == nil || sh.Privileged || sh.Env["A"] != "1" || strings.Join(sh.Args, "|") != "x|y z" {
		t.Errorf("shell provisioner: %+v", sh)
	}

	// unknown options and types are refused by name
	bad := shell("bad", "echo")
	bad.Options["frobnicate"] = true
	web.Provisioners = []vagrantfile.Provisioner{bad, {Type: "puppet", Name: "pp", Line: 12}}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{web}}
	res = p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "message", res.errOut, "frobnicate", "Vagrantfile:12", "puppet", "2 problems")
}

// envNameOf reads the environment name from the project's record.
func envNameOf(t *testing.T, p *run) string {
	t.Helper()
	rec, ok, err := readRecord(p.dir)
	if err != nil || !ok {
		t.Fatalf("no record: %v", err)
	}
	return rec.Name
}

func TestSyncedFoldersAndNetworks(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Folders = []vagrantfile.Folder{
		{Host: ".", Guest: "/vagrant"},
		{Host: "src", Guest: "/srv/src", Type: "rsync", Line: 4},
		{Host: "data", Guest: "/data", Type: "nfs", Line: 5},
	}
	web.Networks = []vagrantfile.Network{{Kind: "forwarded_port", Guest: 80, Host: 8081, Line: 6, Protocol: "tcp"}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	for _, d := range []string{"src", "data"} {
		_ = os.Mkdir(filepath.Join(p.dir, d), 0o755)
	}
	res := p.must("up")
	if strings.Count(res.errOut, "Warning:") != 1 || !strings.Contains(res.errOut, "rsync") {
		t.Errorf("each kind of unsupported folder type is noted once:\n%s", res.errOut)
	}
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if spec.ProjectPath != api.HostPath(p.dir) {
		t.Errorf("project path %q, want %q", spec.ProjectPath, p.dir)
	}
	if got := len(spec.Machines[0].SyncedFolders); got != 3 {
		t.Errorf("%d synced folders", got)
	}
	if got := len(spec.Machines[0].Networks); got != 1 {
		t.Errorf("%d networks", got)
	}
	// the owner is the owner of the project folder
	if spec.Owner.UID != os.Getuid() {
		t.Errorf("owner %+v", spec.Owner)
	}
	port := p.must("port")
	contains(t, "port", port.out, "80")
	contains(t, "port --guest", p.must("port", "--guest", "80").out, "8081")
	if p.do("port", "--guest", "81").code != 1 {
		t.Error("a guest port that isn't forwarded must fail")
	}
}

func TestOwnerRules(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mk := func(env map[string]string, euid, egid int) *session {
		a := New("vagrant")
		a.Getenv = func(k string) string { return env[k] }
		a.Geteuid = func() int { return euid }
		a.Getegid = func() int { return egid }
		return &session{a: a}
	}
	// a folder of an ordinary user: its owner
	me := os.Getuid()
	if me != 0 {
		if o := mk(nil, 0, 0).ownerOf(dir); o.UID != me {
			t.Errorf("owner of an ordinary folder: %+v", o)
		}
	}
	// root's folder (what /mnt/c shows): the sudo user, else ourselves, else root
	root := t.TempDir()
	if me == 0 {
		if o := mk(map[string]string{"SUDO_UID": "1000", "SUDO_GID": "1001"}, 0, 0).ownerOf(root); o != (api.Owner{UID: 1000, GID: 1001}) {
			t.Errorf("sudo user: %+v", o)
		}
		if o := mk(nil, 0, 0).ownerOf(root); o.UID != 0 {
			t.Errorf("real root: %+v", o)
		}
		if o := mk(map[string]string{"SUDO_UID": "0", "SUDO_GID": "0"}, 0, 0).ownerOf(root); o.UID != 0 {
			t.Errorf("sudo from root: %+v", o)
		}
		if o := mk(nil, 1234, 1235).ownerOf(root); o != (api.Owner{UID: 1234, GID: 1235}) {
			t.Errorf("a user working in a root-owned folder: %+v", o)
		}
	} else {
		t.Log("not root: the root-owned cases are covered by TestOwnerOfRootOwnedFolder")
	}
}

func TestOwnerOfRootOwnedFolder(t *testing.T) {
	// ownerOf reads the folder's owner with fileOwner; replace it to model /mnt/c.
	defer func(f func(string) (int, int)) { statOwner = f }(statOwner)
	statOwner = func(string) (int, int) { return 0, 0 }
	mk := func(env map[string]string, euid, egid int) *session {
		a := New("vagrant")
		a.Getenv = func(k string) string { return env[k] }
		a.Geteuid = func() int { return euid }
		a.Getegid = func() int { return egid }
		return &session{a: a}
	}
	cases := []struct {
		name string
		env  map[string]string
		euid int
		want api.Owner
	}{
		{"sudo user", map[string]string{"SUDO_UID": "1000", "SUDO_GID": "1001"}, 0, api.Owner{UID: 1000, GID: 1001}},
		{"a user in a root-owned folder", nil, 1234, api.Owner{UID: 1234, GID: 1234}},
		{"plain root stays root", nil, 0, api.Owner{UID: 0, GID: 0}},
		{"sudo from the root account", map[string]string{"SUDO_UID": "0", "SUDO_GID": "0"}, 0, api.Owner{}},
	}
	for _, c := range cases {
		if got := mk(c.env, c.euid, 1234).ownerOf("/mnt/c/x"); got.UID != c.want.UID {
			t.Errorf("%s: %+v, want uid %d", c.name, got, c.want.UID)
		}
	}
}

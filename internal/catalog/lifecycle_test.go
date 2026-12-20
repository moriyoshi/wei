package catalog

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

const goodLifecycle = `
launcher:
  unit: demo.service
  restart_timeout: 120
ready:
  tcp: 5432
  exec: [demo-ping, -q]
data: /var/lib/demo
hooks:
  first_start: { script: first-start.sh, timeout: 600 }
  configure: { script: configure.sh }
  backup: { script: backup.sh, timeout: 7200 }
  restore: { script: restore.sh, from: ["1.35", "1.36"] }
  upgrade: { script: upgrade.sh, from: ["1.36"] }
`

func TestALifecycleIsReadStrictly(t *testing.T) {
	l, ps := ParseLifecycle([]byte(goodLifecycle), nil)
	if len(ps) > 0 || l == nil {
		t.Fatalf("%v", ps)
	}
	if l.Launcher == nil || l.Launcher.Unit != "demo.service" || l.Launcher.RestartTimeout != 120 || l.Ready.TCP != 5432 || l.Data != "/var/lib/demo" {
		t.Fatalf("%+v", l)
	}
	var names []string
	for _, h := range l.Hooks {
		names = append(names, h.Name)
	}
	if got := strings.Join(names, ","); got != "first_start,configure,backup,restore,upgrade" {
		t.Errorf("the hooks are in a fixed order, not the author's or the alphabet's: %s", got)
	}
	if h, ok := l.Hook("restore"); !ok || strings.Join(h.From, ",") != "1.35,1.36" {
		t.Errorf("%+v", h)
	}
	if h, _ := l.Hook("configure"); h.HookTimeout() != 120 {
		t.Errorf("the default of configure is 120 seconds: %d", h.HookTimeout())
	}
	if h, _ := l.Hook("first_start"); h.HookTimeout() != 600 {
		t.Errorf("%d", h.HookTimeout())
	}
	d := l.Describe()
	if d == nil || d.Launcher.Unit != "demo.service" || d.Hooks["upgrade"].Script != "upgrade.sh" || d.Hooks["upgrade"].From[0] != "1.36" {
		t.Errorf("%+v", d)
	}
	// A launcher alone, a hook alone and nothing at all are valid in a box that is not a catalog entry (no `ready` is required there).
	for _, ok := range []string{"launcher: {unit: a.service}", "hooks: {first_start: {script: a.sh}}", "data: /x"} {
		if l, ps := ParseLifecycle([]byte(ok), nil); len(ps) > 0 || l == nil {
			t.Errorf("%s: %v", ok, ps)
		}
	}
}

func TestALifecycleRefusalsNameTheirPointer(t *testing.T) {
	long := strings.Repeat("a", 65)
	cases := []struct {
		name, yaml, ptr, reason string
	}{
		{"not a mapping", "[a]", "/lifecycle", "mapping"},
		{"an unknown key", "owner: root", "/lifecycle/owner", "unknown field"},
		{"an unknown key of the launcher", "launcher: {unit: a.service, nice: 1}", "/lifecycle/launcher/nice", "unknown field"},
		{"a launcher with no unit", "launcher: {}", "/lifecycle/launcher/unit", "required"},
		{"a bad unit", "launcher: {unit: a}", "/lifecycle/launcher/unit", "systemd service unit"},
		{"a unit that is a path", "launcher: {unit: ../a.service}", "/lifecycle/launcher/unit", "systemd service unit"},
		{"an exec launcher", "launcher: {exec: [/bin/a]}", "/lifecycle/launcher/exec", "not supported yet"},
		{"a launcher with a user", "launcher: {unit: a.service, user: app}", "/lifecycle/launcher/user", "not supported yet"},
		{"a launcher with a directory", "launcher: {unit: a.service, dir: /x}", "/lifecycle/launcher/dir", "not supported yet"},
		{"a restart timeout too long", "launcher: {unit: a.service, restart_timeout: 1801}", "/lifecycle/launcher/restart_timeout", "1 to 1800"},
		{"a negative restart timeout", "launcher: {unit: a.service, restart_timeout: -1}", "/lifecycle/launcher/restart_timeout", "1 to 1800"},
		{"a relative data path", "data: var/lib", "/lifecycle/data", "absolute"},
		{"a data path with ..", "data: /var/../etc", "/lifecycle/data", "absolute"},
		{"a bad port", "ready: {tcp: 70000}", "/lifecycle/ready/tcp", "not a port"},
		{"an empty command", "ready: {exec: [\"\"]}", "/lifecycle/ready/exec/0", "empty"},
		{"an unknown hook", "hooks: {reboot: {script: a.sh}}", "/lifecycle/hooks/reboot", "not a hook"},
		{"a hook with no script", "hooks: {configure: {}}", "/lifecycle/hooks/configure/script", "required"},
		{"a script that is a path", "hooks: {configure: {script: ../a.sh}}", "/lifecycle/hooks/configure/script", "never a path"},
		{"a script in a folder", "hooks: {configure: {script: d/a.sh}}", "/lifecycle/hooks/configure/script", "never a path"},
		{"an absolute script", "hooks: {configure: {script: /a.sh}}", "/lifecycle/hooks/configure/script", "never a path"},
		{"a script name that is too long", "hooks: {configure: {script: " + long + "}}", "/lifecycle/hooks/configure/script", "never a path"},
		{"a script that starts with a dot", "hooks: {configure: {script: .a}}", "/lifecycle/hooks/configure/script", "never a path"},
		{"a script of two hooks", "hooks: {configure: {script: a.sh}, backup: {script: a.sh}}", "/lifecycle/hooks/configure/script", "each hook has a file of its own"},
		{"a configure timeout over its most", "hooks: {configure: {script: a.sh, timeout: 601}}", "/lifecycle/hooks/configure/timeout", "1 to 600"},
		{"a first start timeout over its most", "hooks: {first_start: {script: a.sh, timeout: 3601}}", "/lifecycle/hooks/first_start/timeout", "1 to 3600"},
		{"a backup timeout over its most", "hooks: {backup: {script: a.sh, timeout: 7201}}", "/lifecycle/hooks/backup/timeout", "1 to 7200"},
		{"a negative timeout", "hooks: {backup: {script: a.sh, timeout: -5}}", "/lifecycle/hooks/backup/timeout", "1 to 7200"},
		{"from on another hook", "hooks: {configure: {script: a.sh, from: [\"1\"]}}", "/lifecycle/hooks/configure/from", "upgrade and restore"},
		{"too many versions", "hooks: {upgrade: {script: a.sh, from: [" + strings.TrimSuffix(strings.Repeat(`"1",`, 17), ",") + "]}}", "/lifecycle/hooks/upgrade/from", "at most 16"},
		{"a version that is not one", "hooks: {upgrade: {script: a.sh, from: [\"1 2\"]}}", "/lifecycle/hooks/upgrade/from/0", "not a version"},
		{"a version that is too long", "hooks: {upgrade: {script: a.sh, from: [\"" + long + "\"]}}", "/lifecycle/hooks/upgrade/from/0", "not a version"},
		{"a control character in a version", "hooks: {upgrade: {script: a.sh, from: [\"1\\u0007\"]}}", "/lifecycle/hooks/upgrade/from/0", "not a version"},
		{"too large", "data: /" + strings.Repeat("a", 9000), "/lifecycle", "at most"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, ps := ParseLifecycle([]byte(c.yaml), nil)
			if l != nil {
				t.Fatal("taken")
			}
			for _, p := range ps {
				if p.Pointer == c.ptr && strings.Contains(p.Reason, c.reason) {
					return
				}
			}
			t.Fatalf("want %s ~ %q; got %v", c.ptr, c.reason, ps)
		})
	}
	// ready.tcp is checked against the service's ports when the caller has them.
	if _, ps := ParseLifecycle([]byte("ready: {tcp: 1}"), nil); len(ps) != 0 {
		t.Errorf("%v", ps)
	}
}

// The old spelling of what moved into the lifecycle is refused naming the new place, so that nothing is read twice.
func TestWhatMovedIntoTheLifecycleIsRefusedNamingTheNewPlace(t *testing.T) {
	cases := []struct {
		name, from, to, ptr, reason string
	}{
		{"service.unit", "service:\n", "service:\n  unit: demo.service\n", "/service/unit", "moved to /lifecycle/launcher/unit"},
		{"service.ready", "service:\n", "service:\n  ready: {tcp: 5432}\n", "/service/ready", "moved to /lifecycle/ready"},
		{"service.data", "service:\n", "service:\n  data: /var/lib/demo\n", "/service/data", "moved to /lifecycle/data"},
		{"first_boot", "service:\n", "first_boot:\n  - script: first-boot.sh\nservice:\n", "/first_boot", "moved to /lifecycle/hooks/first_start"},
		{"first_boot with an inline script", "service:\n", "first_boot:\n  - run: \"#!/bin/sh\\ntrue\"\nservice:\n", "/first_boot", "moved to /lifecycle/hooks/first_start"},
		{"a top-level ready", "service:\n", "ready: {tcp: 1}\nservice:\n", "/ready", "lifecycle.ready"},
		{"no lifecycle at all in a service", "lifecycle:\n  launcher:\n    unit: demo.service\n  ready:\n    tcp: 5432\n    exec: [demo-ping, -q]\n  data: /var/lib/demo\n  hooks:\n    first_start: { script: first-start.sh }\n", "", "/lifecycle", "required for a service"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(serviceEntry, c.from, c.to, 1)
			if text == serviceEntry {
				t.Fatal("the case changes nothing")
			}
			e, ps := Parse([]byte(text), "demo")
			if e != nil {
				t.Fatal("taken")
			}
			for _, p := range ps {
				if p.Pointer == c.ptr && strings.Contains(p.Reason, c.reason) {
					return
				}
			}
			t.Fatalf("want %s ~ %q; got %v", c.ptr, c.reason, ps)
		})
	}
}

// A hook is a file of the entry's folder: a missing file, a file that is not a regular file and an entry that is a lone file are refused
// naming the hook's script.
func TestAHookIsAFileOfTheEntrysFolder(t *testing.T) {
	load := func(fsys fstest.MapFS) []Problem {
		_, ps := Load(fsys, "test")
		return ps
	}
	if ps := load(fstest.MapFS{"demo/entry.yaml": {Data: []byte(serviceEntry)}}); len(ps) != 1 || ps[0].Pointer != "/lifecycle/hooks/first_start/script" || !strings.Contains(ps[0].Reason, "first-start.sh") {
		t.Errorf("a missing script: %v", ps)
	}
	if ps := load(fstest.MapFS{"demo.yaml": {Data: []byte(serviceEntry)}}); len(ps) != 1 || !strings.Contains(ps[0].Reason, "a hook is a script of the entry's folder") {
		t.Errorf("an entry that is a lone file: %v", ps)
	}
	if ps := load(fstest.MapFS{"demo/entry.yaml": {Data: []byte(serviceEntry)}, "demo/first-start.sh": {Data: []byte(serviceHook), Mode: fs.ModeSymlink | 0o777}}); len(ps) != 1 {
		t.Errorf("a script that is not a regular file: %v", ps)
	}
	if ps := load(fstest.MapFS{"demo/entry.yaml": {Data: []byte(serviceEntry)}, "demo/first-start.sh": {Data: []byte(serviceHook)}}); len(ps) != 0 {
		t.Errorf("the good one: %v", ps)
	}
}

func TestTheBuildPutsTheHooksInTheImageAsRootOnly(t *testing.T) {
	e := loadFolder(t, "demo", strings.Replace(serviceEntry, "first_start: { script: first-start.sh }", "first_start: { script: first-start.sh }\n    configure: { script: configure.sh }", 1),
		map[string]string{"first-start.sh": serviceHook, "configure.sh": "#!/bin/sh\ntrue\n"})
	p, err := e.Plan("", "", "amd64")
	if err != nil || len(p.Hooks) != 2 {
		t.Fatalf("%v %+v", err, p)
	}
	b, err := HooksArchive(p.Hooks)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(b))
	got := map[string]int64{}
	modes := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h.Size
		modes[h.Name] = h.Mode
		if h.Uid != 0 || h.Gid != 0 {
			t.Errorf("%s is not root's", h.Name)
		}
	}
	if modes["./"] != 0o755 || modes["first-start.sh"] != 0o700 || modes["configure.sh"] != 0o700 || got["first-start.sh"] != int64(len(serviceHook)) {
		t.Errorf("%v %v", got, modes)
	}
	if _, err := HooksArchive([]PlanHook{{Hook: Hook{Script: "../x"}}}); err == nil {
		t.Error("a path was taken for a script name")
	}
}

// Moving the scripts into the image changed every service's recipe: every box that was built before is outdated (`box outdated` compares
// the recipe hash the box carries with the one the entry has now), and the one entry that is not a service is not. These are the hashes the
// seven built-in entries had before the lifecycle, taken from the code of that day.
func TestEveryBuiltBoxOfAServiceIsOutdatedAfterTheLifecycleAndBaseIsNot(t *testing.T) {
	before := map[string]string{
		"base":      "d3c0bdbfb4dfa53bbf5352780b7f3f2d0a4f80de1633e0dcad8fcd709837c9b5",
		"k3s":       "9d9c719e465e07d6780101dcd19731f7e7fa373f17df93cc3584a21995a18bd6",
		"mariadb":   "025db4f07f0a5a2e7fb640aa3607a8985b4045f76293bd719662d81c9f2e5cb0",
		"nats":      "cd96a9c30ce1a05edec52b1af49627a84302cfd05a9f13cb41804819d3e6ada3",
		"postgres":  "0465f47987b4c477abdc99e4d744937f33d011a160a850b7b9304287fe68f06c",
		"rustfs":    "517de79c469cc89f5f15678d06174894a4f39f148870a29a6ba5973a37e978c4",
		"seaweedfs": "c894d4164a5a4306ffe2ea74d583f920fe40989022bfa9c5762d932639565ab4",
		"valkey":    "7a6b959a71f7685b82b3a5059ce7e86c3fd05cd769e3e396c998ea13c32dbcb4",
	}
	s := Builtin()
	for name, old := range before {
		e, ok := s.Get(name)
		if !ok {
			t.Errorf("no entry %s", name)
			continue
		}
		p, err := e.Plan("", "", "amd64")
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case name == "base" && p.RecipeHash != old:
			t.Errorf("base is not a service and must keep its recipe hash: %s", p.RecipeHash)
		case name != "base" && p.RecipeHash == old:
			t.Errorf("%s: the recipe hash is what it was before the lifecycle, so its built box would not be outdated", name)
		}
	}
}

func TestTheBuiltInServicesAreLaunchedAndSetUpByHooksOfTheirOwn(t *testing.T) {
	s := Builtin()
	for _, e := range s.Entries() {
		if e.Service == nil {
			if e.Lifecycle != nil {
				t.Errorf("%s: is not a service and has a lifecycle", e.Name)
			}
			continue
		}
		h, ok := e.Lifecycle.Hook("first_start")
		if !ok || h.Script != "first-start.sh" {
			t.Errorf("%s: %+v", e.Name, e.Lifecycle)
		}
		p, err := e.Plan("", "", "amd64")
		// k3s and valkey also have a configure step (their parameters can change later).
		wantHooks := 1
		if e.Name == "k3s" || e.Name == "valkey" {
			wantHooks = 2
		}
		if err != nil || len(p.Hooks) != wantHooks || !bytes.HasPrefix(p.Hooks[0].Text, []byte("#!/bin/sh")) {
			t.Errorf("%s: %v", e.Name, err)
		}
		tcp, _, unit := e.ReadyCheck()
		if tcp == 0 || e.Name != "postgres" && unit == "" {
			t.Errorf("%s: ready %d unit %q", e.Name, tcp, unit)
		}
		if got := e.SecretCredentialKeys(); len(got) == 0 || got[0] != "password" && e.Name != "k3s" {
			t.Errorf("%s: secret files %v", e.Name, got)
		}
	}
}

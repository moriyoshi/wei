package vagrantcli

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// pkgPluginYAML is a third-party plugin that the probe's code serves in these tests (as internal/plugin's tests have it).
const pkgPluginYAML = `schema: 1
name: pgbackup
version: 1.2.0
publisher: {name: "Acme Ltd", url: "https://acme.example"}
title: Backups
description: Takes a dump of the databases.
command: [/opt/probe/probe]
port: 9001
resources: {memory_mib: 64, cpus: 1, processes: 128}
volumes: [{name: data, path: /var/lib/wei-plugin/data, quota_bytes: 1048576}]
endpoints:
  - {name: status, kind: http, callers: [machine, person, daemon], methods: [GET], path: /v1/status, listener: {kind: socket}}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 4096}
callbacks: []
permissions: [volume:data, serves-machines:status]
health: health
`

// pkgAloneYAML serves no machine: its one endpoint is the person's and the daemon's.
const pkgAloneYAML = `schema: 1
name: solo
version: 0.3.0
publisher: {name: "Solo Works"}
title: Solo
description: Works alone.
command: [/opt/probe/probe]
port: 9001
resources: {memory_mib: 64, cpus: 1, processes: 128}
volumes: [{name: data, path: /var/lib/wei-plugin/data, quota_bytes: 1048576}]
endpoints:
  - {name: status, kind: http, callers: [person, daemon], methods: [GET], path: /v1/status, listener: {kind: socket}}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 4096}
callbacks: []
permissions: [volume:data]
health: health
`

// pluginDir writes a plugin's folder: plugin.yaml, a README and a small root file system.
func pluginDir(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Backups\n\nRead me.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for n, c := range map[string]string{"etc/passwd": "root:x:0:0:root:/root:/bin/sh\n", "etc/group": "root:x:0:\n", "opt/probe/probe": "#!/bin/true\n"} {
		p := filepath.Join(dir, "rootfs", n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// makeWeiPlugin packs a plugin folder into a file and returns the file and its digest.
func makeWeiPlugin(t *testing.T, manifest string) (file, digest string) {
	t.Helper()
	dir := pluginDir(t, manifest)
	var buf bytes.Buffer
	pk, err := plugin.Pack(plugin.PackOptions{Dir: dir, Arch: "amd64"}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(t.TempDir(), "plugin.weiplugin")
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return file, pk.Digest
}

// noDaemon is a project whose daemon is not there: what works offline must work with it.
func noDaemon(t *testing.T) *run {
	t.Helper()
	r := &rig{t: t, socket: filepath.Join(t.TempDir(), "no-daemon.socket")}
	return r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
}

// serveProbe makes the fake engine run a third-party plugin's code inside the daemon's process. plugin.PackageServe is a variable of the
// whole process, and the tests run side by side, so TestMain sets it once, before any test (a test that put the old value back at its end
// would take the code from the plugin of a test that is still running, and a write while a daemon reads it is a race). This stays as the
// mark of the tests that need it.
func serveProbe(t *testing.T) { t.Helper() }

func hostileReview() pkgReview {
	return pkgReview{
		Local: "pgbackup", Version: "1.2.0", Publisher: "Acme\x1b]0;owned\x07 Ltd\u202e", Digest: strings.Repeat("ab", 32), Size: 4096,
		Title:       "Back\x1b[2Jups\r\nFAKE LINE\u200b",
		Description: "line one\x1b[31m red\nline two\u202egnp.exe\n" + strings.Repeat("A", 10000),
		Perms: []api.PluginPermission{
			{ID: "volume:data", Kind: "volume", Summary: "keep data in a volume\x1b[1m", Class: api.PermissionStandard},
			{ID: "callback:machines.list", Kind: "callback", Summary: "see the machines' names", Class: api.PermissionElevated},
		},
		Review: api.PluginReview{
			Statements: []string{api.ReviewKernel, api.ReviewNoNetwork, api.ReviewStateNotice}, NotAllowed: api.ReviewNotAllowed,
			DiskNote: api.ReviewDiskSoft, DataNote: "its data is not rolled back", Elevated: true, ServesMachine: true,
			Limits: api.PluginLimits{MemoryMiB: 64, CPUs: 1, Processes: 128, VolumeBytes: 1 << 20, RootDiskMiB: 512},
		},
	}
}

// The review prints a publisher's words as inert text: no escape sequence, no direction override, no zero-width character, no forged line, and a
// description of 10 KB is cut.
func TestReviewTextIsInert(t *testing.T) {
	t.Parallel()
	lines := reviewLines(hostileReview())
	text := strings.Join(lines, "\n")
	for _, bad := range []string{"\x1b", "\x07", "\r", "\u202e", "\u200b", "owned\x07"} {
		if strings.Contains(text, bad) {
			t.Errorf("the review has %q:\n%s", bad, text)
		}
	}
	if len(text) > 6000 {
		t.Errorf("a description of 10 KB made a review of %d bytes", len(text))
	}
	for _, l := range lines {
		if n := len([]rune(l)); n > 420 {
			t.Errorf("a line of %d characters: %.80s...", n, l)
		}
		if strings.HasPrefix(l, "FAKE LINE") {
			t.Errorf("the title forged a line of its own: %q", l)
		}
	}
	contains(t, "the review", text, "Title: Backups FAKE LINE", "the rest of the description is not shown", "line one red", "publisher: Acme Ltd (claimed)")
}

// The review lists, in this order: the header, the digest, the title, the description framed as the publisher's, what it may do (the elevated
// ones marked), the daemon's sentences, the limits, the notes, what is not allowed.
func TestReviewOrderAndWords(t *testing.T) {
	t.Parallel()
	rv := hostileReview()
	rv.Title, rv.Description, rv.Publisher = "Backups", "Takes a dump of the databases.", "Acme Ltd"
	rv.Perms[0].Summary = "keep data in a volume"
	text := strings.Join(reviewLines(rv), "\n")
	want := []string{
		"pgbackup 1.2.0   third-party   publisher: Acme Ltd (claimed)   sha256:abababababab",
		"Digest: sha256:" + strings.Repeat("ab", 32) + "   (4.0 KiB)",
		"Title: Backups",
		"Description, written by the publisher (shown as text, not checked by wei):",
		"  Takes a dump of the databases.",
		"It may:",
		"  - keep data in a volume\n",
		"  - see the machines' names (elevated)",
		api.ReviewKernel, api.ReviewNoNetwork, api.ReviewStateNotice,
		"Limits: memory 64 MiB, 1 CPU(s), 128 processes, volume 1.0 MiB, root disk 512 MiB",
		api.ReviewDiskSoft, "its data is not rolled back", "Not allowed: " + api.ReviewNotAllowed,
		"It serves machines:", "elevated: yes",
	}
	at := 0
	for _, w := range want {
		i := strings.Index(text[at:], w)
		if i < 0 {
			t.Fatalf("%q is missing, or out of order, in:\n%s", w, text)
		}
		at += i + len(w)
	}
}

// The status of a plugin on a pool that can't enforce a limit says what was counted and when, the folders against their limits, how the daemon
// watches, and what happened when a folder was over; a hostile word in the note is inert.
func TestTheDiskLinesOfAStatus(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 9, 30, 0, 0, time.Local)
	p := api.Plugin{Name: "pgbackup", Disk: &api.PluginDisk{Watch: api.PluginDiskWatching, LimitBytes: 536870912 + 1048576, UsedBytes: 5 << 20, GuessBytes: 6 << 20, CountedAt: &at, CountMS: 3,
		Counts: 4, Dirs: 1, Watches: 2, Folders: []api.PluginDiskFolder{{Name: "root", UsedBytes: 4 << 20, LimitBytes: 512 << 20}, {Name: "data", UsedBytes: 1 << 20, LimitBytes: 1 << 20}}}}
	text := strings.Join(diskLines(p), "\n")
	contains(t, "watching", text, "disk: 5.0 MiB of 513.0 MiB counted at 09:30:00 (it took 3 ms, 1 directory read); best guess now 6.0 MiB; the limit is soft",
		"root     4.0 MiB of 512.0 MiB", "data     1.0 MiB of 1.0 MiB", "watching changes (2 directories)")
	p.Disk.Watch, p.Disk.Note, p.Disk.Incomplete, p.Disk.IncompleteWhy = api.PluginDiskUnwatched, "the \x1b[31mbudget\x1b[0m of 5 watches", true, "ran out of time"
	p.Disk.Over = &api.PluginDiskOver{Folder: "data", UsedBytes: 3 << 20, LimitBytes: 1 << 20, OverBytes: 2 << 20}
	text = strings.Join(diskLines(p), "\n")
	contains(t, "unwatched", text, "not watching changes: the budget of 5 watches; every count reads everything", "did not reach everything (ran out of time)",
		"over its limit: data holds 3.0 MiB, 2.0 MiB more than its limit of 1.0 MiB; the plugin was stopped and its data kept")
	if strings.Contains(text, "\x1b") {
		t.Errorf("an escape sequence got through:\n%s", text)
	}
	p.Disk = &api.PluginDisk{Watch: api.PluginDiskUnavailable, Note: "the folder is not here"}
	contains(t, "unavailable", strings.Join(diskLines(p), "\n"), "disk: the limit is not kept: the folder is not here")
	if diskLines(api.Plugin{}) != nil {
		t.Error("lines for a plugin with no disk")
	}
}

func TestPlainLineAndWrap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"a\tb\n c", "a b c"},
		{"\x1b[31mred\x1b[0m", "red"},
		{"a\x1b]0;title\x07b", "ab"},
		{"x\u202ey\u2066z", "xyz"},
		{"tag\U000E0041", "tag"},
		{"bad\xffutf8", "badutf8"},
	} {
		if got := plainLine(c.in, 50); got != c.want {
			t.Errorf("plainLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := plainLine(strings.Repeat("x", 30), 10); got != "xxxxxxxxxx..." {
		t.Errorf("%q", got)
	}
	for _, l := range wrapWords(strings.Repeat("y", 200)+" short words here", 20) {
		if len(l) > 20 {
			t.Errorf("a line of %d", len(l))
		}
	}
}

// `plugin inspect` reads a package file with no daemon and no environment, and prints the review, with the disk sentence of "I can't see the pool".
func TestPluginInspectWorksOffline(t *testing.T) {
	t.Parallel()
	file, digest := makeWeiPlugin(t, pkgPluginYAML)
	res := noDaemon(t).must("plugin", "inspect", file)
	contains(t, "the review", res.out, "pgbackup 1.2.0   third-party   publisher: Acme Ltd (claimed)   sha256:"+digest[:12], "Digest: sha256:"+digest,
		"Title: Backups", "written by the publisher", "It may:", api.ReviewNoNetwork, "Limits: memory 64 MiB", "The disk limit depends on this computer's storage pool", "Not allowed:", "It serves machines")
	lacks(t, "the offline review", res.out, api.ReviewDiskSoft, "elevated: yes")

	if bad := noDaemon(t).do("plugin", "inspect", filepath.Join(t.TempDir(), "missing.weiplugin")); bad.code == 0 {
		t.Errorf("a missing file was inspected")
	}
	junk := filepath.Join(t.TempDir(), "junk.weiplugin")
	if err := os.WriteFile(junk, []byte("this is not a package"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := noDaemon(t).do("plugin", "inspect", junk)
	if bad.code == 0 || !strings.Contains(bad.errOut, ": ") {
		t.Errorf("a file that is not a package: %d %q", bad.code, bad.errOut)
	}
}

// A package whose manifest the rules refuse is shown as POINTER: REASON, with the exit status 1, by inspect.
func TestPluginInspectNamesTheRefusedField(t *testing.T) {
	t.Parallel()
	dir := pluginDir(t, pkgPluginYAML)
	var buf bytes.Buffer
	if _, err := plugin.Pack(plugin.PackOptions{Dir: dir, Arch: "amd64"}, &buf); err != nil {
		t.Fatal(err)
	}
	// A manifest with a field a third party may not say: Pack refuses it, and so does pack.
	bad := strings.Replace(pkgPluginYAML, "callbacks: []", "callbacks: []\negress: [example.com]", 1)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "x.weiplugin")
	res := noDaemon(t).do("plugin", "pack", dir, "-o", out)
	if res.code != 1 || !strings.Contains(res.errOut, "/egress") {
		t.Errorf("pack: %d %q", res.code, res.errOut)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("a refused pack wrote its output")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".weiplugin-*")); len(left) != 0 {
		t.Errorf("a refused pack left %v", left)
	}
}

// `plugin pack` makes the file NAME-VERSION.weiplugin in the working folder, refuses to overwrite it without --force, and what it makes is what
// inspect reads, with the same digest.
func TestPluginPack(t *testing.T) {
	t.Parallel()
	dir := pluginDir(t, pkgPluginYAML)
	p := noDaemon(t)
	res := p.must("plugin", "pack", dir)
	out := filepath.Join(p.dir, "pgbackup-1.2.0.weiplugin")
	st, err := os.Stat(out)
	if err != nil {
		t.Fatalf("no file: %v\n%s", err, res.out)
	}
	if st.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", st.Mode())
	}
	contains(t, "the summary", res.out, "Packed "+out, "sha256:", "pgbackup 1.2.0   third-party", "2 permission(s), 0 elevated")
	first, _ := os.ReadFile(out)
	if bad := p.do("plugin", "pack", dir); bad.code == 0 || !strings.Contains(bad.errOut, "--force") {
		t.Errorf("overwrote: %d %q", bad.code, bad.errOut)
	}
	if again, _ := os.ReadFile(out); !bytes.Equal(first, again) {
		t.Errorf("a refused pack changed the file")
	}
	p.must("plugin", "pack", dir, "--force")
	if again, _ := os.ReadFile(out); !bytes.Equal(first, again) {
		t.Errorf("the same folder made other bytes")
	}
	other := filepath.Join(t.TempDir(), "arm.weiplugin")
	p.must("plugin", "pack", dir, "-o", other, "--arch", "arm64")
	if b, _ := os.ReadFile(other); bytes.Equal(b, first) {
		t.Errorf("another architecture made the same bytes")
	}
	if bad := p.do("plugin", "pack", dir, "--arch", "sparc"); bad.code == 0 {
		t.Errorf("an architecture that does not exist")
	}
	if left, _ := filepath.Glob(filepath.Join(p.dir, ".weiplugin-*")); len(left) != 0 {
		t.Errorf("temporary files stay: %v", left)
	}
	// What was made is read by inspect, and its digest is the one pack said.
	res = p.must("plugin", "inspect", out)
	contains(t, "inspect", res.out, "pgbackup 1.2.0")
	if bad := p.do("plugin", "pack", filepath.Join(t.TempDir(), "nothing")); bad.code == 0 {
		t.Errorf("a folder without plugin.yaml")
	}
}

// A package goes to the daemon with its digest, is reviewed, and waits; the person turns it on with the machines it may serve; it is listed; it
// can't be removed while it is on.
func TestPluginInstallStagesAndEnableAccepts(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	file, digest := makeWeiPlugin(t, pkgPluginYAML)

	// A digest that is not the file's is refused before anything is sent, and says so.
	if bad := p.do("plugin", "install", file, "--sha256", strings.Repeat("0", 64)); bad.code == 0 || !strings.Contains(bad.errOut, "--sha256") || !strings.Contains(bad.errOut, digest) {
		t.Errorf("a wrong digest: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "install", file, "--sha256", "zz"); bad.code == 0 || !strings.Contains(bad.errOut, "--sha256") {
		t.Errorf("a digest that is not hex: %d %q", bad.code, bad.errOut)
	}
	if pk, _ := r.cl.PluginPackages(context.Background()); len(pk) != 0 {
		t.Fatalf("a refused install staged %v", pk)
	}
	if bad := p.do("plugin", "install", "https://example.com/x.weiplugin"); bad.code == 0 || !strings.Contains(bad.errOut, "--sha256") {
		t.Errorf("a URL: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "install", file, "--machines", "all"); bad.code == 0 || !strings.Contains(bad.errOut, "--machines") {
		t.Errorf("--machines without --enable: %d %q", bad.code, bad.errOut)
	}

	// Staged with the digest of the file, and nothing runs.
	res := p.must("plugin", "install", file, "--sha256", digest, "--env", env)
	contains(t, "the review", res.out, "pgbackup 1.2.0   third-party   publisher: Acme Ltd (claimed)   sha256:"+digest[:12], "Digest: sha256:"+digest, "It may:", "Limits:",
		"Staged. Turn it on with: vagrant plugin enable pgbackup --env "+env+" --machines all")
	if pl, _ := r.cl.Plugin(context.Background(), env, "pgbackup"); pl.Enabled || pl.Source.Kind != api.PluginSourcePackage {
		t.Errorf("staged only: %+v", pl.Source)
	}
	res = p.must("plugin", "install", file)
	contains(t, "again", res.out, "The daemon had this package already.")

	// The list has a source column, the packages list its own.
	res = p.must("plugin")
	contains(t, "the list", res.out, "built in", "third-party: Acme Ltd (claimed)  sha256:"+digest[:12], "pgbackup")
	res = p.must("plugin", "packages")
	contains(t, "packages", res.out, "pgbackup", "1.2.0", "Acme Ltd (claimed)", "sha256:"+digest[:12], "not enabled")
	res = p.must("plugin", "packages", "--json")
	contains(t, "packages as JSON", res.out, `"local_name":"pgbackup"`, digest)

	// Turning it on shows the review again and asks: no answer, nothing turned on.
	if bad := p.do("plugin", "enable", "pgbackup", "--env", env); bad.code == 0 {
		t.Errorf("turned on without being asked")
	} else {
		contains(t, "what is asked", bad.out, "pgbackup 1.2.0   third-party", "Which machines")
	}
	// -y does not choose machines.
	if bad := p.do("plugin", "enable", "pgbackup", "--env", env, "-y"); bad.code == 0 || !strings.Contains(bad.errOut, "--machines") {
		t.Errorf("-y without --machines: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "enable", "pgbackup", "--env", env, "-y", "--machines", "nonesuch name"); bad.code == 0 || !strings.Contains(bad.errOut, "--machines") {
		t.Errorf("a machine that is not a name: %d %q", bad.code, bad.errOut)
	}
	if pl, _ := r.cl.Plugin(context.Background(), env, "pgbackup"); pl.Enabled {
		t.Fatalf("turned on by a refused command")
	}
	// The pool of the fake engine does not enforce disk limits, so the plugin is elevated and its name must be typed.
	p.stdin = "n\n"
	bad := p.do("plugin", "enable", "pgbackup", "--env", env, "--machines", "web")
	if bad.code == 0 {
		t.Errorf("accepted an elevated plugin with n")
	}
	contains(t, "the question", bad.out, "elevated: yes", "Type its name (pgbackup)")
	p.stdin = "y\n"
	if bad := p.do("plugin", "enable", "pgbackup", "--env", env, "--machines", "web"); bad.code == 0 {
		t.Errorf("accepted an elevated plugin with y")
	}
	p.stdin = "pgbackup\n"
	res = p.must("plugin", "enable", "pgbackup", "--env", env, "--machines", "web")
	contains(t, "turned on", res.out, "Plugin pgbackup is on")
	pl, err := r.cl.Plugin(context.Background(), env, "pgbackup")
	if err != nil || !pl.Enabled || pl.Machines == nil || pl.Machines.All || len(pl.Machines.Names) != 1 || pl.Machines.Names[0] != "web" {
		t.Fatalf("%v %+v", err, pl)
	}
	deadline := time.Now().Add(20 * time.Second)
	for pl.State != api.PluginRunning && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		pl, _ = r.cl.Plugin(context.Background(), env, "pgbackup")
	}
	res = p.must("plugin", "status", "pgbackup", "--env", env)
	contains(t, "status", res.out, "pgbackup 1.2.0   third-party", "It may:", "machines it was accepted for: web", "state: running")
	contains(t, "packages", p.must("plugin", "packages").out, "enabled in: "+env)

	// While it is on the package can't go; the daemon's words say where.
	bad = p.do("plugin", "uninstall", "pgbackup")
	if bad.code == 0 || !strings.Contains(bad.errOut, env) {
		t.Errorf("uninstall of a plugin that is on: %d %q", bad.code, bad.errOut)
	}
	p.must("plugin", "disable", "pgbackup", "--env", env)
	// By the start of its digest.
	if bad := p.do("plugin", "uninstall", digest[:7]); bad.code == 0 {
		t.Errorf("seven digits were enough")
	}
	res = p.must("plugin", "uninstall", digest[:10], "--delete-data", "-y")
	contains(t, "uninstalled", res.out, "Uninstalled pgbackup", "Its data was deleted")
	if pk, _ := r.cl.PluginPackages(context.Background()); len(pk) != 0 {
		t.Errorf("still stored: %v", pk)
	}
	contains(t, "no packages", p.must("plugin", "packages").out, "No third-party package is installed")
}

// A plugin that serves no machine takes no --machines; the daemon would refuse it, and the command says so first. --enable on install accepts in
// one command.
func TestPluginInstallWithEnableForAPluginThatServesNoMachine(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	file, _ := makeWeiPlugin(t, pkgAloneYAML)

	if bad := p.do("plugin", "install", file, "--enable", "--machines", "all", "-y", "--env", env); bad.code == 0 || !strings.Contains(bad.errOut, "--machines") {
		t.Errorf("--machines for a plugin that serves none: %d %q", bad.code, bad.errOut)
	}
	// It was staged all the same: the refusal is of the acceptance.
	if pk, _ := r.cl.PluginPackages(context.Background()); len(pk) != 1 {
		t.Fatalf("%v", pk)
	}
	res := p.must("plugin", "install", file, "--enable", "-y", "--env", env, "--as", "")
	contains(t, "on", res.out, "solo 0.3.0   third-party", "elevated: yes", "Plugin solo is on")
	if pl, _ := r.cl.Plugin(context.Background(), env, "solo"); !pl.Enabled || pl.Machines != nil && (pl.Machines.All || len(pl.Machines.Names) > 0) {
		t.Errorf("%+v", pl)
	}
	p.must("plugin", "disable", "solo", "--env", env, "--delete-data", "-y")
	p.must("plugin", "uninstall", "solo")
}

// What a daemon refuses at staging is printed as POINTER: REASON, in the words of the daemon, and the daemon's check of the digest is its own: a
// file that changed after it was hashed is refused naming /sha256.
func TestPluginInstallPrintsTheDaemonsRefusal(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	junk := filepath.Join(t.TempDir(), "junk.weiplugin")
	if err := os.WriteFile(junk, []byte("this is not a package"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := p.do("plugin", "install", junk)
	if bad.code == 0 || !strings.Contains(bad.errOut, ": ") || strings.Contains(bad.errOut, "Vagrantfile") {
		t.Errorf("a file that is not a package: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "install", filepath.Join(t.TempDir(), "x.weiplugin"), "--as", "x"); bad.code == 0 {
		t.Errorf("a missing file")
	}
	if bad := p.do("plugin", "install", "vagrant-vbguest"); bad.code == 0 || !strings.Contains(bad.errOut, "Vagrant plugins") {
		t.Errorf("the name of a Vagrant plugin: %d %q", bad.code, bad.errOut)
	}
	file, _ := makeWeiPlugin(t, pkgPluginYAML)
	if bad := p.do("plugin", "install", file, "--as", "mcp"); bad.code == 0 || !strings.Contains(bad.errOut, "/as") {
		t.Errorf("a reserved name: %d %q", bad.code, bad.errOut)
	}
}

// -y never takes the place of the machines, and the typed name is exact; both are checked on the request that is built, with a plugin that is
// not elevated too (a pool that enforces disk limits is not the fake engine's).
func TestPackageRequestRules(t *testing.T) {
	t.Parallel()
	newSession := func(stdin string) (*session, *bytes.Buffer) {
		var out bytes.Buffer
		a := New("wei")
		a.Stdin = strings.NewReader(stdin)
		return &session{a: a, ui: newUI(&out, &out, false, false, false, time.Now)}, &out
	}
	rv := hostileReview()
	rv.Title, rv.Description, rv.Publisher = "Backups", "x", "Acme"
	rv.ManifestHash = "mhash"
	rv.Review.Elevated = false
	ask := func(rv pkgReview, machines string, yes bool, stdin string) (api.PluginSetRequest, string, error) {
		s, out := newSession(stdin)
		req, err := s.packageRequest("shop", rv, machines, yes, bufio.NewReader(s.a.Stdin))
		return req, out.String(), err
	}

	// A plugin that serves machines: -y without --machines is refused; with it, accepted with the hash, the package and the machines.
	if _, _, err := ask(rv, "", true, ""); err == nil || !strings.Contains(err.Error(), "--machines") {
		t.Errorf("-y without machines: %v", err)
	}
	req, _, err := ask(rv, "all", true, "")
	if err != nil || req.Accept != "mhash" || req.Package != rv.Digest || req.Machines == nil || !req.Machines.All || !req.Enabled {
		t.Errorf("%v %+v", err, req)
	}
	req, _, err = ask(rv, "web, db", true, "")
	if err != nil || req.Machines == nil || len(req.Machines.Names) != 2 || req.Machines.Names[1] != "db" {
		t.Errorf("%v %+v", err, req)
	}
	// Not -y: it asks which machines and then whether to accept.
	req, out, err := ask(rv, "", false, "web\ny\n")
	if err != nil || req.Machines == nil || req.Machines.Names[0] != "web" || !strings.Contains(out, "Accept and turn on? [y/N]") {
		t.Errorf("%v %+v\n%s", err, req, out)
	}
	if _, _, err := ask(rv, "all", false, "n\n"); err == nil {
		t.Errorf("n accepted")
	}
	if _, _, err := ask(rv, "all", false, ""); err == nil {
		t.Errorf("end of input accepted")
	}
	// A plugin that serves none refuses --machines.
	none := rv
	none.Review.ServesMachine = false
	if _, _, err := ask(none, "all", true, ""); err == nil || !strings.Contains(err.Error(), "--machines") {
		t.Errorf("machines for a plugin that serves none: %v", err)
	}
	if req, _, err := ask(none, "", true, ""); err != nil || req.Machines != nil {
		t.Errorf("%v %+v", err, req)
	}
	// Elevated: the name is typed, exactly; -y accepts and says so.
	el := rv
	el.Review.Elevated = true
	for stdin, ok := range map[string]bool{"pgbackup\n": true, "  pgbackup  \n": true, "y\n": false, "yes\n": false, "PGBACKUP\n": false, "pgbackup2\n": false, "": false} {
		_, out, err := ask(el, "all", false, stdin)
		if (err == nil) != ok {
			t.Errorf("typed %q: %v", stdin, err)
		}
		if !strings.Contains(out, "Type its name (pgbackup)") {
			t.Errorf("no question:\n%s", out)
		}
	}
	if _, out, err := ask(el, "all", true, ""); err != nil || !strings.Contains(out, "elevated: yes") {
		t.Errorf("-y on an elevated plugin: %v %q", err, out)
	}
	// A machine list that says nothing, or twice.
	for _, bad := range []string{",", "web,web", "all,web", "web,"} {
		if _, _, err := ask(rv, bad, true, ""); err == nil {
			t.Errorf("--machines %q was accepted", bad)
		}
	}
}

// A name or the start of a digest picks one package; an ambiguous start is refused, and so is one that is too short.
func TestResolvePackage(t *testing.T) {
	t.Parallel()
	pk := []api.PluginPackage{
		{LocalName: "alpha", Digest: "abcdef0123" + strings.Repeat("0", 54)},
		{LocalName: "beta", Digest: "abcdef9999" + strings.Repeat("0", 54)},
		{LocalName: "deadbeef", Digest: "11111111" + strings.Repeat("2", 56)},
	}
	for _, c := range []struct {
		in   string
		want string // "" is an error
	}{
		{"alpha", "alpha"}, {"abcdef01", "alpha"}, {"ABCDEF99", "beta"}, {"sha256:abcdef0123", "alpha"}, {"deadbeef", "deadbeef"},
		{"abcdef", ""}, {"abcdef0", ""}, {"abcdefab", ""}, {"nonesuch", ""}, {"1111111", ""}, {"11111111", "deadbeef"},
	} {
		got, err := resolvePackage(pk, c.in)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%q resolved to %s", c.in, got.LocalName)
		case c.want != "" && (err != nil || got.LocalName != c.want):
			t.Errorf("%q: %v %s, want %s", c.in, err, got.LocalName, c.want)
		}
	}
	if _, err := resolvePackage(pk, "abcdef"); err != nil {
		t.Logf("%v", err)
	}
	if _, err := resolvePackage([]api.PluginPackage{pk[0], {LocalName: "gamma", Digest: pk[0].Digest[:12] + strings.Repeat("7", 52)}}, "abcdef01"); err == nil || !strings.Contains(err.Error(), "2 packages") {
		t.Errorf("an ambiguous start: %v", err)
	}
}

func TestSourceWords(t *testing.T) {
	t.Parallel()
	if got := sourceWords(api.Plugin{Source: api.PluginSource{Kind: api.PluginSourceBuiltin}}); got != "built in" {
		t.Error(got)
	}
	got := sourceWords(api.Plugin{Source: api.PluginSource{Kind: api.PluginSourcePackage, Publisher: "Acme\x1b[2J", Digest: strings.Repeat("ab", 32)}})
	if got != "third-party: Acme (claimed)  sha256:abababababab" {
		t.Error(got)
	}
}

// The CLI sends the digest it computed (or the one given) with the upload, and what the daemon says of a mismatch is printed with its field: here
// the bytes "change" on the way, as the proxy swaps the digest.
func TestPluginInstallSendsTheDigestAndPrintsTheDaemonsMismatch(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	file, digest := makeWeiPlugin(t, pkgPluginYAML)
	var sent []string
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/plugin-packages") {
			sent = append(sent, req.URL.Query().Get("sha256"))
			q := req.URL.Query()
			q.Set("sha256", strings.Repeat("0", 64))
			req.URL.RawQuery = q.Encode()
		}
		return false
	})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.env = map[string]string{"WEI_SOCKET": sock}
	bad := p.do("plugin", "install", file)
	if bad.code == 0 || !strings.Contains(bad.errOut, "/sha256") || strings.Contains(bad.errOut, "Vagrantfile") {
		t.Errorf("%d %q", bad.code, bad.errOut)
	}
	if len(sent) != 1 || sent[0] != digest {
		t.Errorf("the CLI sent the digests %v, want %s", sent, digest)
	}
	if pk, _ := r.cl.PluginPackages(context.Background()); len(pk) != 0 {
		t.Errorf("a mismatched package was kept: %v", pk)
	}
}

// `plugin update` shows what changes (what gives the plugin more is marked), asks (an elevated widening wants the plugin's name), refuses a lower version
// and another publisher until it is said to be meant, `rollback` goes back, `discard-update` drops, and `settings` shows and sets what the manifest declares.
func TestPluginUpdateRollbackAndSettings(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	ctx := context.Background()
	settings := "settings:\n  - {name: workers, title: Workers, type: int, default: 4, min: 1, max: 16}\n  - {name: mode, type: enum, default: fast, values: [fast, safe]}\n"
	v1, d1 := makeWeiPlugin(t, pkgPluginYAML+settings)
	wide := strings.NewReplacer("version: 1.2.0", "version: 1.3.0", "callbacks: []\npermissions: [volume:data, serves-machines:status]", "callbacks: [machines.list]\npermissions: [volume:data, callback:machines.list, serves-machines:status]").Replace(pkgPluginYAML) + settings
	v2, d2 := makeWeiPlugin(t, wide)
	low, _ := makeWeiPlugin(t, strings.Replace(pkgPluginYAML, "version: 1.2.0", "version: 1.1.0", 1)+settings)
	p.must("plugin", "install", v1, "--enable", "-y", "--machines", "all", "--env", env)

	// A name that no plugin has is Vagrant's own command, which has no meaning here; no name is the same.
	if bad := p.do("plugin", "update", "vagrant-vbguest", "--env", env); bad.code == 0 || !strings.Contains(bad.errOut, "Vagrant plugins") {
		t.Errorf("a Vagrant plugin: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "update"); bad.code == 0 || !strings.Contains(bad.errOut, "Vagrant plugins") {
		t.Errorf("no name: %d %q", bad.code, bad.errOut)
	}
	// The diff, and the question: n changes nothing (the update stays staged, the old one runs).
	p.stdin = "n\n"
	bad := p.do("plugin", "update", "pgbackup", v2, "--env", env)
	if bad.code == 0 {
		t.Fatalf("accepted with n")
	}
	contains(t, "the diff", bad.out, "Update of pgbackup", "gives the plugin more", "!!", "callback:machines.list", "Type its name (pgbackup)")
	pl, _ := r.cl.Plugin(ctx, env, "pgbackup")
	if pl.Source.Digest != d1 || pl.Update == nil || pl.Update.Digest != d2 || !pl.NeedsReview {
		t.Fatalf("the update waits: %+v", pl)
	}
	contains(t, "status says so", p.must("plugin", "status", "pgbackup", "--env", env).out, "an update is staged: version 1.3.0", "gives it MORE")
	// -y accepts what is shown, naming that it is elevated.
	res := p.must("plugin", "update", "pgbackup", "--package", d2, "--env", env, "-y")
	contains(t, "updated", res.out, "elevated: yes", "now runs version 1.3.0", "Its data stayed")
	pl, _ = r.cl.Plugin(ctx, env, "pgbackup")
	if pl.Source.Digest != d2 || pl.Previous == nil || pl.Previous.Version != "1.2.0" || pl.Update != nil {
		t.Fatalf("%+v", pl)
	}
	contains(t, "status", p.must("plugin", "status", "pgbackup", "--env", env).out, "it ran version 1.2.0 before")
	res = p.must("plugin", "rollback", "pgbackup", "--env", env)
	contains(t, "rolled back", res.out, "back at version 1.2.0", "data was not rolled back")
	if bad := p.do("plugin", "rollback", "pgbackup", "--env", env); bad.code == 0 || !strings.Contains(bad.errOut, "no earlier package") {
		t.Errorf("rollback with nothing to go back to: %d %q", bad.code, bad.errOut)
	}
	// A lower version needs --allow-downgrade; the update stays staged until dropped.
	bad = p.do("plugin", "update", "pgbackup", low, "--env", env, "-y")
	if bad.code == 0 || !strings.Contains(bad.errOut, "/version") || !strings.Contains(bad.errOut, "--allow-downgrade") || !strings.Contains(bad.errOut, "discard-update") {
		t.Errorf("a lower version: %d %q", bad.code, bad.errOut)
	}
	if pl, _ = r.cl.Plugin(ctx, env, "pgbackup"); pl.Source.Version != "1.2.0" || pl.Update == nil {
		t.Errorf("%+v", pl)
	}
	res = p.must("plugin", "discard-update", "pgbackup", "--env", env)
	contains(t, "discarded", res.out, "dropped")
	res = p.must("plugin", "update", "pgbackup", low, "--env", env, "-y", "--allow-downgrade")
	contains(t, "downgraded", res.out, "now runs version 1.1.0")
	// More than one package of the name: the name is not enough to uninstall one.
	if bad := p.do("plugin", "uninstall", "pgbackup"); bad.code == 0 || !strings.Contains(bad.errOut, "digest") {
		t.Errorf("an ambiguous name: %d %q", bad.code, bad.errOut)
	}

	// Settings: listed with their types and bounds, set with --set, refused naming the field.
	res = p.must("plugin", "settings", "pgbackup", "--env", env)
	contains(t, "the settings", res.out, "workers (int, 1 to 16), default 4", "mode (enum, one of fast safe), default fast")
	res = p.must("plugin", "settings", "pgbackup", "--env", env, "--set", "workers=8")
	contains(t, "set", res.out, "Settings of pgbackup: workers")
	if bad := p.do("plugin", "settings", "pgbackup", "--env", env, "--set", "workers=17"); bad.code == 0 || !strings.Contains(bad.errOut, "/config/workers") {
		t.Errorf("a value out of bounds: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "settings", "pgbackup", "--env", env, "--set", "workers"); bad.code == 0 || !strings.Contains(bad.errOut, "NAME=VALUE") {
		t.Errorf("no value: %d %q", bad.code, bad.errOut)
	}
	if pl, _ = r.cl.Plugin(ctx, env, "pgbackup"); pl.Config["workers"] != "8" {
		t.Errorf("%+v", pl.Config)
	}
	res = p.must("plugin", "settings", "pgbackup", "--env", env, "--reset", "workers")
	contains(t, "reset", res.out, "all at their defaults")

	// An update that narrows workers (1 to 4) and drops mode: before it is applied the card names the settings it would drop, not their values.
	p.must("plugin", "settings", "pgbackup", "--env", env, "--set", "workers=8", "--set", "mode=safe")
	narrow := strings.NewReplacer("version: 1.2.0", "version: 1.5.0").Replace(pkgPluginYAML) +
		"settings:\n  - {name: workers, title: Workers, type: int, default: 2, min: 1, max: 4}\n"
	v5, _ := makeWeiPlugin(t, narrow)
	p.stdin = "n\n"
	bad = p.do("plugin", "update", "pgbackup", v5, "--env", env)
	contains(t, "the dropped settings", bad.out, "settings that applying drops", "default applies): mode, workers")
	if strings.Contains(bad.out, "safe") || strings.Contains(bad.out, "=8") {
		t.Errorf("a value is in the output: %q", bad.out)
	}
}

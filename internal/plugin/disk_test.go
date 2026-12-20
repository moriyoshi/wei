package plugin_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
)

// The soft disk limit at the service: a third-party plugin on a pool that can't enforce a limit is watched by the daemon. The stub engine's folders
// are real folders of the test (what a `dir` pool's would be), and the guess is the real pool's use, read every 50 ms here.

const vol = "vol-wei-plugin-pgbackup" // what the stub's volume service names the volume of pgbackup's `data`

func diskRig(t *testing.T, tweak func(*plugin.ThirdParty)) (*pkgRig, api.PluginPackage) {
	t.Helper()
	var pol plugin.ThirdParty
	if tweak != nil {
		tweak(&pol)
	}
	p := newPkgRig(t, pol)
	p.svc.SetDiskGuessEvery(50 * time.Millisecond)
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	p.eng.setMachines(running("web"))
	return p, v
}

func (p *pkgRig) view() api.Plugin {
	v, err := p.svc.View(context.Background(), "shop", "pgbackup")
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func (p *pkgRig) waitFor(what string, ok func(api.Plugin) bool) api.Plugin {
	p.t.Helper()
	for i := 0; i < 400; i++ {
		if v := p.view(); ok(v) {
			return v
		}
		time.Sleep(25 * time.Millisecond)
	}
	v := p.view()
	p.t.Fatalf("waited for %s: state %s %q disk %+v", what, v.State, v.Reason, v.Disk)
	return v
}

func fill(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
}

func counted(v api.Plugin) bool { return v.Disk != nil && v.Disk.Counts >= 1 }

func (p *pkgRig) on(v api.PluginPackage) {
	p.t.Helper()
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		p.t.Fatal(err)
	}
	p.waitFor("running", func(v api.Plugin) bool { return v.State == api.PluginRunning })
}

func TestAPluginOverItsDiskLimitIsStoppedAndItsDataKept(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.on(pk)
	v := p.waitFor("the first count", counted)
	d := v.Disk
	if d.Watch != api.PluginDiskWatching || d.Over != nil || d.LimitBytes != (512<<20)+1048576 || len(d.Folders) != 2 || d.Folders[0].Name != "root" || d.Folders[1].Name != "data" || d.Folders[1].LimitBytes != 1048576 {
		t.Fatalf("%+v", d)
	}
	if d.CountedAt == nil || !d.Full || d.Watches < 2 || d.NextCountAt == nil {
		t.Fatalf("%+v", d)
	}
	// The plugin writes 3 MiB into its 1 MiB volume. The pool's use grew, so an exact count is brought forward, finds it, and stops the plugin.
	start := time.Now()
	keep := filepath.Join(p.eng.folder("shop", "pgbackup", vol), "dump", "db.sql")
	fill(t, keep, 3<<20)
	v = p.waitFor("the plugin to be stopped", func(v api.Plugin) bool { return v.State == api.PluginError })
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("stopped after %v", took)
	}
	for _, want := range []string{"over its disk limit", `"data"`, "3.0 MiB", "2.0 MiB more than its limit of 1.0 MiB", "data kept"} {
		if want == "data kept" {
			want = "its data kept"
		}
		if !strings.Contains(v.Reason, want) {
			t.Errorf("the reason has no %q: %s", want, v.Reason)
		}
	}
	if o := v.Disk.Over; o == nil || o.Folder != "data" || o.OverBytes < 2<<20 || o.LimitBytes != 1048576 {
		t.Errorf("over: %+v", v.Disk.Over)
	}
	if len(v.Reason) > api.MaxPluginReason {
		t.Errorf("the reason is %d characters", len(v.Reason))
	}
	// Stopped, the data kept, and the volume's record is not touched.
	p.wait("the container stopped", func() bool {
		insts, _ := p.eng.PluginInstances(context.Background())
		return len(insts) == 1 && !insts[0].Running
	})
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the plugin's data was not kept: %v", err)
	}
	if len(p.vol.removed) != 0 {
		t.Errorf("a volume was removed: %v", p.vol.removed)
	}
	logged := strings.Join(p.changes(), "\n")
	if !strings.Contains(logged, "over-disk-limit pgbackup daemon failed: over its disk limit") {
		t.Errorf("the change log:\n%s", logged)
	}
	// It stays so: a restart of the machine or a reconcile does not start it.
	time.Sleep(300 * time.Millisecond)
	if v := p.view(); v.State != api.PluginError {
		t.Errorf("state %s", v.State)
	}
	// Enabled again while there is no room: counted again from the start, and stopped again.
	p.on2(pk)
	p.waitFor("stopped again", func(v api.Plugin) bool { return v.State == api.PluginError && v.Disk != nil && v.Disk.Over != nil })
	// Once there is room, enabling it again keeps it running.
	if err := os.Remove(keep); err != nil {
		t.Fatal(err)
	}
	p.on2(pk)
	p.waitFor("running with room", func(v api.Plugin) bool { return v.State == api.PluginRunning && counted(v) && v.Disk.Over == nil })
	time.Sleep(500 * time.Millisecond)
	if v := p.view(); v.State != api.PluginRunning {
		t.Errorf("state %s %s", v.State, v.Reason)
	}
}

// on2 is enable again, without waiting for it to run.
func (p *pkgRig) on2(v api.PluginPackage) {
	p.t.Helper()
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		p.t.Fatal(err)
	}
}

func TestAPluginUnderItsLimitIsLeftAlone(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.on(pk)
	p.waitFor("the first count", counted)
	fill(t, filepath.Join(p.eng.folder("shop", "pgbackup", vol), "small"), 300<<10)
	fill(t, filepath.Join(p.eng.folder("shop", "pgbackup", ""), "var", "log", "x"), 5<<20)
	// The writes bring a count forward (the pool grew), and the count finds both folders under their limits (the root has 512 MiB).
	v := p.waitFor("a second count", func(v api.Plugin) bool { return v.Disk != nil && v.Disk.Counts >= 2 })
	if v.State != api.PluginRunning || v.Disk.Over != nil {
		t.Fatalf("%s %+v", v.State, v.Disk)
	}
	if v.Disk.UsedBytes < 5<<20 || v.Disk.Folders[1].UsedBytes < 300<<10 || v.Disk.Folders[1].UsedBytes >= 1048576 {
		t.Errorf("%+v", v.Disk)
	}
	if v.Disk.GuessBytes < v.Disk.UsedBytes {
		t.Errorf("the guess is under the count: %+v", v.Disk)
	}
}

// Another program fills the disk: the pool's use grows by more than the plugin's whole limit, the guess asks for a count, the count finds the plugin
// under its limit, and nothing happens.
func TestAnotherProgramFillingTheDiskDoesNotStopAPlugin(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.on(pk)
	p.waitFor("the first count", counted)
	other := filepath.Join(p.eng.data, "somebody-else", "big")
	fill(t, other, 24<<20)
	v := p.waitFor("a count after it", func(v api.Plugin) bool { return v.Disk != nil && v.Disk.Counts >= 2 })
	if v.State != api.PluginRunning || v.Disk.Over != nil || v.Disk.UsedBytes > 1<<20 {
		t.Fatalf("%s %q %+v", v.State, v.Reason, v.Disk)
	}
	time.Sleep(300 * time.Millisecond)
	if v := p.view(); v.State != api.PluginRunning {
		t.Fatalf("stopped by somebody else's disk use: %s", v.Reason)
	}
}

// The T1b scenario's volume: links to a folder and a file of the host, to the root, loops. The count is of the volume's own files; the canary is not
// entered, not counted and not touched, and the plugin that is under its limit stays up.
func TestLinksInAPluginsVolumeAreNotFollowed(t *testing.T) {
	p, pk := diskRig(t, nil)
	canary := filepath.Join(p.eng.data, "host-canary")
	fill(t, filepath.Join(canary, "big.bin"), 24<<20)
	fill(t, filepath.Join(p.eng.data, "host-file"), 3<<20)
	hash := func() string {
		h := sha256.New()
		for _, f := range []string{filepath.Join(canary, "big.bin"), filepath.Join(p.eng.data, "host-file")} {
			fi, _ := os.Lstat(f)
			fmt.Fprintf(h, "%s %d %v\n", f, fi.Size(), fi.ModTime())
			b, _ := os.Open(f)
			_, _ = io.Copy(h, b)
			b.Close()
		}
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	before := hash()
	p.on(pk)
	p.waitFor("the first count", counted)
	dir := p.eng.folder("shop", "pgbackup", vol)
	for name, target := range map[string]string{"to-host-dir": canary, "to-host-file": filepath.Join(p.eng.data, "host-file"), "to-root": "/", "loop": "loop", "parent": ".."} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	fill(t, filepath.Join(dir, "real", "f"), 700<<10) // more than half of the volume's room: the pool grew enough to bring a count forward
	v := p.waitFor("a count with the links", func(v api.Plugin) bool {
		return v.Disk != nil && v.Disk.Counts >= 2 && v.Disk.Folders[1].UsedBytes >= 700<<10
	})
	if v.State != api.PluginRunning || v.Disk.Folders[1].UsedBytes >= 1048576 {
		t.Fatalf("%s %q: the volume holds %d bytes, which is more than it does: a link was followed", v.State, v.Reason, v.Disk.Folders[1].UsedBytes)
	}
	if hash() != before {
		t.Fatal("the host's files changed")
	}
}

func TestAPoolWhoseFoldersTheDaemonCannotSee(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.eng.mu.Lock()
	p.eng.foldersErr = engine.Unavailable("/var/lib/incus/storage-pools/default/containers/x/rootfs is not a folder the daemon can see (Incus may be on another computer)")
	p.eng.mu.Unlock()
	p.on(pk)
	v := p.waitFor("the status", func(v api.Plugin) bool { return v.Disk != nil })
	if v.Disk.Watch != api.PluginDiskUnavailable || !strings.Contains(v.Disk.Note, "another computer") || v.State != api.PluginRunning {
		t.Fatalf("%s %+v", v.State, v.Disk)
	}
	logged := strings.Join(p.changes(), "\n")
	if !strings.Contains(logged, "disk-limit pgbackup daemon failed: the soft disk limit is not kept: ") {
		t.Errorf("the change log:\n%s", logged)
	}
	// It is looked for again in a minute, not at every reconcile.
	time.Sleep(300 * time.Millisecond)
	p.eng.mu.Lock()
	calls := p.eng.folderCalls
	p.eng.mu.Unlock()
	if calls != 1 {
		t.Errorf("the folders were asked for %d times", calls)
	}
}

func TestAPoolThatEnforcesHasNoWatch(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.eng.mu.Lock()
	p.eng.pool = "btrfs"
	p.eng.mu.Unlock()
	p.svc.ForgetDiskProbe()
	p.on(pk)
	time.Sleep(300 * time.Millisecond)
	if v := p.view(); v.Disk != nil {
		t.Errorf("a pool that enforces the limit is not watched: %+v", v.Disk)
	}
	p.eng.mu.Lock()
	calls := p.eng.folderCalls
	p.eng.mu.Unlock()
	if calls != 0 {
		t.Errorf("%d", calls)
	}
}

func TestNoWatchesMeansFullWalksAndSaysSo(t *testing.T) {
	p, pk := diskRig(t, func(t *plugin.ThirdParty) { t.MaxWatches = -1 })
	p.on(pk)
	v := p.waitFor("the first count", counted)
	if v.Disk.Watch != api.PluginDiskUnwatched || !strings.Contains(v.Disk.Note, "max_watches") || v.Disk.Watches != 0 || !v.Disk.Full {
		t.Fatalf("%+v", v.Disk)
	}
	// Still kept: it is the count that is dearer.
	fill(t, filepath.Join(p.eng.folder("shop", "pgbackup", vol), "x"), 3<<20)
	p.waitFor("stopped", func(v api.Plugin) bool { return v.State == api.PluginError })
}

func TestTurningAPluginOffEndsItsWatchAndItsStatus(t *testing.T) {
	p, pk := diskRig(t, nil)
	p.on(pk)
	p.waitFor("the first count", counted)
	if _, err := p.svc.Set(context.Background(), "shop", "pgbackup", api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	if v := p.view(); v.Disk != nil || v.Enabled {
		t.Errorf("%+v", v)
	}
	// The watch is gone: what grows now is not counted (a goroutine would still be doing it).
	p.svc.Close()
}

var _ = errors.New

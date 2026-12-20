//go:build !windows

package guest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeUnit is the launcher as systemd tells about it: a start key that changes at every start, and whether it runs.
type fakeUnit struct {
	mu       sync.Mutex
	key      int
	active   bool
	restarts int
	failWith error
}

func (u *fakeUnit) start() { u.mu.Lock(); u.key++; u.active = true; u.mu.Unlock() }
func (u *fakeUnit) stop()  { u.mu.Lock(); u.active = false; u.mu.Unlock() }

// pendingRig points the state and the systemd questions at fakes, and makes a parameters directory with the box's `restart` parameters.
func pendingRig(t *testing.T) (*fakeUnit, pendingSpec, func(name, value string)) {
	t.Helper()
	hookDirs(t)
	u := &fakeUnit{active: true, key: 1}
	oldKey, oldActive, oldRestart, oldBoot := unitStartKey, unitIsActive, unitRestart, bootIDFile
	unitStartKey = func(_ context.Context, _ string) (string, bool) {
		u.mu.Lock()
		defer u.mu.Unlock()
		return "boot/" + string(rune('a'+u.key)), u.active
	}
	unitIsActive = func(context.Context, string) bool { u.mu.Lock(); defer u.mu.Unlock(); return u.active }
	unitRestart = func(context.Context, string) error {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.restarts++
		if u.failWith != nil {
			return u.failWith
		}
		u.key++
		u.active = true
		return nil
	}
	t.Cleanup(func() { unitStartKey, unitIsActive, unitRestart, bootIDFile = oldKey, oldActive, oldRestart, oldBoot })
	dir := t.TempDir()
	set := func(name, value string) {
		// As the volume service does: a new file, renamed over the old.
		tmp := filepath.Join(dir, "."+name+".tmp")
		if err := os.WriteFile(tmp, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	set("workers", "2")
	set("level", "info")
	return u, pendingSpec{Unit: "demo.service", Names: []string{"workers"}, Params: dir}, set
}

func TestAChangedRestartFileIsPendingUntilTheUnitIsLaunchedAgain(t *testing.T) {
	ctx := context.Background()
	u, spec, set := pendingRig(t)
	// The first start: the application was launched with what the files say.
	if p := recordConfigured(ctx, spec, true); len(p) != 0 {
		t.Fatalf("pending after the first start: %v", p)
	}
	// A parameter that is not a restart one changes nothing; the same text in a new file (an atomic replace) changes nothing.
	set("level", "debug")
	set("workers", "2")
	if p := currentPending(ctx, spec); len(p) != 0 {
		t.Errorf("pending without a change: %v", p)
	}
	// The answer changes and the configure step ends: the files are what the next launch reads, the application still runs the old one.
	set("workers", "8")
	if p := recordConfigured(ctx, spec, false); len(p) != 1 || p[0] != "workers" {
		t.Fatalf("pending after the configure step: %v", p)
	}
	if p := currentPending(ctx, spec); len(p) != 1 {
		t.Errorf("the next look does not say it: %v", p)
	}
	// Somebody restarts the unit (systemctl restart, a crash and its own Restart=, a reboot): a launch nobody noted, with what was configured.
	u.start()
	if p := currentPending(ctx, spec); len(p) != 0 {
		t.Errorf("a restart by anyone did not clear it: %v", p)
	}
	// And a change again, then a stop and a start (a halted machine that boots).
	set("workers", "9")
	if p := recordConfigured(ctx, spec, false); len(p) != 1 {
		t.Fatalf("%v", p)
	}
	u.stop()
	if p := currentPending(ctx, spec); len(p) != 1 {
		t.Errorf("a stopped unit is a launch: %v", p)
	}
	u.start()
	if p := currentPending(ctx, spec); len(p) != 0 {
		t.Errorf("the start after a stop did not clear it: %v", p)
	}
}

func TestAMachineWithNoRecordIsNotPendingAndAFileThatChangedBeforeTheConfigureStepIsNotMissed(t *testing.T) {
	ctx := context.Background()
	_, spec, set := pendingRig(t)
	// No record at all (a machine set up before this): adopted as it is.
	if p := currentPending(ctx, spec); len(p) != 0 {
		t.Fatalf("an old machine is pending: %v", p)
	}
	// The daemon wrote a new file and the configure step has not run yet: the application runs with the old one, so it is already pending.
	set("workers", "5")
	if p := currentPending(ctx, spec); len(p) != 1 {
		t.Errorf("a changed file was missed: %v", p)
	}
	// A box with no restart parameter, or no unit, says nothing at all.
	if p := currentPending(ctx, pendingSpec{Unit: "demo.service", Params: spec.Params}); p != nil {
		t.Errorf("%v", p)
	}
}

func TestAConfigureThatFailsDoesNotRecordWhatWasNotConfigured(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	u := &fakeUnit{active: true, key: 1}
	oldKey, oldActive := unitStartKey, unitIsActive
	unitStartKey = func(context.Context, string) (string, bool) { return "boot/x" + string(rune('a'+u.key)), u.active }
	unitIsActive = func(context.Context, string) bool { return u.active }
	t.Cleanup(func() { unitStartKey, unitIsActive = oldKey, oldActive })
	params := t.TempDir()
	if err := os.WriteFile(filepath.Join(params, "workers"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeHook(t, "configure.sh", "if [ -e \"$WEI_PARAMETERS_DIR/fail\" ]; then echo broke >&2; exit 1; fi\necho \"changed=$WEI_CHANGED running=$WEI_RUNNING\"\n")
	sess := lifecycleSession(t)
	h := start(creds, "configure.sh")
	h.Name, h.Changed = api.HookConfigure, []string{"workers"}
	h.Unit, h.Restart, h.ParametersDir = "demo.service", []string{"workers"}, params
	h.ParameterKeys = []string{"workers"}
	out, done := hookOn(t, sess, h)
	if !done.OK || len(done.Pending) != 0 || !strings.Contains(strings.Join(out, "\n"), "changed=workers running=1") {
		l, _ := os.ReadFile(markPath(launchFile))
		c, _ := os.ReadFile(markPath(configuredFile))
		t.Fatalf("%+v %q launch %s configured %s", done, out, l, c)
	}
	// The next one: the answer changed, the script fails, so nothing is recorded: the same files still differ from what was launched
	// (the application is pending, as the files say), and the failure is the hook's.
	if err := os.WriteFile(filepath.Join(params, "workers"), []byte("4"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(params, "fail"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, done = hookOn(t, sess, h)
	if done.OK || done.Pending != nil {
		t.Fatalf("a failed hook says pending: %+v", done)
	}
	// A stopped unit: WEI_RUNNING is 0.
	u.stop()
	_ = os.Remove(filepath.Join(params, "fail"))
	out, done = hookOn(t, sess, h)
	if !done.OK || !strings.Contains(strings.Join(out, "\n"), "running=0") {
		t.Errorf("%+v %q", done, out)
	}
}

func TestTheRestartModeRestartsTheUnitWaitsForTheCheckAndSaysWhatIsPending(t *testing.T) {
	if !haveTool("systemctl") {
		t.Skip("no systemctl in this machine: the restart asks systemd")
	}
	ctx := context.Background()
	u, spec, set := pendingRig(t)
	recordConfigured(ctx, spec, true)
	set("workers", "6")
	if p := recordConfigured(ctx, spec, false); len(p) != 1 {
		t.Fatalf("%v", p)
	}
	var events []api.LifecycleEvent
	say := func(ev api.LifecycleEvent) error { events = append(events, ev); return nil }
	r := &api.LifecycleRestart{Unit: spec.Unit, TimeoutSeconds: 20, Restart: spec.Names, ParametersDir: spec.Params,
		Ready: api.LifecycleReady{Exec: []string{"true"}}}
	lifecycleRestartPoll = 10 * time.Millisecond
	runRestart(ctx, r, say, func(string, ...any) {})
	last := events[len(events)-1]
	if last.Done == nil || !last.Done.OK || len(last.Done.Pending) != 0 || u.restarts != 1 {
		t.Fatalf("%+v restarts %d", last, u.restarts)
	}
	// A unit that does not restart is a failure with a sentence, and the answers are not touched.
	u.failWith = os.ErrPermission
	events = nil
	runRestart(ctx, r, say, func(string, ...any) {})
	last = events[len(events)-1]
	if last.Done == nil || last.Done.OK || !strings.Contains(last.Done.Error, "did not restart") {
		t.Errorf("%+v", last)
	}
	// A request that names something that is not a unit, or a parameter, is refused before anything is done.
	events = nil
	bad := *r
	bad.Unit = "../../etc/passwd"
	runRestart(ctx, &bad, say, func(string, ...any) {})
	if last = events[len(events)-1]; last.Done == nil || last.Done.OK || u.restarts != 2 {
		t.Errorf("%+v", last)
	}
	bad = *r
	bad.Restart = []string{"a b"}
	events = nil
	runRestart(ctx, &bad, say, func(string, ...any) {})
	if last = events[len(events)-1]; last.Done == nil || last.Done.OK || !strings.Contains(last.Done.Error, "not a parameter name") {
		t.Errorf("%+v", last)
	}
}

func TestTheStateModeRecordsTheFilesAsConfiguredWithoutAHook(t *testing.T) {
	ctx := context.Background()
	_, spec, set := pendingRig(t)
	recordConfigured(ctx, spec, true)
	set("workers", "7")
	var got api.LifecycleDone
	runState(ctx, &api.LifecycleRestart{Unit: spec.Unit, Restart: spec.Names, ParametersDir: spec.Params}, func(ev api.LifecycleEvent) error {
		if ev.Done != nil {
			got = *ev.Done
		}
		return nil
	})
	if !got.OK || len(got.Pending) != 1 || got.Pending[0] != "workers" {
		t.Errorf("%+v", got)
	}
}

// A hook says what is pending, and a restart by anyone clears it before the watch looks again: the watch has never seen the pending state, and
// still has to tell the daemon that it is gone.
func TestTheWatchTellsThatPendingEndedWhichOnlyAHookHadReported(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u, spec, set := pendingRig(t)
	recordConfigured(ctx, spec, true)
	f := &fakeApp{booted: true, listening: true}
	p := f.probe(api.LifecycleReady{TCP: 5432})
	p.pending = func(ctx context.Context) []string { return currentPending(ctx, spec) }
	reports := make(chan api.LifecycleReport, 16)
	go func() {
		_ = watchLifecycle(ctx, p, 300*time.Millisecond, time.Hour, func(r api.LifecycleReport) error { reports <- r; return nil })
	}()
	select {
	case r := <-reports:
		if len(r.Pending) != 0 {
			t.Fatalf("%+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no first report")
	}
	set("workers", "9")
	if got := recordConfigured(ctx, spec, false); len(got) != 1 { // the configure hook ended; the daemon is told by its done line
		t.Fatalf("pending after the hook: %v", got)
	}
	u.start() // somebody restarts the unit; the watch does not look in between
	select {
	case r := <-reports:
		if len(r.Pending) != 0 {
			t.Errorf("%+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not say that nothing is pending any more")
	}
}

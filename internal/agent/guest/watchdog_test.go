package guest

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

type wdFixture struct {
	t        *testing.T
	m        *muxState
	w        *watchdog
	start    time.Time
	restarts int
	busy     string
	logs     strings.Builder
	mu       sync.Mutex
}

func newWD(t *testing.T) *wdFixture {
	f := &wdFixture{t: t, start: time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)}
	f.m = newMuxState(f.start)
	dir := t.TempDir()
	f.w = newWatchdog(f.m, Options{StateDir: dir, Log: log.New(&lockedWriter{f}, "", 0), Watchdog: WatchdogOptions{
		Restarter: func(context.Context) error { f.restarts++; return nil },
		Busy:      func() (string, error) { return f.busy, nil },
	}})
	return f
}

type lockedWriter struct{ f *wdFixture }

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	return l.f.logs.Write(p)
}

func (f *wdFixture) at(d time.Duration) { f.w.step(context.Background(), f.start.Add(d)) }

func TestWatchdogRestartsThreeTimesWithGrowingPauses(t *testing.T) {
	f := newWD(t)
	f.at(89 * time.Second)
	if f.restarts != 0 {
		t.Fatal("restarted before the grace time")
	}
	f.at(91 * time.Second)
	if f.restarts != 1 {
		t.Fatalf("restarts %d at 91 s", f.restarts)
	}
	f.at(91*time.Second + 3*time.Minute - time.Second) // just before the first pause (3 min) is over
	if f.restarts != 1 {
		t.Fatal("restarted again too soon")
	}
	f.at(91*time.Second + 3*time.Minute)
	if f.restarts != 2 {
		t.Fatalf("restarts %d after the first pause", f.restarts)
	}
	second := 91*time.Second + 3*time.Minute
	f.at(second + 6*time.Minute - time.Second) // the second pause is 6 min
	if f.restarts != 2 {
		t.Fatal("restarted again too soon (second pause)")
	}
	f.at(second + 6*time.Minute)
	if f.restarts != 3 {
		t.Fatalf("restarts %d", f.restarts)
	}
	f.at(60 * time.Minute)
	if f.restarts != 3 {
		t.Fatal("restarted a fourth time")
	}
	if !strings.Contains(f.logs.String(), "stopping until a session connects") {
		t.Fatalf("no giving-up line in the log:\n%s", f.logs.String())
	}
	if n, _, given := f.w.stats(); n != 3 || !given {
		t.Fatal(n, given)
	}
}

func TestWatchdogLeavesAConnectedSessionAlone(t *testing.T) {
	f := newWD(t)
	f.m.attach()
	f.at(time.Hour)
	if f.restarts != 0 {
		t.Fatal("restarted with a session connected")
	}
	f.m.detach() // lastGone is now (real time); the test clock is far earlier
	f.m.mu.Lock()
	f.m.lastGone = f.start.Add(time.Hour)
	f.m.mu.Unlock()
	f.at(time.Hour + 80*time.Second)
	if f.restarts != 0 {
		t.Fatal("restarted before the grace time after the session ended")
	}
	f.at(time.Hour + 100*time.Second)
	if f.restarts != 1 {
		t.Fatalf("restarts %d", f.restarts)
	}
}

func TestWatchdogRespectsAGoodbyeOnPurpose(t *testing.T) {
	for _, reason := range []int{mux.ByeStopped, mux.ByeHalting} {
		f := newWD(t)
		f.m.attach()
		f.m.bye(api.MuxBye{Reason: reason})
		f.m.detach()
		f.m.mu.Lock()
		f.m.lastGone = f.start
		f.m.mu.Unlock()
		f.at(time.Hour)
		if f.restarts != 0 {
			t.Fatalf("reason %d: restarted after a goodbye on purpose", reason)
		}
	}
	// a goodbye that says "back soon" does not stop it
	f := newWD(t)
	f.m.attach()
	f.m.bye(api.MuxBye{Reason: mux.ByeRestart})
	f.m.detach()
	f.m.mu.Lock()
	f.m.lastGone = f.start
	f.m.mu.Unlock()
	f.at(2 * time.Minute)
	if f.restarts != 1 {
		t.Fatalf("restarts %d after a restart goodbye", f.restarts)
	}
	// and a new session clears an earlier "stopped"
	g := newWD(t)
	g.m.attach()
	g.m.bye(api.MuxBye{Reason: mux.ByeStopped})
	g.m.detach()
	g.m.attach()
	g.m.detach()
	g.m.mu.Lock()
	g.m.lastGone = g.start
	g.m.mu.Unlock()
	g.at(2 * time.Minute)
	if g.restarts != 1 {
		t.Fatalf("restarts %d: a new session should have cleared the goodbye", g.restarts)
	}
}

func TestWatchdogNeverCutsSomeoneElsesExec(t *testing.T) {
	f := newWD(t)
	f.busy = "powershell.exe, pid 123"
	f.at(2 * time.Minute)
	f.at(10 * time.Minute)
	if f.restarts != 0 {
		t.Fatal("restarted while an exec ran through the Incus agent")
	}
	if !strings.Contains(f.logs.String(), "in use (powershell.exe, pid 123)") {
		t.Fatalf("not logged:\n%s", f.logs.String())
	}
	f.busy = ""
	f.at(10*time.Minute + 31*time.Second) // the retry is 30 s after the last look
	if f.restarts != 1 {
		t.Fatalf("restarts %d once the exec ended", f.restarts)
	}
}

func TestWatchdogSwitchOff(t *testing.T) {
	f := newWD(t)
	if err := os.WriteFile(filepath.Join(f.w.off), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.at(time.Hour)
	if f.restarts != 0 {
		t.Fatal("restarted although the switch file exists")
	}
	os.Remove(f.w.off)
	t.Setenv("WEI_AGENT_WATCHDOG", "off")
	f.at(time.Hour)
	if f.restarts != 0 {
		t.Fatal("restarted although the environment says off")
	}
	t.Setenv("WEI_AGENT_WATCHDOG", "")
	f.at(time.Hour)
	if f.restarts != 1 {
		t.Fatalf("restarts %d after switching on", f.restarts)
	}
}

func TestNoWatchdogWithoutARestarter(t *testing.T) {
	// On Linux there is no Incus agent problem to guard against.
	if newWatchdog(newMuxState(time.Now()), Options{StateDir: t.TempDir(), Log: log.New(io.Discard, "", 0)}) != nil && defaultRestarterIsNil() {
		t.Fatal("a watchdog was made without a restarter")
	}
}

func defaultRestarterIsNil() bool {
	r, _ := defaultIncusAgentControl()
	return r == nil
}

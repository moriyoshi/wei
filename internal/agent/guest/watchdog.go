package guest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The watchdog over the Incus agent (Windows guests).
//
// The host talks to a Windows machine through one long session (package mux)
// because the Incus agent's virtio socket there can stop answering after some
// new connections (docs/windows.md). Our agent sees locally whether a session
// is connected. If none has been for a while after the machine booted or the
// last one ended, it restarts the Incus-Agent service, which clears the stall,
// so that the host's next attempt to start a session works.
//
// It does not act when
//   - a session is connected;
//   - the host closed the last session on purpose and said it would be away
//     long (a goodbye with the reason "stopped" or "halting");
//   - something else is running through the Incus agent (a person's own
//     `incus exec`): a restart would cut it;
//   - it was switched off: the file `no-incus-watchdog` in the agent's state
//     directory, or WEI_AGENT_WATCHDOG=off in the agent's environment.
//
// It restarts at most Max times, with growing pauses, and then stops until a
// session connects. Every action is written to the agent's log.

// WatchdogOptions configure the watchdog; zero values are the defaults.
type WatchdogOptions struct {
	// Restarter restarts the Incus agent. The default is the platform's (the
	// Incus-Agent service on Windows; none elsewhere, which turns the watchdog off).
	Restarter func(ctx context.Context) error
	// Busy says what a restart would cut ("" for nothing).
	Busy func() (string, error)
	// Grace is how long without a session before the first restart.
	Grace time.Duration
	// Pauses[n-1] is how long to wait after the n-th restart before the next.
	Pauses []time.Duration
	// Max is the number of restarts (3).
	Max int
	// Tick is how often the state is looked at.
	Tick time.Duration
}

type watchdog struct {
	m    *muxState
	opts WatchdogOptions
	log  func(string, ...any)
	off  string // the switch file

	mu       sync.Mutex
	seenGen  int
	attempts int
	nextAt   time.Time
	restarts int
	last     time.Time
	givenUp  bool
	busyLog  time.Time
}

func newWatchdog(m *muxState, o Options) *watchdog {
	wo := o.Watchdog
	if wo.Restarter == nil {
		wo.Restarter, wo.Busy = defaultIncusAgentControl()
	}
	if wo.Restarter == nil {
		return nil
	}
	if wo.Grace <= 0 {
		wo.Grace = 90 * time.Second
	}
	if len(wo.Pauses) == 0 {
		wo.Pauses = []time.Duration{3 * time.Minute, 6 * time.Minute}
	}
	if wo.Max <= 0 {
		wo.Max = 3
	}
	if wo.Tick <= 0 {
		wo.Tick = 5 * time.Second
	}
	return &watchdog{m: m, opts: wo, log: o.Log.Printf, off: filepath.Join(o.StateDir, "no-incus-watchdog")}
}

// enabled reports whether the switch is on (it is checked at every step, so it
// can be changed while the agent runs).
func (w *watchdog) enabled() bool {
	if strings.EqualFold(os.Getenv("WEI_AGENT_WATCHDOG"), "off") {
		return false
	}
	_, err := os.Stat(w.off)
	return err != nil
}

func (w *watchdog) stats() (int, time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.restarts, w.last, w.givenUp
}

func (w *watchdog) run(ctx context.Context) {
	t := time.NewTicker(w.opts.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			w.step(ctx, now)
		}
	}
}

// step looks at the state once and acts if it must.
func (w *watchdog) step(ctx context.Context, now time.Time) {
	if !w.enabled() {
		return
	}
	sn := w.m.snapshot()
	w.mu.Lock()
	defer w.mu.Unlock()
	if sn.Attached > 0 || sn.Attaches != w.seenGen {
		// A session is, or was since the last look: start afresh.
		w.seenGen = sn.Attaches
		w.attempts, w.nextAt, w.givenUp = 0, time.Time{}, false
		if sn.Attached > 0 {
			return
		}
	}
	if sn.StopBye != nil || w.givenUp {
		return
	}
	due := w.nextAt
	if due.IsZero() {
		due = sn.LastGone.Add(w.opts.Grace)
	}
	if now.Before(due) {
		return
	}
	if w.opts.Busy != nil {
		what, err := w.opts.Busy()
		if err != nil {
			w.log("incus agent watchdog: can't tell whether the Incus agent is in use (%v); not restarting it", err)
			w.nextAt = now.Add(time.Minute)
			return
		}
		if what != "" {
			if now.Sub(w.busyLog) > 5*time.Minute {
				w.busyLog = now
				w.log("incus agent watchdog: no session for %s, but the Incus agent is in use (%s); not restarting it", now.Sub(sn.LastGone).Truncate(time.Second), what)
			}
			w.nextAt = now.Add(30 * time.Second)
			return
		}
	}
	w.attempts++
	w.restarts++
	w.last = now
	w.log("incus agent watchdog: no session from the host for %s: restarting the Incus agent (attempt %d of %d)", now.Sub(sn.LastGone).Truncate(time.Second), w.attempts, w.opts.Max)
	rctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	err := w.opts.Restarter(rctx)
	cancel()
	if err != nil {
		w.log("incus agent watchdog: the restart failed: %v", err)
	}
	if w.attempts >= w.opts.Max {
		w.givenUp = true
		w.log("incus agent watchdog: %d restarts made and still no session: stopping until a session connects (restart the machine, or see docs/windows.md)", w.attempts)
		return
	}
	pause := w.opts.Pauses[min(w.attempts-1, len(w.opts.Pauses)-1)]
	w.nextAt = now.Add(pause)
}

var _ = fmt.Sprintf

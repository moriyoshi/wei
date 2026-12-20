//go:build !windows

package guest

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/desktop"
)

// A desktop (`desktop run`) is detached from the agent's service on purpose, so an upgrade of the agent does not end what a
// person has open. It then runs the previous program until it is stopped and started again, and the new agent's operations
// on it ("unknown operation") do not work. keepFresh starts it again into the new program at a quiet moment: nobody views it
// (no SPICE client), it shows no windows, and no program that was started on it runs. A desktop that is in use is left alone
// and tried again; the daemon's page says "outdated" meanwhile (ScreenInfo.outdated).
//
// A desktop whose state file has no program hash (an agent before the hash was kept) is unknown, not stale, as everywhere.
//
// The Windows desktop has nothing of the kind: its session helper is a child of the agent's service in a job object, and
// ends with the service (desktopManager.watch), so the new agent's helper is the new program.

const (
	freshFirstLook = 20 * time.Second
	freshEvery     = 30 * time.Second
)

// keepFresh runs until the desktop is current, or does not run, or has been restarted.
func (m *desktopManager) keepFresh(ctx context.Context) {
	m.keepFreshWith(ctx, freshFirstLook, freshEvery)
}

func (m *desktopManager) keepFreshWith(ctx context.Context, first, every time.Duration) {
	wait := first
	said := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = every
		done, quiet := m.refreshStale(ctx)
		if done {
			return
		}
		if !quiet && !said {
			said = true
			m.log.Printf("the desktop runs the previous program of the agent; it is started again when nobody views it and nothing is open on it")
		}
	}
}

// refreshStale looks once: done says there is nothing more to wait for (current, not running, unknown, or restarted).
func (m *desktopManager) refreshStale(ctx context.Context) (done, quiet bool) {
	st := m.current()
	if st == nil || st.ExeSHA256 == "" || st.ExeSHA256 == selfSHA256() || selfSHA256() == "" {
		return true, true
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	rep, err := desktop.CtlDo(cctx, m.ctlPath(st), st.peer(), desktop.CtlRequest{Op: "status"}, 3*time.Second)
	cancel()
	if err != nil || !rep.OK || rep.Status == nil {
		// An old desktop that does not know the question, or one that does not answer: left as it is.
		return false, false
	}
	if s := rep.Status; s.Viewers > 0 || s.Windows > 0 || s.Programs > 0 {
		return false, false
	}
	req := api.DesktopRequest{User: st.User, Width: st.Width, Height: st.Height, Keymap: st.Keymap, Locale: st.Locale}
	if err := m.stop(ctx); err != nil {
		m.log.Printf("could not stop the desktop to start it again into the new program: %v", err)
		return true, true
	}
	if _, err := m.start(ctx, req); err != nil {
		m.log.Printf("the desktop was stopped to start it again into the new program, and did not start: %v", err)
		return true, true
	}
	m.log.Printf("the desktop was started again into the new program of the agent (nobody was using it)")
	return true, true
}

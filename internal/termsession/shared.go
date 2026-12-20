package termsession

import (
	"fmt"
	"sort"
	"time"

	"github.com/moriyoshi/wei/api"
)

// This file is what a shared manager (people's terminals, see Options.Shared)
// adds to a session: viewers who all type, a countdown to the end while there
// are none, and the description the web UI reads.

// viewersChangedLocked tells the viewers that there are more or fewer of them.
func (s *Session) viewersChangedLocked() {
	if !s.shared {
		return
	}
	s.viewerVer++
	if len(s.watchers) > 0 {
		s.detachedSince = time.Time{}
	}
}

// Attach is Watch for a viewer of a shared session that has a size: the
// terminal takes it before the snapshot is made, so that the snapshot fits the
// viewer. The snapshot starts with the lines that have scrolled off the top
// of the screen (up to 2000), which the viewer's terminal keeps as its
// scrollback.
func (s *Session) Attach(cols, rows int) (w *Watcher, snapshot []byte) {
	cols, rows = clamp(cols, MinCols, maxCols), clamp(rows, MinRows, maxRows)
	s.mu.Lock()
	if s.shared && s.state == api.TerminalRunning {
		s.mu.Unlock()
		s.resizeTo(cols, rows)
		s.mu.Lock()
	}
	s.mu.Unlock()
	w, snapshot = s.watch(s.shared)
	s.mu.Lock()
	w.cols, w.rows = cols, rows
	s.mu.Unlock()
	return w, snapshot
}

// durationWords says d for a person: "10 minutes".
func durationWords(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		if n := int(d / time.Minute); n != 1 {
			return fmt.Sprintf("%d minutes", n)
		}
		return "1 minute"
	default:
		return d.Round(time.Second).String()
	}
}

// WebInfo describes a session of a shared manager for the web UI.
func (s *Session) WebInfo() api.WebTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := api.WebTerminal{
		ID: s.id, Environment: api.Name(s.env), Machine: api.Name(s.machine), State: s.state, Reason: s.reason,
		Cols: s.cols, Rows: s.rows, CreatedAt: s.created, LastUsedAt: s.lastUsed,
		Viewers: len(s.watchers),
	}
	if s.lastOutput.After(t.LastUsedAt) {
		t.LastUsedAt = s.lastOutput
	}
	if s.exitCode != nil {
		c := *s.exitCode
		t.ExitCode = &c
	}
	switch {
	case s.state != api.TerminalRunning:
		k := s.keptTill
		t.KeptUntil = &k
	case len(s.watchers) == 0:
		d := s.detachedSince
		e := d.Add(s.m.detach)
		t.DetachedSince, t.ExpiresAt = &d, &e
	}
	if s.emu != nil && s.state == api.TerminalRunning {
		t.FullScreen = s.emu.AltScreen()
	}
	return t
}

// DetachMinutes is how long a session without a viewer is kept, in whole
// minutes (at least one), for the page to show.
func (m *Manager) DetachMinutes() int {
	return max(1, int((m.detach+time.Minute-1)/time.Minute))
}

// ListMachine returns the sessions of a machine, oldest first, ended ones
// included until they are forgotten. Only a shared manager has it: the
// sessions of MCP clients are listed by owner.
func (m *Manager) ListMachine(env, machine string) []api.WebTerminal {
	ss := m.snapshot(func(s *Session) bool { return s.env == env && s.machine == machine })
	out := make([]api.WebTerminal, 0, len(ss))
	for _, s := range ss {
		out = append(out, s.WebInfo())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// GetOn returns a session of owner on the machine. A session of another
// machine is not found: the path of a request names the machine, and the
// handle must belong to it.
func (m *Manager) GetOn(owner, env, machine, id string) (*Session, error) {
	s, err := m.Get(owner, id)
	if err != nil || s.env != env || s.machine != machine {
		return nil, ErrNotFound
	}
	return s, nil
}

// End ends the session if it runs, and then drops it from the list, so that
// a person who ended it doesn't see it again. Its viewers still hear why.
func (m *Manager) End(owner, id string) error {
	s, err := m.Get(owner, id)
	if err != nil {
		return err
	}
	s.End("ended by a person")
	m.forget(s)
	return nil
}

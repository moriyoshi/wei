package mcpscreen

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// DefaultClipboardLease is how long the bar on a person's text lasts unless
// renewed. The housekeeping renews it every third of that while a client holds
// the screen, so a daemon that goes away leaves the bar on for no longer.
const DefaultClipboardLease = 3 * time.Minute

// ErrNoClipboard is what the clipboard of a VM console gets: its guest has no
// agent to read it with.
var ErrNoClipboard = errors.New("a VM console has no clipboard that a tool can reach")

// ErrClipboardUnsupported: the machine's agent cannot read or set the clipboard.
var ErrClipboardUnsupported = engine.ErrClipboardUnsupported

// ClipboardWitness is what a people's side can say about a person's text: it
// is an extra of People that a side may have. A Windows machine's agent can't
// tell where a text on its clipboard came from, so the daemon remembers
// whether a person's viewer may have offered one (it needs to see the kind of
// message the viewer sent, never its content).
type ClipboardWitness interface {
	// PersonMayHaveOffered says whether a person's viewer has offered text on
	// the screen's machine since the clipboard was last cleared. After a
	// restart of the daemon, unknown counts as yes.
	PersonMayHaveOffered(env, machine string) bool
	// ClipboardCleared says the clipboard of the machine has been cleared.
	ClipboardCleared(env, machine string)
}

// guardClipboard bars a person's text from the clipboard of a screen that has
// windows (a desktop; the console of a machine that can act on windows), and
// removes what is there. An agent that can't is not an error: the clipboard
// tool is refused for it, and a person's text may still be pasted by ctrl-v.
func (m *Manager) guardClipboard(ctx context.Context, s *Session) error {
	if !s.HasWindows() {
		return nil
	}
	may := true
	w, _ := m.o.People.(ClipboardWitness)
	if w != nil {
		may = w.PersonMayHaveOffered(s.env, s.machine)
	}
	// One guard call at a time, so that the lifting of the bar by a screen that
	// ended cannot land after the bar of the one that replaces it.
	m.guardMu.Lock()
	defer m.guardMu.Unlock()
	s.mu.Lock()
	s.guarded = true
	s.mu.Unlock()
	supported, cleared, err := m.o.Engine.GuardDesktopClipboard(ctx, s.env, s.machine, true, m.o.ClipboardLease, may)
	if err != nil {
		s.mu.Lock()
		s.guarded = false
		s.mu.Unlock()
		// The bar may be on (the agent answered after it set it): lift it, so that
		// a person who keeps their screen can share their clipboard again.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _, _ = m.o.Engine.GuardDesktopClipboard(lctx, s.env, s.machine, false, 0, false)
		cancel()
		return fmt.Errorf("the clipboard of the screen could not be cleared of a person's text, so the screen is not handed out: %w", err)
	}
	if !supported {
		s.mu.Lock()
		s.guarded = false
		s.mu.Unlock()
		m.o.Log.Warn("the machine's agent cannot guard the clipboard against a person's text", "screen", s.id, "environment", s.env, "machine", s.machine)
		return nil
	}
	if w != nil && (cleared || may) {
		w.ClipboardCleared(s.env, s.machine)
	}
	return nil
}

// renewGuards keeps the bar on while a screen is held.
func (m *Manager) renewGuards() {
	defer m.wg.Done()
	t := time.NewTicker(max(m.o.ClipboardLease/3, 10*time.Millisecond))
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		done := map[[2]string]bool{}
		for _, s := range m.snapshot(func(s *Session) bool { return s.isOpen() && s.isGuarded() }) {
			k := [2]string{s.env, s.machine}
			if done[k] {
				continue
			}
			done[k] = true
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _, err := m.o.Engine.GuardDesktopClipboard(ctx, s.env, s.machine, true, m.o.ClipboardLease, false)
			cancel()
			if err != nil {
				m.o.Log.Warn("the clipboard bar of a held screen could not be renewed", "screen", s.id, "error", err)
			}
		}
	}
}

// unguard lifts the bar when the last held screen of the machine has ended.
func (m *Manager) unguard(s *Session) {
	if !s.isGuarded() {
		return
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return // Shutdown lifts the bar itself
	}
	go func() {
		m.guardMu.Lock()
		defer m.guardMu.Unlock()
		if len(m.snapshot(func(o *Session) bool {
			return o != s && o.env == s.env && o.machine == s.machine && o.isOpen() && o.isGuarded()
		})) > 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _, _ = m.o.Engine.GuardDesktopClipboard(ctx, s.env, s.machine, false, 0, false)
	}()
}

func (s *Session) isGuarded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.guarded
}

// Clipboard does one action on the clipboard of the screen's machine. A read
// counts as use of the screen, and is remembered as ClipboardReadAt. What it
// reads is the guest's text, not to be trusted.
func (s *Session) Clipboard(ctx context.Context, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error) {
	if !s.HasWindows() {
		return nil, ErrNoClipboard
	}
	if s.Ended() {
		return nil, ErrEnded
	}
	if req.Action == agentapi.ClipGuard {
		return nil, &InputError{Index: -1, Field: "action", Msg: "guard is not for clients"}
	}
	if err := req.Validate(); err != nil {
		return nil, &InputError{Index: -1, Field: "clipboard", Msg: err.Error()}
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	rep, err := s.m.o.Engine.DesktopClipboard(ctx, s.env, s.machine, req)
	s.Touch()
	if err == nil && req.Action == agentapi.ClipRead {
		now := s.m.o.Now().UTC()
		s.mu.Lock()
		s.clipReadAt = &now
		s.mu.Unlock()
	}
	return rep, err
}

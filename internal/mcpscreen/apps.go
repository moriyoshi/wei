package mcpscreen

import (
	"context"
	"sort"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// Apps lists the applications of the machine's menu and, on a desktop, the
// programs that have windows. Nothing on the screen changes, so it needs no
// input turn. A console lists the menu of the session signed in on it (the
// engine says where that is: a guest whose console is its desktop answers as
// a desktop does); it can't tell which have windows, so q.Running is refused.
func (s *Session) Apps(ctx context.Context, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error) {
	if s.Ended() {
		return nil, ErrEnded
	}
	if s.Kind() == api.ScreenConsole {
		q.Target = agentapi.TargetConsole
	}
	s.Touch()
	return s.m.o.Engine.FindDesktopApps(ctx, s.env, s.machine, q)
}

// OpenApp starts an application or a command and waits for its window (on a
// console, whose windows are not known, for the program to have started: see
// agentapi.OpenStarted). It is a thing done on the screen, so it takes its
// turn with input.
func (s *Session) OpenApp(ctx context.Context, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	if s.Ended() {
		return nil, ErrEnded
	}
	req.Target, req.CommandUser = "", ""
	if s.Kind() == api.ScreenConsole {
		req.Target = agentapi.TargetConsole
	}
	if err := req.Validate(); err != nil {
		return nil, &InputError{Index: -1, Field: "app", Msg: err.Error()}
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	r, err := s.m.o.Engine.OpenDesktopApp(ctx, s.env, s.machine, req)
	s.Touch()
	s.markAction()
	return r, err
}

// SwitchWindow raises a window with its dialogs and gives it the keyboard.
func (s *Session) SwitchWindow(ctx context.Context, id uint32) (*agentapi.DesktopSwitched, error) {
	if !s.HasWindows() {
		return nil, ErrNoWindows
	}
	if s.Ended() {
		return nil, ErrEnded
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	r, err := s.m.o.Engine.SwitchDesktopWindow(ctx, s.env, s.machine, agentapi.WindowSwitch{ID: id})
	s.Touch()
	s.markAction()
	return r, err
}

// CloseWindow asks a window to close, as its close button does, and waits up to
// wait for what comes of it.
func (s *Session) CloseWindow(ctx context.Context, id uint32, wait time.Duration) (*agentapi.DesktopClosed, error) {
	if !s.HasWindows() {
		return nil, ErrNoWindows
	}
	if s.Ended() {
		return nil, ErrEnded
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	r, err := s.m.o.Engine.CloseDesktopWindow(ctx, s.env, s.machine, agentapi.WindowClose{ID: id, WaitMS: int(wait / time.Millisecond)})
	s.Touch()
	s.markAction()
	return r, err
}

// useRoot is the top-level window a window belongs to (its own, when it is not
// a dialog).
func useRoot(byID map[uint32]*agentapi.DesktopWindow, w *agentapi.DesktopWindow) *agentapi.DesktopWindow {
	for range 32 {
		p := byID[w.ParentID]
		if w.ParentID == 0 || p == nil {
			return w
		}
		w = p
	}
	return w
}

// UseOrder numbers the top-level windows that were ever used by how recently:
// 1 is the one used last. A dialog counts as use of its window. A window that
// was never used has no number.
func UseOrder(ws []agentapi.DesktopWindow) map[uint32]int {
	byID := make(map[uint32]*agentapi.DesktopWindow, len(ws))
	for i := range ws {
		byID[ws[i].ID] = &ws[i]
	}
	use := map[uint32]uint64{}
	for i := range ws {
		if ws[i].LastUse == 0 {
			continue
		}
		if r := useRoot(byID, &ws[i]); ws[i].LastUse > use[r.ID] {
			use[r.ID] = ws[i].LastUse
		}
	}
	ids := make([]uint32, 0, len(use))
	for id := range use {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return use[ids[i]] > use[ids[j]] })
	out := make(map[uint32]int, len(ids))
	for i, id := range ids {
		out[id] = i + 1
	}
	return out
}

// PreviousWindow is the window that was used before the one in use now, as
// alt-tab picks it: the current one is the window that has the keyboard (or
// that of its dialog), and the previous the most recently used other
// top-level window. It is nil when there is none.
func PreviousWindow(ws []agentapi.DesktopWindow) *agentapi.DesktopWindow {
	order := UseOrder(ws)
	byID := make(map[uint32]*agentapi.DesktopWindow, len(ws))
	var current uint32
	for i := range ws {
		byID[ws[i].ID] = &ws[i]
	}
	for i := range ws {
		if ws[i].Focused {
			current = useRoot(byID, &ws[i]).ID
		}
	}
	var best *agentapi.DesktopWindow
	for id, n := range order {
		if id == current || byID[id] == nil {
			continue
		}
		if best == nil || n < order[best.ID] {
			best = byID[id]
		}
	}
	return best
}

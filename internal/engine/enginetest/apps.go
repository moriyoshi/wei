package enginetest

import (
	"context"
	"errors"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// The window calls of the fake follow what the guest agent does: the rules are
// in screentest.Menu, which the fake guest of incustest uses too.

// WatchDesktopWindows implements engine.Engine: the list with its revision,
// held until it changes when w.After is the revision of the list the caller
// has.
func (f *Fake) WatchDesktopWindows(ctx context.Context, env, machine string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	ws, err := menu.Watch(ctx, d.display, w)
	if err != nil {
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/wait_ms", Reason: err.Error()}}, "%v", err)
	}
	return ws, nil
}

// FindDesktopApps implements engine.Engine. The menu is the machine's, so it
// is listed before a desktop runs (with no windows), as the guest does.
func (f *Fake) FindDesktopApps(ctx context.Context, env, machine string, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error) {
	if q.Target == agentapi.TargetConsole {
		if res, err, ok := f.findOnConsole(env, machine, q); ok {
			return res, err
		}
	}
	f.mu.Lock()
	e, _, merr := f.machine(env, machine)
	var reason string
	if merr == nil {
		reason = desktopReason(f.machineView(env, e, machine))
	}
	d := f.windowSourceLocked(env, machine)
	f.mu.Unlock()
	if merr != nil {
		return nil, merr
	}
	if reason != "" && d == nil {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "%s", reason)
	}
	var disp *screentest.Display
	if d != nil {
		disp = d.display
	}
	res, err := menu.Find(disp, q)
	if err != nil {
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/limit", Reason: err.Error()}}, "%v", err)
	}
	return res, nil
}

func (f *Fake) record(d *fakeDesktop, l api.DesktopLaunch) {
	f.mu.Lock()
	d.launch = append(d.launch, l)
	f.mu.Unlock()
}

// OpenDesktopApp implements engine.Engine.
func (f *Fake) OpenDesktopApp(ctx context.Context, env, machine string, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	if err := req.Validate(); err != nil {
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/app", Reason: err.Error()}}, "%v", err)
	}
	if req.Target == agentapi.TargetConsole {
		if res, err, ok := f.openOnConsole(env, machine, req); ok {
			return res, err
		}
	}
	f.mu.Lock()
	d := f.windowSourceLocked(env, machine)
	_, _, merr := f.machine(env, machine)
	f.mu.Unlock()
	if merr != nil {
		return nil, merr
	}
	if d == nil {
		return nil, engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first.")
	}
	res, err := menu.Open(d.display, req)
	switch {
	case errors.Is(err, screentest.ErrNoApp):
		return nil, engine.NotFound("the desktop has no application %q", req.App)
	case err != nil:
		return nil, fakeWindowError(err)
	}
	f.record(d, api.DesktopLaunch{App: req.App, Command: req.Command})
	return res, nil
}

func fakeWindowError(err error) error {
	switch {
	case errors.Is(err, screentest.ErrNoWindow):
		return engine.NotFound("no such window: it may have been closed")
	case errors.Is(err, screentest.ErrUserBusy):
		return engine.ConflictCode(api.CodeUserBusy, "A person is moving or resizing a window with the pointer: try again in a moment.")
	}
	return engine.Invalid(api.FieldErrors{{Pointer: "/window", Reason: err.Error()}}, "%v", err)
}

// SwitchDesktopWindow implements engine.Engine.
func (f *Fake) SwitchDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowSwitch) (*agentapi.DesktopSwitched, error) {
	if err := req.Validate(); err != nil {
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/window", Reason: err.Error()}}, "%v", err)
	}
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	r, err := menu.Switch(d.display, req.ID)
	if err != nil {
		return nil, fakeWindowError(err)
	}
	return r, nil
}

// CloseDesktopWindow implements engine.Engine.
func (f *Fake) CloseDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowClose) (*agentapi.DesktopClosed, error) {
	if err := req.Validate(); err != nil {
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/window", Reason: err.Error()}}, "%v", err)
	}
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	r, err := menu.Close(d.display, req.ID, time.Duration(req.WaitMS)*time.Millisecond)
	if err != nil {
		return nil, fakeWindowError(err)
	}
	return r, nil
}

// SetConsoleSeat sets who is signed in on a machine's console and whether
// programs may start there (see screentest.ConsoleSeat).
func (f *Fake) SetConsoleSeat(env, machine string, seat screentest.ConsoleSeat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.consoleSeats == nil {
		f.consoleSeats = map[string]screentest.ConsoleSeat{}
	}
	f.consoleSeats[env+"/"+machine] = seat
}

// ConsoleLaunches is what was started on a machine's console, in order.
func (f *Fake) ConsoleLaunches(env, machine string) []agentapi.DesktopOpen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentapi.DesktopOpen(nil), f.consoleLaunched[env+"/"+machine]...)
}

// consoleReady says whether the machine can have a console that a program is
// started on, as a console call does; f.mu is held.
func (f *Fake) consoleCallLocked(env, machine string) (screentest.ConsoleSeat, error, bool) {
	// A machine whose console reports windows is a Windows guest: its console
	// is its desktop, and its calls are the desktop's.
	if f.consoleWindows {
		return screentest.ConsoleSeat{}, nil, false
	}
	e, _, merr := f.machine(env, machine)
	if merr != nil {
		return screentest.ConsoleSeat{}, merr, true
	}
	if reason := desktopReason(f.machineView(env, e, machine)); reason != "" {
		return screentest.ConsoleSeat{}, engine.ConflictCode(api.CodeScreenUnavailable, "%s", reason), true
	}
	return f.consoleSeats[env+"/"+machine], nil, true
}

func (f *Fake) findOnConsole(env, machine string, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error, bool) {
	f.mu.Lock()
	seat, err, ours := f.consoleCallLocked(env, machine)
	f.mu.Unlock()
	if !ours {
		return nil, nil, false
	}
	if err != nil {
		return nil, err, true
	}
	res, err := menu.FindConsole(seat, q)
	return res, fakeConsoleError(err), true
}

func (f *Fake) openOnConsole(env, machine string, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error, bool) {
	f.mu.Lock()
	seat, err, ours := f.consoleCallLocked(env, machine)
	f.mu.Unlock()
	if !ours {
		return nil, nil, false
	}
	if err != nil {
		return nil, err, true
	}
	req.CommandUser = ""
	if len(req.Command) > 0 {
		req.CommandUser = seat.Own
		if req.CommandUser == "" {
			req.CommandUser = seat.User
		}
		if req.CommandUser == "" {
			req.CommandUser = screentest.DefaultConsoleUser
		}
	}
	res, err := menu.OpenConsole(seat, req)
	if err == nil {
		f.mu.Lock()
		if f.consoleLaunched == nil {
			f.consoleLaunched = map[string][]agentapi.DesktopOpen{}
		}
		f.consoleLaunched[env+"/"+machine] = append(f.consoleLaunched[env+"/"+machine], req)
		f.mu.Unlock()
	}
	if errors.Is(err, screentest.ErrNoApp) {
		return nil, engine.NotFound("the machine has no application %q", req.App), true
	}
	return res, fakeConsoleError(err), true
}

func fakeConsoleError(err error) error {
	var cr *screentest.ConsoleRefusal
	if errors.As(err, &cr) {
		return engine.ConsoleRefused(cr.Reason)
	}
	if err != nil {
		return engine.Invalid(api.FieldErrors{{Pointer: "/app", Reason: err.Error()}}, "%v", err)
	}
	return nil
}

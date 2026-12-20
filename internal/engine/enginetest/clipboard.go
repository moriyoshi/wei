package enginetest

import (
	"context"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// GuardCall is one call of GuardDesktopClipboard.
type GuardCall struct {
	Bar                  bool
	Lease                time.Duration
	PersonMayHaveOffered bool
}

// NoClipboard makes the agent of a machine one that can't do the clipboard,
// as an older agent can't (the calls say engine.ErrClipboardUnsupported, and
// a guard is unsupported).
func (f *Fake) NoClipboard(env, machine string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clipOff == nil {
		f.clipOff = map[string]bool{}
	}
	f.clipOff[env+"/"+machine] = on
}

// ClipboardGuards returns what the daemon asked of a machine's guard.
func (f *Fake) ClipboardGuards(env, machine string) []GuardCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]GuardCall(nil), f.guards[env+"/"+machine]...)
}

// GuardFails makes the guard of a machine's clipboard fail with err when it is
// asked to bar a person's text (the open of a screen then fails), or work
// again when err is nil.
func (f *Fake) GuardFails(env, machine string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.guardErr == nil {
		f.guardErr = map[string]error{}
	}
	f.guardErr[env+"/"+machine] = err
}

func (f *Fake) clipboardOff(env, machine string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clipOff[env+"/"+machine]
}

// DesktopClipboard implements engine.Engine.
func (f *Fake) DesktopClipboard(ctx context.Context, env, machine string, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	if f.clipboardOff(env, machine) {
		return nil, engine.ErrClipboardUnsupported
	}
	return d.display.Clipboard(req)
}

// GuardDesktopClipboard implements engine.Engine.
func (f *Fake) GuardDesktopClipboard(ctx context.Context, env, machine string, bar bool, lease time.Duration, personMayHaveOffered bool) (bool, bool, error) {
	// What was asked is recorded even when nothing runs to answer it.
	f.mu.Lock()
	if f.guards == nil {
		f.guards = map[string][]GuardCall{}
	}
	f.guards[env+"/"+machine] = append(f.guards[env+"/"+machine], GuardCall{bar, lease, personMayHaveOffered})
	off, fail := f.clipOff[env+"/"+machine], f.guardErr[env+"/"+machine]
	f.mu.Unlock()
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return false, false, err
	}
	if off {
		return false, false, nil
	}
	if fail != nil && bar {
		return true, false, fail
	}
	req := agentapi.ClipboardRequest{Action: agentapi.ClipGuard, Bar: bar}
	if bar {
		req.LeaseS = max(1, int(lease/time.Second))
	}
	rep, err := d.display.Clipboard(req)
	if err != nil {
		return true, false, err
	}
	return true, rep.Cleared, nil
}

// DesktopDisplay is the display of a machine's running desktop, for a test to
// act as a person's viewer or a program of the guest (see screentest.Display).
func (f *Fake) DesktopDisplay(env, machine string) (*screentest.Display, error) {
	d, err := f.runningDesktop(env, machine)
	if err != nil {
		return nil, err
	}
	return d.display, nil
}

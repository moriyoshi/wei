package incustest

import (
	"context"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

var _ incus.DesktopClipboardAgent = (*agentConn)(nil)

// Clipboard implements incus.DesktopClipboardAgent: it answers as the agent
// does. A Windows agent has no primary selection, and cannot tell where a text
// came from, so its guard clears whatever text there is.
func (a *agentConn) Clipboard(ctx context.Context, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	d, err := a.runningDesktop()
	if err != nil {
		return nil, err
	}
	if a.isWindows() {
		if req.Selection == agentapi.SelPrimary {
			return nil, &host.RemoteError{Status: 400, Code: "bad_request", Message: "selection: a Windows machine has no primary selection"}
		}
		if req.Action == agentapi.ClipGuard {
			if !req.Bar {
				return &agentapi.ClipboardReply{Outcome: agentapi.ClipDone}, nil
			}
			had, _ := d.display.Clipboard(agentapi.ClipboardRequest{Action: agentapi.ClipRead, Max: 1})
			_, _ = d.display.Clipboard(agentapi.ClipboardRequest{Action: agentapi.ClipClear})
			return &agentapi.ClipboardReply{Outcome: agentapi.ClipDone, Cleared: had != nil && had.Outcome == agentapi.ClipText}, nil
		}
	}
	return d.display.Clipboard(req)
}

// DesktopDisplay is the display of an instance's running desktop, for a test to
// act as a person's viewer or a program of the guest. It is nil when no
// desktop runs there.
func (w *World) DesktopDisplay(instance string) *screentest.Display {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.desktop != nil {
		return g.desktop.display
	}
	return nil
}

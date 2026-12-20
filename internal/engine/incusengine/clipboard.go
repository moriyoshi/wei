package incusengine

import (
	"context"
	"errors"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
)

// clipboardAgent is the machine's agent as one that does the clipboard, when it
// says it can: a Linux agent with the desktop's capability, a Windows agent with its own.
// windows says which of the two the machine is.
func (e *Engine) clipboardAgent(ctx context.Context, env, name string) (ca incus.DesktopClipboardAgent, windows bool, err error) {
	da, err := e.desktopOf(ctx, env, name)
	if err != nil {
		return nil, false, err
	}
	ca, ok := da.(incus.DesktopClipboardAgent)
	if !ok {
		return nil, false, engine.ErrClipboardUnsupported
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return nil, false, engine.ErrClipboardUnsupported
	}
	windows = agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows
	ai, err := e.o.Agents.Client(inst.Name).Info(ctx)
	if err != nil {
		return nil, false, e.desktopErr(ctx, env, name, err, "")
	}
	need := agentapi.CapClipboard
	if windows {
		need = agentapi.CapClipboardWindows
	}
	if !agentapi.HasCapability(ai.Capabilities, need) {
		return nil, windows, engine.ErrClipboardUnsupported
	}
	return ca, windows, nil
}

// DesktopClipboard implements engine.Engine.
func (e *Engine) DesktopClipboard(ctx context.Context, env, name string, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error) {
	ca, _, err := e.clipboardAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	rep, err := ca.Clipboard(ctx, req)
	if err != nil {
		return nil, e.desktopErr(ctx, env, name, err, "/clipboard")
	}
	return rep, nil
}

// GuardDesktopClipboard implements engine.Engine.
func (e *Engine) GuardDesktopClipboard(ctx context.Context, env, name string, bar bool, lease time.Duration, personMayHaveOffered bool) (supported, cleared bool, err error) {
	ca, windows, err := e.clipboardAgent(ctx, env, name)
	if errors.Is(err, engine.ErrClipboardUnsupported) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if windows && !(bar && personMayHaveOffered) {
		return true, false, nil // nothing to remove that we know of: the machine's own clipboard is left alone
	}
	req := agentapi.ClipboardRequest{Action: agentapi.ClipGuard, Bar: bar}
	if bar {
		req.LeaseS = max(1, int(lease/time.Second))
	}
	rep, err := ca.Clipboard(ctx, req)
	if err != nil {
		return true, false, e.desktopErr(ctx, env, name, err, "/clipboard")
	}
	return true, rep.Cleared, nil
}

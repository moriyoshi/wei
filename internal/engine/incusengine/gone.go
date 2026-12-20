package incusengine

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// A request that waits on the guest agent (the window list's long poll, a
// capture, a screen) ends with an error about a connection when the machine is
// halted, restarted or destroyed under it, or when the agent is replaced by an
// upgrade. That is not a failure of the daemon, and not the agent's being
// unreachable: the machine went away, which a client has to be told as such
// (409 screen_unavailable) and which is not logged as an error. What stays as
// it was: the same loss on a machine that keeps running, which is the agent's
// error, and every error that is not a lost connection.

// goneSettle is how long a lost connection waits for Incus to say that the
// machine is stopping, when nothing said so yet: the connection is cut before
// the event, or the read, of a guest that powered itself off.
var goneSettle = 2 * time.Second

// connectionLost tells the errors of a connection that was cut from the rest.
func connectionLost(err error) bool {
	return errors.Is(err, host.ErrUnreachable) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

// machineLeaving says whether the machine's agent is going away on purpose:
// the machine is not running (or does not exist any more), a stop was asked
// for or reported, it is restarting, or the agent is being replaced.
func (e *Engine) machineLeaving(env, name string) bool {
	m, err := e.machineRef(env, name)
	if err != nil || m.State != api.StateRunning {
		return true
	}
	return e.Leaving(env, name) != engine.NotLeaving
}

// Leaving implements engine.LeavingReporter: why the machine's screens and
// shells are going away, from what this daemon asked for and what Incus
// reported. A stop comes first: a machine that is stopping is not about to
// come back, whatever else is going on.
func (e *Engine) Leaving(env, name string) engine.Leaving {
	m, err := e.machineRef(env, name)
	if err != nil || m.State != api.StateRunning {
		return engine.Stopping
	}
	inst := machine.InstanceName(env, name)
	e.mu.Lock()
	li := e.life[inst]
	stopping := li != nil && (li.stopPending || li.stopEvent.After(li.runningAt))
	e.mu.Unlock()
	switch {
	case stopping:
		return engine.Stopping
	case e.rebooting(inst):
		return engine.Restarting
	case e.up.upgrading(inst):
		return engine.AgentReplaced
	}
	return engine.NotLeaving
}

// lostAgent turns the loss of the agent connection, on a machine that is
// leaving, into the answer for a client. It returns err unchanged for any other
// error, and ctx's error when the request itself was cancelled (nobody is
// listening, and the handler does not log that).
func (e *Engine) lostAgent(ctx context.Context, env, name string, err error) error {
	if err == nil || !connectionLost(err) {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	deadline := time.Now().Add(goneSettle)
	inst := machine.InstanceName(env, name)
	for first := true; ; first = false {
		if e.machineLeaving(env, name) {
			return engine.ConflictCode(api.CodeScreenUnavailable, "The machine stopped, is restarting, or its guest agent was just replaced: try again when it runs.")
		}
		if first {
			e.refresh(ctx, inst)
			continue
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// desktopErr is desktopError for a request made of the machine's agent.
func (e *Engine) desktopErr(ctx context.Context, env, name string, err error, field string) error {
	return desktopError(e.lostAgent(ctx, env, name, err), field)
}

// windowErr is windowError for a request made of the machine's agent.
func (e *Engine) windowErr(ctx context.Context, env, name string, err error, field string) error {
	return windowError(e.lostAgent(ctx, env, name, err), field)
}

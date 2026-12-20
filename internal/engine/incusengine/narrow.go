package incusengine

import (
	"context"
	"errors"
	"net"
	"strconv"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

var _ engine.Narrow = (*Engine)(nil)

// runningGuest finds a running machine that has finished its setup, and the
// user and instance that go with it (the checks of Terminal).
func (e *Engine) runningGuest(env, name string) (string, machine.GuestRecord, error) {
	m, err := e.machineRef(env, name)
	if err != nil {
		return "", machine.GuestRecord{}, err
	}
	if m.State != api.StateRunning {
		return "", machine.GuestRecord{}, engine.Conflict("machine %q is not running", name)
	}
	if err := e.requireReady(); err != nil {
		return "", machine.GuestRecord{}, err
	}
	inst := e.instanceFor(env, name)
	var g machine.GuestRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyGuest, &g) || g.Name == "" {
		return "", g, engine.Conflict("machine %q has not finished its setup; run `up` again", name)
	}
	if machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows {
		return "", g, engine.Conflict("machine %q runs Windows: commands and ports are not offered there yet", name)
	}
	return inst.Name, g, nil
}

// MachineID is the identity of the machine's instance: Incus's volatile.uuid,
// which a machine made again under the same name (and a copy) does not share.
// An instance that has none (a fake) is told by when it was made.
func (e *Engine) MachineID(_ context.Context, env, name string) (string, error) {
	// Before Incus has been read (the daemon has just started) no instance is known: that is not
	// "no such machine", and the program must not take its devices away because of it.
	if err := e.requireReady(); err != nil {
		return "", err
	}
	if _, err := e.machineRef(env, name); err != nil {
		return "", err
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		// An operation that holds the machine can have it gone from the cache for a moment (found on a real
		// Incus: a snapshot restore): that is "can't tell yet", not "destroyed", or the program would log the
		// device out and make another with another address.
		if op := e.o.Ops.Holder(env, name); op != "" {
			return "", engine.Unavailable("machine %q of environment %q is being changed by operation %s", name, env, op)
		}
		return "", engine.NotFound("no machine named %q in environment %q", name, env)
	}
	if id := inst.Config["volatile.uuid"]; id != "" {
		return id, nil
	}
	return "created-" + strconv.FormatInt(inst.CreatedAt.UnixNano(), 10), nil
}

// GuestUser implements engine.Narrow.
func (e *Engine) GuestUser(_ context.Context, env, name string) (string, error) {
	_, g, err := e.runningGuest(env, name)
	return g.Name, err
}

// Exec implements engine.Narrow: the login shell runs the command line as the
// machine's user, with the same variables the terminal gives (no TERM: there
// is no terminal).
func (e *Engine) Exec(ctx context.Context, env, name string, req engine.ExecRequest, s engine.ExecStreams) (int, error) {
	inst, g, err := e.runningGuest(env, name)
	if err != nil {
		return 0, err
	}
	shell := g.Shell
	if shell == "" {
		shell = "/bin/sh"
	}
	code, err := e.o.Incus.Exec(ctx, inst, incus.ExecSpec{
		Argv: []string{shell, "-l", "-c", req.Command}, Dir: g.Home,
		Env: map[string]string{"HOME": g.Home, "USER": g.Name, "LOGNAME": g.Name, "SHELL": shell},
		UID: uint32(g.UID), GID: uint32(g.GID), UserSet: true,
	}, incus.ExecIO{Stdin: s.Stdin, Stdout: s.Stdout, Stderr: s.Stderr, Signals: req.Signals})
	if err != nil {
		return 0, e.terminalEnd(ctx, env, name, err)
	}
	return code, nil
}

// DialPort implements engine.Narrow.
func (e *Engine) DialPort(ctx context.Context, env, name string, port int) (net.Conn, error) {
	inst, _, err := e.runningGuest(env, name)
	if err != nil {
		return nil, err
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	la, ok := a.(incus.LoopbackAgent)
	if !ok {
		return nil, engine.Conflict("the guest agent of the machine has no loopback connections")
	}
	c, err := la.DialLoopback(ctx, port)
	switch {
	case err == nil:
		return c, nil
	case errors.Is(err, host.ErrConnectionRefused):
		return nil, engine.ErrPortRefused
	case errors.Is(err, host.ErrAgentTooOld):
		return nil, engine.Conflict("%s", e.agentOldText(env, name, "a loopback connection"))
	case errors.Is(err, host.ErrTooManyConnections):
		return nil, engine.Conflict("%v", err)
	}
	return nil, e.terminalEnd(ctx, env, name, err)
}

var _ engine.Linker = (*Engine)(nil)

// linkAgent finds the agent of a running machine and checks that it can have a link.
func (e *Engine) linkAgent(ctx context.Context, env, name string) (incus.LinkAgent, error) {
	inst, _, err := e.runningGuest(env, name)
	if err != nil {
		return nil, err
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	la, ok := a.(incus.LinkAgent)
	if !ok {
		return nil, engine.Conflict("the guest agent of the machine has no network link")
	}
	return la, nil
}

// linkError maps what the agent says to what the caller sees.
func (e *Engine) linkError(ctx context.Context, env, name string, err error) error {
	switch {
	case errors.Is(err, host.ErrLinkUnsupported):
		return engine.Conflict("%v", err)
	case errors.Is(err, host.ErrAgentTooOld):
		return engine.Conflict("%s", e.agentOldText(env, name, "the network link"))
	}
	return e.terminalEnd(ctx, env, name, err)
}

// OpenLink implements engine.Linker.
func (e *Engine) OpenLink(ctx context.Context, env, name string, cfg agentapi.LinkConfig) (net.Conn, error) {
	la, err := e.linkAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	if _, err := la.SetLink(ctx, cfg); err != nil {
		return nil, e.linkError(ctx, env, name, err)
	}
	c, err := la.DialLink(ctx)
	if err != nil {
		return nil, e.linkError(ctx, env, name, err)
	}
	return c, nil
}

// LinkStatus implements engine.LinkReporter.
func (e *Engine) LinkStatus(ctx context.Context, env, name string) (agentapi.LinkStatus, error) {
	la, err := e.linkAgent(ctx, env, name)
	if err != nil {
		return agentapi.LinkStatus{}, err
	}
	st, err := la.LinkStatus(ctx)
	if err != nil {
		return agentapi.LinkStatus{}, e.linkError(ctx, env, name, err)
	}
	return *st, nil
}

// RemoveLink implements engine.Linker.
func (e *Engine) RemoveLink(ctx context.Context, env, name string) error {
	la, err := e.linkAgent(ctx, env, name)
	if err != nil {
		return err
	}
	if err := la.RemoveLink(ctx); err != nil {
		return e.linkError(ctx, env, name, err)
	}
	return nil
}

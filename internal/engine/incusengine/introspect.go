package incusengine

import (
	"context"
	"errors"
	"sort"

	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

var (
	_ engine.Introspecter = (*Engine)(nil)
	_ engine.Relayer      = (*Engine)(nil)
	_ incus.RelayAgent    = (*host.Client)(nil)
)

// IntrospectMachines implements engine.Introspecter: the instances that are ours, with their normal user and the spec's introspection
// object. A spec that is not stored (a machine launched some other way) says nothing.
func (e *Engine) IntrospectMachines(ctx context.Context) ([]engine.IntrospectMachine, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	type key struct{ env, name string }
	e.mu.Lock()
	var out []engine.IntrospectMachine
	envs := map[string]bool{}
	for name, inst := range e.cache {
		env, mname, ok := machine.Identity(inst.Config, name)
		if !ok {
			continue
		}
		var g machine.GuestRecord
		machine.Decode(inst.Config, machine.KeyGuest, &g)
		id := inst.Config["volatile.uuid"]
		if id == "" {
			id = "created-" + inst.CreatedAt.String()
		}
		out = append(out, engine.IntrospectMachine{Env: env, Machine: mname, ID: id, Running: inst.StatusCode == iapi.Running, User: g.Name})
		envs[env] = true
	}
	e.mu.Unlock()
	specs := map[key]*api.IntrospectionSpec{}
	if e.o.Store != nil {
		for env := range envs {
			stored, err := e.o.Store.GetSpec(env)
			if err != nil {
				continue
			}
			for _, ms := range stored.Spec.Machines {
				if ms.Introspection != nil {
					specs[key{env, string(ms.Name)}] = ms.Introspection
				}
			}
		}
	}
	for i := range out {
		out[i].Spec = specs[key{out[i].Env, out[i].Machine}]
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Env != out[j].Env {
			return out[i].Env < out[j].Env
		}
		return out[i].Machine < out[j].Machine
	})
	return out, nil
}

// relayAgent finds the agent of a running machine that can have relays.
func (e *Engine) relayAgent(ctx context.Context, env, name string) (incus.RelayAgent, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return nil, engine.NotFound("no machine named %q in environment %q", name, env)
	}
	if inst.StatusCode != iapi.Running {
		return nil, engine.Conflict("machine %q is not running", name)
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst.Name)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	ra, ok := a.(incus.RelayAgent)
	if !ok {
		return nil, host.ErrRelayUnsupported
	}
	return ra, nil
}

// RelayAttach implements engine.Relayer. The control session comes first: the agent removes the socket when the session ends, so a
// socket never outlives what carries its connections.
func (e *Engine) RelayAttach(ctx context.Context, env, machine, name string, cfg agentapi.RelayConfig) (*mux.Session, error) {
	ra, err := e.relayAgent(ctx, env, machine)
	if err != nil {
		return nil, err
	}
	sess, err := ra.DialRelayControl(ctx, name, mux.Config{})
	if err != nil {
		return nil, err
	}
	if _, err := ra.PutRelay(ctx, name, cfg); err != nil {
		_ = sess.Close()
		return nil, err
	}
	return sess, nil
}

// RelayDetach implements engine.Relayer.
func (e *Engine) RelayDetach(ctx context.Context, env, machine, name string) error {
	ra, err := e.relayAgent(ctx, env, machine)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) || errors.Is(err, host.ErrRelayUnsupported) {
			return nil
		}
		return err
	}
	if err := ra.DeleteRelay(ctx, name); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrRelayUnsupported) {
		return err
	}
	return nil
}

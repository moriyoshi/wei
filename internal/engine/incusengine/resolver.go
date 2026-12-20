package incusengine

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"sort"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/state"
)

var _ engine.Resolverer = (*Engine)(nil)

// hostnamesOf is the hostname of each machine of an environment as its spec says. The resolver's loop asks every second, and reading and
// decoding the spec file each time was a third of what an idle daemon spent in a minute (JOURNAL.md, 2026-12-31): what was made of the file is
// kept until the file is another one (state.SameSpecFile).
func (e *Engine) hostnamesOf(env string) map[string]string {
	fi, err := e.o.Store.SpecInfo(env)
	if err != nil {
		return map[string]string{}
	}
	e.hnMu.Lock()
	c, ok := e.hnCache[env]
	e.hnMu.Unlock()
	if ok && state.SameSpecFile(c.fi, fi) {
		return c.names
	}
	hn := map[string]string{}
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		return hn // not kept: the next look tries again
	}
	for _, ms := range stored.Spec.Machines {
		hn[string(ms.Name)] = machine.GuestHostname(ms.Hostname, string(ms.Name))
	}
	e.hnReads.Add(1)
	e.hnMu.Lock()
	if e.hnCache == nil {
		e.hnCache = map[string]hostnameEntry{}
	}
	e.hnCache[env] = hostnameEntry{fi: fi, names: hn}
	e.hnMu.Unlock()
	return hn
}

type hostnameEntry struct {
	fi    os.FileInfo
	names map[string]string // read-only once stored
}

// ResolverMachines implements engine.Resolverer: every instance that is ours, with what its peers need to name it. The addresses are the daemon's own
// records (the isolated address it chose) or Incus's (the instance's state): never anything a guest said.
func (e *Engine) ResolverMachines(ctx context.Context) ([]engine.ResolverMachine, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	hostnames := map[string]map[string]string{}
	hostnameOf := func(env, name string) string {
		hn, ok := hostnames[env]
		if !ok {
			hn = e.hostnamesOf(env)
			hostnames[env] = hn
		}
		if h, ok := hn[name]; ok {
			return h
		}
		return machine.GuestHostname("", name)
	}
	e.mu.Lock()
	var snap []struct {
		env, name string
		inst      *iapi.InstanceFull
	}
	for name, inst := range e.cache {
		env, mname, ok := machine.Identity(inst.Config, name)
		if !ok || api.IsDaemonOwned(env) {
			continue
		}
		snap = append(snap, struct {
			env, name string
			inst      *iapi.InstanceFull
		}{env, mname, inst})
	}
	e.mu.Unlock()
	var out []engine.ResolverMachine
	for _, s := range snap {
		var rec machine.EgressRecord
		machine.Decode(s.inst.Config, machine.KeyEgress, &rec)
		iso := api.Isolation(rec.Isolation)
		if iso == "" {
			iso = api.IsolationNone
		}
		id := s.inst.Config["volatile.uuid"]
		if id == "" {
			id = "created-" + s.inst.CreatedAt.String()
		}
		m := engine.ResolverMachine{Env: s.env, Machine: s.name, ID: id, Running: s.inst.StatusCode == iapi.Running, Isolation: iso, Via: api.EgressVia(rec.Via),
			Hostname: hostnameOf(s.env, s.name)}
		switch iso {
		case api.IsolationPeers:
			m.Address = rec.Address
		case api.IsolationNone:
			if m.Running {
				for _, a := range machine.Addresses(s.inst.State) {
					if p, err := parseIPv4(a); err == nil {
						m.Address = p
						break
					}
				}
			}
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Env != out[j].Env {
			return out[i].Env < out[j].Env
		}
		return out[i].Machine < out[j].Machine
	})
	return out, nil
}

// resolverAgent finds the agent of a running machine that can have a resolver.
func (e *Engine) resolverAgent(ctx context.Context, env, name string) (incus.ResolverAgent, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	if api.IsDaemonOwned(env) {
		return nil, engine.NotFound("no machine named %q in environment %q", name, env)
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
	ra, ok := a.(incus.ResolverAgent)
	if !ok {
		return nil, host.ErrResolverUnsupported
	}
	return ra, nil
}

// ResolverSet implements engine.Resolverer.
func (e *Engine) ResolverSet(ctx context.Context, env, name string, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error) {
	ra, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return ra.SetResolver(ctx, cfg)
}

// ResolverStatus implements engine.Resolverer.
func (e *Engine) ResolverStatus(ctx context.Context, env, name string) (*agentapi.ResolverStatus, error) {
	ra, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return ra.ResolverStatus(ctx)
}

// ResolverRemove implements engine.Resolverer.
func (e *Engine) ResolverRemove(ctx context.Context, env, name string) error {
	ra, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) || errors.Is(err, host.ErrResolverUnsupported) {
			return nil
		}
		return err
	}
	if err := ra.RemoveResolver(ctx); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrResolverUnsupported) {
		return err
	}
	return nil
}

// ResolverAttach implements engine.Resolverer.
func (e *Engine) ResolverAttach(ctx context.Context, env, name string) (*mux.Session, error) {
	ra, err := e.resolverAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return ra.DialResolverControl(ctx, mux.Config{})
}

// parseIPv4 returns an address if it is an IPv4 one (the records are of IPv4 addresses: a machine's address on its isolated network is one, and so is
// the first an instance has under Incus's own bridge).
func parseIPv4(s string) (string, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return "", errors.New("not an IPv4 address")
	}
	return a.String(), nil
}

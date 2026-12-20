package incusengine

import (
	"context"
	"fmt"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/machine"
)

// The rules between the machines of an environment (internal/egress/peers.go) as the host holds them: the daemon turns the names of machines into
// the names of their ports (a hash of the instance's name, which is the same before the machine exists), and the host's firewall program turns
// ports into addresses in the same step in which it learns them.

var _ engine.Peerer = (*Engine)(nil)

// syncRouted makes the host route between the machines of a bridge, by the rules of the environment (what the daemon keeps for it, and the mark of
// its network: a network that says restricted is restricted whatever the store says), or not: routed false takes the rules and the forwarding of the
// bridge away, which is a call that does nothing for a bridge that never had them. The addresses in the rules are the ports the helper holds
// (syncPorts), so that the rules of a machine follow its name, never an address.
func (e *Engine) syncRouted(ctx context.Context, env, bridge string, routed bool) error {
	var r *isolate.Routed
	if routed {
		var p engine.PeerPolicy
		if e.o.PeerPolicy != nil {
			p = e.o.PeerPolicy(env)
		}
		cfg, ok, err := e.ourNetwork(ctx, env)
		if err != nil {
			return err
		}
		marked := ok && cfg[machine.KeyPeerMode] == machine.PeerModeRestricted
		if marked {
			p.Restricted = true // the store may be lost; the mark is not
		} else if p.Restricted && ok {
			if err := e.setPeerMark(ctx, env, true); err != nil {
				return fmt.Errorf("mark the isolated network of %q restricted: %w", env, err)
			}
		}
		rr := routedOf(env, p)
		r = &rr
	}
	if err := e.o.Isolator.Routed(ctx, bridge, r); err != nil {
		if r == nil {
			return nil // nothing to take away that was ever asked for: a program that does not know the call is no trouble
		}
		return fmt.Errorf("set up the routing between the machines of %s on the host: %w", bridge, err)
	}
	return nil
}

// routedOf is the policy as the host's firewall program takes it.
func routedOf(env string, p engine.PeerPolicy) isolate.Routed {
	r := isolate.Routed{Only: p.Restricted}
	port := func(name string) string {
		if name == api.PeerAnyMachine {
			return isolate.AnyMachine
		}
		return machine.HostPort(machine.InstanceName(env, name))
	}
	for _, pr := range p.Rules {
		ir := isolate.PeerRule{ID: pr.ID, Action: pr.Action, From: port(pr.From), To: port(pr.To), Proto: pr.Proto}
		if pr.Proto == api.PeerProtoAny {
			ir.Proto = ""
		}
		for _, pp := range pr.Ports {
			ir.Ports = append(ir.Ports, isolate.PortRange{From: pp.From, To: pp.To})
		}
		r.Rules = append(r.Rules, ir)
	}
	return r
}

// ourNetwork reads the environment's isolated network when it is there and ours.
func (e *Engine) ourNetwork(ctx context.Context, env string) (map[string]string, bool, error) {
	name := machine.IsolatedBridgeName(env)
	n, err := e.o.Incus.GetNetwork(ctx, name)
	if err != nil {
		if incus.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, wrap(err)
	}
	if !machine.IsOurIsolatedFor(n.Config, name, env) {
		return nil, false, nil // somebody else's network of that name: never touched
	}
	return n.Config, true, nil
}

// setPeerMark writes the mark that says the network's routed peers are restricted, or takes it away. It is only the network that we made.
func (e *Engine) setPeerMark(ctx context.Context, env string, restricted bool) error {
	name := machine.IsolatedBridgeName(env)
	return wrapNil(e.o.Incus.UpdateNetworkConfig(ctx, name, func(cfg map[string]string) map[string]string {
		if !machine.IsOurIsolatedFor(cfg, name, env) {
			return cfg
		}
		out := make(map[string]string, len(cfg)+1)
		for k, v := range cfg {
			out[k] = v
		}
		if restricted {
			out[machine.KeyPeerMode] = machine.PeerModeRestricted
		} else {
			delete(out, machine.KeyPeerMode)
		}
		return out
	}))
}

func wrapNil(err error) error {
	if err == nil {
		return nil
	}
	return wrap(err)
}

// PeerApply implements engine.Peerer. The order keeps the environment closed whichever step fails: to restrict, the mark first (a network that is
// marked is restricted whatever the store says), then the host's table; to open, the table first, then the mark.
func (e *Engine) PeerApply(ctx context.Context, env string, p engine.PeerPolicy) error {
	if e.o.Isolator == nil {
		return errNoIsolator
	}
	cfg, ok, err := e.ourNetwork(ctx, env)
	if err != nil {
		return err
	}
	if !ok {
		return nil // the network is made at the first start of a machine, which sends the policy
	}
	bridge := machine.IsolatedBridgeName(env)
	marked := cfg[machine.KeyPeerMode] == machine.PeerModeRestricted
	if p.Restricted && !marked {
		if err := e.setPeerMark(ctx, env, true); err != nil {
			return fmt.Errorf("mark the isolated network of %q restricted: %w", env, err)
		}
	}
	if err := e.o.Isolator.Routed(ctx, bridge, ptr(routedOf(env, p))); err != nil {
		if p.Restricted && !marked {
			_ = e.setPeerMark(ctx, env, false) // it was not restricted before this call, and still is not
		}
		return fmt.Errorf("the host's firewall refused the rules of %s: %w", bridge, err)
	}
	if !p.Restricted && marked {
		if err := e.setPeerMark(ctx, env, false); err != nil {
			return fmt.Errorf("take the restricted mark off the isolated network of %q: %w", env, err)
		}
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// PeerState implements engine.Peerer.
func (e *Engine) PeerState(ctx context.Context, env string) (engine.PeerState, error) {
	var st engine.PeerState
	if e.o.Isolator == nil {
		return st, errNoIsolator
	}
	cfg, ok, err := e.ourNetwork(ctx, env)
	if err != nil {
		return st, err
	}
	if !ok {
		return st, nil
	}
	st.Exists = true
	st.Marked = cfg[machine.KeyPeerMode] == machine.PeerModeRestricted
	bridge := machine.IsolatedBridgeName(env)
	if err := e.o.Isolator.Verify(ctx, bridge); err != nil {
		st.Reason = err.Error()
	} else {
		st.Enforced = true
	}
	stats, err := e.o.Isolator.Stats(ctx, bridge)
	if err == nil {
		st.Hits, st.Bytes = map[string]uint64{}, map[string]uint64{}
		for _, r := range stats.Rules {
			st.Hits[r.ID] = r.Packets
			st.Bytes[r.ID] = r.Bytes
		}
		st.Drops = api.PeerDrops{Packets: stats.DroppedPackets, Bytes: stats.DroppedBytes}
		st.CutPending = stats.CutPending
	}
	// counters that can't be read (a bridge that is not routed has none) are not a reason to say the table is not in force
	return st, nil
}

// PeerDenied implements engine.Peerer: what the host's lists hold for the environment's bridge, with the addresses turned into the names of the
// environment's machines from the engine's own record of them (the address of a machine is the one the daemon gave it). A tuple whose address is none
// of theirs (a machine that is gone) is left out: the bridge's counters still count it.
func (e *Engine) PeerDenied(ctx context.Context, env string) (engine.PeerDenied, error) {
	var out engine.PeerDenied
	if e.o.Isolator == nil {
		return out, errNoIsolator
	}
	if _, ok, err := e.ourNetwork(ctx, env); err != nil || !ok {
		return out, err
	}
	d, err := e.o.Isolator.Denied(ctx, machine.IsolatedBridgeName(env))
	if err != nil || d == nil {
		return out, err
	}
	names := e.machineAddresses(env)
	out.Full = d.Full
	for _, x := range d.Entries {
		from, to := names[x.Src], names[x.Dst]
		if from == "" || to == "" {
			continue
		}
		out.Entries = append(out.Entries, engine.PeerDeniedEntry{From: from, To: to, Proto: x.Proto, Port: x.Port, Packets: x.Packets, Expires: x.Expires})
	}
	return out, nil
}

// machineAddresses maps the addresses of an environment's machines to their names.
func (e *Engine) machineAddresses(env string) map[string]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]string{}
	for name, inst := range e.cache {
		en, mname, ok := machine.Identity(inst.Config, name)
		if !ok || en != env {
			continue
		}
		var rec machine.EgressRecord
		if machine.Decode(inst.Config, machine.KeyEgress, &rec) && rec.Address != "" {
			out[rec.Address] = mname
		}
	}
	return out
}

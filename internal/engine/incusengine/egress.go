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

var _ engine.Egresser = (*Engine)(nil)

// EgressMachines implements engine.Egresser: the instances that are ours and have an isolation record.
func (e *Engine) EgressMachines(ctx context.Context) ([]engine.EgressMachine, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []engine.EgressMachine
	peers := map[string][]string{}
	for name, inst := range e.cache {
		env, mname, ok := machine.Identity(inst.Config, name)
		if !ok {
			continue
		}
		peers[env] = append(peers[env], mname)
	}
	for name, inst := range e.cache {
		env, mname, ok := machine.Identity(inst.Config, name)
		if !ok {
			continue
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation == "" || rec.Isolation == string(api.IsolationNone) {
			continue
		}
		id := inst.Config["volatile.uuid"]
		if id == "" {
			id = "created-" + inst.CreatedAt.String()
		}
		m := engine.EgressMachine{Env: env, Machine: mname, ID: id, Running: inst.StatusCode == iapi.Running,
			Isolation: api.Isolation(rec.Isolation), Via: api.EgressVia(rec.Via), ViaDefault: rec.ViaDefault, PeerNetwork: rec.PeerNetworkOf(), ProxyPort: rec.ProxyPort, Address: rec.Address}
		if m.Via == "" {
			m.Via = api.EgressNone
		}
		if rec.Isolation == string(api.IsolationPeers) {
			m.Gateway = machine.IsolatedGateway(env).String()
		}
		if rec.Isolation == string(api.IsolationPeers) {
			// The peers' network and the environment's zone (their names for certificates: <machine>.<zone>) are reached directly.
			m.NoProxy = append(m.NoProxy, machine.IsolatedSubnet(env).String(), machine.Zone(env))
			for _, p := range peers[env] {
				if p != mname {
					m.NoProxy = append(m.NoProxy, p)
				}
			}
			sort.Strings(m.NoProxy[2:])
		}
		out = append(out, m)
	}
	// The machines that build the boxes of the catalog are not machines of an environment; they are listed here only.
	for _, c := range e.cat.list() {
		if c.id == "" {
			continue // not started yet
		}
		out = append(out, engine.EgressMachine{Env: engine.CatalogBuildEnvironment, Machine: c.machine, ID: c.id, Running: c.running,
			Isolation: api.IsolationAlone, Via: c.via})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Env != out[j].Env {
			return out[i].Env < out[j].Env
		}
		return out[i].Machine < out[j].Machine
	})
	return out, nil
}

// egressAgent finds the agent of a running machine that can have a proxy.
func (e *Engine) egressAgent(ctx context.Context, env, name string) (incus.EgressAgent, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	instName := ""
	if pname, ok := api.PluginOfSubject(name); ok {
		// A plugin's container: the subject `plugin:<name>` of the person's environment. It is no machine (nothing else about it is looked up
		// by the machines' calls), so only this name is taken, and only for a plugin that this environment has.
		a, _, err := e.pluginAgent(ctx, env, pname)
		if err != nil {
			return nil, err
		}
		ea, ok := a.(incus.EgressAgent)
		if !ok {
			return nil, host.ErrEgressUnsupported
		}
		return ea, nil
	}
	if api.IsDaemonOwned(env) && env != engine.CatalogBuildEnvironment {
		return nil, engine.NotFound("no machine named %q in environment %q", name, env) // no other daemon-owned machines exist
	}
	if env == engine.CatalogBuildEnvironment {
		c := e.cat.byMachine(name)
		if c == nil {
			return nil, engine.NotFound("no machine named %q in environment %q", name, env)
		}
		if !c.running {
			return nil, engine.Conflict("machine %q is not running", name)
		}
		instName = c.instance
	} else {
		inst := e.instanceFor(env, name)
		if inst == nil {
			return nil, engine.NotFound("no machine named %q in environment %q", name, env)
		}
		if inst.StatusCode != iapi.Running {
			return nil, engine.Conflict("machine %q is not running", name)
		}
		instName = inst.Name
	}
	a, _, err := e.o.Agents.Ensure(ctx, instName)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	ea, ok := a.(incus.EgressAgent)
	if !ok {
		return nil, host.ErrEgressUnsupported
	}
	return ea, nil
}

// EgressAttach implements engine.Egresser.
func (e *Engine) EgressAttach(ctx context.Context, env, name string, p agentapi.EgressProxy) (*mux.Session, *agentapi.EgressStatus, error) {
	ea, err := e.egressAgent(ctx, env, name)
	if err != nil {
		return nil, nil, err
	}
	if p.ListenOnly {
		// A plugin's container: an agent that does not know the field would write settings in the plugin's image, so one without the capability is
		// not given the proxy at all.
		pname, _ := api.PluginOfSubject(name)
		a, _, err := e.pluginAgent(ctx, env, pname)
		if err != nil {
			return nil, nil, err
		}
		if !agentapi.HasCapability(agentCaps(ctx, a), agentapi.CapEgressListen) {
			return nil, nil, host.ErrAgentTooOld
		}
	}
	st, err := ea.SetEgress(ctx, agentapi.EgressConfig{Proxy: &p})
	if err != nil {
		return nil, nil, err
	}
	sess, err := ea.DialEgressControl(ctx, mux.Config{})
	if err != nil {
		return nil, nil, err
	}
	return sess, st, nil
}

// EgressDetach implements engine.Egresser.
func (e *Engine) EgressDetach(ctx context.Context, env, name string) error {
	ea, err := e.egressAgent(ctx, env, name)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) || errors.Is(err, host.ErrEgressUnsupported) {
			return nil
		}
		return err
	}
	if err := ea.RemoveEgress(ctx); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrEgressUnsupported) {
		return err
	}
	return nil
}

// EgressInstallCA implements engine.Egresser.
func (e *Engine) EgressInstallCA(ctx context.Context, env, name, kind string, ca agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error) {
	ea, err := e.egressAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	return ea.SetEgressCA(ctx, kind, ca)
}

// EgressRemoveCA implements engine.Egresser.
func (e *Engine) EgressRemoveCA(ctx context.Context, env, name, kind string) error {
	ea, err := e.egressAgent(ctx, env, name)
	if err != nil {
		if errors.Is(err, host.ErrEgressUnsupported) {
			return nil
		}
		return err
	}
	if err := ea.RemoveEgressCA(ctx, kind); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrEgressUnsupported) {
		return err
	}
	return nil
}

// EgressTransparent implements engine.Egresser: the machine is told its default route and resolver again, and the answer says
// whether the agent has made them.
func (e *Engine) EgressTransparent(ctx context.Context, env, name string) (*agentapi.NetworkStatus, error) {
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
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		return nil, err
	}
	var spec api.MachineSpec
	found := false
	for _, ms := range stored.Spec.Machines {
		if string(ms.Name) == name {
			spec, _ = e.effectiveSpec(ms)
			found = true
		}
	}
	if !found {
		return nil, engine.NotFound("no machine named %q in the specification of environment %q", name, env)
	}
	a, _, err := e.o.Agents.Ensure(ctx, inst.Name)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, engine.Conflict("the guest agent of the machine can't be reached yet: %v", err)
	}
	caps := agentCaps(ctx, a)
	if !agentapi.HasCapability(caps, agentapi.CapNetGateway) {
		return nil, host.ErrAgentTooOld
	}
	cfg, err := e.newMC(env, name, nil, false).guestNetwork(spec, inst, caps)
	if err != nil {
		return nil, err
	}
	return a.SetNetwork(ctx, cfg)
}

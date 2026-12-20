package daemon

import (
	"context"
	"errors"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
)

var errNoEgress = errors.New("the egress service has not started")

// pluginEgress is the plugin service's way to the egress service (plugin.Egress): the egress service starts first and the plugin service after it,
// and either may be absent (an engine that can't offer machines), so the service is looked up at each call.
type pluginEgress struct{ d *Daemon }

var _ plugin.Egress = pluginEgress{}

func (p pluginEgress) svc() *egress.Service { return p.d.egressSvc.Load() }

func (p pluginEgress) SetDeclared(env, name string, d plugin.EgressDeclared) {
	if s := p.svc(); s != nil {
		s.SetDeclared(env, name, egress.Declared{Entries: d.Entries, Daemon: d.Daemon, ThirdParty: d.ThirdParty})
	}
}

func (p pluginEgress) ClearDeclared(env, name string) {
	if s := p.svc(); s != nil {
		s.ClearDeclared(env, name)
	}
}

func (p pluginEgress) Forget(env, name string) {
	if s := p.svc(); s != nil {
		s.ForgetPlugin(env, name)
	}
}

func (p pluginEgress) Attached(env, name string) (bool, string) {
	s := p.svc()
	if s == nil {
		return false, "the egress service has not started"
	}
	return s.PluginAttached(env, name)
}

func (p pluginEgress) Kick() {
	if s := p.svc(); s != nil {
		s.Kick()
	}
}

func (p pluginEgress) SyncDaemon(env, name, owner, label, what string, rules []plugin.EgressDaemonRule) []error {
	s := p.svc()
	if s == nil {
		return []error{errNoEgress}
	}
	var drs []egress.DaemonRule
	for _, r := range rules {
		drs = append(drs, egress.DaemonRule{Rule: egress.Rule{Action: egress.Allow, Host: r.Host, Ports: r.Ports, Inspect: r.Inspect, Methods: r.Methods, PathPrefixes: r.PathPrefixes, Queries: r.Queries, Proto: "tcp"}, Values: r.Values})
	}
	return s.SyncPluginDaemon(env, name, owner, label, drs, what)
}

func (p pluginEgress) Inspecting(env, name string) (bool, string) {
	s := p.svc()
	if s == nil {
		return false, "the egress service has not started"
	}
	v, ok := s.PluginEgress(env, name)
	if !ok || v.Inspection == nil {
		return false, "the plugin's way out is not there"
	}
	if v.Inspection.State == api.InspectionOK {
		return true, ""
	}
	return false, "inspection is " + v.Inspection.State + ": " + v.Inspection.Reason
}

func (p pluginEgress) DaemonRuleOf(env, name, owner string) (string, string, bool) {
	if s := p.svc(); s != nil {
		return s.DaemonRuleOf(env, name, owner)
	}
	return "", "", false
}

func (p pluginEgress) DaemonHasValues(env, name, owner string) bool {
	s := p.svc()
	return s != nil && s.DaemonHasValues(env, name, owner)
}

func (p pluginEgress) DropDaemon(env, name, owner, what string) {
	if s := p.svc(); s != nil {
		s.DropPluginDaemon(env, name, owner, what)
	}
}

// pluginSubjects offers the plugins that have a way out to the egress service as machines of their environments (`plugin:<name>`): the engine
// does not list a plugin's container among its machines, and the plugin service knows which ones have a way out.
func (h egressHost) pluginMachines(ctx context.Context) ([]egress.MachineInfo, error) {
	if h.plugins == nil || h.pl == nil {
		return nil, nil
	}
	subs := h.plugins()
	if len(subs) == 0 {
		return nil, nil
	}
	insts, err := h.pl.PluginInstances(ctx)
	if err != nil {
		return nil, err
	}
	byKey := map[string]engine.PluginInstance{}
	for _, in := range insts {
		byKey[in.Env+"/"+in.Name] = in
	}
	var out []egress.MachineInfo
	for _, sub := range subs {
		mi := egress.MachineInfo{Env: sub.Env, Machine: api.PluginSubject(sub.Plugin), ID: "plugin-" + sub.Env + "/" + sub.Plugin, Isolation: api.IsolationAlone,
			Via: api.EgressProxy, ViaDefault: true, ProxyPort: engine.PluginProxyPort}
		if in, ok := byKey[sub.Env+"/"+sub.Plugin]; ok {
			mi.ID, mi.Running = in.ID, in.Running
		}
		out = append(out, mi)
	}
	return out, nil
}

// trustCoverage answers the callback egress.trust-coverage of the `certs` plugin from the egress service's record of what the agents reported.
type trustCoverage struct{ s *egress.Service }

var _ plugin.TrustCoverageSource = trustCoverage{}

func (t trustCoverage) TrustCoverage(env string) []plugin.MachineTrust {
	var out []plugin.MachineTrust
	for _, m := range t.s.InspectionOf(env) {
		out = append(out, plugin.MachineTrust{Machine: m.Machine, State: m.EnvironmentState, Reason: m.EnvironmentReason, Fingerprint: m.EnvironmentFingerprint,
			InspectionState: m.State, InspectionFingerprint: m.Fingerprint, Coverage: m.Coverage})
	}
	return out
}

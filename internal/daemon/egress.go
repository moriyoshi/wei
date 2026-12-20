package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/certs"
)

// egressHost offers the engine's isolated machines to the egress service.
type egressHost struct {
	e engine.Egresser
	// r is the engine's side of the machines' resolvers (nil: the engine has none, and no machine is given one).
	r engine.Resolverer
	// plugins lists the plugins that have a way out of their own (the plugin service's), and pl is the engine's side of their containers: they are
	// subjects of the service (`plugin:<name>`) next to the machines (plugin_egress.go).
	plugins func() []plugin.EgressSubject
	pl      engine.Plugger
}

var errNoResolver = errors.New("the engine has no resolvers")

// ResolverMachines, ResolverSet, ResolverStatus and ResolverRemove make egressHost an egress.ResolverHost.
func (h egressHost) ResolverMachines(ctx context.Context) ([]egress.ResolverMachine, error) {
	if h.r == nil {
		return nil, errNoResolver
	}
	ms, err := h.r.ResolverMachines(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]egress.ResolverMachine, 0, len(ms))
	for _, m := range ms {
		out = append(out, egress.ResolverMachine{Env: m.Env, Machine: m.Machine, ID: m.ID, Running: m.Running, Isolation: m.Isolation, Via: m.Via,
			Hostname: m.Hostname, Address: m.Address})
	}
	return out, nil
}

func (h egressHost) ResolverSet(ctx context.Context, env, machine string, cfg agentapi.ResolverConfig) (*agentapi.ResolverStatus, error) {
	if h.r == nil {
		return nil, errNoResolver
	}
	return h.r.ResolverSet(ctx, env, machine, cfg)
}

func (h egressHost) ResolverStatus(ctx context.Context, env, machine string) (*agentapi.ResolverStatus, error) {
	if h.r == nil {
		return nil, errNoResolver
	}
	return h.r.ResolverStatus(ctx, env, machine)
}

func (h egressHost) ResolverRemove(ctx context.Context, env, machine string) error {
	if h.r == nil {
		return errNoResolver
	}
	return h.r.ResolverRemove(ctx, env, machine)
}

// ResolverAttach makes egressHost an egress.ResolverAttacher.
func (h egressHost) ResolverAttach(ctx context.Context, env, machine string) (*mux.Session, error) {
	if h.r == nil {
		return nil, errNoResolver
	}
	return h.r.ResolverAttach(ctx, env, machine)
}

var _ egress.ResolverHost = egressHost{}
var _ egress.ResolverAttacher = egressHost{}

func (h egressHost) Machines(ctx context.Context) ([]egress.MachineInfo, error) {
	ms, err := h.e.EgressMachines(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]egress.MachineInfo, 0, len(ms))
	for _, m := range ms {
		out = append(out, egress.MachineInfo{Env: m.Env, Machine: m.Machine, ID: m.ID, Running: m.Running, Isolation: m.Isolation, Via: m.Via,
			ProxyPort: m.ProxyPort, Address: m.Address, Gateway: m.Gateway, ViaDefault: m.ViaDefault, PeerNetwork: m.PeerNetwork, NoProxy: m.NoProxy})
	}
	pm, err := h.pluginMachines(ctx)
	if err != nil {
		return nil, err
	}
	return append(out, pm...), nil
}

func (h egressHost) Attach(ctx context.Context, env, machine string, p agentapi.EgressProxy) (*mux.Session, *agentapi.EgressStatus, error) {
	return h.e.EgressAttach(ctx, env, machine, p)
}

func (h egressHost) Detach(ctx context.Context, env, machine string) error {
	return h.e.EgressDetach(ctx, env, machine)
}

func (h egressHost) Transparent(ctx context.Context, env, machine string) (*agentapi.NetworkStatus, error) {
	return h.e.EgressTransparent(ctx, env, machine)
}

func (h egressHost) InstallCA(ctx context.Context, env, machine, kind string, ca agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error) {
	return h.e.EgressInstallCA(ctx, env, machine, kind, ca)
}

func (h egressHost) RemoveCA(ctx context.Context, env, machine, kind string) error {
	err := h.e.EgressRemoveCA(ctx, env, machine, kind)
	var ee *engine.Error
	if errors.As(err, &ee) && ee.Kind == engine.KindNotFound {
		return egress.ErrMachineGone
	}
	return err
}

func (h egressHost) TransparentUnavailable(ctx context.Context) string {
	return h.e.TransparentUnavailable(ctx)
}

func (h egressHost) PeerFilterUnavailable(ctx context.Context) string {
	return h.e.PeerFilterUnavailable(ctx)
}

func (h egressHost) PeerRoutedUnavailable(ctx context.Context) string {
	return h.e.PeerRoutedUnavailable(ctx)
}

// PeerApply and PeerStatus make egressHost an egress.PeerHost: the rules between the machines of an environment, held by the engine's host
// firewall. An engine that holds none answers egress.ErrPeersUnsupported.
func (h egressHost) PeerApply(ctx context.Context, env string, p egress.PeerSend) error {
	pe, ok := h.e.(engine.Peerer)
	if !ok {
		return egress.ErrPeersUnsupported
	}
	return pe.PeerApply(ctx, env, engine.PeerPolicy{Restricted: p.Restricted, Rules: p.Rules})
}

func (h egressHost) PeerStatus(ctx context.Context, env string) (egress.PeerStatus, error) {
	pe, ok := h.e.(engine.Peerer)
	if !ok {
		return egress.PeerStatus{}, egress.ErrPeersUnsupported
	}
	st, err := pe.PeerState(ctx, env)
	if err != nil {
		return egress.PeerStatus{}, err
	}
	return egress.PeerStatus{Exists: st.Exists, Marked: st.Marked, Enforced: st.Enforced, Reason: st.Reason, CutPending: st.CutPending, Hits: st.Hits, Bytes: st.Bytes, Drops: st.Drops}, nil
}

func (h egressHost) PeerDenied(ctx context.Context, env string) (egress.DeniedRead, error) {
	pe, ok := h.e.(engine.Peerer)
	if !ok {
		return egress.DeniedRead{}, egress.ErrPeersUnsupported
	}
	d, err := pe.PeerDenied(ctx, env)
	if err != nil {
		return egress.DeniedRead{}, err
	}
	out := egress.DeniedRead{Full: d.Full}
	for _, x := range d.Entries {
		out.Entries = append(out.Entries, egress.DeniedSeen{From: x.From, To: x.To, Proto: x.Proto, Port: x.Port, Packets: x.Packets, Expires: x.Expires})
	}
	return out, nil
}

var _ egress.PeerDeniedHost = egressHost{}

// egressConfig is the daemon's configuration as the egress service takes it.
func egressConfig(c config.Egress) egress.Config {
	return egress.Config{
		Enabled: c.On(), Ask: c.AsksPerson(), HoldSeconds: c.HoldSeconds, OnceSeconds: c.OnceSeconds, InspectWaitSeconds: inspectWait(c), SpecRules: c.SpecRules,
		PeerMaxRules: c.Peers.MaxRules,
		Cap:          egress.Cap{Allow: c.Cap.Allow, Deny: c.Cap.Deny, Ports: c.Cap.Ports, MaxRulesPerEnv: c.Cap.MaxRulesPerEnv},
		Limits: egress.Limits{ConnectionsPerMachine: c.Limits.ConnectionsPerMachine, PendingPerMachine: c.Limits.PendingPerMachine,
			ConnectionsTotal: c.Limits.ConnectionsTotal, PendingTotal: c.Limits.PendingTotal, BytesPerSecond: c.Limits.BytesPerSecond},
		DNSGate:   c.DNSGateOrDefault(),
		DNSLimits: egress.DNSLimits{UnmatchedNamesPerMinute: c.DNS.Limits.UnmatchedNamesPerMinute, LongLabelNamesPerMinute: c.DNS.Limits.LongLabelNamesPerMinute},
	}
}

// startEgress starts the egress service over the engine, when the engine can offer machines to it (the service answers questions
// about rules in any case).
func (d *Daemon) startEgress(ctx context.Context, o Options, lg *slog.Logger) (*egress.Service, error) {
	var host egress.Host
	if eg, ok := d.eng.(engine.Egresser); ok {
		r, _ := d.eng.(engine.Resolverer)
		pl, _ := d.eng.(engine.Plugger)
		host = egressHost{e: eg, r: r, pl: pl, plugins: func() []plugin.EgressSubject {
			if ps := d.pluginSvc.Load(); ps != nil {
				return ps.EgressSubjects()
			}
			return nil
		}}
	}
	via := o.Config.Egress.AllowVia
	if len(via) == 0 {
		via = []string{"proxy", "transparent"}
	}
	connPort, dnsPort := o.Config.Egress.TransparentPorts()
	d.certs = certs.NewLateClient(func() certs.Caller {
		if ps := d.pluginSvc.Load(); ps != nil {
			return ps
		}
		return nil
	})
	svc, err := egress.New(egress.Options{
		Authority: d.certs,
		Dir:       strings.TrimRight(o.StateDir, "/"), Config: egressConfig(o.Config.Egress), Host: host, Log: lg,
		ForceIsolation: o.Config.Egress.Level(), ForbidOpenPeers: !o.Config.Egress.OpenPeersAllowed(), AllowVia: via, TransparentPort: connPort, TransparentDNSPort: dnsPort, Changes: d.changes,
	})
	if err != nil {
		return nil, err
	}
	svc.Start(ctx)
	return svc, nil
}

var _ = api.IsolationNone

// buildEgress isolates the machines that build the boxes of the catalog: the egress service gives each the destinations of its
// recipe (rules of the source "daemon") and nothing else, and says whether its proxy is attached.
type buildEgress struct{ d *Daemon }

func (b buildEgress) Enabled() (bool, string) {
	svc := b.d.egressSvc.Load()
	if svc == nil {
		return false, "the egress service has not started"
	}
	if !svc.Policy().Config().Enabled {
		return false, "the daemon's configuration turns the feature off (egress.enabled)"
	}
	return true, ""
}

func (b buildEgress) Allow(env, machine string, rules []api.EgressRuleSpec) []error {
	svc := b.d.egressSvc.Load()
	if svc == nil {
		return []error{errors.New("the egress service has not started")}
	}
	return svc.SyncDaemon(env, machine, rules)
}

func (b buildEgress) Attached(env, machine string) (bool, string) {
	svc := b.d.egressSvc.Load()
	if svc == nil {
		return false, "the egress service has not started"
	}
	v, ok := svc.MachineEgress(env, machine)
	switch {
	case !ok:
		return false, "the egress service has not seen the machine yet"
	case v.State == "ok":
		return true, ""
	case v.Reason != "":
		return false, v.Reason
	}
	return false, "the proxy is " + v.State
}

func (b buildEgress) Forget(env string) {
	if svc := b.d.egressSvc.Load(); svc != nil {
		svc.ForgetQuietly(env)
	}
}

// inspectWait is egress.inspect_wait_seconds as the egress service takes it.
func inspectWait(c config.Egress) *int {
	v := c.InspectWait()
	return &v
}

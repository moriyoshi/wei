package tailnet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

// Tailscale Funnel (.agents/docs/design/tailscale-membership.md, "Funnel: built"): a rule makes one TCP port of a member machine's loopback
// reachable from the public internet through one of the device's three public ports. The rules are the daemon's own record, kept in the machine's
// entry of tailnet.json with the identity (volatile.uuid) of the machine they were opened for, so that a machine made again under the same name,
// or a copy, never has one. Only a person opens one (OpenFunnel, from the API's two doors), and only with the public address typed.
//
// A Vagrantfile can ask (api.TailnetSpec): the daemon keeps what each environment's spec asks for in memory (SyncSpec), shows it, and holds it.
// A person who allows an ask opens the rule the ordinary way; a rule that came from an ask ends when the Vagrantfile stops asking.

// FunnelRule is one open rule, as it is kept.
type FunnelRule struct {
	PublicPort  int `json:"public_port"`
	MachinePort int `json:"machine_port"`
	// Instance is the machine the rule was opened for (Incus's volatile.uuid). The rule is dead for any other machine.
	Instance string `json:"instance"`
	// Source is api.FunnelByPerson or api.FunnelByVagrantfile.
	Source string `json:"source"`
	// Confirmed is the public address that the person confirmed by typing it: the one the daemon computed (the typed text was only compared with it).
	Confirmed string    `json:"confirmed"`
	By        string    `json:"by,omitempty"`
	At        time.Time `json:"at"`
	// Rev changes at each act of a person, so that the host program tries again a rule that it gave up on.
	Rev int64 `json:"rev"`
}

// closedRule is a rule that ended, with the machine it was for, so that the change log can say it.
type closedRule struct {
	env, machine string
	rule         FunnelRule
}

// funnelDetail is the text of a change-log entry of a rule: the ports, the public address (when it is known), and where the rule came from. It
// never has anything of a visitor, and none is known here.
func funnelDetail(public, machinePort int, address, source, why string) string {
	d := fmt.Sprintf("public port %d to machine port %d", public, machinePort)
	if address != "" {
		d += ", address " + address
	}
	if source != "" {
		d += ", source " + source
	}
	if why != "" {
		d += ": " + why
	}
	return d
}

// funnelLog writes a line of the change log about a rule. by is who acted: web, socket or incus for a person, daemon for what ends by itself.
func (s *Service) funnelLog(env, machine, action, by, outcome, detail string) {
	if s.o.Changes == nil {
		return
	}
	s.o.Changes.Add(api.ChangeEntry{Time: s.o.Now().UTC(), Environment: env, Kind: api.ChangeFunnel, Action: action, Subject: machine, Machines: []string{machine}, By: by, Outcome: outcome, Detail: detail})
}

// funnelEnded says in the change log that the daemon ended rules, and why.
func (s *Service) funnelEnded(rules []closedRule, why string) {
	for _, c := range rules {
		s.funnelLog(c.env, c.machine, api.ChangeFunnelClose, api.ByDaemon, api.OutcomeOK, funnelDetail(c.rule.PublicPort, c.rule.MachinePort, c.rule.Confirmed, c.rule.Source, why))
	}
}

// noteFunnelErrorsLocked says in the change log that the host program gave up on a rule: its report for the rule moved to error. A rule is
// noted once for each revision of it (a person who opens it again starts a new one). s.mu is held.
func (s *Service) noteFunnelErrorsLocked(k [2]string, old, now narrow.MachineStatus) {
	i := find(s.list, k[0], k[1])
	if i < 0 {
		return
	}
	for _, f := range now.Funnel {
		if f.State != narrow.FunnelStatusError {
			continue
		}
		if old.ID == now.ID && slices.ContainsFunc(old.Funnel, func(o narrow.FunnelStatus) bool {
			return o.PublicPort == f.PublicPort && o.Rev == f.Rev && o.State == narrow.FunnelStatusError
		}) {
			continue
		}
		for _, r := range s.list[i].Funnel {
			if r.PublicPort == f.PublicPort && r.Rev == f.Rev && r.Instance == now.ID {
				s.funnelLog(k[0], k[1], api.ChangeFunnelError, api.ByDaemon, api.OutcomeFailed,
					funnelDetail(r.PublicPort, r.MachinePort, r.Confirmed, r.Source, "the host program gave up serving it after retries: "+f.Message))
			}
		}
	}
}

// FunnelDecline is an ask that a person said no to; it holds while the Vagrantfile asks for the same.
type FunnelDecline struct {
	Env         string `json:"env"`
	Machine     string `json:"machine"`
	PublicPort  int    `json:"public_port"`
	MachinePort int    `json:"machine_port"`
}

// SpecSource is what the service reads to learn what the Vagrantfiles ask for, when it starts.
type SpecSource interface {
	ListEnvironments(ctx context.Context) ([]api.Environment, error)
	GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error)
}

// nextRevLocked is a revision that no rule has had: the clock's, or one more than the last given when the clock did not move. s.mu is held.
func (s *Service) nextRevLocked() int64 {
	s.rev = max(s.o.Now().UnixNano(), s.rev+1)
	return s.rev
}

func (s *Service) forbidden() bool { return s.o.FunnelForbidden }

// Name implements service.Service.
func (*Service) Name() string { return "tailnet" }

// SyncSpec implements service.Service: it keeps what the environment's machines ask of the tailnet. A rule that a Vagrantfile asked for and that
// the Vagrantfile no longer asks for is closed, and so is a decline of an ask that is gone.
func (s *Service) SyncSpec(_ context.Context, env string, spec *api.EnvironmentSpec) {
	if spec == nil {
		return
	}
	asks := map[string][]api.TailnetFunnelSpec{}
	for _, m := range spec.Machines {
		if m.Tailnet != nil && len(m.Tailnet.Funnel) > 0 {
			asks[string(m.Name)] = slices.Clone(m.Tailnet.Funnel)
		}
	}
	s.mu.Lock()
	changed := false
	for k := range s.asks {
		if k[0] == env {
			if _, ok := asks[k[1]]; !ok {
				delete(s.asks, k)
				changed = true
			}
		}
	}
	for name, a := range asks {
		k := [2]string{env, name}
		if !slices.Equal(s.asks[k], a) {
			changed = true
		}
		if s.asks == nil {
			s.asks = map[[2]string][]api.TailnetFunnelSpec{}
		}
		s.asks[k] = a
	}
	closed := s.dropStaleLocked(env)
	s.mu.Unlock()
	if changed || closed {
		s.notify()
	}
}

// dropStaleLocked closes the rules of env whose ask left the Vagrantfile, and forgets the declines of asks that are gone. s.mu is held.
func (s *Service) dropStaleLocked(env string) bool {
	asked := func(machine string, public, mport int) bool {
		return slices.ContainsFunc(s.asks[[2]string{env, machine}], func(f api.TailnetFunnelSpec) bool { return f.PublicPort == public && f.MachinePort == mport })
	}
	changed := false
	var closed []closedRule
	next := slices.Clone(s.list)
	for i := range next {
		if next[i].Env != env {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(next[i].Funnel), func(r FunnelRule) bool {
			gone := r.Source == api.FunnelByVagrantfile && !asked(next[i].Machine, r.PublicPort, r.MachinePort)
			if gone {
				closed = append(closed, closedRule{env, next[i].Machine, r})
				s.o.Log.Info("funnel rule closed: the Vagrantfile no longer asks for it", "environment", env, "machine", next[i].Machine, "public_port", r.PublicPort, "machine_port", r.MachinePort)
			}
			return gone
		})
		if len(kept) != len(next[i].Funnel) {
			next[i].Funnel, changed = kept, true
		}
	}
	decl := slices.DeleteFunc(slices.Clone(s.declines), func(d FunnelDecline) bool { return d.Env == env && !asked(d.Machine, d.PublicPort, d.MachinePort) })
	if len(decl) != len(s.declines) {
		changed = true
	}
	if !changed {
		return false
	}
	if err := s.persist(next, s.envKeys, s.defaults, decl); err != nil {
		s.o.Log.Warn("the Funnel rules could not be kept", "error", err)
		return false
	}
	s.list, s.declines = next, decl
	s.funnelEnded(closed, "the Vagrantfile no longer asks for it")
	return true
}

// SyncAll reads every environment's spec once, so that a service that was made after the specs were put knows what they ask.
func (s *Service) SyncAll(ctx context.Context, src SpecSource) {
	envs, err := src.ListEnvironments(ctx)
	if err != nil {
		s.o.Log.Debug("the specs could not be read for Funnel asks", "error", err)
		return
	}
	for _, e := range envs {
		spec, err := src.GetEnvironmentSpec(ctx, string(e.Name))
		if err != nil {
			continue
		}
		s.SyncSpec(ctx, string(e.Name), &spec)
	}
}

// MachineGone implements service.Service: the rules of a machine that was destroyed end with it (the membership's entry stays, as it does for
// any machine, for a person to see).
func (s *Service) MachineGone(env, machine string) {
	s.closeFunnel(func(e Entry) bool { return e.Env == env && e.Machine == machine }, "the machine was destroyed")
}

// EnvironmentGone implements service.Service.
func (s *Service) EnvironmentGone(env string) {
	s.mu.Lock()
	for k := range s.asks {
		if k[0] == env {
			delete(s.asks, k)
		}
	}
	decl := slices.DeleteFunc(slices.Clone(s.declines), func(d FunnelDecline) bool { return d.Env == env })
	if len(decl) != len(s.declines) {
		if err := s.persist(s.list, s.envKeys, s.defaults, decl); err == nil {
			s.declines = decl
		}
	}
	s.mu.Unlock()
	s.closeFunnel(func(e Entry) bool { return e.Env == env }, "the environment was deleted")
}

// closeFunnel closes every rule of the entries that match, and says why.
func (s *Service) closeFunnel(match func(Entry) bool, why string) bool {
	s.mu.Lock()
	next := slices.Clone(s.list)
	n := 0
	var closed []closedRule
	for i := range next {
		if match(next[i]) && len(next[i].Funnel) > 0 {
			n += len(next[i].Funnel)
			for _, r := range next[i].Funnel {
				closed = append(closed, closedRule{next[i].Env, next[i].Machine, r})
			}
			s.o.Log.Info("funnel rules closed: "+why, "environment", next[i].Env, "machine", next[i].Machine, "rules", len(next[i].Funnel))
			next[i].Funnel = nil
		}
	}
	if n == 0 {
		s.mu.Unlock()
		return false
	}
	if err := s.persist(next, s.envKeys, s.defaults, s.declines); err != nil {
		s.mu.Unlock()
		s.o.Log.Warn("the Funnel rules could not be kept", "error", err)
		return false
	}
	s.list = next
	s.mu.Unlock()
	s.funnelEnded(closed, why)
	s.notify()
	return true
}

// CloseAllFunnel closes every rule: the feature is being turned off.
func (s *Service) CloseAllFunnel() {
	s.closeFunnel(func(Entry) bool { return true }, "the feature was turned off")
}

// ForgetFunnel closes every rule in the file of a feature that is off (it is not read otherwise, and nothing is written unless a rule was
// there): a feature that is turned on again later starts with no rule public. It reports how many it closed.
//
// changes may be nil. Each rule closed is a line of it, by the daemon.
func ForgetFunnel(path string, changes *changelog.Log) (int, error) {
	f, err := loadAll(path)
	if err != nil {
		return 0, err
	}
	n := 0
	var closed []closedRule
	for i := range f.Machines {
		n += len(f.Machines[i].Funnel)
		for _, r := range f.Machines[i].Funnel {
			closed = append(closed, closedRule{f.Machines[i].Env, f.Machines[i].Machine, r})
		}
		f.Machines[i].Funnel = nil
	}
	if n == 0 {
		return 0, nil
	}
	if err := saveFile(path, f); err != nil {
		return n, err
	}
	(&Service{o: Options{Changes: changes, Now: time.Now}}).funnelEnded(closed, "the tailnet feature is off")
	return n, nil
}

// pruneFunnel closes the rules of a machine that is not the one they were opened for: it was destroyed, or made again.
func (s *Service) pruneFunnel(ctx context.Context) {
	s.mu.Lock()
	var todo []Entry
	for _, e := range s.list {
		if len(e.Funnel) > 0 {
			todo = append(todo, e)
		}
	}
	s.mu.Unlock()
	for _, e := range todo {
		id, err := s.o.Engine.MachineID(ctx, e.Env, e.Machine)
		var ee *engine.Error
		switch {
		case err == nil:
		case errors.As(err, &ee) && ee.Kind == engine.KindNotFound:
			id = ""
		default:
			continue // can't tell now (Incus is not ready): nothing is served meanwhile, and nothing is decided
		}
		s.closeFunnelRules(e.Env, e.Machine, func(r FunnelRule) bool { return r.Instance != id }, "the machine was destroyed or made again: a rule is only for the machine it was opened for")
	}
}

func (s *Service) closeFunnelRules(env, machine string, which func(FunnelRule) bool, why string) {
	s.mu.Lock()
	i := find(s.list, env, machine)
	if i < 0 {
		s.mu.Unlock()
		return
	}
	next := slices.Clone(s.list)
	var closed []FunnelRule
	next[i].Funnel = slices.DeleteFunc(slices.Clone(next[i].Funnel), func(r FunnelRule) bool {
		if which(r) {
			closed = append(closed, r)
			return true
		}
		return false
	})
	if len(closed) == 0 {
		s.mu.Unlock()
		return
	}
	if err := s.persist(next, s.envKeys, s.defaults, s.declines); err != nil {
		s.mu.Unlock()
		s.o.Log.Warn("the Funnel rules could not be kept", "error", err)
		return
	}
	s.list = next
	s.mu.Unlock()
	for _, r := range closed {
		s.o.Log.Info("funnel rule closed: "+why, "environment", env, "machine", machine, "public_port", r.PublicPort, "machine_port", r.MachinePort)
		s.funnelEnded([]closedRule{{env, machine, r}}, why)
	}
	s.notify()
}

// funnelAddress is the address that a rule on public would have, from what the host program said of the device. "" until it is known.
func (s *Service) funnelAddress(env, machine, id string, public int) string {
	s.mu.Lock()
	rep, have := s.reports[[2]string{env, machine}]
	s.mu.Unlock()
	if !have || rep.ID != id || rep.Assigned == "" || rep.Tailnet == "" {
		return ""
	}
	return api.FunnelURL(rep.Assigned, rep.Tailnet, public)
}

func fieldInvalid(pointer, code, format string, a ...any) *engine.Error {
	return engine.Invalid(api.FieldErrors{{Pointer: pointer, Code: code, Reason: fmt.Sprintf(format, a...)}}, format, a...)
}

// OpenFunnel opens a rule, or changes the machine port of the one that is open on that port. It is a person's act: by says through which door
// (web or socket). The machine must be a member, with a device whose name is known, and the typed address must be the one the daemon computed.
func (s *Service) OpenFunnel(ctx context.Context, env, machine string, public int, req api.TailnetFunnelRequest, by string) (api.TailnetFunnelRule, error) {
	if s.forbidden() {
		return api.TailnetFunnelRule{}, engine.ConflictCode(api.CodeFunnelForbidden, "Funnel is forbidden by tailscale.funnel in the daemon's configuration (/etc/wei/config.yaml)")
	}
	if !api.ValidFunnelPublicPort(public) {
		return api.TailnetFunnelRule{}, fieldInvalid("/public_port", "", "%d is not a port that Funnel serves: use 443, 8443 or 10000", public)
	}
	if req.MachinePort < 1 || req.MachinePort > 65535 {
		return api.TailnetFunnelRule{}, fieldInvalid("/machine_port", "", "machine_port must be a port from 1 to 65535")
	}
	m, err := s.o.Engine.GetMachine(ctx, env, machine)
	if err != nil {
		return api.TailnetFunnelRule{}, err
	}
	if m.State == api.StateNotCreated {
		return api.TailnetFunnelRule{}, engine.ConflictCode(api.CodeMachineNotCreated, "machine %q of environment %q has not been made yet; run `up` first", machine, env)
	}
	id, err := s.o.Engine.MachineID(ctx, env, machine)
	if err != nil {
		return api.TailnetFunnelRule{}, err
	}
	s.mu.Lock()
	i := find(s.list, env, machine)
	var e Entry
	if i >= 0 {
		e = s.list[i]
	}
	s.mu.Unlock()
	if i < 0 || (!e.FollowRecreate && e.Instance != id) {
		return api.TailnetFunnelRule{}, fieldInvalid("/tailnet", "", "the machine is not a member of the tailnet: make it one first (`wei tailnet enable %s`); a Funnel rule belongs to a member", machine)
	}
	url := s.funnelAddress(env, machine, id, public)
	if url == "" {
		return api.TailnetFunnelRule{}, engine.ConflictCode(api.CodeFunnelAddressUnknown, "the machine's public address is not known yet: its device has not come up on the tailnet (see `wei tailnet status`); try again when it is up")
	}
	if !api.SameFunnelURL(req.ConfirmURL, url) {
		return api.TailnetFunnelRule{}, fieldInvalid("/confirm_url", api.CodeFunnelConfirm, "type the machine's public address to open it: %s (what you typed is not it)", url)
	}
	now := s.o.Now().UTC().Truncate(time.Second)
	src := api.FunnelByPerson
	s.mu.Lock()
	if slices.ContainsFunc(s.asks[[2]string{env, machine}], func(f api.TailnetFunnelSpec) bool { return f.PublicPort == public && f.MachinePort == req.MachinePort }) {
		src = api.FunnelByVagrantfile
	}
	rule := FunnelRule{PublicPort: public, MachinePort: req.MachinePort, Instance: id, Source: src, Confirmed: url, By: by, At: now, Rev: s.nextRevLocked()}
	next := slices.Clone(s.list)
	// The entry may have changed while the engine was asked: look again.
	i = find(next, env, machine)
	if i < 0 {
		s.mu.Unlock()
		return api.TailnetFunnelRule{}, fieldInvalid("/tailnet", "", "the machine is not a member of the tailnet")
	}
	next[i].Funnel = append(slices.DeleteFunc(slices.Clone(next[i].Funnel), func(r FunnelRule) bool { return r.PublicPort == public }), rule)
	slices.SortFunc(next[i].Funnel, func(a, b FunnelRule) int { return a.PublicPort - b.PublicPort })
	decl := slices.DeleteFunc(slices.Clone(s.declines), func(d FunnelDecline) bool { return d.Env == env && d.Machine == machine && d.PublicPort == public })
	if err := s.persist(next, s.envKeys, s.defaults, decl); err != nil {
		s.mu.Unlock()
		return api.TailnetFunnelRule{}, fmt.Errorf("the rule could not be kept: %w", err)
	}
	s.list, s.declines = next, decl
	s.mu.Unlock()
	s.o.Log.Info("funnel rule opened by a person: the machine's service is public on the internet", "environment", env, "machine", machine,
		"public_port", public, "machine_port", req.MachinePort, "address", req.ConfirmURL, "source", src, "by", by)
	s.funnelLog(env, machine, api.ChangeFunnelOpen, by, api.OutcomeOK, funnelDetail(public, req.MachinePort, url, src, ""))
	s.notify()
	return s.funnelRuleView(ctx, e, rule, id, m.State), nil
}

// CloseFunnel closes the rule on a public port. It is not an error that there was none.
func (s *Service) CloseFunnel(ctx context.Context, env, machine string, public int, by string) error {
	if !api.ValidFunnelPublicPort(public) {
		return fieldInvalid("/public_port", "", "%d is not a port that Funnel serves: use 443, 8443 or 10000", public)
	}
	if _, err := s.o.Engine.GetMachine(ctx, env, machine); err != nil {
		return err
	}
	s.mu.Lock()
	i := find(s.list, env, machine)
	var had *FunnelRule
	if i >= 0 {
		for _, r := range s.list[i].Funnel {
			if r.PublicPort == public {
				c := r
				had = &c
			}
		}
	}
	if had == nil {
		s.mu.Unlock()
		return nil
	}
	next := slices.Clone(s.list)
	next[i].Funnel = slices.DeleteFunc(slices.Clone(next[i].Funnel), func(r FunnelRule) bool { return r.PublicPort == public })
	if err := s.persist(next, s.envKeys, s.defaults, s.declines); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("the rule could not be closed: %w", err)
	}
	s.list = next
	s.mu.Unlock()
	s.o.Log.Info("funnel rule closed by a person", "environment", env, "machine", machine, "public_port", public, "machine_port", had.MachinePort, "by", by)
	s.funnelLog(env, machine, api.ChangeFunnelClose, by, api.OutcomeOK, funnelDetail(public, had.MachinePort, had.Confirmed, had.Source, ""))
	s.notify()
	return nil
}

// DeclineFunnel says no to the ask on a public port; it is not offered again while the Vagrantfile asks for the same.
func (s *Service) DeclineFunnel(ctx context.Context, env, machine string, public int, by string) error {
	if !api.ValidFunnelPublicPort(public) {
		return fieldInvalid("/public_port", "", "%d is not a port that Funnel serves: use 443, 8443 or 10000", public)
	}
	if _, err := s.o.Engine.GetMachine(ctx, env, machine); err != nil {
		return err
	}
	s.mu.Lock()
	k := [2]string{env, machine}
	idx := slices.IndexFunc(s.asks[k], func(f api.TailnetFunnelSpec) bool { return f.PublicPort == public })
	if idx < 0 {
		s.mu.Unlock()
		return engine.NotFound("the Vagrantfile of machine %q of environment %q asks for nothing on public port %d", machine, env, public)
	}
	d := FunnelDecline{Env: env, Machine: machine, PublicPort: public, MachinePort: s.asks[k][idx].MachinePort}
	if !slices.Contains(s.declines, d) {
		next := append(slices.Clone(s.declines), d)
		if err := s.persist(s.list, s.envKeys, s.defaults, next); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("the answer could not be kept: %w", err)
		}
		s.declines = next
	}
	s.mu.Unlock()
	s.o.Log.Info("funnel ask declined by a person", "environment", env, "machine", machine, "public_port", public, "machine_port", d.MachinePort, "by", by)
	s.funnelLog(env, machine, api.ChangeFunnelDecline, by, api.OutcomeOK, funnelDetail(public, d.MachinePort, "", api.FunnelByVagrantfile, "the Vagrantfile's ask"))
	s.notify()
	return nil
}

// FunnelPort is what GET .../tailnet/funnel/{public_port} says.
func (s *Service) FunnelPort(ctx context.Context, env, machine string, public int) (api.TailnetFunnelPort, error) {
	if !api.ValidFunnelPublicPort(public) {
		return api.TailnetFunnelPort{}, fieldInvalid("/public_port", "", "%d is not a port that Funnel serves: use 443, 8443 or 10000", public)
	}
	m, err := s.o.Engine.GetMachine(ctx, env, machine)
	if err != nil {
		return api.TailnetFunnelPort{}, err
	}
	out := api.TailnetFunnelPort{Environment: api.Name(env), Machine: api.Name(machine), PublicPort: public, Notice: api.FunnelNotice}
	id, idErr := s.o.Engine.MachineID(ctx, env, machine)
	if idErr == nil && !s.forbidden() {
		out.URL = s.funnelAddress(env, machine, id, public)
	}
	s.mu.Lock()
	i := find(s.list, env, machine)
	var e Entry
	if i >= 0 {
		e = s.list[i]
	}
	s.mu.Unlock()
	if idErr == nil {
		for _, r := range e.Funnel {
			if r.PublicPort == public && r.Instance == id {
				v := s.funnelRuleView(ctx, e, r, id, m.State)
				out.Rule = &v
			}
		}
	}
	if out.Rule == nil {
		for _, a := range s.funnelAsks(ctx) {
			if string(a.Environment) == env && string(a.Machine) == machine && a.PublicPort == public {
				c := a
				out.Ask = &c
			}
		}
	}
	return out, nil
}

// funnelRuleView is a rule as people see it: the state comes from what the program says of it, and from the machine.
func (s *Service) funnelRuleView(_ context.Context, e Entry, r FunnelRule, id string, ms api.MachineState) api.TailnetFunnelRule {
	at, by := r.At, r.By
	v := api.TailnetFunnelRule{PublicPort: r.PublicPort, MachinePort: r.MachinePort, URL: s.funnelAddress(e.Env, e.Machine, id, r.PublicPort), Source: r.Source, OpenedAt: &at, OpenedBy: by, State: api.FunnelPending}
	s.mu.Lock()
	conn, _ := s.connected()
	rep, have := s.reports[[2]string{e.Env, e.Machine}]
	s.mu.Unlock()
	switch {
	case ms != api.StateRunning:
		v.State, v.Message = api.FunnelHalted, "The machine is not running. The rule is kept and nothing answers until it runs again."
	case !conn:
		v.Message = msgAway
	case !have || rep.ID != id:
		v.Message = "Waiting for the host program to bring the device up and serve the rule."
	default:
		v.Message = "Waiting for the host program to serve the rule."
		for _, f := range rep.Funnel {
			if f.PublicPort != r.PublicPort || f.Rev != r.Rev {
				continue
			}
			switch f.State {
			case narrow.FunnelStatusUp:
				v.State, v.Message = api.FunnelUp, ""
			case narrow.FunnelStatusError:
				v.State, v.Message = api.FunnelError, f.Message
			}
		}
	}
	return v
}

// attachFunnel puts a member's open rules on its view.
func (s *Service) attachFunnel(ctx context.Context, tm *api.TailnetMachine, e Entry) {
	if len(e.Funnel) == 0 || s.forbidden() {
		return
	}
	id, err := s.o.Engine.MachineID(ctx, e.Env, e.Machine)
	if err != nil {
		return
	}
	ms := api.StateRunning
	if m, err := s.o.Engine.GetMachine(ctx, e.Env, e.Machine); err == nil {
		ms = m.State
	}
	for _, r := range e.Funnel {
		if r.Instance == id {
			tm.Funnel = append(tm.Funnel, s.funnelRuleView(ctx, e, r, id, ms))
		}
	}
}

// funnelAsks lists what Vagrantfiles ask for that is not a rule.
func (s *Service) funnelAsks(ctx context.Context) []api.TailnetFunnelAsk {
	s.mu.Lock()
	asks := make(map[[2]string][]api.TailnetFunnelSpec, len(s.asks))
	for k, v := range s.asks {
		asks[k] = v
	}
	list := slices.Clone(s.list)
	declines := slices.Clone(s.declines)
	s.mu.Unlock()
	keys := make([][2]string, 0, len(asks))
	for k := range asks {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int {
		if a[0] != b[0] {
			return compare(a[0], b[0])
		}
		return compare(a[1], b[1])
	})
	var out []api.TailnetFunnelAsk
	for _, k := range keys {
		var e *Entry
		if i := find(list, k[0], k[1]); i >= 0 {
			e = &list[i]
		}
		id, idErr := s.o.Engine.MachineID(ctx, k[0], k[1])
		for _, f := range asks[k] {
			a := api.TailnetFunnelAsk{Environment: api.Name(k[0]), Machine: api.Name(k[1]), PublicPort: f.PublicPort, MachinePort: f.MachinePort, State: api.FunnelAskPending}
			if e != nil && idErr == nil {
				if slices.ContainsFunc(e.Funnel, func(r FunnelRule) bool {
					return r.PublicPort == f.PublicPort && r.MachinePort == f.MachinePort && r.Instance == id
				}) {
					continue // it is a rule now
				}
				a.URL = s.funnelAddress(k[0], k[1], id, f.PublicPort)
			}
			switch {
			case s.forbidden():
				a.State, a.Message = api.FunnelAskForbidden, "Funnel is forbidden by tailscale.funnel in the daemon's configuration."
			case e == nil || idErr != nil || (!e.FollowRecreate && e.Instance != id):
				a.State, a.Message = api.FunnelAskNeedsMember, "The machine is not a member of the tailnet: enable it first, then allow this."
			case slices.Contains(declines, FunnelDecline{Env: k[0], Machine: k[1], PublicPort: f.PublicPort, MachinePort: f.MachinePort}):
				a.State, a.Message = api.FunnelAskDeclined, "A person said no."
			default:
				a.Message = "The Vagrantfile asks for this. Nothing is public until a person allows it with the public address typed."
			}
			out = append(out, a)
		}
	}
	return out
}

// narrowFunnel is the rules of an entry as the narrow socket's policy has them.
func narrowFunnel(rules []FunnelRule) []narrow.FunnelPort {
	out := make([]narrow.FunnelPort, 0, len(rules))
	for _, r := range rules {
		out = append(out, narrow.FunnelPort{PublicPort: r.PublicPort, MachinePort: r.MachinePort, Instance: r.Instance, Rev: r.Rev})
	}
	return out
}

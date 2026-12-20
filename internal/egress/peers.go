package egress

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/isolate"
)

// The rules between the machines of an environment whose peers are routed (docs/egress.md, "Between machines"; .agents/docs/design/peer-rules.md).
// They are the host's firewall's: this file keeps them (egress.json, beside the rules for the internet), judges what a person writes, sends the
// list to the host's firewall program first and keeps it second, and sends it again when the daemon starts or a machine is made again.

// PeerEnv is what is kept of one environment's routed peers.
type PeerEnv struct {
	// Mode is "restricted" (only what an allow rule says), or empty for open. ModeBy is who set it: "person", or "network_mark" for a mode that was
	// found again in the mark of the environment's network after the store was lost.
	Mode   string        `json:"mode,omitempty"`
	ModeBy string        `json:"mode_by,omitempty"`
	Rules  []*PeerRecord `json:"rules,omitempty"`
	// Spec are the rules the Vagrantfile lists (peer_rules), each for the machine whose block lists it, replaced as a set at each `up`; SpecDeny says that the
	// Vagrantfile makes the environment restricted (peer_default :deny), whatever else is said. Which of them are in force is egress.spec_rules
	// (specSent): deny rules and SpecDeny always; allow rules when it is honor.
	Spec     []*PeerRecord `json:"spec,omitempty"`
	SpecDeny bool          `json:"spec_deny,omitempty"`
}

// PeerRecord is a rule between two machines, as it is kept.
type PeerRecord struct {
	ID        string                  `json:"id"`
	Action    string                  `json:"action"`
	From      string                  `json:"from"`
	To        string                  `json:"to"`
	Proto     string                  `json:"proto"`
	Ports     []provapi.PeerPortRange `json:"ports,omitempty"`
	CreatedAt time.Time               `json:"created_at"`
	CreatedBy string                  `json:"created_by"`
	// DeclaredBy is the machine whose block of the Vagrantfile lists a rule of the Vagrantfile's (empty for a person's).
	DeclaredBy string `json:"declared_by,omitempty"`
}

// cleaned drops what is not a rule any more (the file is read, not trusted): a record that fails the helper's own validation is not kept half
// understood. nil: nothing is left to keep.
func (e *PeerEnv) cleaned() *PeerEnv {
	if e == nil {
		return nil
	}
	out := &PeerEnv{}
	if e.Mode == provapi.PeerModeRestricted {
		out.Mode, out.ModeBy = e.Mode, e.ModeBy
	}
	seen := map[string]bool{}
	for _, r := range e.Rules {
		if r == nil || seen[r.ID] {
			continue
		}
		if r.shapeErr() != nil {
			continue
		}
		seen[r.ID] = true
		r.DeclaredBy = ""
		out.Rules = append(out.Rules, r)
	}
	for _, r := range e.Spec {
		if r == nil || seen[r.ID] || r.DeclaredBy == "" || !provapi.ValidName(r.DeclaredBy) || r.shapeErr() != nil {
			continue
		}
		seen[r.ID] = true
		out.Spec = append(out.Spec, r)
	}
	out.SpecDeny = e.SpecDeny
	if out.Mode == "" && len(out.Rules) == 0 && len(out.Spec) == 0 && !out.SpecDeny {
		return nil
	}
	return out
}

func (e *PeerEnv) clone() *PeerEnv {
	if e == nil {
		return &PeerEnv{}
	}
	c := *e
	c.Rules = cloneRecords(e.Rules)
	c.Spec = cloneRecords(e.Spec)
	return &c
}

func cloneRecords(rs []*PeerRecord) []*PeerRecord {
	out := make([]*PeerRecord, len(rs))
	for i, r := range rs {
		cp := *r
		cp.Ports = slices.Clone(r.Ports)
		out[i] = &cp
	}
	return out
}

// shapeErr says what is wrong with the shape of a record: the helper's own validation, with a port name where a machine's name is (the daemon
// makes the real ones when it sends the rule), and a machine's name that is not one.
func (r *PeerRecord) shapeErr() error {
	for _, n := range []string{r.From, r.To} {
		if n != provapi.PeerAnyMachine && !provapi.ValidName(n) {
			return fmt.Errorf("%q is not a machine name", n)
		}
	}
	h := r.helper()
	for _, side := range []*string{&h.From, &h.To} {
		if *side != isolate.AnyMachine {
			*side = "wp0000000000"
		}
	}
	if r.From == r.To && r.From != provapi.PeerAnyMachine {
		return errors.New("a machine does not route to itself")
	}
	if h.From == h.To && h.From != isolate.AnyMachine {
		h.To = "wp0000000001"
	}
	return (isolate.Routed{Rules: []isolate.PeerRule{h}}).Validate()
}

// helper is the rule as the host's firewall program takes it (names of machines; the daemon turns them into ports).
func (r *PeerRecord) helper() isolate.PeerRule {
	pr := isolate.PeerRule{ID: r.ID, Action: r.Action, From: r.From, To: r.To, Proto: r.Proto}
	if r.Proto == provapi.PeerProtoAny {
		pr.Proto = ""
	}
	for _, p := range r.Ports {
		pr.Ports = append(pr.Ports, isolate.PortRange{From: p.From, To: p.To})
	}
	return pr
}

// PeerEnvOf is what is kept for an environment (a copy; empty for none).
func (p *Policy) PeerEnvOf(env string) *PeerEnv {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peers[env].clone()
}

// SetPeerEnv replaces what is kept for an environment and writes the file; when that fails the old state is back and the error is returned.
func (p *Policy) SetPeerEnv(env string, e *PeerEnv) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	old, had := p.peers[env]
	if c := e.cleaned(); c != nil {
		p.peers[env] = c
	} else {
		delete(p.peers, env)
	}
	p.rev++
	if err := p.saveLocked(); err != nil {
		if had {
			p.peers[env] = old
		} else {
			delete(p.peers, env)
		}
		return err
	}
	return nil
}

// PeerEnvironments lists the environments that have a mode or rules between their machines.
func (p *Policy) PeerEnvironments() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Collect(maps.Keys(p.peers))
	sort.Strings(out)
	return out
}

// ---- what the host does ----

// PeerSend is what the host's firewall is told for an environment: the mode and the rules, by the names of the machines.
type PeerSend struct {
	Restricted bool
	Rules      []provapi.PeerRule
}

// PeerStatus is what the host says of an environment's routed peers now.
type PeerStatus struct {
	// Marked: the environment's isolated network says restricted (the mark that outlives the store). Exists: the network is there.
	Marked, Exists bool
	// Enforced: the host's table is what was sent; Reason says why not.
	Enforced   bool
	Reason     string
	CutPending bool
	// Hits are the packets each rule matched, by the rule's id, and Bytes their bytes; Drops what the end of the bridge's rules dropped.
	Hits  map[string]uint64
	Bytes map[string]uint64
	Drops provapi.PeerDrops
}

// PeerHost is what the rules between machines need of the engine. A Host that is not one gives the environments no rules.
type PeerHost interface {
	// PeerApply makes the host hold the policy (an environment whose network is not there yet holds it from its first start), or says why not.
	PeerApply(ctx context.Context, env string, p PeerSend) error
	// PeerStatus reads what the host holds for the environment.
	PeerStatus(ctx context.Context, env string) (PeerStatus, error)
}

// PeerDeniedHost is a PeerHost that also lists what its firewall denied between the machines (by the machines' names, from the engine's own table of
// them: never from anything a guest said). A host that is not one has no list, and the daemon says so.
type PeerDeniedHost interface {
	PeerHost
	PeerDenied(ctx context.Context, env string) (DeniedRead, error)
}

// ErrPeersUnsupported is the answer of a host that holds no rules between machines.
var ErrPeersUnsupported = errors.New("this daemon can't hold rules between the machines of an environment (its engine has no host firewall for them)")

// PeerApplyError is a policy that the host's firewall program refused: nothing was kept.
type PeerApplyError struct{ Err error }

func (e *PeerApplyError) Error() string {
	return "the host's firewall did not take the rules between the machines: " + e.Err.Error()
}
func (e *PeerApplyError) Unwrap() error { return e.Err }

func (s *Service) peerHost() (PeerHost, bool) {
	if s.o.Host == nil {
		return nil, false
	}
	h, ok := s.o.Host.(PeerHost)
	return h, ok
}

// peerMachines lists the machines of an environment that have a card on its isolated network, and whether its peers are routed.
func (s *Service) peerMachines(ctx context.Context, env string) (names []string, routed bool, err error) {
	if s.o.Host == nil {
		return nil, false, ErrPeersUnsupported
	}
	ms, err := s.o.Host.Machines(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("the machines of the environment can't be listed now: %w", err)
	}
	for _, m := range ms {
		if m.Env != env || m.Isolation != provapi.IsolationPeers {
			continue
		}
		if _, plugin := provapi.PluginOfSubject(m.Machine); plugin {
			continue
		}
		names = append(names, m.Machine)
		if m.PeerNetwork == provapi.PeerRouted {
			routed = true
		}
	}
	sort.Strings(names)
	return names, routed, nil
}

func notRouted() error {
	return &RefusedError{Code: provapi.CodePeerNetworkNotRouted, Field: "egress/peer_network",
		Why: "rules between machines need routed peers (egress.peer_network: routed): on filtered or open peers the machines share one segment and the host sees none of their traffic"}
}

// restricted says that the environment's routed peers reach each other only where an allow rule says: a person made it so, or the Vagrantfile did (peer_default
// deny). It is restricted when either says so, so a Vagrantfile never opens what a person closed and a person never opens what the Vagrantfile closed.
func (e *PeerEnv) restricted() bool { return e.Mode == provapi.PeerModeRestricted || e.SpecDeny }

// sendOf is the environment's rules as the host takes them: the person's, then the Vagrantfile's that are in force (every deny rule, and the allow rules when
// egress.spec_rules is honor), and a rule that is the same as one already there once.
func (s *Service) sendOf(e *PeerEnv) PeerSend {
	ps := PeerSend{Restricted: e.restricted()}
	seen := map[string]bool{}
	add := func(r *PeerRecord) {
		if k := ruleKey(r); !seen[k] {
			seen[k] = true
			ps.Rules = append(ps.Rules, provapi.PeerRule{ID: r.ID, Action: r.Action, From: r.From, To: r.To, Proto: r.Proto, Ports: slices.Clone(r.Ports)})
		}
	}
	for _, r := range e.Rules {
		add(r)
	}
	honor := s.policy.Config().SpecRules == SpecHonor
	for _, r := range e.Spec {
		if r.Action == provapi.PeerActionDeny || honor {
			add(r)
		}
	}
	return ps
}

// specHeld says why a rule of the Vagrantfile's is not in the host's table ("" for one that is): an allow rule while egress.spec_rules is not honor.
func (s *Service) specHeld(r *PeerRecord) string {
	if r.Action != provapi.PeerActionAllow {
		return ""
	}
	switch s.policy.Config().SpecRules {
	case SpecPropose:
		return "proposed: egress.spec_rules is propose, a person has to adopt the Vagrantfile's allow rules (wei egress adopt)"
	case SpecIgnore:
		return "ignored: egress.spec_rules is ignore"
	}
	return ""
}

// PeerPolicyFor is what the host is told for an environment when one of its machines starts (restricted, and the rules by machine name).
func (s *Service) PeerPolicyFor(env string) PeerSend { return s.sendOf(s.policy.PeerEnvOf(env)) }

// PeerPolicyNote says what an environment has between its machines that only routed peers can hold ("" when it has nothing): it is the reason a
// spec that makes its peers filtered or open is refused, naming /egress/peer_network.
func (s *Service) PeerPolicyNote(env string) string {
	e := s.policy.PeerEnvOf(env)
	var parts []string
	if n := len(e.Rules); n > 0 {
		parts = append(parts, fmt.Sprintf("%d rule(s) between its machines", n))
	}
	if e.Mode == provapi.PeerModeRestricted {
		parts = append(parts, "it is restricted")
	}
	if len(parts) == 0 {
		return ""
	}
	return "the environment has " + strings.Join(parts, " and ") + ", which only routed peers can hold: delete the rules and open it (wei peers mode open), or keep peer_network routed"
}

func newPeerID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "pr_" + hex.EncodeToString(b[:])
}

// ruleKey is what makes two rules the same rule.
func ruleKey(r *PeerRecord) string {
	return strings.Join([]string{r.Action, r.From, r.To, r.Proto, provapi.PeerPortsString(r.Ports)}, "|")
}

// checkPeerRequest judges what a person wrote, against the machines of the environment, and makes the record.
func checkPeerRequest(req provapi.PeerRuleRequest, machines []string) (*PeerRecord, error) {
	r := &PeerRecord{Action: req.Action, From: req.From, To: req.To, Proto: req.Proto, Ports: slices.Clone(req.Ports)}
	if r.Action == "" {
		r.Action = provapi.PeerActionAllow
	}
	if r.Proto == "" {
		r.Proto = provapi.PeerProtoTCP
	}
	known := func(field, name string) error {
		if name == provapi.PeerAnyMachine || slices.Contains(machines, name) {
			return nil
		}
		return &FieldError{Field: field, Why: fmt.Sprintf("%q is not a machine of the environment (it has: %s); a rule is for the machines' names, or * for every one", name, strings.Join(machines, ", "))}
	}
	if err := known("from", r.From); err != nil {
		return nil, err
	}
	if err := known("to", r.To); err != nil {
		return nil, err
	}
	if r.From == r.To && r.From != provapi.PeerAnyMachine {
		return nil, &FieldError{Field: "to", Why: "a machine does not route to itself: name another machine, or *"}
	}
	switch r.Proto {
	case provapi.PeerProtoTCP, provapi.PeerProtoUDP:
	case provapi.PeerProtoICMP, provapi.PeerProtoAny:
		if len(r.Ports) > 0 {
			return nil, &FieldError{Field: "ports", Why: "ports go with tcp or udp: icmp has none, and any is every protocol and every port"}
		}
	default:
		return nil, &FieldError{Field: "proto", Why: "not one of tcp, udp, icmp or any"}
	}
	if len(r.Ports) > provapi.MaxPeerPortRanges {
		return nil, &FieldError{Field: "ports", Why: fmt.Sprintf("at most %d ports or ranges in one rule: use more rules", provapi.MaxPeerPortRanges)}
	}
	for _, p := range r.Ports {
		if p.From < 1 || p.From > 65535 || p.To < 0 || p.To > 65535 || (p.To != 0 && p.To < p.From) {
			return nil, &FieldError{Field: "ports", Why: fmt.Sprintf("%v is not a port or a range of ports (1 to 65535)", p)}
		}
	}
	r.ID = "pr_00000000"
	err := r.shapeErr()
	r.ID = ""
	if err != nil {
		return nil, &FieldError{Field: "from", Why: err.Error()}
	}
	return r, nil
}

// applyPeers sends the environment's policy to the host, and says why not as a PeerApplyError.
func (s *Service) applyPeers(ctx context.Context, env string, e *PeerEnv) error {
	h, ok := s.peerHost()
	if !ok {
		return ErrPeersUnsupported
	}
	if err := h.PeerApply(ctx, env, s.sendOf(e)); err != nil {
		return &PeerApplyError{Err: err}
	}
	return nil
}

func (s *Service) peerChange(env, action, subject, by, detail string, machines ...string) {
	if s.o.Changes == nil {
		return
	}
	s.o.Changes.Add(provapi.ChangeEntry{Time: s.now().UTC(), Environment: env, Kind: provapi.ChangePeerRule, Action: action, Subject: subject, Machines: machines, By: by, Outcome: provapi.OutcomeOK, Detail: detail})
}

// AddPeerRule writes a rule of a person. The host's firewall is told first and the rule is kept when it holds it.
func (s *Service) AddPeerRule(ctx context.Context, env string, req provapi.PeerRuleRequest, by string) (provapi.PeerRule, error) {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	machines, routed, err := s.peerMachines(ctx, env)
	if err != nil {
		return provapi.PeerRule{}, err
	}
	if !routed {
		return provapi.PeerRule{}, notRouted()
	}
	rec, err := checkPeerRequest(req, machines)
	if err != nil {
		return provapi.PeerRule{}, err
	}
	cur := s.policy.PeerEnvOf(env)
	for _, o := range cur.Rules {
		if ruleKey(o) == ruleKey(rec) {
			return s.peerRule(cur, o, machines, nil, env), nil // the same rule is the rule that is there
		}
	}
	if max := s.policy.Config().PeerMaxRules; len(cur.Rules)+len(cur.Spec) >= max {
		return provapi.PeerRule{}, &RefusedError{Code: CodeTooManyRules, Why: fmt.Sprintf("environment %q has %d rules between its machines (the Vagrantfile's included), the most egress.peers.max_rules allows", env, len(cur.Rules)+len(cur.Spec))}
	}
	rec.ID = newPeerID()
	for slices.ContainsFunc(cur.Rules, func(o *PeerRecord) bool { return o.ID == rec.ID }) {
		rec.ID = newPeerID()
	}
	rec.CreatedAt, rec.CreatedBy = s.now().UTC(), by
	next := cur.clone()
	next.Rules = append(next.Rules, rec)
	if err := s.applyPeers(ctx, env, next); err != nil {
		return provapi.PeerRule{}, err
	}
	if err := s.policy.SetPeerEnv(env, next); err != nil {
		// kept second: the host holds what the file does not, so it is put back as it was
		_ = s.applyPeers(ctx, env, cur)
		return provapi.PeerRule{}, fmt.Errorf("the rule could not be kept: %w", err)
	}
	s.peerSent(env, next)
	s.peerChange(env, "add", rec.String(), by, "rule "+rec.ID, ruleMachines(rec)...)
	s.notify()
	return s.peerRule(next, rec, machines, nil, env), nil
}

func (r *PeerRecord) String() string {
	return provapi.PeerRule{Action: r.Action, From: r.From, To: r.To, Proto: r.Proto, Ports: r.Ports}.String()
}

func ruleMachines(r *PeerRecord) []string {
	var out []string
	for _, n := range []string{r.From, r.To} {
		if n != provapi.PeerAnyMachine && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// DeletePeerRule removes a rule (one that is gone is not an error). The host is told first.
func (s *Service) DeletePeerRule(ctx context.Context, env, id, by string) error {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	cur := s.policy.PeerEnvOf(env)
	i := slices.IndexFunc(cur.Rules, func(r *PeerRecord) bool { return r.ID == id })
	if i < 0 {
		if slices.ContainsFunc(cur.Spec, func(r *PeerRecord) bool { return r.ID == id }) {
			return &RefusedError{Code: CodeRuleFromSpec, Why: "this rule is the Vagrantfile's: change it there (or adopt the Vagrantfile's allow rules with wei egress adopt, which makes them yours)"}
		}
		return nil
	}
	gone := cur.Rules[i]
	next := cur.clone()
	next.Rules = slices.Delete(next.Rules, i, i+1)
	if err := s.applyPeers(ctx, env, next); err != nil {
		return err
	}
	if err := s.policy.SetPeerEnv(env, next); err != nil {
		_ = s.applyPeers(ctx, env, cur)
		return fmt.Errorf("the rule could not be removed: %w", err)
	}
	s.peerSent(env, next)
	s.peerChange(env, "delete", gone.String(), by, "rule "+gone.ID, ruleMachines(gone)...)
	s.notify()
	return nil
}

// SetPeerMode opens the environment's routed peers to each other, or restricts them to what the allow rules say.
func (s *Service) SetPeerMode(ctx context.Context, env, mode, by string) (provapi.PeerPolicy, error) {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	if mode != provapi.PeerModeOpen && mode != provapi.PeerModeRestricted {
		return provapi.PeerPolicy{}, &FieldError{Field: "mode", Why: "not one of open or restricted"}
	}
	_, routed, err := s.peerMachines(ctx, env)
	if err != nil {
		return provapi.PeerPolicy{}, err
	}
	if !routed {
		return provapi.PeerPolicy{}, notRouted()
	}
	cur := s.policy.PeerEnvOf(env)
	if mode == provapi.PeerModeOpen && cur.SpecDeny {
		return provapi.PeerPolicy{}, &RefusedError{Code: CodeModeFromSpec, Why: "the Vagrantfile makes this environment restricted (peer_default :deny): open it there, not here"}
	}
	next := cur.clone()
	next.Mode, next.ModeBy = "", ""
	if mode == provapi.PeerModeRestricted {
		next.Mode, next.ModeBy = provapi.PeerModeRestricted, "person"
	}
	if next.Mode != cur.Mode {
		if err := s.applyPeers(ctx, env, next); err != nil {
			return provapi.PeerPolicy{}, err
		}
		if err := s.policy.SetPeerEnv(env, next); err != nil {
			_ = s.applyPeers(ctx, env, cur)
			return provapi.PeerPolicy{}, fmt.Errorf("the mode could not be kept: %w", err)
		}
		s.peerSent(env, next)
		s.peerChange(env, "mode", mode, by, "mode "+mode)
		s.notify()
	}
	return s.peerPolicyLocked(ctx, env), nil
}

// PeerPolicyOf is what an environment's routed peers may do now, and what the host's table says of it.
func (s *Service) PeerPolicyOf(ctx context.Context, env string) provapi.PeerPolicy {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	return s.peerPolicyLocked(ctx, env)
}

// PeerRules lists the rules.
func (s *Service) PeerRules(ctx context.Context, env string) []provapi.PeerRule {
	return s.PeerPolicyOf(ctx, env).Rules
}

func (s *Service) peerPolicyLocked(ctx context.Context, env string) provapi.PeerPolicy {
	cur := s.policy.PeerEnvOf(env)
	out := provapi.PeerPolicy{Environment: provapi.Name(env), Mode: provapi.PeerModeOpen, ModeSource: "default", Rules: []provapi.PeerRule{}}
	if cur.restricted() {
		out.Mode = provapi.PeerModeRestricted
		switch {
		case cur.SpecDeny:
			out.ModeSource = provapi.PeerModeByVagrantfile
		case cur.ModeBy != "":
			out.ModeSource = cur.ModeBy
		default:
			out.ModeSource = "person"
		}
	}
	machines, routed, err := s.peerMachines(ctx, env)
	var st PeerStatus
	var stErr error
	h, hostOK := s.peerHost()
	if hostOK && routed {
		st, stErr = h.PeerStatus(ctx, env)
		s.peerObserve(env, st)
	}
	s.peerSentMu.Lock()
	applyErr := s.peerApplyErr[env]
	s.peerSentMu.Unlock()
	switch {
	case err != nil:
		out.State, out.Reason = "not_enforced", err.Error()
	case !routed:
		out.State = "not_routed"
	case !hostOK:
		out.State, out.Reason = "not_enforced", ErrPeersUnsupported.Error()
	case stErr != nil:
		out.State, out.Reason = "not_enforced", "the host's firewall can't be read: "+stErr.Error()
	case applyErr != "":
		out.State, out.Reason = "not_enforced", "the host's firewall did not take the rules the Vagrantfile gives (trying again): "+applyErr
	case st.Enforced || !st.Exists:
		// A network that is not made yet holds the rules from its first start: nothing is wrong.
		out.State = "enforced"
		if !st.Exists {
			out.Reason = "the isolated network is not made yet (no machine of the environment has started): the rules are in force from the first start"
		}
	default:
		out.State, out.Reason = "not_enforced", st.Reason
	}
	if routed && stErr == nil && st.Marked && !cur.restricted() {
		out.Mode, out.ModeSource = provapi.PeerModeRestricted, provapi.PeerModeByMark
	}
	for _, r := range cur.Rules {
		out.Rules = append(out.Rules, s.peerRule(cur, r, machines, &st, env))
	}
	person := map[string]bool{}
	for _, r := range cur.Rules {
		person[ruleKey(r)] = true
	}
	for _, r := range cur.Spec {
		out.Rules = append(out.Rules, s.peerRule(cur, r, machines, &st, env))
	}
	if routed && stErr == nil && st.Enforced {
		d := st.Drops
		out.Drops = &d
	}
	out.CutPending = st.CutPending
	return out
}

func (s *Service) peerRule(env *PeerEnv, r *PeerRecord, machines []string, st *PeerStatus, envName string) provapi.PeerRule {
	pr := provapi.PeerRule{ID: r.ID, Action: r.Action, From: r.From, To: r.To, Proto: r.Proto, Ports: slices.Clone(r.Ports), Source: provapi.PeerSourcePerson, Created: r.CreatedAt, By: r.CreatedBy}
	if r.DeclaredBy != "" {
		pr.Source, pr.DeclaredBy = provapi.PeerSourceVagrantfile, r.DeclaredBy
		pr.Held = s.specHeld(r)
	}
	if r.Action == provapi.PeerActionAllow && !env.restricted() {
		pr.Inert = true
	}
	for _, n := range []string{r.From, r.To} {
		if n != provapi.PeerAnyMachine && !slices.Contains(machines, n) && pr.Waiting == "" {
			pr.Waiting = n
		}
	}
	if st != nil && pr.Held == "" {
		pr.Hits, pr.Bytes = st.Hits[r.ID], st.Bytes[r.ID]
		if t, ok := s.peerLastHit(envName, r.ID); ok {
			pr.LastHit = &t
		}
	}
	return pr
}

// ---- keeping the host's table what the store says ----

// peerSent notes that the host holds this policy for the environment (the reconcile sends it again when this is not what it should hold).
func (s *Service) peerSent(env string, e *PeerEnv) {
	s.peerSentMu.Lock()
	s.peerSentAt[env] = peerDigest(s.sendOf(e))
	delete(s.peerApplyErr, env)
	s.peerSentMu.Unlock()
}

func peerDigest(p PeerSend) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%t;", p.Restricted)
	for _, r := range p.Rules {
		b.WriteString(r.ID + "=" + provapi.PeerRule{Action: r.Action, From: r.From, To: r.To, Proto: r.Proto, Ports: r.Ports}.String() + ";")
	}
	return b.String()
}

// syncPeers makes the host hold what the store says for every environment whose peers are routed: once when the daemon starts (a change made while
// it was away, or a firewall program that lost its state, would otherwise wait for the next start of a machine), and again whenever a send failed
// or what is kept changed under it. It also reads the mark of the environment's network: a restricted mark with a store that says open is a store
// that was lost, and the environment stays restricted. And it looks at the host's counters, for the last use of each rule and for what was denied
// (peers_denied.go).
func (s *Service) syncPeers(ctx context.Context, infos []MachineInfo) {
	h, ok := s.peerHost()
	if !ok {
		return
	}
	routed := map[string]bool{}
	for _, i := range infos {
		if i.Isolation == provapi.IsolationPeers && i.PeerNetwork == provapi.PeerRouted {
			routed[i.Env] = true
		}
	}
	envs := make([]string, 0, len(routed))
	for env := range routed {
		envs = append(envs, env)
	}
	sort.Strings(envs)
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	for _, env := range envs {
		cur := s.policy.PeerEnvOf(env)
		st, stErr := h.PeerStatus(ctx, env)
		if stErr == nil && st.Marked && !cur.restricted() {
			next := cur.clone()
			next.Mode, next.ModeBy = provapi.PeerModeRestricted, provapi.PeerModeByMark
			if err := s.policy.SetPeerEnv(env, next); err == nil {
				cur = next
				s.peerChange(env, "mode", "restricted", "daemon", "mode restricted: the stored rules were lost, and the mark on the environment's network says restricted")
			}
		}
		want := s.sendOf(cur)
		s.peerSentMu.Lock()
		sent := s.peerSentAt[env]
		s.peerSentMu.Unlock()
		if sent != peerDigest(want) || stErr != nil || !(st.Enforced || !st.Exists) {
			if err := h.PeerApply(ctx, env, want); err != nil {
				s.log.Warn("egress: the host's firewall did not take the rules between the machines; trying again", "environment", env, "error", err)
				s.peerSentMu.Lock()
				delete(s.peerSentAt, env)
				s.peerApplyErr[env] = briefErr(err)
				s.peerSentMu.Unlock()
				continue
			}
			s.peerSent(env, cur)
			st, stErr = h.PeerStatus(ctx, env)
		}
		if stErr == nil {
			s.peerObserve(env, st)
			s.readDeniedLocked(ctx, env, cur, st, true)
		}
	}
}

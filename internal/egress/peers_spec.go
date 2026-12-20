package egress

import (
	"context"
	"fmt"
	"slices"
	"sort"

	provapi "github.com/moriyoshi/wei/api"
)

// What a Vagrantfile says about the rules between the machines of its environment (peer_rules and peer_default of each machine's provider block): the
// project's proposals, under the same knob as the rules for the internet. egress.spec_rules says what is done with the allow rules (honor, the default:
// they are in force; propose: they wait for a person to adopt them; ignore); a deny rule and `peer_default :deny` always hold, because they only
// narrow what the machines may do (.agents/docs/design/peer-rules.md, "Who writes rules").

// PeerSpec is what a spec says of an environment's routed peers.
type PeerSpec struct {
	// Deny: every machine says peer_default :deny.
	Deny bool
	// Machines are the machines of the spec on the isolated network (a rule's from and to are among them, or *).
	Machines []string
	// Rules are the rules each machine's block lists, by the machine's name.
	Rules map[string][]provapi.PeerRuleRequest
}

func specKey(r *PeerRecord) string { return r.DeclaredBy + "|" + ruleKey(r) }

// SyncPeerSpec replaces the Vagrantfile's rules (as a set per machine) and `peer_default` with what the spec says, as every `up` does: a rule that did not change
// keeps its id, and what is gone is taken out. The host is told when the environment's peers are routed and what is in force changed, and what could not be
// done is said (a rule the checks refuse is left out and returned; the rest is kept). A host that does not take the new policy is told again by the reconcile,
// and a machine does not start without it. Nothing is written to the change log for a Vagrantfile that is the same as last time.
func (s *Service) SyncPeerSpec(ctx context.Context, env string, sp PeerSpec) (problems []error) {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	cur := s.policy.PeerEnvOf(env)
	if len(cur.Spec) == 0 && !cur.SpecDeny && len(sp.Rules) == 0 && !sp.Deny {
		return nil // nothing then, nothing now: not a call to anyone
	}
	old := map[string]*PeerRecord{}
	for _, r := range cur.Spec {
		old[specKey(r)] = r
	}
	person := map[string]bool{}
	for _, r := range cur.Rules {
		person[ruleKey(r)] = true
	}
	max := s.policy.Config().PeerMaxRules
	names := make([]string, 0, len(sp.Rules))
	for n := range sp.Rules {
		names = append(names, n)
	}
	sort.Strings(names)
	var recs []*PeerRecord
	seen := map[string]bool{}
	now := s.now().UTC()
	for _, n := range names {
		for _, req := range sp.Rules[n] {
			rec, err := checkPeerRequest(req, sp.Machines)
			if err != nil {
				problems = append(problems, fmt.Errorf("machine %s: the rule %s -> %s was not kept: %w", n, req.From, req.To, err))
				continue
			}
			rec.DeclaredBy = n
			k := ruleKey(rec)
			if seen[k] || person[k] {
				continue // the same text in two blocks is one rule, and a rule that a person has adopted is theirs
			}
			if len(cur.Rules)+len(recs) >= max {
				problems = append(problems, &RefusedError{Code: CodeTooManyRules, Why: fmt.Sprintf("the rule %s was not kept: the environment has the most rules between its machines that egress.peers.max_rules allows (%d)", rec.String(), max)})
				continue
			}
			seen[k] = true
			if o, ok := old[specKey(rec)]; ok {
				rec.ID, rec.CreatedAt, rec.CreatedBy = o.ID, o.CreatedAt, o.CreatedBy
			} else {
				rec.ID = newPeerID()
				for slices.ContainsFunc(cur.Rules, func(o *PeerRecord) bool { return o.ID == rec.ID }) || slices.ContainsFunc(recs, func(o *PeerRecord) bool { return o.ID == rec.ID }) {
					rec.ID = newPeerID()
				}
				rec.CreatedAt, rec.CreatedBy = now, "vagrantfile"
			}
			recs = append(recs, rec)
		}
	}
	next := cur.clone()
	next.Spec, next.SpecDeny = recs, sp.Deny
	added, removed := specDiff(cur.Spec, recs)
	if len(added) == 0 && len(removed) == 0 && cur.SpecDeny == next.SpecDeny {
		return problems
	}
	if err := s.policy.SetPeerEnv(env, next); err != nil {
		return append(problems, fmt.Errorf("the Vagrantfile's rules between the machines could not be kept: %w", err))
	}
	for _, r := range added {
		s.peerChange(env, "sync_add", r.String(), provapi.ByVagrantfile, fmt.Sprintf("rule %s, declared by %s%s", r.ID, r.DeclaredBy, s.heldNote(r)), ruleMachines(r)...)
	}
	for _, r := range removed {
		s.peerChange(env, "sync_remove", r.String(), provapi.ByVagrantfile, fmt.Sprintf("rule %s, declared by %s", r.ID, r.DeclaredBy), ruleMachines(r)...)
	}
	if cur.SpecDeny != next.SpecDeny {
		mode := "open (the Vagrantfile no longer says peer_default :deny)"
		if next.SpecDeny {
			mode = "restricted (the Vagrantfile says peer_default :deny)"
		}
		s.peerChange(env, "mode", map[bool]string{true: "restricted", false: "open"}[next.SpecDeny], provapi.ByVagrantfile, "mode "+mode)
	}
	// The host: when the environment's peers are routed now. Otherwise the start of its first routed machine sends the policy, and the reconcile
	// sends it again if it is not what the host holds.
	s.peerSentMu.Lock()
	delete(s.peerSentAt, env)
	s.peerSentMu.Unlock()
	if _, routed, err := s.peerMachines(ctx, env); err == nil && routed {
		if err := s.applyPeers(ctx, env, next); err != nil {
			s.log.Warn("egress: the host's firewall did not take the rules the Vagrantfile gives between the machines; trying again", "environment", env, "error", err)
			s.peerSentMu.Lock()
			s.peerApplyErr[env] = briefErr(err)
			s.peerSentMu.Unlock()
			problems = append(problems, err)
		} else {
			s.peerSent(env, next)
		}
	}
	s.notify()
	return problems
}

func (s *Service) heldNote(r *PeerRecord) string {
	if h := s.specHeld(r); h != "" {
		return " (" + h + ")"
	}
	return ""
}

// specDiff says what the new list adds to the old one and takes from it (a rule is the same when its declaring machine and its text are).
func specDiff(old, next []*PeerRecord) (added, removed []*PeerRecord) {
	o, n := map[string]bool{}, map[string]bool{}
	for _, r := range old {
		o[specKey(r)] = true
	}
	for _, r := range next {
		n[specKey(r)] = true
	}
	for _, r := range next {
		if !o[specKey(r)] {
			added = append(added, r)
		}
	}
	for _, r := range old {
		if !n[specKey(r)] {
			removed = append(removed, r)
		}
	}
	return added, removed
}

// AdoptPeerRules makes the Vagrantfile's allow rules between the machines the person's own (egress.spec_rules: propose), and says how many. They stay when the
// Vagrantfile changes; its deny rules and peer_default stay the project's. The host is told before the store keeps it.
func (s *Service) AdoptPeerRules(ctx context.Context, env, by string) (int, error) {
	s.peerMu.Lock()
	defer s.peerMu.Unlock()
	cur := s.policy.PeerEnvOf(env)
	next := cur.clone()
	next.Spec = nil
	var adopted []*PeerRecord
	person := map[string]bool{}
	for _, r := range cur.Rules {
		person[ruleKey(r)] = true
	}
	for _, r := range cur.Spec {
		if r.Action != provapi.PeerActionAllow {
			next.Spec = append(next.Spec, r)
			continue
		}
		adopted = append(adopted, r)
		if person[ruleKey(r)] {
			continue
		}
		person[ruleKey(r)] = true
		r.CreatedBy, r.DeclaredBy = by, ""
		next.Rules = append(next.Rules, r)
	}
	if len(adopted) == 0 {
		return 0, nil
	}
	if max := s.policy.Config().PeerMaxRules; len(next.Rules)+len(next.Spec) > max {
		return 0, &RefusedError{Code: CodeTooManyRules, Why: fmt.Sprintf("adopting the Vagrantfile's rules would make %d rules between the machines, the most egress.peers.max_rules allows (%d)", len(next.Rules)+len(next.Spec), max)}
	}
	if _, routed, err := s.peerMachines(ctx, env); err == nil && routed {
		if err := s.applyPeers(ctx, env, next); err != nil {
			return 0, err
		}
	}
	if err := s.policy.SetPeerEnv(env, next); err != nil {
		_ = s.applyPeers(ctx, env, cur)
		return 0, fmt.Errorf("the rules could not be kept: %w", err)
	}
	s.peerSent(env, next)
	for _, r := range adopted {
		s.peerChange(env, "adopt", r.String(), by, "rule "+r.ID+" is now the person's", ruleMachines(r)...)
	}
	s.notify()
	return len(adopted), nil
}

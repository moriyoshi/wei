package egress

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

// ErrNoRule says that no rule has that id.
var ErrNoRule = errors.New("no such rule")

func ruleFromRequest(env string, r provapi.EgressRuleRequest, now time.Time) Rule {
	out := RuleFromSpec(r.Spec(), string(r.Machine))
	out.Env = env
	if r.ExpiresIn > 0 {
		out.Duration = 0
		out.Expires = now.Add(time.Duration(r.ExpiresIn) * time.Second)
	}
	return out
}

// credentialValues turns the credentials of a request into the names that the rule keeps and the values that Secrets keeps. A header
// without a value keeps what the rule has (kept holds those, and a header that has none is refused).
func credentialValues(req provapi.EgressRuleRequest, kept map[string]string) (names []string, values map[string]string, err error) {
	if ptr, why := req.CheckCredentials(); ptr != "" {
		return nil, nil, &FieldError{Field: strings.TrimPrefix(ptr, "/"), Why: why}
	}
	values = map[string]string{}
	for i, c := range req.Credentials {
		l := lower(c.Header)
		v := c.Value
		if v == "" {
			old, ok := kept[l]
			if !ok {
				return nil, nil, &FieldError{Field: fmt.Sprintf("credentials/%d/value", i), Why: "this header has no value yet: send one"}
			}
			v = old
		}
		names = append(names, c.Header)
		values[l] = v
	}
	return names, values, nil
}

// AddRule saves a rule that a person made. The caller has checked who the caller is; by names them in the audit log.
func (s *Service) AddRule(env string, req provapi.EgressRuleRequest, by string) (provapi.EgressRule, error) {
	nr := ruleFromRequest(env, req, s.now())
	names, values, err := credentialValues(req, nil)
	if err != nil {
		return provapi.EgressRule{}, err
	}
	nr.Credentials = names
	r, err := s.policy.Add(nr, by)
	if err != nil {
		return provapi.EgressRule{}, err
	}
	if len(values) > 0 {
		if err := s.secrets.Set(r.ID, values); err != nil {
			_, _ = s.policy.Delete(env, r.ID)
			return provapi.EgressRule{}, err
		}
	}
	s.audit.Rule(env, "add", r, by, describeRule(r))
	s.pending.Reevaluate(env)
	s.rulesChanged()
	return s.apiRule(r), nil
}

// UpdateRule changes a person's rule. Credentials: none given keeps the rule's; a list replaces them (a header without a value
// keeps its value); an empty list removes them.
func (s *Service) UpdateRule(env, id string, req provapi.EgressRuleRequest, by string) (provapi.EgressRule, error) {
	old, ok := s.policy.Get(env, id)
	if !ok {
		return provapi.EgressRule{}, ErrNoRule
	}
	if provapi.IsPluginSubject(old.Machine) {
		// A plugin's rule stays the plugin's whichever route changes it (a rule that lost its subject would become the environment's).
		if req.Machine != "" && string(req.Machine) != old.Machine {
			return provapi.EgressRule{}, &FieldError{Field: "machine", Why: "a rule for a plugin has no machine: it is the plugin's"}
		}
		req.Machine = provapi.Name(old.Machine)
	}
	nr := ruleFromRequest(env, req, s.now())
	var values map[string]string
	before := s.secrets.values(id)
	if req.Credentials == nil {
		nr.Credentials = old.Credentials
	} else {
		names, v, err := credentialValues(req, before)
		if err != nil {
			return provapi.EgressRule{}, err
		}
		nr.Credentials, values = names, v
	}
	if req.Credentials != nil {
		// The values first: the rule never has a header that it has no value for.
		if err := s.secrets.Set(id, values); err != nil {
			return provapi.EgressRule{}, err
		}
	}
	r, err := s.policy.Update(env, id, func(c *Rule) {
		keep := *c
		*c = nr
		c.Once = keep.Once && req.ExpiresIn == 0
		if req.ExpiresIn == 0 {
			c.Expires = keep.Expires
		}
		c.Duration = 0
	})
	if err != nil {
		if req.Credentials != nil {
			_ = s.secrets.Set(id, before)
		}
		return provapi.EgressRule{}, err
	}
	s.audit.Rule(env, "change", r, by, describeRule(r))
	s.pending.Reevaluate(env)
	s.rulesChanged()
	return s.apiRule(r), nil
}

// DeleteRule removes a person's rule; a rule that is gone is not an error.
func (s *Service) DeleteRule(env, id, by string) error {
	r, _ := s.policy.Get(env, id)
	ok, err := s.policy.Delete(env, id)
	if err != nil {
		return err
	}
	if ok {
		r.ID = id
		s.audit.Rule(env, "delete", r, by, describeRule(r))
		s.rulesChanged()
	}
	return nil
}

// Rules lists the rules of an environment.
func (s *Service) Rules(env string) []provapi.EgressRule {
	rs := s.policy.List(env)
	out := make([]provapi.EgressRule, 0, len(rs))
	for _, r := range rs {
		out = append(out, s.apiRule(r))
	}
	return out
}

// PendingOf lists the questions of an environment.
func (s *Service) PendingOf(env string) []provapi.EgressPending {
	ps := s.pending.List(env)
	out := make([]provapi.EgressPending, 0, len(ps))
	for _, p := range ps {
		out = append(out, s.toAPIPending(p))
	}
	return out
}

// Decide answers a question. The caller has checked that the caller is a person.
func (s *Service) Decide(env, id string, d provapi.EgressDecision, by string) (provapi.EgressDecisionResult, error) {
	a := Answer{Decision: d.Decision, Scope: d.Scope, Machine: string(d.Machine), By: by}
	if d.Rule != nil {
		r := RuleFromSpec(*d.Rule, "")
		r.Env = env
		if d.Rule.Host == "" {
			r.Host = ""
		}
		if d.Rule.Proto == "" {
			r.Proto = ""
		}
		a.Rule = &r
	}
	p, rules, err := s.pending.Decide(env, id, a)
	var ad *ErrAlreadyDecided
	if err != nil && !errors.As(err, &ad) {
		return provapi.EgressDecisionResult{}, err
	}
	res := provapi.EgressDecisionResult{Pending: s.toAPIPending(p), Rules: []provapi.EgressRule{}}
	if ad != nil {
		res.Pending = s.toAPIPending(ad.Standing)
	}
	for _, r := range rules {
		res.Rules = append(res.Rules, s.apiRule(r))
	}
	if len(rules) > 0 {
		s.rulesChanged()
	}
	if ad != nil {
		return res, err
	}
	return res, nil
}

// Unmute lets a muted machine be asked about again.
func (s *Service) Unmute(env, machine, by string) bool { return s.pending.Unmute(env, machine, by) }

// Adopt makes the project's allow rules of an environment the person's own (egress.spec_rules: propose).
func (s *Service) Adopt(env, by string) int {
	n := s.policy.Adopt(env, by)
	if n > 0 {
		s.audit.Change(env, "adopt", "", "", by, provapi.OutcomeOK, fmt.Sprintf("%d allow rule(s) of the Vagrantfile are now the person's", n))
		s.pending.Reevaluate(env)
		s.rulesChanged()
	}
	return n
}

// ForgetPersonal removes the rules a person made in an environment.
func (s *Service) ForgetPersonal(env, by string) int {
	n := s.policy.ForgetPersonal(env)
	if n > 0 {
		s.audit.Change(env, "forget", "", "", by, provapi.OutcomeOK, fmt.Sprintf("removed %d rule(s) a person made", n))
		s.rulesChanged()
	}
	return n
}

// Log returns the audit entries of an environment in memory.
func (s *Service) Log(env string, since time.Time, limit int) []provapi.EgressLogEntry {
	s.audit.FlushAll() // the denials of the last minute are counted in one entry; a person who looks wants them now
	es := s.audit.Recent(env, since, limit)
	out := make([]provapi.EgressLogEntry, 0, len(es))
	for _, e := range es {
		machine, plugin := e.Machine, ""
		if n, ok := provapi.PluginOfSubject(machine); ok {
			machine, plugin = "", n
		}
		le := provapi.EgressLogEntry{At: e.At, Kind: e.Kind, Machine: machine, Plugin: plugin, Destination: e.Destination, Port: e.Port, Proto: e.Proto,
			Detail: e.Detail, Rule: e.Rule, By: e.By, Count: e.Count}
		if e.Kind == LogPeerDeny {
			// Between two machines: both ends are machines of the environment, and neither is "the destination" of an internet request.
			le.Peer, le.Machine, le.Destination = &provapi.PeerLogEnds{From: e.Machine, To: e.Destination}, e.Machine, e.Destination
		}
		out = append(out, le)
	}
	return out
}

// CheckSpecRule judges a spec's allow rule against the cap, for the validation of a spec: the code and the reason of a refusal.
func (s *Service) CheckSpecRule(r provapi.EgressRuleSpec) (code, why string) {
	rule := RuleFromSpec(r, "")
	rule.Source = SourceSpec
	rule.Env = "x"
	if rule.Compile() != nil {
		return "", "" // the grammar is the validation's own
	}
	cfg := s.policy.Config()
	if w := cfg.ruleCapped(&rule); w != "" {
		return provapi.CodeEgressCap, "the daemon's configuration does not let anyone allow " + rule.Host + " (" + w + ")"
	}
	return "", ""
}

// Flush writes what is held back: the counters of rules and the aggregated lines of the log.
func (s *Service) Flush() {
	s.policy.Flush()
	s.audit.FlushAll()
}

// Options is the daemon's setting as the validation of a spec needs it.
func (s *Service) Options() *provapi.EgressOptions {
	cfg := s.policy.Config()
	o := &provapi.EgressOptions{Enabled: cfg.Enabled, CheckRule: s.CheckSpecRule, MaxRules: cfg.Cap.MaxRulesPerEnv, ForbidOpenPeers: s.o.ForbidOpenPeers,
		PeerFilterUnavailable: s.peerFilterWhy(context.Background()), PeerRoutedUnavailable: s.peerRoutedWhy(context.Background())}
	if cfg.Enabled {
		o.TransparentUnavailable = s.transparentWhy(context.Background())
	}
	for _, v := range s.o.AllowVia {
		o.AllowVia = append(o.AllowVia, provapi.EgressVia(v))
	}
	return o
}

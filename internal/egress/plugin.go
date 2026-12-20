package egress

import (
	"fmt"
	"slices"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// A plugin's way out (.agents/docs/design/plugin-egress.md). A plugin's container is a subject like a machine: the machine name is `plugin:<name>`,
// inside the environment of the person that turned the plugin on. What differs is who may allow what:
//
//   - the manifest says what the plugin may ask for (declaredSet); a destination outside it is refused with no question, and no rule of a person
//     lets it through;
//   - a rule of the environment that allows never reaches a plugin (appliesTo), and one that denies does;
//   - a plugin has its own limits, and its questions are answered with once or plugin only.

// Limits of a plugin's way out (the design's "Limits"): its connections at once and its questions that wait.
const (
	PluginConnections = 16
	PluginPending     = 4
)

type declEntry struct {
	pat  dest.Pattern
	port int
	text string
}

type declaredSet struct {
	entries []declEntry
	// daemon: the plugin's manifest asks for `egress:daemon`, the rules that the daemon makes for it.
	daemon     bool
	thirdParty bool
}

// Declared is what a plugin's manifest asks to reach.
type Declared struct {
	// Entries are `host:port` (api.ParsePluginEgress has checked them: a name, `*.name` or `**.name` for a first-party plugin, and a port).
	Entries []string
	// Daemon: the plugin may be given rules by the daemon (`egress:daemon`).
	Daemon     bool
	ThirdParty bool
}

// SetDeclared says what a plugin's manifest asks for (the plugin service calls it when a plugin is turned on or its manifest changed). An entry
// that does not parse is dropped (the manifest was checked when it was read).
func (s *Service) SetDeclared(env, plugin string, d Declared) {
	changed := s.policy.SetDeclared(env, provapi.PluginSubject(plugin), d)
	if changed {
		s.pending.Reevaluate(env)
		s.rulesChanged()
	}
}

// SetDeclared stores the set and says whether it changed.
func (p *Policy) SetDeclared(env, subject string, d Declared) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	set := &declaredSet{daemon: d.Daemon, thirdParty: d.ThirdParty}
	for _, e := range d.Entries {
		h, port, ok := splitDeclared(e)
		if !ok {
			continue
		}
		pat, err := dest.ParsePattern(h)
		if err != nil {
			continue
		}
		set.entries = append(set.entries, declEntry{pat: pat, port: port, text: e})
	}
	slices.SortFunc(set.entries, func(a, b declEntry) int { return strings.Compare(a.text, b.text) })
	k := mkey(env, subject)
	old := p.declared[k]
	if old != nil && old.daemon == set.daemon && old.thirdParty == set.thirdParty && len(old.entries) == len(set.entries) {
		same := true
		for i := range old.entries {
			if old.entries[i].text != set.entries[i].text {
				same = false
			}
		}
		if same {
			return false
		}
	}
	p.declared[k] = set
	p.rev++
	return true
}

// ForgetDeclared drops what a plugin asked for (it was removed, or its data was).
func (p *Policy) ForgetDeclared(env, subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.declared, mkey(env, subject))
}

// DeclaredOf lists what a plugin's manifest asks for, and whether it may be given rules by the daemon.
func (p *Policy) DeclaredOf(env, subject string) (entries []string, daemon, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.declared[mkey(env, subject)]
	if d == nil {
		return nil, false, false
	}
	for _, e := range d.entries {
		entries = append(entries, e.text)
	}
	return entries, d.daemon, true
}

func splitDeclared(e string) (host string, port int, ok bool) {
	i := strings.LastIndex(e, ":")
	if i <= 0 {
		return "", 0, false
	}
	n := 0
	for _, c := range e[i+1:] {
		if c < '0' || c > '9' || n > 65535 {
			return "", 0, false
		}
		n = n*10 + int(c-'0')
	}
	if n < 1 || n > 65535 {
		return "", 0, false
	}
	return e[:i], n, true
}

// declaredLocked says whether a plugin's manifest asks for the destination.
func (p *Policy) declaredLocked(env, subject string, t dest.Target, names []string) bool {
	d := p.declared[mkey(env, subject)]
	if d == nil {
		return false
	}
	for _, e := range d.entries {
		if e.port == t.Port && patternMatches(e.pat, t, names) {
			return true
		}
	}
	return false
}

// ruleDeclaredLocked says whether every destination a rule of a plugin names is asked for by the manifest: its host is covered by an entry's
// host, and each of its ports is the entry's port. A rule with no port names every port, which no entry does.
func (p *Policy) ruleDeclaredLocked(r *Rule) bool {
	d := p.declared[mkey(r.Env, r.Machine)]
	if d == nil || len(r.Ports) == 0 {
		return false
	}
	for _, port := range r.Ports {
		ok := false
		for _, e := range d.entries {
			if e.port == port && e.pat.Covers(r.pat) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// checkDeclaredLocked refuses an allow rule that a person (or an answer) makes for a plugin if the manifest does not ask for what it names: the
// rule would never be in force, and a person who made it would think the plugin could reach it.
func (p *Policy) checkDeclaredLocked(r *Rule) error {
	if r.Action != Allow || !provapi.IsPluginSubject(r.Machine) || r.Source == SourceDaemon {
		return nil
	}
	if p.ruleDeclaredLocked(r) {
		return nil
	}
	why := fmt.Sprintf("the plugin %s does not ask for %s in its manifest", pluginName(r.Machine), r.Host)
	if len(r.Ports) == 0 {
		why += " (a rule for a plugin names a port: the manifest's entries are host:port)"
	}
	return &RefusedError{Code: CodeNotDeclared, Field: "host", Why: why}
}

func pluginName(subject string) string {
	n, _ := provapi.PluginOfSubject(subject)
	return n
}

func daemonRuleError(r *Rule) error {
	what := r.CreatedBy
	if what == "" {
		what = "a feature of the daemon"
	}
	return &RefusedError{Code: CodeRuleFromDaemon, Why: "this rule was made by the daemon for " + what + ": change that, and the rule follows it"}
}

// ---- the daemon's rules ----

// DaemonRule is a rule that the daemon makes for a feature, with the values of the headers it adds.
type DaemonRule struct {
	Rule
	// Values are the headers (any case) and their values; the rule's Credentials are made from them. nil keeps what the rule has now (the same
	// owner, the same position); an empty map removes the values. Never logged, never in an answer.
	Values map[string]string
}

// SyncDaemonOwned replaces the rules that the daemon gives one subject for one owner, as a set (the build machines of the catalog; a Gossip remote's host
// for the plugin). They are rules of the source `daemon`: always in force whatever egress.spec_rules says (a recipe is not a Vagrantfile), no
// declaration needed, and still inside the daemon's cap. A rule keeps its id and its counters while it has the same owner and the same position
// (so the header values, which are kept by id, stay with it); its CreatedBy says the owner. Rules that can't be kept are reported.
func (p *Policy) SyncDaemonOwned(env, machine, owner string, rules []DaemonRule, label string) (problems []error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if provapi.IsPluginSubject(machine) {
		if d := p.declared[mkey(env, machine)]; d == nil || !d.daemon {
			return []error{&RefusedError{Code: CodeNotDeclared, Field: "host", Why: "the plugin's manifest does not ask for daemon rules (egress:daemon)"}}
		}
	}
	var old []*Rule
	var keep []*Rule
	for _, r := range p.rules {
		if r.Env == env && r.Machine == machine && r.Source == SourceDaemon && r.Owner == owner {
			old = append(old, r)
			continue
		}
		keep = append(keep, r)
	}
	now := p.now()
	used := map[int]bool{}
	for i, dr := range rules {
		r := dr.Rule
		r.Env, r.Machine, r.Source, r.Owner = env, machine, SourceDaemon, owner
		if r.Proto == "" {
			r.Proto = "tcp"
		}
		// The values first, under the rule's names: the rule never lists a header that has no value.
		if dr.Values != nil {
			r.Credentials = nil
			for h := range dr.Values {
				r.Credentials = append(r.Credentials, h)
			}
			slices.Sort(r.Credentials)
		} else if i < len(old) {
			r.Credentials = old[i].Credentials
		}
		if err := r.Valid(); err != nil {
			problems = append(problems, err)
			continue
		}
		if err := p.checkNewLocked(&r); err != nil {
			problems = append(problems, err)
			continue
		}
		// An old rule of the same position, or of the same decision, is the same rule.
		var prev *Rule
		for j, o := range old {
			if !used[j] && (j == i || o.Key() == r.Key()) {
				prev, used[j] = o, true
				break
			}
		}
		if prev != nil {
			r.ID, r.CreatedAt, r.Hits, r.LastHit = prev.ID, prev.CreatedAt, prev.Hits, prev.LastHit
		} else {
			r.ID, r.CreatedAt = newID(), now
		}
		r.CreatedBy = label
		if dr.Values != nil && p.setValues != nil {
			if err := p.setValues(r.ID, lowerKeys(dr.Values)); err != nil {
				problems = append(problems, err)
				continue
			}
		}
		c := r
		keep = append(keep, &c)
	}
	p.rules = keep
	p.rev++
	if err := p.saveLocked(); err != nil {
		problems = append(problems, err)
	}
	return problems
}

func lowerKeys(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[lower(k)] = v
	}
	return out
}

// DropDaemon removes the rules of one owner on one subject (what made them is gone). It says how many.
func (p *Policy) DropDaemon(env, machine, owner string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.Machine == machine && r.Source == SourceDaemon && r.Owner == owner {
			n++
			continue
		}
		keep = append(keep, r)
	}
	p.rules = keep
	if n > 0 {
		p.rev++
		_ = p.saveLocked()
	}
	return n
}

// DaemonRules lists copies of the rules of one owner on one subject.
func (p *Policy) DaemonRules(env, machine, owner string) []Rule {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Rule
	for _, r := range p.rules {
		if r.Env == env && r.Machine == machine && r.Source == SourceDaemon && r.Owner == owner {
			out = append(out, *r)
		}
	}
	return out
}

// DropSubject removes everything about one plugin subject: its rules (a person's and the daemon's), its questions' state is the service's. It says
// how many rules went.
func (p *Policy) DropSubject(env, machine string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.Machine == machine {
			n++
			continue
		}
		keep = append(keep, r)
	}
	p.rules = keep
	delete(p.declared, mkey(env, machine))
	delete(p.noAsk, mkey(env, machine))
	delete(p.rates, mkey(env, machine))
	if n > 0 {
		p.rev++
		_ = p.saveLocked()
	}
	return n
}

var _ = time.Second

// ---- the view ----

// pluginView is a plugin's way out as the API says it. full adds its own rules and questions (the route of one plugin).
func (s *Service) pluginView(i MachineInfo, full bool) provapi.EgressPlugin {
	name := pluginName(i.Machine)
	mv := s.machineView(i)
	out := provapi.EgressPlugin{Plugin: provapi.Name(name), Environment: provapi.Name(i.Env), Kind: provapi.EgressPluginFirstParty, State: mv.State, Reason: mv.Reason,
		Port: mv.ProxyPort, Declared: []string{}, BytesPerSecond: mv.BytesPerSecond, Connections: mv.Connections, Muted: mv.Muted, Counters: mv.Counters, Inspection: mv.Inspection}
	if entries, daemon, ok := s.policy.DeclaredOf(i.Env, i.Machine); ok {
		out.Declared, out.DaemonRules = append(out.Declared, entries...), daemon
	}
	s.policy.mu.Lock()
	if d := s.policy.declared[mkey(i.Env, i.Machine)]; d != nil && d.thirdParty {
		out.Kind = provapi.EgressPluginThirdParty
	}
	s.policy.mu.Unlock()
	if full {
		out.Rules, out.Pending = []provapi.EgressRule{}, []provapi.EgressPending{}
		for _, r := range s.policy.List(i.Env) {
			if r.Machine == i.Machine {
				out.Rules = append(out.Rules, s.apiRule(r))
			}
		}
		for _, p := range s.pending.List(i.Env) {
			if slices.Contains(p.Machines, i.Machine) {
				out.Pending = append(out.Pending, s.toAPIPending(p))
			}
		}
	}
	return out
}

// PluginEgress is GET .../plugins/{plugin}/egress: false for a plugin that has no way out of its own (no subject).
func (s *Service) PluginEgress(env, plugin string) (provapi.EgressPlugin, bool) {
	s.mu.Lock()
	i, ok := s.infos[mkey(env, provapi.PluginSubject(plugin))]
	s.mu.Unlock()
	if !ok {
		return provapi.EgressPlugin{}, false
	}
	return s.pluginView(i, true), true
}

// PluginAttached says whether a plugin's proxy is attached now, and why not.
func (s *Service) PluginAttached(env, plugin string) (bool, string) {
	s.mu.Lock()
	i, ok := s.infos[mkey(env, provapi.PluginSubject(plugin))]
	s.mu.Unlock()
	if !ok {
		return false, "the egress service has not seen the plugin's container yet"
	}
	v := s.machineView(i)
	if v.State == "ok" {
		return true, ""
	}
	if v.Reason != "" {
		return false, v.Reason
	}
	return false, "the plugin's proxy is " + v.State
}

// AddPluginRule saves a rule that a person made for a plugin. Only the destinations the plugin's manifest asks for may be allowed
// (egress_not_declared). req.Machine must be empty (the rule is the plugin's).
func (s *Service) AddPluginRule(env, plugin string, req provapi.EgressRuleRequest, by string) (provapi.EgressRule, error) {
	if req.Machine != "" {
		return provapi.EgressRule{}, &FieldError{Field: "machine", Why: "a rule for a plugin has no machine: it is the plugin's"}
	}
	req.Machine = provapi.Name(provapi.PluginSubject(plugin))
	return s.AddRule(env, req, by)
}

// UpdatePluginRule changes a person's rule for a plugin; the rule must be the plugin's.
func (s *Service) UpdatePluginRule(env, plugin, id string, req provapi.EgressRuleRequest, by string) (provapi.EgressRule, error) {
	old, ok := s.policy.Get(env, id)
	if !ok || old.Machine != provapi.PluginSubject(plugin) {
		return provapi.EgressRule{}, ErrNoRule
	}
	if req.Machine != "" {
		return provapi.EgressRule{}, &FieldError{Field: "machine", Why: "a rule for a plugin has no machine: it is the plugin's"}
	}
	return s.UpdateRule(env, id, req, by)
}

// DeletePluginRule removes a person's rule of a plugin.
func (s *Service) DeletePluginRule(env, plugin, id, by string) error {
	if old, ok := s.policy.Get(env, id); ok && old.Machine != provapi.PluginSubject(plugin) {
		return nil // not this plugin's rule: it is as if it were gone
	}
	return s.DeleteRule(env, id, by)
}

// PluginRules lists the rules of one plugin.
func (s *Service) PluginRules(env, plugin string) []provapi.EgressRule {
	out := []provapi.EgressRule{}
	for _, r := range s.policy.List(env) {
		if r.Machine == provapi.PluginSubject(plugin) {
			out = append(out, s.apiRule(r))
		}
	}
	return out
}

// SyncDaemon replaces the rules that the daemon itself gives one machine (the build machines of the catalog: the destinations an entry lists),
// as a set. They are allow rules of the source `daemon`: always honoured whatever egress.spec_rules says (a recipe is not a Vagrantfile), and
// still inside the daemon's cap. A rule that did not change keeps its id.
func (p *Policy) SyncDaemon(env, machine string, rules []Rule) (problems []error) {
	drs := make([]DaemonRule, len(rules))
	for i, r := range rules {
		drs[i] = DaemonRule{Rule: r}
	}
	return p.SyncDaemonOwned(env, machine, "", drs, "catalog")
}

// ClearDeclared takes what a plugin's manifest asked for away (the plugin was turned off). Its rules are kept; none is in force until it asks again.
func (s *Service) ClearDeclared(env, plugin string) {
	s.policy.ForgetDeclared(env, provapi.PluginSubject(plugin))
	s.policy.mu.Lock()
	s.policy.rev++
	s.policy.mu.Unlock()
	s.pending.Reevaluate(env)
	s.rulesChanged()
}

// Kick has the next look at the machines happen at once.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

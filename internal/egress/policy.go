package egress

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Spec rules (the Vagrantfile's): what the daemon does with the allow rules a project lists (egress.spec_rules).
const (
	SpecHonor   = "honor"
	SpecPropose = "propose"
	SpecIgnore  = "ignore"
)

// Limits are the safety caps of the feature.
type Limits struct {
	ConnectionsPerMachine int
	PendingPerMachine     int
	ConnectionsTotal      int
	PendingTotal          int
	// BytesPerSecond limits what one machine carries through the host, in each direction (0: no limit).
	BytesPerSecond int
}

// Cap is what an administrator lets anybody allow (egress.cap in the daemon's configuration).
type Cap struct {
	// Allow, when not empty, lists the only destinations that can be allowed by anyone.
	Allow []string
	// Deny lists destinations that are refused whatever a rule says.
	Deny []string
	// Ports, when not empty, lists the only ports that can be allowed.
	Ports []int
	// MaxRulesPerEnv bounds the rules of one environment (0: 200).
	MaxRulesPerEnv int

	allow, deny []dest.Pattern
}

// Compile parses the patterns, and names the one that is wrong.
func (c *Cap) Compile() error {
	c.allow, c.deny = nil, nil
	for _, s := range c.Allow {
		p, err := dest.ParsePattern(s)
		if err != nil {
			return fmt.Errorf("cap.allow: %q: %w", s, err)
		}
		c.allow = append(c.allow, p)
	}
	for _, s := range c.Deny {
		p, err := dest.ParsePattern(s)
		if err != nil {
			return fmt.Errorf("cap.deny: %q: %w", s, err)
		}
		c.deny = append(c.deny, p)
	}
	for _, p := range c.Ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("cap.ports: %d is not a port between 1 and 65535", p)
		}
	}
	return nil
}

// Set says whether any cap is in force.
func (c *Cap) Set() bool { return len(c.Allow) > 0 || len(c.Deny) > 0 || len(c.Ports) > 0 }

// Config is the daemon's setting of the feature, as the policy needs it.
type Config struct {
	Enabled     bool
	Ask         bool
	HoldSeconds int
	OnceSeconds int
	// InspectWaitSeconds is egress.inspect_wait_seconds: how long a connection that a rule inspects waits for a certificate manager that is
	// starting or stopped (nil: DefaultInspectWait; 0: not at all).
	InspectWaitSeconds *int
	SpecRules          string
	Cap                Cap
	Limits             Limits
	// DNSGate is egress.dns.gate: GateStrict (the default) or GateConnect.
	DNSGate string
	// DNSLimits are egress.dns.limits: the budgets of the names that no rule covers, which only GateConnect lets through (dnsbudget.go).
	DNSLimits DNSLimits
	// PeerMaxRules is egress.peers.max_rules: the most rules between the machines of an environment (0: 200).
	PeerMaxRules int
}

// DefaultInspectWait is the wait for a certificate manager that is starting or stopped, when the configuration says nothing.
const DefaultInspectWait = 30 * time.Second

// InspectWait is how long an inspected connection waits for a certificate manager that is starting or stopped.
func (c Config) InspectWait() time.Duration {
	if c.InspectWaitSeconds == nil {
		return DefaultInspectWait
	}
	return time.Duration(*c.InspectWaitSeconds) * time.Second
}

// The values of Config.DNSGate.
const (
	GateStrict  = "strict"
	GateConnect = "connect"
)

// Defaults fills what is not said.
func (c *Config) Defaults() {
	if c.HoldSeconds == 0 {
		c.HoldSeconds = 120
	}
	if c.OnceSeconds == 0 {
		c.OnceSeconds = 300
	}
	if c.SpecRules == "" {
		c.SpecRules = SpecHonor
	}
	if c.DNSGate == "" {
		c.DNSGate = GateStrict
	}
	c.DNSLimits.defaults()
	if c.Cap.MaxRulesPerEnv == 0 {
		c.Cap.MaxRulesPerEnv = 200
	}
	if c.PeerMaxRules == 0 {
		c.PeerMaxRules = 200
	}
	if c.Limits.ConnectionsPerMachine == 0 {
		c.Limits.ConnectionsPerMachine = 64
	}
	if c.Limits.PendingPerMachine == 0 {
		c.Limits.PendingPerMachine = 8
	}
	if c.Limits.ConnectionsTotal == 0 {
		c.Limits.ConnectionsTotal = 512
	}
	if c.Limits.PendingTotal == 0 {
		c.Limits.PendingTotal = 64
	}
}

// What an evaluation says.
type Outcome int

// The outcomes.
const (
	// Allowed: a rule lets it through.
	Allowed Outcome = iota
	// Denied: a deny rule, the cap or the settings say no. Not promptable.
	Denied
	// Refused: the destination is never reachable.
	Refused
	// Asked: nothing decided it, and a person may.
	Asked
)

// Query is a connection to judge.
type Query struct {
	Env, Machine string
	Target       dest.Target
	Proto        string
	// Names are the names the machine looked up that answered with the target's address (for an address target).
	Names []string
	// Claimed is the name the machine's own first bytes carry for a bare address that no lookup names (the transparent way out:
	// peekClaimedName). It is the machine's word: it is shown with the question and nothing is decided on it.
	Claimed string
	// Provisioning: the machine is being provisioned now (R4).
	Provisioning bool
	// Ask is the machine's own setting: false means nobody is asked for this machine.
	Ask bool
	// Lookup: the machine looks a name up (the transparent way out's resolver, R3). The target is the name and has port 0, and
	// what is judged is the name: a rule allows it whatever port the rule lists, and a deny rule denies it only if it lists no
	// port (a rule for one port of a name does not stop the machine from learning the name's addresses).
	Lookup bool
	// Via is the way out the machine has (the question says which).
	Via provapi.EgressVia
}

// Verdict is the answer.
type Verdict struct {
	Outcome Outcome
	// Code is the refusal code of api/egress.go (denied, refused).
	Code   string
	Reason string
	// Rule is the deny rule that decided, or the first allow rule.
	Rule *Rule
	// Allow lists every allow rule that covers the connection (copies): the connection passes if it passes the restrictions of
	// any one of them.
	Allow []Rule
}

// RefusedError is a rule that can't be saved, with the code the API gives.
type RefusedError struct {
	Code  string // egress_refused_destination, egress_cap, too_many_rules, rule_from_vagrantfile
	Field string
	Why   string
}

func (e *RefusedError) Error() string { return e.Why }

// The codes (the same words as api.Code*).
const (
	CodePluginOff          = "plugin_off" // a rule inspects and the environment has no certs plugin
	CodeRefusedDestination = "egress_refused_destination"
	CodeCap                = "egress_cap"
	CodeTooManyRules       = "too_many_rules"
	CodeRuleFromSpec       = "rule_from_vagrantfile"
	CodeModeFromSpec       = provapi.CodeModeFromVagrantfile // the Vagrantfile makes an environment's routed peers restricted: a person can't open it
	CodeRuleFromDaemon     = "rule_from_daemon"              // a rule that the daemon made for one of its features: change the feature
	CodeNotDeclared        = "egress_not_declared"           // an allow rule for a plugin names a destination its manifest does not ask for
	CodeNoClientCert       = "no_such_client_cert"           // a rule names a client certificate that is not imported (from the API, not from a spec)
	CodeClientCertInUse    = "client_cert_in_use"
	CodeTooManyClientCerts = "too_many_client_certs"
)

// Policy is the list of rules and what evaluates them.
type Policy struct {
	mu      sync.Mutex
	path    string
	cfg     Config
	rules   []*Rule
	refuser *Refuser
	now     func() time.Time
	// inspectOK says why a rule that inspects can't be kept in an environment ("" when it can): inspection needs its certs plugin.
	inspectOK func(env string) string
	// clientCertOK says whether the environment has a client certificate of that name (nil: any name is taken, for tests of the policy alone).
	clientCertOK func(env, name string) bool
	// denyOnce: a destination that was denied once is refused again for a minute without asking.
	denyOnce map[string]time.Time
	// noAsk lists the machines whose spec says `ask: false`, by env/machine.
	noAsk map[string]bool
	// strict are the environments whose inspected connections are refused while the certificate manager is not running, even the ones whose
	// leaf is cached (the default is to serve the cache). A person's choice, kept with the rules.
	strict map[string]bool
	// declared is what each plugin's manifest asks to reach, by env/subject (plugin.go): set by the plugin service, not kept in the rules' file.
	declared map[string]*declaredSet
	// setValues keeps the values of the headers that a rule of the daemon adds (nil: none are kept, for tests of the policy alone).
	setValues func(id string, values map[string]string) error
	// peers are the mode and the rules between the machines of the environments (peers.go).
	peers map[string]*PeerEnv
	// rates are the byte rates the specs ask for (`bytes_per_second`), by env/machine; absent: the spec says none.
	rates map[string]int64
	// dirty: a counter changed since the file was written.
	dirty bool
	// rev counts the changes to the set of rules (not the counters of their use): the overview carries it, so that a client that
	// holds the rules of an environment learns that they changed.
	rev     int64
	flushed time.Time
	// onSave is told, whenever the rules are written, which rules that have credentials exist (so that the values of rules that are
	// gone are forgotten).
	onSave func(ids map[string]bool)
}

const policyFileVersion = 1

type policyFile struct {
	Version int      `json:"version"`
	Rules   []*Rule  `json:"rules"`
	NoAsk   []string `json:"no_ask,omitempty"`
	// Rates are the byte rates the machines' specs ask for, by env/machine.
	Rates map[string]int64 `json:"rates,omitempty"`
	// StrictInspection lists the environments that opted out of serving cached leaves while the certificate manager is not running.
	StrictInspection []string `json:"strict_inspection,omitempty"`
	// Peers are the rules between the machines of an environment, and its mode (peers.go).
	Peers map[string]*PeerEnv `json:"peers,omitempty"`
}

// OpenPolicy reads the rules from path (it need not exist).
func OpenPolicy(path string, cfg Config, ref *Refuser, now func() time.Time) (*Policy, error) {
	if now == nil {
		now = time.Now
	}
	cfg.Defaults()
	if err := cfg.Cap.Compile(); err != nil {
		return nil, err
	}
	p := &Policy{path: path, cfg: cfg, refuser: ref, now: now, denyOnce: map[string]time.Time{}, noAsk: map[string]bool{}, rates: map[string]int64{}, strict: map[string]bool{}, peers: map[string]*PeerEnv{}, declared: map[string]*declaredSet{}}
	if path == "" {
		return p, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var f policyFile
	if err := json.Unmarshal(b, &f); err != nil {
		// A file that can't be read is kept as it is and the feature starts with no rules: the rules of a person are not
		// guessed at, and a new file does not destroy the old one.
		_ = os.Rename(path, path+".damaged")
		return p, fmt.Errorf("%s is damaged and was moved to %s.damaged: %w", path, path, err)
	}
	if f.Version > policyFileVersion {
		return nil, fmt.Errorf("%s is from a newer version of the daemon (version %d)", path, f.Version)
	}
	for _, k := range f.NoAsk {
		p.noAsk[k] = true
	}
	for _, k := range f.StrictInspection {
		p.strict[k] = true
	}
	for env, pe := range f.Peers {
		if pe = pe.cleaned(); pe != nil {
			p.peers[env] = pe
		}
	}
	for k, v := range f.Rates {
		if v > 0 {
			p.rates[k] = v
		}
	}
	for _, r := range f.Rules {
		if r == nil || r.Compile() != nil {
			continue // a rule that no longer parses is dropped, not kept half understood
		}
		p.rules = append(p.rules, r)
	}
	return p, nil
}

// Revision is a number that changes whenever a rule is added, changed or removed (a use of a rule is no change).
func (p *Policy) Revision() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rev
}

// Config returns the effective configuration.
func (p *Policy) Config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

func (p *Policy) saveLocked() error {
	if p.onSave != nil {
		ids := map[string]bool{}
		for _, r := range p.rules {
			if len(r.Credentials) > 0 {
				ids[r.ID] = true
			}
		}
		p.onSave(ids)
	}
	if p.path == "" {
		return nil
	}
	f := policyFile{Version: policyFileVersion, Rules: p.rules}
	for k := range p.noAsk {
		f.NoAsk = append(f.NoAsk, k)
	}
	sort.Strings(f.NoAsk)
	for k := range p.strict {
		f.StrictInspection = append(f.StrictInspection, k)
	}
	sort.Strings(f.StrictInspection)
	if len(p.rates) > 0 {
		f.Rates = maps.Clone(p.rates)
	}
	if len(p.peers) > 0 {
		f.Peers = p.peers
	}
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		return err
	}
	p.dirty, p.flushed = false, p.now()
	return nil
}

// ---- evaluation ----

// capReasonFor says why a destination is outside the cap, or ""; for the lookup of a name the port is not looked at.
func (c *Config) capReasonFor(t dest.Target, names []string, lookup bool) string {
	for _, d := range c.Cap.deny {
		if patternMatches(d, t, names) {
			return "the daemon's configuration (egress.cap.deny) refuses " + d.String()
		}
	}
	if len(c.Cap.allow) > 0 {
		ok := false
		for _, a := range c.Cap.allow {
			if patternMatches(a, t, names) {
				ok = true
				break
			}
		}
		if !ok {
			return "the daemon's configuration (egress.cap.allow) does not list this destination"
		}
	}
	if !lookup && len(c.Cap.Ports) > 0 && !slices.Contains(c.Cap.Ports, t.Port) {
		return fmt.Sprintf("the daemon's configuration (egress.cap.ports) does not allow port %d", t.Port)
	}
	return ""
}

// ruleCapped says whether a rule lies outside the cap (it was saved before the cap was lowered): it then allows nothing.
func (c *Config) ruleCapped(r *Rule) string {
	if r.Action != Allow {
		return ""
	}
	if len(c.Cap.allow) > 0 {
		covered := false
		for _, a := range c.Cap.allow {
			if a.Covers(r.pat) {
				covered = true
				break
			}
		}
		if !covered {
			return "outside egress.cap.allow"
		}
	}
	if len(c.Cap.Ports) > 0 {
		if len(r.Ports) == 0 {
			return "every port, outside egress.cap.ports"
		}
		for _, p := range r.Ports {
			if !slices.Contains(c.Cap.Ports, p) {
				return fmt.Sprintf("port %d is outside egress.cap.ports", p)
			}
		}
	}
	for _, d := range c.Cap.deny {
		if d.Covers(r.pat) {
			return "inside egress.cap.deny"
		}
	}
	return ""
}

// active says whether a rule is in force at all now.
func (p *Policy) activeLocked(r *Rule, q Query, now time.Time) bool {
	if !r.Live(now, q.Provisioning) {
		return false
	}
	if r.Action == Allow {
		if r.Source == SourceSpec && p.cfg.SpecRules != SpecHonor {
			return false
		}
		if p.cfg.ruleCapped(r) != "" {
			return false
		}
	}
	return true
}

// Evaluate judges a connection, in the order of the design: what is never reachable, the cap, deny rules, allow rules, then
// the question. It counts nothing and asks nobody.
func (p *Policy) Evaluate(q Query) Verdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	t := q.Target
	if !p.cfg.Enabled {
		return Verdict{Outcome: Denied, Code: "denied", Reason: "the daemon's configuration turns this feature off (egress.enabled: false)"}
	}
	// 1. never reachable
	if t.IsAddr() {
		if why := p.refuser.Check(t.Addr); why != "" {
			return Verdict{Outcome: Refused, Code: "refused", Reason: t.Host() + " is " + why + ": no rule can allow it"}
		}
	} else if why := CheckName(t.Name); why != "" {
		return Verdict{Outcome: Refused, Code: "refused", Reason: t.Name + " is " + why + ": no rule can allow it"}
	}
	// 2. the cap
	if why := p.cfg.capReasonFor(t, q.Names, q.Lookup); why != "" {
		code := "denied"
		return Verdict{Outcome: Denied, Code: code, Reason: why}
	}
	// 3. deny rules: deny beats allow
	var allow []Rule
	var first *Rule
	for _, r := range p.rules {
		if !appliesTo(r, q) || !matchesQuery(r, q, true) {
			continue
		}
		if r.Action == Deny && r.Live(now, q.Provisioning) { // a deny rule of a Vagrantfile counts whatever egress.spec_rules says
			c := *r
			return Verdict{Outcome: Denied, Code: "denied", Reason: denyReason(r), Rule: &c}
		}
	}
	// 4. allow rules. A plugin's person-made rule is in force only for what the plugin's manifest asks for (a manifest that dropped a line
	// takes the rule out of force, and a person's rule stays kept); a rule of the daemon's needs no declaration.
	plugin := provapi.IsPluginSubject(q.Machine)
	declared := !plugin || p.declaredLocked(q.Env, q.Machine, q.Target, q.Names)
	for _, r := range p.rules {
		if r.Action != Allow || !appliesTo(r, q) || !matchesQuery(r, q, false) || !p.activeLocked(r, q, now) {
			continue
		}
		if plugin && !declared && r.Source != SourceDaemon {
			continue
		}
		if first == nil || r.pat.Specificity() > first.pat.Specificity() { // the more specific rule is the one that is named and counted
			first = r
		}
		allow = append(allow, *r)
	}
	if first != nil {
		c := *first
		return Verdict{Outcome: Allowed, Rule: &c, Allow: allow}
	}
	if !declared {
		// A plugin asks for something its manifest does not name: nobody is asked (a question would teach a person to allow what the plugin never
		// said it needs), and no rule can allow it but the daemon's own.
		return Verdict{Outcome: Refused, Code: "refused", Reason: q.Target.Host() + ":" + strconv.Itoa(q.Target.Port) + " is not a destination the plugin asks for in its manifest"}
	}
	if until, ok := p.denyOnce[onceKey(q)]; ok && now.Before(until) {
		return Verdict{Outcome: Denied, Code: "denied", Reason: "a person denied this connection a moment ago"}
	}
	// 5. the question
	if !q.Ask || !p.cfg.Ask {
		why := "no rule allows it and nobody is asked"
		if !p.cfg.Ask {
			why += " (the daemon's configuration says egress.ask: false)"
		} else {
			why += " (the machine's egress_ask is false)"
		}
		return Verdict{Outcome: Denied, Code: "denied", Reason: why}
	}
	return Verdict{Outcome: Asked}
}

func denyReason(r *Rule) string {
	if r.Source == SourceSpec {
		return fmt.Sprintf("a rule of the project's Vagrantfile denies %s (edit the Vagrantfile to change it)", r.Host)
	}
	return fmt.Sprintf("a rule denies %s (%s)", r.Host, r.ID)
}

// matchesQuery is Rule.Matches for a connection, and for a lookup of a name (R3) the match of the name alone: the rule's ports and
// protocol say nothing about whether a machine may learn a name's addresses, so an allow rule covers the lookup whatever it lists,
// and a deny rule only when it lists no port.
func matchesQuery(r *Rule, q Query, deny bool) bool {
	if !q.Lookup {
		return r.Matches(q.Target, q.Names, q.Proto)
	}
	if deny && len(r.Ports) > 0 {
		return false
	}
	return patternMatches(r.pat, q.Target, q.Names)
}

// appliesTo says whether a rule is about a query's subject. A rule of one machine (or of one plugin: Machine is `plugin:<name>`) is about that
// subject only. A rule of the whole environment is about every machine, and about a plugin only when it denies: what a person allows
// for the machines of an environment is no word about what a plugin may reach (a plugin has its own rules and its own manifest), while a
// deny rule of the environment is one a person means for every way out of it.
func appliesTo(r *Rule, q Query) bool {
	if r.Env != q.Env {
		return false
	}
	if r.Machine == "" {
		return !provapi.IsPluginSubject(q.Machine) || r.Action == Deny
	}
	return r.Machine == q.Machine
}

func onceKey(q Query) string {
	return q.Env + "\x1f" + q.Machine + "\x1f" + q.Target.String() + "\x1f" + q.Proto
}

// DenyOnce remembers a "deny once": the same connection is refused for a minute without a question.
func (p *Policy) DenyOnce(q Query) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.denyOnce[onceKey(q)] = p.now().Add(time.Minute)
}

// Hit counts a use of a rule. The file is written at most once a minute for counters alone.
func (p *Policy) Hit(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.rules {
		if r.ID == id {
			r.Hits++
			r.LastHit = p.now()
			p.dirty = true
		}
	}
	if p.dirty && p.now().Sub(p.flushed) > time.Minute {
		_ = p.saveLocked()
	}
}

// Flush writes the counters if they changed.
func (p *Policy) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dirty {
		_ = p.saveLocked()
	}
}

// ---- the rules ----

// checkNew says whether a rule may be saved: not a destination that is never reachable, not outside the cap.
func (p *Policy) checkNewLocked(r *Rule) error {
	if r.Action == Allow && r.Inspect && p.inspectOK != nil {
		if why := p.inspectOK(r.Env); why != "" {
			return &RefusedError{Code: CodePluginOff, Field: "inspect", Why: why}
		}
	}
	// A rule that a person or a question makes must name a certificate that exists; a rule of a Vagrantfile (or of the daemon) may name one that is
	// not imported yet: it is kept, and its connections are refused until it is (a project names what it needs; a person provides it).
	if r.ClientCert != "" && r.Source != SourceSpec && r.Source != SourceDaemon && p.clientCertOK != nil && !p.clientCertOK(r.Env, r.ClientCert) {
		return &RefusedError{Code: CodeNoClientCert, Field: "client_cert", Why: fmt.Sprintf("the environment has no client certificate named %q: import it first (`wei certs client import`)", r.ClientCert)}
	}
	if r.Action == Allow {
		switch r.pat.Kind {
		case dest.KindAddr, dest.KindCIDR:
			why := dest.StaticPrefix(r.pat.Prefix)
			if p.refuser != nil && why == "" {
				why = p.refuser.CheckPrefix(r.pat.Prefix)
			}
			if why != "" {
				return &RefusedError{Code: CodeRefusedDestination, Field: "host", Why: fmt.Sprintf("%s is %s: it can never be reached, whatever a rule says", r.Host, why)}
			}
		case dest.KindName, dest.KindWild, dest.KindDeep:
			probe := r.pat.Name
			if r.pat.Kind != dest.KindName {
				probe = "x." + probe // *.local and **.local mean the names under local
			}
			if why := CheckName(probe); why != "" {
				return &RefusedError{Code: CodeRefusedDestination, Field: "host", Why: fmt.Sprintf("%s is %s: it can never be reached, whatever a rule says", r.Host, why)}
			}
		}
		if why := p.cfg.ruleCapped(r); why != "" {
			return &RefusedError{Code: CodeCap, Field: "host", Why: fmt.Sprintf("the daemon's configuration does not let anyone allow %s (%s)", r.Host, why)}
		}
	}
	return nil
}

func (p *Policy) countLocked(env string) int {
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.Source != SourceSpec {
			n++
		}
	}
	return n
}

// Add saves a rule made by a person. The rule is validated, and checked against what is never reachable and the cap.
func (p *Policy) Add(r Rule, by string) (Rule, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.Proto == "" {
		r.Proto = "tcp"
	}
	r.Source = SourcePerson
	if err := r.Valid(); err != nil {
		var fe *FieldError
		if errors.As(err, &fe) {
			return Rule{}, fe
		}
		return Rule{}, err
	}
	if err := p.checkNewLocked(&r); err != nil {
		return Rule{}, err
	}
	if err := p.checkDeclaredLocked(&r); err != nil {
		return Rule{}, err
	}
	// The same rule again is the rule that is there (the answer is the same, and a double click does not make two).
	now := p.now()
	for _, o := range p.rules {
		if o.Key() == r.Key() && o.Source == SourcePerson && (o.Expires.IsZero() || now.Before(o.Expires)) {
			if !r.Expires.IsZero() && !o.Expires.IsZero() && r.Expires.After(o.Expires) {
				o.Expires = r.Expires
				p.rev++
				_ = p.saveLocked()
			}
			return *o, nil
		}
	}
	if p.countLocked(r.Env) >= p.cfg.Cap.MaxRulesPerEnv {
		return Rule{}, &RefusedError{Code: CodeTooManyRules, Why: fmt.Sprintf("environment %q has %d rules, the most egress.cap.max_rules_per_env allows", r.Env, p.cfg.Cap.MaxRulesPerEnv)}
	}
	r.ID = newID()
	r.CreatedAt, r.CreatedBy = now, by
	r.Hits, r.LastHit = 0, time.Time{}
	c := r
	p.rules = append(p.rules, &c)
	p.rev++
	if err := p.saveLocked(); err != nil {
		p.rules = p.rules[:len(p.rules)-1]
		return Rule{}, fmt.Errorf("keep the rule: %w", err)
	}
	return c, nil
}

// Delete removes a person's rule (a spec rule is refused). A rule that is gone is not an error.
func (p *Policy) Delete(env, id string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, r := range p.rules {
		if r.ID == id && r.Env == env {
			if r.Source == SourceSpec {
				return false, &RefusedError{Code: CodeRuleFromSpec, Why: "this rule is from the project's Vagrantfile: change it there (a deny rule from it can't be removed here)"}
			}
			if r.Source == SourceDaemon {
				return false, daemonRuleError(r)
			}
			p.rules = append(p.rules[:i:i], p.rules[i+1:]...)
			p.rev++
			return true, p.saveLocked()
		}
	}
	return false, nil
}

// Get returns a copy of one rule.
func (p *Policy) Get(env, id string) (Rule, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.rules {
		if r.ID == id && r.Env == env {
			return *r, true
		}
	}
	return Rule{}, false
}

// Update changes a person's rule (host, ports, and the rest as in Add); the identity and the counters stay.
func (p *Policy) Update(env, id string, mod func(*Rule)) (Rule, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.rules {
		if r.ID != id || r.Env != env {
			continue
		}
		if r.Source == SourceSpec {
			return Rule{}, &RefusedError{Code: CodeRuleFromSpec, Why: "this rule is from the project's Vagrantfile: change it there"}
		}
		if r.Source == SourceDaemon {
			return Rule{}, daemonRuleError(r)
		}
		c := *r
		mod(&c)
		c.ID, c.Env, c.Source, c.CreatedAt, c.CreatedBy, c.Hits, c.LastHit = r.ID, r.Env, r.Source, r.CreatedAt, r.CreatedBy, r.Hits, r.LastHit
		if err := c.Valid(); err != nil {
			return Rule{}, err
		}
		if err := p.checkNewLocked(&c); err != nil {
			return Rule{}, err
		}
		if err := p.checkDeclaredLocked(&c); err != nil {
			return Rule{}, err
		}
		*r = c
		p.rev++
		return c, p.saveLocked()
	}
	return Rule{}, nil
}

// List returns copies of the rules of an environment, spec rules first and then by creation time.
func (p *Policy) List(env string) []Rule {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	var out []Rule
	for _, r := range p.rules {
		if r.Env != env {
			continue
		}
		if !r.Expires.IsZero() && now.After(r.Expires.Add(10*time.Minute)) {
			continue // expired rules stay in view for ten minutes
		}
		out = append(out, *r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Source == SourceSpec) != (out[j].Source == SourceSpec) {
			return out[i].Source == SourceSpec
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// NeedsCA says whether some rule that is in force inspects HTTPS for a machine: then the environment's CA is in the machine's trust
// store. A rule that only applies while provisioning counts (the CA stays put between the machine's runs of it).
func (p *Policy) NeedsCA(env, machine string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	q := Query{Env: env, Machine: machine, Provisioning: true}
	for _, r := range p.rules {
		if r.Inspect && r.Action == Allow && appliesTo(r, q) && p.activeLocked(r, q, now) {
			return true
		}
	}
	return false
}

// Environments lists the environments that have rules.
func (p *Policy) Environments() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.rules {
		if !slices.Contains(out, r.Env) {
			out = append(out, r.Env)
		}
	}
	sort.Strings(out)
	return out
}

// RuleState says how the daemon's configuration treats a rule now: "" in force, or why not.
func (p *Policy) RuleState(r Rule) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.Action == Allow && r.Source == SourceSpec {
		switch p.cfg.SpecRules {
		case SpecPropose:
			return "proposed: egress.spec_rules is propose, a person has to adopt the Vagrantfile's allow rules"
		case SpecIgnore:
			return "ignored: egress.spec_rules is ignore"
		}
	}
	if why := p.cfg.ruleCapped(&r); why != "" {
		return "capped: " + why
	}
	if r.Action == Allow && r.Source != SourceDaemon && provapi.IsPluginSubject(r.Machine) && !p.ruleDeclaredLocked(&r) {
		return "not_declared: the plugin's manifest does not ask for this destination (any more)"
	}
	return ""
}

// SyncSpec replaces the rules of one machine's (or the environment's) spec as a set. A rule that did not change keeps its
// identity and counters. Rules that can't be kept (never reachable, or too many) are reported, and the rest are kept.
func (p *Policy) SyncSpec(env, machine string, rules []Rule) (problems []error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := map[string]*Rule{}
	var keep []*Rule
	for _, r := range p.rules {
		if r.Env == env && r.Machine == machine && r.Source == SourceSpec {
			old[r.Key()] = r
			continue
		}
		keep = append(keep, r)
	}
	now := p.now()
	for _, r := range rules {
		r.Env, r.Machine, r.Source = env, machine, SourceSpec
		if r.Proto == "" {
			r.Proto = "tcp"
		}
		if err := r.Valid(); err != nil {
			problems = append(problems, err)
			continue
		}
		if err := p.checkNewLocked(&r); err != nil {
			problems = append(problems, err)
			continue
		}
		if r.Duration > 0 {
			r.Expires = now.Add(time.Duration(r.Duration) * time.Second)
		}
		if o, ok := old[r.Key()]; ok {
			if r.Duration > 0 {
				o.Expires = r.Expires // a rule with a duration lasts that long from the last `up`
			}
			keep = append(keep, o)
			delete(old, r.Key())
			continue
		}
		r.ID, r.CreatedAt, r.CreatedBy = newID(), now, "vagrantfile"
		c := r
		keep = append(keep, &c)
	}
	p.rules = keep
	p.rev++
	_ = p.saveLocked()
	return problems
}

// Adopt makes the project's allow rules of an environment into rules of a person (egress.spec_rules: propose), and says how
// many. They are the person's from then on: the Vagrantfile no longer replaces them.
func (p *Policy) Adopt(env, by string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.Source == SourceSpec && r.Action == Allow {
			r.Source, r.CreatedBy = SourcePerson, by
			n++
		}
	}
	if n > 0 {
		p.rev++
		_ = p.saveLocked()
	}
	return n
}

// StrictInspection says whether the environment opted out of serving cached leaves while its certificate manager is not running.
func (p *Policy) StrictInspection(env string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.strict[env]
}

// SetStrictInspection records the choice and says whether it changed anything.
func (p *Policy) SetStrictInspection(env string, strict bool) (changed bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.strict[env] == strict {
		return false, nil
	}
	if strict {
		p.strict[env] = true
	} else {
		delete(p.strict, env)
	}
	if err := p.saveLocked(); err != nil {
		if strict {
			delete(p.strict, env)
		} else {
			p.strict[env] = true
		}
		return false, err
	}
	return true, nil
}

// Forget removes every rule of an environment (its last machine was destroyed).
func (p *Policy) Forget(env string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	if p.strict[env] {
		delete(p.strict, env)
		n++
	}
	for k := range p.noAsk {
		if strings.HasPrefix(k, mkey(env, "")) {
			delete(p.noAsk, k)
			n++
		}
	}
	for k := range p.rates {
		if strings.HasPrefix(k, mkey(env, "")) {
			delete(p.rates, k)
			n++
		}
	}
	if _, ok := p.peers[env]; ok {
		delete(p.peers, env)
		n++
	}
	keep := p.rules[:0]
	for _, r := range p.rules {
		if r.Env == env {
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
}

// ForgetPersonal removes the rules a person made in an environment (the web UI's "Forget my rules").
func (p *Policy) ForgetPersonal(env string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.Source != SourceSpec && r.Source != SourceDaemon { // what the daemon made is not a person's: it goes with what made it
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

// MachineStopped ends the rules that last until the machine stops (R4).
func (p *Policy) MachineStopped(env, machine string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if r.Env == env && r.UntilStop && (r.Machine == machine || (r.Machine == "" && !provapi.IsPluginSubject(machine))) {
			// An environment's rule that lasts until stop ends when any of its machines stops: the person asked for a rule
			// that does not outlive the run, and the daemon can't tell the others' runs apart.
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

// EndAllUntilStop ends every rule that lasts until a machine stops (the daemon starts).
func (p *Policy) EndAllUntilStop() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if r.UntilStop {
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

// Sweep drops what expired more than ten minutes ago, and the old marks of "deny once".
func (p *Policy) Sweep() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	keep := p.rules[:0]
	n := 0
	for _, r := range p.rules {
		if !r.Expires.IsZero() && now.After(r.Expires.Add(10*time.Minute)) {
			n++
			continue
		}
		keep = append(keep, r)
	}
	p.rules = keep
	for k, t := range p.denyOnce {
		if now.After(t) {
			delete(p.denyOnce, k)
		}
	}
	if n > 0 {
		p.rev++
		_ = p.saveLocked()
	}
}

// SetAsk records what a machine's spec says about asking (`ask: false` means nobody is asked for this machine).
func (p *Policy) SetAsk(env, machine string, ask bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := mkey(env, machine)
	if p.noAsk[k] == !ask {
		return
	}
	if ask {
		delete(p.noAsk, k)
	} else {
		p.noAsk[k] = true
	}
	_ = p.saveLocked()
}

// Asks says whether a machine's questions go to a person (the daemon's own setting is checked separately).
func (p *Policy) Asks(env, machine string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.noAsk[mkey(env, machine)]
}

// SyncRates replaces the byte rates the specs of an environment's machines ask for (`bytes_per_second`; a machine that is not in
// the map, or has 0, asks for none).
func (p *Policy) SyncRates(env string, bps map[string]int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := map[string]int64{}
	for k, v := range p.rates {
		if !strings.HasPrefix(k, mkey(env, "")) {
			next[k] = v
		}
	}
	for name, v := range bps {
		if v > 0 {
			next[mkey(env, name)] = v
		}
	}
	if maps.Equal(next, p.rates) {
		return
	}
	p.rates = next
	_ = p.saveLocked()
}

// Rate is the byte rate of a machine, in bytes a second each way: the lower of what the daemon's configuration says
// (limits.bytes_per_second, for every machine) and what the machine's spec asks for; 0 is no limit. A spec can make it lower, and
// can't make it higher than the daemon's.
func (p *Policy) Rate(env, machine string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return lowestRate(int64(p.cfg.Limits.BytesPerSecond), p.rates[mkey(env, machine)])
}

// lowestRate is the smaller of two rates, where 0 is no limit.
func lowestRate(a, b int64) int64 {
	switch {
	case a <= 0:
		return max(b, 0)
	case b <= 0:
		return a
	}
	return min(a, b)
}

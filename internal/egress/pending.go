package egress

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// States of a question.
const (
	StateWaiting = "waiting"
	StateExpired = "expired"
	StateDecided = "decided"
	StateMuted   = "muted"
)

// Pending is a question waiting for a person (the snapshot the API is made from).
type Pending struct {
	ID       string
	Env      string
	Machines []string
	// Dest is the name or the address the machine asked for.
	Dest string
	// Addr is set when Dest is an address; Names are the names the machines looked up that answered with it.
	Addr  netip.Addr
	Names []string
	// Claimed is the name that the machine's own first bytes carry (a TLS server name, an HTTP Host) for an address that no lookup
	// names: what the machine says, never a lookup, and no rule is made for it.
	Claimed string
	Port    int
	Proto   string
	Kind    string
	// Via is the way out of the machines that asked ("proxy" or "transparent"); the prompt says what it can't tell (the program of
	// a transparent connection).
	Via provapi.EgressVia
	// Attempts counts the connections that asked, and FirstAt and LastAt bound them.
	Attempts  int
	FirstAt   time.Time
	LastAt    time.Time
	ExpiresAt time.Time
	State     string
	// Program is the program that asked, as the machine reports it.
	Program *api.EgressProgram
	// Decision is what the standing decision is, once there is one (waiting questions have none).
	Decision string
	Scope    string
	By       string
	// Muted: for State muted, the machine and the time it is muted until.
	MutedUntil time.Time
}

// Answer is a person's decision on a question.
type Answer struct {
	// Decision is allow or deny; Scope is once, machine or environment.
	Decision string
	Scope    string
	// Machine, with scope machine, is the one machine the rule is for when several asked; empty: every machine that asked.
	Machine string
	// Rule overrides what the rule says (the host, ports, protocol and restrictions the person chose); zero fields keep the
	// default: the destination asked for and this port.
	Rule *Rule
	By   string
}

// ErrAlreadyDecided is the answer to a decision that disagrees with the one that was made.
type ErrAlreadyDecided struct{ Standing Pending }

func (e *ErrAlreadyDecided) Error() string {
	return fmt.Sprintf("already decided: %s (%s)", e.Standing.Decision, e.Standing.Scope)
}

// ErrNoPending says that no question has that id.
var ErrNoPending = errors.New("no such question")

type pending struct {
	dmu sync.Mutex // held while a decision on the question is made
	Pending
	key    string
	done   chan struct{}
	timer  *time.Timer
	target dest.Target
	proto  string
	asks   map[string]Query // by machine: the query of the first attempt of each
	ans    *Answer
}

// askResult is what a waiting connection learns.
type askResult int

const (
	// ResolvedDecided: a person (or a rule made meanwhile) decided; evaluate again.
	ResolvedDecided askResult = iota
	// ResolvedTimeout: nobody answered in time.
	ResolvedTimeout
	// ResolvedLimit: too many questions.
	ResolvedLimit
	// ResolvedMuted: the machine asks too often.
	ResolvedMuted
	// ResolvedGone: the caller gave up.
	ResolvedGone
)

type muteState struct {
	denials []time.Time
	until   time.Time
	id      string
}

// pendingSet is the set of questions.
type pendingSet struct {
	mu      sync.Mutex
	now     func() time.Time
	limits  func() Limits
	hold    func() time.Duration
	policy  *Policy
	audit   *Audit
	changed func()
	items   map[string]*pending
	byKey   map[string]*pending
	muted   map[string]*muteState // by env/machine
	seq     int
	onceFor func() time.Duration
}

const (
	// expiredKept is how long an expired question stays listed.
	expiredKept = 10 * time.Minute
	// muteAfter denials or expiries within muteWindow mute a machine for muteFor.
	muteAfter  = 5
	muteWindow = 10 * time.Minute
	muteFor    = 10 * time.Minute
)

func newPendingSet(p *Policy, a *Audit, now func() time.Time, changed func()) *pendingSet {
	if now == nil {
		now = time.Now
	}
	return &pendingSet{now: now, policy: p, audit: a, changed: changed, items: map[string]*pending{}, byKey: map[string]*pending{}, muted: map[string]*muteState{},
		limits:  func() Limits { return p.Config().Limits },
		hold:    func() time.Duration { return time.Duration(p.Config().HoldSeconds) * time.Second },
		onceFor: func() time.Duration { return time.Duration(p.Config().OnceSeconds) * time.Second }}
}

// pendingMax is how many questions one subject may have waiting: a machine's limit, or a plugin's own (which is lower and not the
// configuration's).
func pendingMax(machine string, lim Limits) int {
	if provapi.IsPluginSubject(machine) {
		return min(PluginPending, lim.PendingPerMachine)
	}
	return lim.PendingPerMachine
}

func pkey(q Query) string {
	k := q.Env + "\x1f" + q.Target.String() + "\x1f" + q.Proto
	if provapi.IsPluginSubject(q.Machine) {
		// A plugin's question is its own: it never joins a machine's (a person's answer to one is no answer to the other), nor another plugin's.
		k += "\x1f" + q.Machine
	}
	if q.Lookup {
		k += "\x1flookup" // the question of a name is not the question of a connection to it
	}
	return k
}

func (ps *pendingSet) notify() {
	if ps.changed != nil {
		ps.changed()
	}
}

// countLocked is how many open questions a machine takes part in, and how many exist.
func (ps *pendingSet) countLocked(env, machine string) (mine, all int) {
	for _, p := range ps.items {
		if p.State != StateWaiting {
			continue
		}
		all++
		if p.Env == env && slices.Contains(p.Machines, machine) {
			mine++
		}
	}
	return
}

// Ask raises a question, or joins the one that is open for the same destination, and waits for the answer. It returns when a
// person decided, the hold time passed, or ctx ended. The caller evaluates the policy again after ResolvedDecided.
func (ps *pendingSet) Ask(ctx context.Context, q Query, program *api.EgressProgram, kind string) (askResult, string) {
	ps.mu.Lock()
	now := ps.now()
	mk := mkey(q.Env, q.Machine)
	if m := ps.muted[mk]; m != nil && now.Before(m.until) {
		ps.mu.Unlock()
		return ResolvedMuted, fmt.Sprintf("this machine asked for too many destinations that were refused or not answered; new ones are refused until %s (a person can unmute it)", m.until.Format("15:04:05"))
	}
	key := pkey(q)
	p := ps.byKey[key]
	lim := ps.limits()
	if p != nil && p.State != StateWaiting {
		// A retry of a question that expired or was decided: it is asked again (a decision made meanwhile is a rule, and the
		// caller would have found it).
		ps.removeLocked(p)
		p = nil
	}
	if p == nil {
		mine, all := ps.countLocked(q.Env, q.Machine)
		if max := pendingMax(q.Machine, lim); mine >= max {
			ps.mu.Unlock()
			ps.audit.Aggregate(Entry{Kind: LogLimit, Env: q.Env, Machine: q.Machine, Detail: fmt.Sprintf("more than %d questions of this machine wait", max)})
			return ResolvedLimit, fmt.Sprintf("this machine already has %d questions waiting for a person; answer or deny them first", max)
		}
		if all >= lim.PendingTotal {
			ps.mu.Unlock()
			ps.audit.Aggregate(Entry{Kind: LogLimit, Env: q.Env, Machine: q.Machine, Detail: fmt.Sprintf("more than %d questions wait in all", lim.PendingTotal)})
			return ResolvedLimit, "too many questions wait for a person on this computer; answer or deny some first"
		}
		ps.seq++
		id := "p_" + strconv.Itoa(ps.seq) + "_" + newID()[2:8]
		p = &pending{key: key, done: make(chan struct{}), target: q.Target, proto: q.Proto, asks: map[string]Query{}}
		p.Pending = Pending{ID: id, Env: q.Env, Dest: q.Target.Host(), Port: q.Target.Port, Proto: q.Proto, Kind: kind, Via: q.Via,
			FirstAt: now, State: StateWaiting, Program: program, Names: slices.Clone(q.Names), Claimed: q.Claimed}
		if q.Target.IsAddr() {
			p.Addr = q.Target.Addr
		}
		p.ExpiresAt = now.Add(ps.hold())
		hold := ps.hold()
		p.timer = time.AfterFunc(hold, func() { ps.expire(p) })
		ps.items[id] = p
		ps.byKey[key] = p
		ps.audit.Note(Entry{Kind: LogPrompt, Env: q.Env, Machine: q.Machine, Destination: p.Dest, Port: p.Port, Proto: p.Proto})
	} else if !slices.Contains(p.Machines, q.Machine) {
		if mine, _ := ps.countLocked(q.Env, q.Machine); mine >= pendingMax(q.Machine, lim) {
			ps.mu.Unlock()
			return ResolvedLimit, fmt.Sprintf("this machine already has %d questions waiting for a person", lim.PendingPerMachine)
		}
	}
	if !slices.Contains(p.Machines, q.Machine) {
		p.Machines = append(p.Machines, q.Machine)
		p.asks[q.Machine] = q
	}
	if p.Program == nil {
		p.Program = program
	}
	if p.Claimed == "" {
		p.Claimed = q.Claimed
	}
	p.Attempts++
	p.LastAt = now
	done := p.done
	ps.mu.Unlock()
	ps.notify()

	select {
	case <-done:
		ps.mu.Lock()
		defer ps.mu.Unlock()
		if p.State == StateExpired {
			return ResolvedTimeout, "nobody answered in time: " + ps.where(p)
		}
		return ResolvedDecided, ""
	case <-ctx.Done():
		return ResolvedGone, ""
	}
}

func (ps *pendingSet) where(p *pending) string {
	if p.Port == 0 {
		return fmt.Sprintf("allow or deny the name %s with `wei egress allow %s` or in the web UI", p.Dest, p.Dest)
	}
	return fmt.Sprintf("allow or deny %s:%d with `wei egress allow %s` or in the web UI", p.Dest, p.Port, p.Dest)
}

// expire ends the wait of a question that nobody answered.
func (ps *pendingSet) expire(p *pending) {
	ps.mu.Lock()
	if p.State != StateWaiting {
		ps.mu.Unlock()
		return
	}
	p.State = StateExpired
	p.ExpiresAt = ps.now()
	close(p.done)
	machines := slices.Clone(p.Machines)
	for _, m := range machines {
		ps.recordDenialLocked(p.Env, m)
	}
	id := p.ID
	time.AfterFunc(expiredKept, func() {
		ps.mu.Lock()
		if cur := ps.items[id]; cur != nil && cur.State == StateExpired {
			ps.removeLocked(cur)
		}
		ps.mu.Unlock()
		ps.notify()
	})
	ps.mu.Unlock()
	ps.audit.Note(Entry{Kind: LogExpire, Env: p.Env, Machine: firstOr(machines), Destination: p.Dest, Port: p.Port, Proto: p.Proto})
	ps.notify()
}

func firstOr(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

func (ps *pendingSet) removeLocked(p *pending) {
	delete(ps.items, p.ID)
	if ps.byKey[p.key] == p {
		delete(ps.byKey, p.key)
	}
	if p.timer != nil {
		p.timer.Stop()
	}
}

// recordDenialLocked counts a denial or an expiry of a machine and mutes it after too many.
func (ps *pendingSet) recordDenialLocked(env, machine string) {
	now := ps.now()
	mk := mkey(env, machine)
	m := ps.muted[mk]
	if m == nil {
		m = &muteState{}
		ps.muted[mk] = m
	}
	m.denials = append(slices.DeleteFunc(m.denials, func(t time.Time) bool { return now.Sub(t) > muteWindow }), now)
	if len(m.denials) >= muteAfter && !now.Before(m.until) {
		m.until = now.Add(muteFor)
		ps.seq++
		m.id = "m_" + strconv.Itoa(ps.seq)
		ps.audit.Note(Entry{Kind: LogMute, Env: env, Machine: machine, Detail: fmt.Sprintf("%d questions denied or unanswered in %s: new destinations are refused without a question until %s", len(m.denials), muteWindow, m.until.Format("15:04:05"))})
		m.denials = nil
	}
}

// Muted says whether a machine is muted, and until when.
func (ps *pendingSet) Muted(env, machine string) (time.Time, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	m := ps.muted[mkey(env, machine)]
	if m == nil || !ps.now().Before(m.until) {
		return time.Time{}, false
	}
	return m.until, true
}

// Unmute lets a machine be asked about again.
func (ps *pendingSet) Unmute(env, machine, by string) bool {
	ps.mu.Lock()
	m := ps.muted[mkey(env, machine)]
	was := m != nil && ps.now().Before(m.until)
	if m != nil {
		m.until, m.denials = time.Time{}, nil
	}
	ps.mu.Unlock()
	if was {
		ps.audit.Note(Entry{Kind: LogUnmute, Env: env, Machine: machine, By: by})
		ps.notify()
	}
	return was
}

// List returns the questions of an environment (all when env is empty): the waiting ones, the recently expired and decided
// ones, and a line for each muted machine.
func (ps *pendingSet) List(env string) []Pending {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	var out []Pending
	for _, p := range ps.items {
		if env != "" && p.Env != env {
			continue
		}
		c := p.Pending
		c.Machines = slices.Clone(p.Machines)
		out = append(out, c)
	}
	for k, m := range ps.muted {
		if !now.Before(m.until) || m.id == "" {
			continue
		}
		e, mach := splitMkey(k)
		if env != "" && e != env {
			continue
		}
		out = append(out, Pending{ID: m.id, Env: e, Machines: []string{mach}, Dest: mach, State: StateMuted, MutedUntil: m.until, FirstAt: m.until.Add(-muteFor), LastAt: m.until.Add(-muteFor), ExpiresAt: m.until})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FirstAt.Equal(out[j].FirstAt) {
			return out[i].FirstAt.Before(out[j].FirstAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func splitMkey(k string) (env, machine string) {
	for i := 0; i < len(k); i++ {
		if k[i] == '/' {
			return k[:i], k[i+1:]
		}
	}
	return k, ""
}

// Waiting counts the questions that wait.
func (ps *pendingSet) Waiting() int {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	n := 0
	for _, p := range ps.items {
		if p.State == StateWaiting {
			n++
		}
	}
	return n
}

// Suggestions are the rules a client may offer for a question, in the order they should be offered: this name and this port;
// this name, any port; the domain's names (`**.domain`) and this port; (for an address) the address and this port.
func Suggestions(p Pending) []Rule {
	var out []Rule
	add := func(host string, ports []int) {
		if p.Port == 0 { // a name that was looked up: no port to offer
			for _, o := range out {
				if o.Host == host {
					return
				}
			}
			ports = nil
		}
		out = append(out, Rule{Action: Allow, Host: host, Proto: p.Proto, Ports: ports})
	}
	if len(p.Machines) > 0 && provapi.IsPluginSubject(p.Machines[0]) {
		// A plugin asked: this name and this port, and nothing wider. Its manifest names exactly what it may ask for.
		add(p.Dest, []int{p.Port})
		return out
	}
	if p.Addr.IsValid() {
		add(p.Addr.String(), []int{p.Port})
		for _, n := range p.Names {
			add(n, []int{p.Port})
		}
		add(p.Addr.String(), nil)
		return out
	}
	add(p.Dest, []int{p.Port})
	add(p.Dest, nil)
	if d := dest.Registrable(p.Dest); d != "" && d != p.Dest {
		// `**.`, not `*.`: the question's own name may be several labels under the domain, and the offer must cover it. A person who
		// wants one label only writes `*.domain` in the add-rule box.
		add("**."+d, []int{p.Port})
		add("**."+d, nil)
	}
	return out
}

// Decide answers a question. It saves the rules the answer stands for (a person's, with the creator), lets the waiting
// connections go on, and settles the other questions that the new rules decide.
func (ps *pendingSet) Decide(env, id string, a Answer) (Pending, []Rule, error) {
	if a.Decision != Allow && a.Decision != Deny {
		return Pending{}, nil, fieldErr("decision", "must be allow or deny")
	}
	switch a.Scope {
	case "once", "machine", "environment", "plugin":
	default:
		return Pending{}, nil, fieldErr("scope", "must be once, machine, environment or plugin")
	}
	if a.Machine != "" && a.Scope != "machine" {
		return Pending{}, nil, fieldErr("machine", "names the machine of a rule for one machine: it goes with scope machine")
	}
	ps.mu.Lock()
	// A line of a muted machine: allow unmutes, deny keeps it muted.
	for k, m := range ps.muted {
		if m.id == id {
			e, mach := splitMkey(k)
			ps.mu.Unlock()
			if e != env {
				return Pending{}, nil, ErrNoPending
			}
			if a.Decision == Allow {
				ps.Unmute(e, mach, a.By)
			}
			return Pending{ID: id, Env: e, Machines: []string{mach}, State: StateDecided, Decision: a.Decision, Scope: a.Scope, By: a.By}, nil, nil
		}
	}
	p := ps.items[id]
	if p == nil || p.Env != env {
		ps.mu.Unlock()
		return Pending{}, nil, ErrNoPending
	}
	// One answer at a time for a question: a second window that decides the opposite finds the first one's, and saves no rule.
	ps.mu.Unlock()
	p.dmu.Lock()
	defer p.dmu.Unlock()
	ps.mu.Lock()
	if p.State == StateDecided {
		standing := p.Pending
		ps.mu.Unlock()
		if p.ans != nil && p.ans.Decision == a.Decision && p.ans.Scope == a.Scope {
			return standing, nil, nil
		}
		return Pending{}, nil, &ErrAlreadyDecided{Standing: standing}
	}
	machines := slices.Clone(p.Machines)
	if a.Machine != "" && !slices.Contains(machines, a.Machine) {
		ps.mu.Unlock()
		return Pending{}, nil, fieldErr("machine", "this machine did not ask: "+strings.Join(machines, ", ")+" did")
	}
	if plugin := len(machines) > 0 && provapi.IsPluginSubject(machines[0]); plugin && (a.Scope == "machine" || a.Scope == "environment") {
		ps.mu.Unlock()
		return Pending{}, nil, fieldErr("scope", "a plugin's question is answered with once or plugin: what a person allows for a machine or for an environment never reaches a plugin")
	} else if !plugin && a.Scope == "plugin" {
		ps.mu.Unlock()
		return Pending{}, nil, fieldErr("scope", "plugin is for a plugin's question: this one is a machine's (use once, machine or environment)")
	}
	q0 := p.asks[firstOr(machines)]
	pc := p.Pending
	proto := p.proto
	tgt := p.target
	ps.mu.Unlock()

	// The rules this stands for.
	base := Rule{Env: env, Action: a.Decision, Host: pc.Dest, Proto: proto}
	if pc.Port != 0 { // a question about a name that was looked up has no port
		base.Ports = []int{pc.Port}
	}
	if a.Rule != nil {
		o := *a.Rule
		base.Host = firstNonEmpty(o.Host, base.Host)
		if o.Proto != "" {
			base.Proto = o.Proto
		}
		if o.Ports != nil {
			base.Ports = o.Ports
		}
		base.Protocol, base.ECH, base.Methods, base.PathPrefixes, base.During, base.UntilStop = o.Protocol, o.ECH, o.Methods, o.PathPrefixes, o.During, o.UntilStop
		base.Inspect = o.Inspect
		base.ClientCert = o.ClientCert
	}
	var saved []Rule
	switch {
	case a.Decision == Deny && a.Scope == "once":
		for _, m := range machines {
			q := q0
			q.Machine = m
			q.Env, q.Target, q.Proto = env, tgt, proto
			ps.policy.DenyOnce(q)
		}
	default:
		targets := []string{""}
		if a.Scope != "environment" { // machine, plugin, and once (the subjects that asked)
			targets = machines
			if a.Machine != "" {
				targets = []string{a.Machine}
			}
		}
		for _, m := range targets {
			r := base
			r.Machine = m
			if a.Decision == Allow && a.Scope == "once" {
				r.Once, r.Expires = true, ps.now().Add(ps.onceFor())
			}
			if a.Decision == Allow && r.Protocol == "" && len(r.Ports) == 1 {
				// the rule says what the host will expect on the connection (R1), so that the person can see it
				r.Protocol = DefaultProtocol(r.Ports[0])
				if r.Protocol == ProtoAny {
					r.Protocol = ""
				}
			}
			s, err := ps.policy.Add(r, a.By)
			if err != nil {
				return Pending{}, saved, err
			}
			saved = append(saved, s)
			ps.audit.Rule(env, "add", s, a.By, describeRule(s)+" (from an answer)")
		}
	}

	ps.mu.Lock()
	if p.State == StateDecided { // another window got in first
		standing := p.Pending
		ps.mu.Unlock()
		return standing, saved, &ErrAlreadyDecided{Standing: standing}
	}
	wasWaiting := p.State == StateWaiting
	p.State, p.Decision, p.Scope, p.By = StateDecided, a.Decision, a.Scope, a.By
	ans := a
	p.ans = &ans
	if wasWaiting {
		close(p.done)
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	if a.Decision == Deny {
		for _, m := range machines {
			ps.recordDenialLocked(env, m)
		}
	}
	snapshot := p.Pending
	snapshot.Machines = slices.Clone(p.Machines)
	id2 := p.ID
	time.AfterFunc(expiredKept, func() {
		ps.mu.Lock()
		if cur := ps.items[id2]; cur != nil && cur.State == StateDecided {
			ps.removeLocked(cur)
		}
		ps.mu.Unlock()
		ps.notify()
	})
	ps.mu.Unlock()
	ps.audit.Note(Entry{Kind: LogDecide, Env: env, Machine: firstOr(machines), Destination: pc.Dest, Port: pc.Port, Proto: pc.Proto, Detail: a.Decision + " " + a.Scope, By: a.By})
	ps.Reevaluate(env)
	ps.notify()
	return snapshot, saved, nil
}

func describeRule(r Rule) string {
	s := r.Action + " " + r.Host
	if len(r.Ports) > 0 {
		s += ":" + fmt.Sprint(r.Ports)
	}
	if r.Once {
		s += " once"
	}
	if r.Inspect {
		s += " inspect"
	}
	if len(r.Credentials) > 0 { // the names of the headers, never their values
		s += " adds " + strings.Join(r.Credentials, ",")
	}
	if r.ClientCert != "" { // the name of the certificate, never anything of it
		s += " presents " + r.ClientCert
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Reevaluate settles the waiting questions of an environment that the rules now decide (a rule was added that covers them).
func (ps *pendingSet) Reevaluate(env string) {
	ps.mu.Lock()
	var ready []*pending
	for _, p := range ps.items {
		if p.Env != env || p.State != StateWaiting {
			continue
		}
		for _, m := range p.Machines {
			q := p.asks[m]
			q.Names = p.Names
			if v := ps.policy.Evaluate(q); v.Outcome != Asked {
				ready = append(ready, p)
				break
			}
		}
	}
	for _, p := range ready {
		p.State = StateDecided
		if p.Decision == "" {
			p.Decision, p.Scope, p.By = "rule", "environment", "a rule"
		}
		close(p.done)
		if p.timer != nil {
			p.timer.Stop()
		}
	}
	ps.mu.Unlock()
	if len(ready) > 0 {
		ps.notify()
	}
}

// Forget drops everything about an environment.
func (ps *pendingSet) Forget(env string) {
	ps.mu.Lock()
	for _, p := range ps.items {
		if p.Env == env {
			if p.State == StateWaiting {
				p.State = StateExpired
				close(p.done)
			}
			ps.removeLocked(p)
		}
	}
	for k := range ps.muted {
		if e, _ := splitMkey(k); e == env {
			delete(ps.muted, k)
		}
	}
	ps.mu.Unlock()
	ps.notify()
}

// ForgetSubject drops the questions of one subject (a plugin that is gone): a question that only it asked goes; its mute goes.
func (ps *pendingSet) ForgetSubject(env, subject string) {
	ps.mu.Lock()
	for _, p := range ps.items {
		if p.Env != env || !slices.Contains(p.Machines, subject) {
			continue
		}
		if p.State == StateWaiting {
			p.State = StateExpired
			close(p.done)
		}
		ps.removeLocked(p)
	}
	delete(ps.muted, mkey(env, subject))
	ps.mu.Unlock()
	ps.notify()
}

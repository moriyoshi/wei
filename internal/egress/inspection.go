package egress

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The CAs of the environment in the machines (docs/egress.md). The agent of each machine has up to two roots of the environment's `certs` plugin in the
// machine's trust store, each for its own reason:
//
//   - the **environment CA**, the root of the environment's own names (it can sign nothing else), while the plugin is turned on, so that every program in
//     the machine trusts Gossip's certificate and the machines' own: it goes when the plugin is turned off or removed;
//   - the **inspection CA**, the root of HTTPS inspection, while some rule inspects: it goes when none does.
//
// Either goes when the machine leaves isolation, or the environment is gone. The state of each machine is on EgressMachine.Inspection (inspection CA) and
// EgressMachine.EnvironmentTrust (environment CA), and a connection that a rule inspects is not carried while the machine can't trust the inspection
// CA or while the plugin is not running: it is refused with the reason (never let through uninspected, never with another authority's certificate).

// caState is what the service knows of one machine's trust in one of its environment's CAs.
type caState struct {
	state  string // provapi.Inspection*; "" before the first look
	reason string
	fp     string // the certificate that is installed (hex SHA-256)
	// coverage is what the agent said of the programs that trust it (shown to a person, never acted on).
	coverage []provapi.EgressCoverage
	id       string // the instance it is installed in
	tried    time.Time
	busy     bool
}

const (
	caRetryDown        = 15 * time.Second
	caRetryPlugin      = 3 * time.Second
	caRetryUnsupported = 20 * time.Second
	caGoneRetry        = time.Minute
)

// The kinds of CA: the inspection CA is the one that has always been called "the CA".
var caKinds = []string{provapi.CertCAInspection, provapi.CertCAEnvironment}

// caOf is the machine's state of the CA of a kind (the caller holds m.mu).
func (m *machine) caOf(kind string) *caState {
	if kind == provapi.CertCAEnvironment {
		return &m.envCA
	}
	return &m.ca
}

// caMachine is the machine record that holds the state of a machine's CAs: one the service looks after (isolated), or one it only has the
// environment CA put in (plain).
func (s *Service) caMachine(env, name string) *machine {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.machines[mkey(env, name)]; m != nil {
		return m
	}
	return s.plain[mkey(env, name)]
}

// plainInfos lists the machines of the environments that are not isolated and are not in infos, as the resolver's list has them (every machine
// of every environment the engine has, for the plugins' containers and the machines of the catalog are left out). ok is false when the list can't be
// had now: nothing is then said of machines that are not in it.
func (s *Service) plainInfos(ctx context.Context, isolated map[string]bool) (out []MachineInfo, ok bool) {
	lh, can := s.o.Host.(interface {
		ResolverMachines(ctx context.Context) ([]ResolverMachine, error)
	})
	if !can {
		return nil, false
	}
	ms, err := lh.ResolverMachines(ctx)
	if err != nil {
		return nil, false
	}
	for _, m := range ms {
		if isolated[mkey(m.Env, m.Machine)] || provapi.IsPluginSubject(m.Machine) || (m.Isolation != "" && m.Isolation != provapi.IsolationNone) {
			continue
		}
		out = append(out, MachineInfo{Env: m.Env, Machine: m.Machine, ID: m.ID, Running: m.Running, Isolation: provapi.IsolationNone, Via: provapi.EgressNone})
	}
	return out, true
}

// notePlain keeps one record per plain machine (state of the environment CA in it), and drops those that are not in the list any more.
func (s *Service) notePlain(plain []MachineInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := map[string]bool{}
	for _, i := range plain {
		k := mkey(i.Env, i.Machine)
		keep[k] = true
		m := s.plain[k]
		if m == nil || m.info.ID != i.ID {
			m = &machine{svc: s, env: i.Env, name: i.Machine}
			s.plain[k] = m
		}
		m.mu.Lock()
		m.info = i
		m.mu.Unlock()
	}
	for k := range s.plain {
		if !keep[k] {
			delete(s.plain, k)
		}
	}
}

// installedOf is the record of the machines that were given the CA of a kind.
func (s *Service) installedOf(kind string) *installedStore {
	if kind == provapi.CertCAEnvironment {
		return s.installedEnv
	}
	return s.installed
}

// agentKind is the kind as the agent's API names it.
func agentKind(kind string) string {
	if kind == provapi.CertCAEnvironment {
		return api.EgressCAEnvironment
	}
	return api.EgressCAInspection
}

// caWhat is how the CA of a kind is called in the audit log and the reasons.
func caWhat(kind string) string {
	if kind == provapi.CertCAEnvironment {
		return "the environment CA"
	}
	return "the inspection CA"
}

// rulesChanged tells the service that the rules changed: the machines are looked at again at once (a machine that is starting wants
// its CA before the first program connects) and clients hear of it.
func (s *Service) rulesChanged() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
	s.notify()
}

// wantsCA says whether a machine should have the CA of a kind now. The inspection CA: a rule inspects for the machine (only a machine with a way out
// through the proxy or the gateway can be inspected). The environment CA: the environment's certificate manager is turned on (not running: a plugin
// that is down keeps what the machines hold) and the machine is not a plugin's container (a plugin is ours and its trust store is left alone); it is
// every machine of the environment that is running, isolated or not, since Gossip and the other machines' certificates are for all of them.
func (s *Service) wantsCA(kind string, i MachineInfo) bool {
	if !i.Running || !s.cfg().Enabled || !s.authStatus(i.Env).Enabled {
		return false
	}
	if kind == provapi.CertCAEnvironment {
		return !provapi.IsPluginSubject(i.Machine)
	}
	return (s.isProxy(i) || s.isTransparent(i)) && s.policy.NeedsCA(i.Env, i.Machine)
}

// authStatus is the state of the environment's certificate manager.
func (s *Service) authStatus(env string) AuthorityStatus {
	if s.o.Authority == nil {
		return AuthorityStatus{State: provapi.PluginOff}
	}
	return s.o.Authority.Status(env)
}

// syncCAs brings the machines' trust stores in line with the rules and the plugin: it puts each CA where it is wanted, and takes it out where it
// is not (and from machines that are no longer there, and the inspection CA from machines that are no longer isolated). infos are the isolated
// machines (seen their keys); the environment CA goes to every other machine as well (plainInfos).
func (s *Service) syncCAs(ctx context.Context, infos []MachineInfo, seen map[string]bool) {
	if s.o.Host == nil || ctx.Err() != nil {
		return
	}
	plain, plainOK := s.plainInfos(ctx, seen)
	seenAll := maps.Clone(seen)
	if plainOK {
		s.notePlain(plain)
		for _, i := range plain {
			seenAll[mkey(i.Env, i.Machine)] = true
		}
		infos = append(slices.Clone(infos), plain...)
	}
	// The roots of each environment that has something to trust, looked at once for all its machines (and not more than every half minute).
	// An environment whose machines hold certificates (they have grants) is looked at for its zone's names as well.
	for _, env := range envsOf(infos) {
		s.grantsOf(ctx, env)
	}
	roots := map[string]rootInfo{}
	for _, i := range infos {
		if _, done := roots[i.Env]; done || !(s.wantsCA(provapi.CertCAInspection, i) || s.wantsCA(provapi.CertCAEnvironment, i)) {
			continue
		}
		ri := rootInfo{}
		if st := s.authStatus(i.Env); st.Ready() {
			var err error
			if ri, err = s.rootOf(ctx, i.Env, true); err != nil && ctx.Err() == nil {
				s.log.Debug("egress: the environment's roots could not be read", "environment", i.Env, "error", err)
			}
		}
		roots[i.Env] = ri
	}
	s.noteAuthorities()
	for _, i := range infos {
		m := s.caMachine(i.Env, i.Machine)
		if m == nil {
			continue
		}
		for _, kind := range caKinds {
			if s.caNeedsWork(kind, m, i, roots[i.Env].of(kind)) {
				s.startCASync(ctx, kind, m)
			}
		}
	}
	// Machines that had a CA and are not there any more (or, for the inspection CA, are not isolated any more).
	for _, kind := range caKinds {
		here := seen
		if kind == provapi.CertCAEnvironment {
			if !plainOK {
				continue // the machines that are not isolated could not be listed: nothing is said of them now
			}
			here = seenAll
		}
		for _, p := range s.installedOf(kind).Installed() {
			k := mkey(p[0], p[1])
			if here[k] {
				continue
			}
			gk := kind + "\x00" + k
			s.mu.Lock()
			last := s.caGone[gk]
			retry := s.now().Sub(last) >= caGoneRetry
			if retry {
				s.caGone[gk] = s.now()
			}
			s.mu.Unlock()
			if !retry {
				continue
			}
			kind, env, machine := kind, p[0], p[1]
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				err := s.o.Host.RemoveCA(rctx, env, machine, agentKind(kind))
				if err == nil || errors.Is(err, ErrMachineGone) || errors.Is(err, host.ErrAgentTooOld) || errors.Is(err, host.ErrEgressUnsupported) {
					s.installedOf(kind).MarkInstalled(env, machine, false)
					s.mu.Lock()
					delete(s.caGone, kind+"\x00"+mkey(env, machine))
					s.mu.Unlock()
					s.audit.Note(Entry{Kind: LogAttach, Env: env, Machine: machine, Detail: "the environment's " + strings.TrimPrefix(caWhat(kind), "the ") + " was taken out of a machine that is gone or no longer wanted to have it"})
				}
			}()
		}
	}
}

// caNeedsWork says whether the machine's CA of a kind has to be looked at: a CA to put (or put again), or to take out. root is the plugin's root of
// that kind (empty when the plugin can't say now).
func (s *Service) caNeedsWork(kind string, m *machine, i MachineInfo, root caRoot) bool {
	want := s.wantsCA(kind, i)
	m.mu.Lock()
	defer m.mu.Unlock()
	ca := m.caOf(kind)
	if ca.busy {
		return false
	}
	has := s.installedOf(kind).isInstalled(i.Env, i.Machine)
	switch {
	case want:
		if ca.state == provapi.InspectionOK && ca.id == i.ID && (root.fp == "" || ca.fp == root.fp) {
			// The machine has a root, and either it is the one the plugin serves or the plugin can't say now (it is not running: the
			// machine is not touched, and the connections are refused by inspectGate meanwhile).
			return false
		}
		if root.fp == "" && ca.state != provapi.InspectionOK {
			// No root to put: say why instead, once in a while.
			if ca.state == provapi.InspectionPending || ca.state == provapi.InspectionDown {
				return s.now().Sub(ca.tried) >= caRetryPlugin
			}
		}
		switch ca.state {
		case provapi.InspectionDown:
			return s.now().Sub(ca.tried) >= caRetryDown
		case provapi.InspectionUnsupported:
			return s.now().Sub(ca.tried) >= caRetryUnsupported
		}
		return true
	case i.Running && has:
		return true // it is not wanted any more: take it out
	}
	if !want {
		ca.state, ca.reason = provapi.InspectionOff, ""
		if !has {
			ca.fp, ca.id = "", ""
		}
	}
	return false
}

func (s *Service) startCASync(ctx context.Context, kind string, m *machine) {
	m.mu.Lock()
	ca := m.caOf(kind)
	if ca.busy {
		m.mu.Unlock()
		return
	}
	ca.busy = true
	m.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.syncCA(ctx, kind, m)
	}()
}

// syncCA puts the CA of a kind in a machine, or takes it out, as the rules and the plugin say now. The caller has set the state's busy.
func (s *Service) syncCA(ctx context.Context, kind string, m *machine) {
	defer func() {
		m.mu.Lock()
		m.caOf(kind).busy = false
		m.mu.Unlock()
		s.notify()
	}()
	m.mu.Lock()
	i := m.info
	m.mu.Unlock()
	what, installed := caWhat(kind), s.installedOf(kind)
	set := func(state, reason string) {
		m.mu.Lock()
		ca := m.caOf(kind)
		ca.state, ca.reason, ca.tried = state, reason, s.now()
		m.mu.Unlock()
	}
	actx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if !s.wantsCA(kind, i) {
		if !installed.isInstalled(i.Env, i.Machine) {
			set(provapi.InspectionOff, "")
			return
		}
		err := s.o.Host.RemoveCA(actx, i.Env, i.Machine, agentKind(kind))
		switch {
		case err == nil, errors.Is(err, ErrMachineGone), errors.Is(err, host.ErrAgentTooOld), errors.Is(err, host.ErrEgressUnsupported):
			installed.MarkInstalled(i.Env, i.Machine, false)
			m.mu.Lock()
			ca := m.caOf(kind)
			ca.fp, ca.id, ca.coverage = "", "", nil
			m.mu.Unlock()
			set(provapi.InspectionOff, "")
			why := "no rule inspects HTTPS any more"
			if kind == provapi.CertCAEnvironment {
				why = "the environment's certificate manager is not turned on"
			}
			s.audit.Note(Entry{Kind: LogAttach, Env: i.Env, Machine: i.Machine, Detail: what + " was taken out of the machine: " + why})
		default:
			set(provapi.InspectionDown, what+" could not be taken out of the machine: "+briefErr(err))
		}
		return
	}
	if st := s.authStatus(i.Env); !st.Ready() {
		// The plugin is not running: nothing to put now. A machine that has the root keeps it (inspectGate refuses its inspected connections meanwhile).
		m.mu.Lock()
		ca := m.caOf(kind)
		ok := ca.state == provapi.InspectionOK && ca.id == i.ID
		m.mu.Unlock()
		if !ok {
			set(provapi.InspectionPending, authorityWhy(st))
		}
		return
	}
	ri, err := s.rootOf(actx, i.Env, true)
	root := ri.of(kind)
	if err == nil && root.fp == "" {
		err = errors.New("the plugin has no " + strings.TrimPrefix(what, "the ") + " yet")
	}
	if err != nil {
		m.mu.Lock()
		ca := m.caOf(kind)
		ok := ca.state == provapi.InspectionOK && ca.id == i.ID
		m.mu.Unlock()
		if !ok {
			set(provapi.InspectionDown, "the environment's roots can't be had from the certificate manager: "+briefErr(err))
		}
		return
	}
	fp := root.fp
	set(provapi.InspectionPending, "putting "+what+" in the machine")
	// Recorded before the call: a daemon that stops in the middle still knows that the machine may have it.
	installed.MarkInstalled(i.Env, i.Machine, true)
	st, err := s.o.Host.InstallCA(actx, i.Env, i.Machine, agentKind(kind), api.EgressCAConfig{Environment: certauth.Tag(i.Env), Certificate: root.pem})
	switch {
	case err == nil:
		if st != nil && !st.Installed {
			set(provapi.InspectionDown, "the agent did not install "+what+": "+briefProblem(st))
			return
		}
		m.mu.Lock()
		ca := m.caOf(kind)
		ca.fp, ca.id = fp, i.ID
		ca.coverage = coverageOf(st)
		m.mu.Unlock()
		set(provapi.InspectionOK, "")
		var warn string
		if st != nil && len(st.Warnings) > 0 {
			warn = ": " + strings.Join(st.Warnings, "; ")
		}
		s.audit.Note(Entry{Kind: LogAttach, Env: i.Env, Machine: i.Machine, Detail: what + " is in the machine's trust store" + warn})
	case errors.Is(err, host.ErrAgentTooOld):
		installed.MarkInstalled(i.Env, i.Machine, false)
		cap := api.CapEgressCA
		if kind == provapi.CertCAEnvironment {
			cap = api.CapEgressEnvCA
		}
		set(provapi.InspectionUnsupported, "the agent in the machine has no `"+cap+"`, so it can't install "+what+": update it (`wei up` updates it, or `wei update-agent`)."+unsupportedTail(kind))
	case errors.Is(err, host.ErrEgressUnsupported):
		installed.MarkInstalled(i.Env, i.Machine, false)
		set(provapi.InspectionUnsupported, "this machine can't have "+what+" installed: "+briefErr(err)+"."+unsupportedTail(kind))
	case errors.Is(err, ErrMachineGone):
		installed.MarkInstalled(i.Env, i.Machine, false)
		set(provapi.InspectionDown, "the machine can't be reached")
	default:
		set(provapi.InspectionDown, "the agent could not install "+what+": "+briefErr(err))
	}
}

// unsupportedTail says what a machine that can't have the CA loses: connections to inspected destinations are refused, for the inspection CA.
func unsupportedTail(kind string) string {
	if kind == provapi.CertCAEnvironment {
		return " Programs in the machine do not trust the environment's own names meanwhile (the agent's own files, and a person's `wei-agent cert get`, are not affected)."
	}
	return " Connections to inspected destinations are refused meanwhile."
}

// coverageOf takes the agent's report of which programs trust the CA. The agent is a program in an untrusted machine: its words are bounded and
// made plain text, its states are one of the three, and nothing here is ever a path, a command or an address for the host to use.
func coverageOf(st *api.EgressCAStatus) []provapi.EgressCoverage {
	if st == nil {
		return nil
	}
	var out []provapi.EgressCoverage
	for _, c := range st.Coverage {
		if len(out) == api.MaxEgressCoverage {
			break
		}
		switch c.State {
		case api.CoverageCovered, api.CoverageNot, api.CoverageUnknown:
		default:
			c.State = api.CoverageUnknown
		}
		out = append(out, provapi.EgressCoverage{Target: cleanLog(c.Target, 80), State: c.State, Detail: cleanLog(c.Detail, 240)})
	}
	return out
}

func briefProblem(st *api.EgressCAStatus) string {
	if st.Problem != "" {
		return st.Problem
	}
	return "no reason given"
}

// inspectGate holds an inspected connection until the certificate manager runs and the machine trusts its root (a machine that has just started
// may be putting it in, and the plugin starts with the first machine), or says why it can't. A connection that no rule inspects is not touched.
func (s *Service) inspectGate(ctx context.Context, m *machine, v Verdict, tgt dest.Target) *refusal {
	if !anyInspect(v.Allow) {
		return nil
	}
	if ref := s.authorityGate(ctx, m, tgt); ref != nil {
		return ref
	}
	deadline := time.Now().Add(20 * time.Second)
	attempted := false
	for {
		m.mu.Lock()
		st, reason, busy := m.ca.state, m.ca.reason, m.ca.busy
		tried := m.ca.tried
		m.mu.Unlock()
		switch {
		case st == provapi.InspectionOK:
			return nil
		case st == provapi.InspectionUnsupported:
			return s.inspectRefusal(m, reason)
		case st == provapi.InspectionDown && s.now().Sub(tried) < caRetryDown:
			return s.inspectRefusal(m, reason)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return s.inspectRefusal(m, reason)
		}
		if busy { // a look is under way (the periodic one): wait for it
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		if attempted {
			return s.inspectRefusal(m, reason)
		}
		attempted = true
		m.mu.Lock()
		start := !m.ca.busy
		m.ca.busy = true
		m.mu.Unlock()
		if start {
			s.syncCA(ctx, provapi.CertCAInspection, m)
		}
	}
}

// authorityGate refuses the connection, as inspection_down, unless the environment's certificate manager answers or its certificate for the
// name is cached and still valid (the environment did not opt out of that). A plugin that is starting or stopped for want of a running machine
// (this connection is from one) is waited for, up to egress.inspect_wait_seconds; one that is off or has failed is not.
func (s *Service) authorityGate(ctx context.Context, m *machine, tgt dest.Target) *refusal {
	st, ok := s.awaitAuthority(ctx, m.env, func() bool { return s.gateCached(m.env, tgt) })
	if ok {
		return nil
	}
	m.add(&m.nRestricted)
	why := "a rule inspects this connection (HTTPS), and " + authorityWhy(st) + ": it is refused, and never let through uninspected or with another authority's certificate"
	if s.outageServes(m.env, st) {
		why = "a rule inspects this connection (HTTPS), and " + authorityWhy(st) + ", and the daemon holds no certificate for " + clipText(tgt.Host(), 80) + " that is still valid: it is refused, and never let through uninspected or with another authority's certificate"
	}
	return &refusal{code: api.EgressCodeInspection, why: why}
}

// awaitAuthority says that an inspected connection may go on: the environment's certificate manager runs, or it does not and cached says that
// the daemon holds what the connection needs (only for an environment that serves its cache, with the plugin turned on). A plugin that is starting
// or stopped is waited for, as long as egress.inspect_wait_seconds says (0: not at all); one that is off or has failed is not. st is the last state seen.
func (s *Service) awaitAuthority(ctx context.Context, env string, cached func() bool) (st AuthorityStatus, ok bool) {
	wait := s.cfg().InspectWait()
	deadline := time.Now().Add(wait)
	for {
		st = s.authStatus(env)
		if st.Ready() {
			return st, true
		}
		if !st.Enabled {
			s.leaves.forget(env) // turned off: nothing it made is served, and it may make another root when it is turned on again
		}
		if s.outageServes(env, st) && cached() {
			return st, true
		}
		waiting := st.Enabled && (st.State == provapi.PluginStarting || st.State == provapi.PluginStopped || st.State == "")
		if !waiting || wait <= 0 || time.Now().After(deadline) || ctx.Err() != nil {
			return st, false
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// outageServes says that, while the environment's certificate manager is not running, the daemon carries the connections it holds a valid
// certificate for: the plugin is turned on (an environment that turned it off gets nothing) and the environment did not opt out.
func (s *Service) outageServes(env string, st AuthorityStatus) bool {
	return st.Enabled && !s.policy.StrictInspection(env)
}

// gateCached says whether a connection to tgt can be carried from the cache. A name is looked up; for an address the name is the hello's, which
// the gate has not seen, so it goes on when the environment has any valid certificate cached, and the leaf's own check refuses a name that is not.
func (s *Service) gateCached(env string, tgt dest.Target) bool {
	if tgt.IsAddr() {
		return s.leaves.anyUsable(env, s.now())
	}
	return s.cachedLeaf(env, tgt.Name) != nil
}

// outageNote says in words what an environment's inspected connections do while its certificate manager is not running.
func (s *Service) outageNote(env string, st AuthorityStatus) string {
	if s.outageServes(env, st) {
		return "names whose certificate the daemon holds, still valid, are still carried (it renews none meanwhile), the other connections that rules inspect are refused"
	}
	if st.Enabled {
		return "connections that rules inspect are refused (this environment opted out of serving cached certificates)"
	}
	return "connections that rules inspect are refused"
}

// noteAuthorities writes a line to the audit log when an environment that inspects HTTPS loses its certificate manager or gets it back.
func (s *Service) noteAuthorities() {
	envs := map[string]bool{}
	for _, e := range s.policy.inspectingEnvs() {
		envs[e] = true
	}
	s.authMu.Lock()
	defer s.authMu.Unlock()
	for env := range s.authSeen {
		if !envs[env] {
			delete(s.authSeen, env)
		}
	}
	for env := range envs {
		st := s.authStatus(env)
		cur := "up"
		if !st.Enabled {
			s.leaves.forget(env) // a plugin that is turned off serves nothing, and what it made may not chain to what it makes when it is turned on
		}
		if !st.Ready() {
			cur = "down:" + authorityWhy(st) + ":" + s.outageNote(env, st)
		}
		prev, seen := s.authSeen[env]
		if seen && prev == cur {
			continue
		}
		s.authSeen[env] = cur
		switch {
		case cur == "up" && seen:
			s.audit.Note(Entry{Kind: LogAttach, Env: env, Detail: "the certificate manager of the environment runs: connections that rules inspect are carried again"})
		case cur != "up":
			s.audit.Note(Entry{Kind: LogRestrict, Env: env, Detail: authorityWhy(st) + ": " + s.outageNote(env, st)})
		}
	}
}

func (s *Service) inspectRefusal(m *machine, reason string) *refusal {
	m.add(&m.nRestricted)
	if reason == "" {
		reason = "the machine does not trust the environment's CA yet"
	}
	why := "a rule inspects this connection (HTTPS), and the machine can't trust the host's certificate: " + reason
	return &refusal{code: api.EgressCodeDenied, why: why}
}

// ---- what the API says ----

func (s *Service) inspectionView(i MachineInfo) *provapi.EgressInspection {
	return s.caView(provapi.CertCAInspection, i)
}

// environmentTrustView is the machine's trust of the environment CA; nil for a plugin's container (its trust store is left alone).
func (s *Service) environmentTrustView(i MachineInfo) *provapi.EgressInspection {
	if provapi.IsPluginSubject(i.Machine) {
		return nil
	}
	return s.caView(provapi.CertCAEnvironment, i)
}

func (s *Service) caView(kind string, i MachineInfo) *provapi.EgressInspection {
	m := s.caMachine(i.Env, i.Machine)
	if m == nil {
		return &provapi.EgressInspection{State: provapi.InspectionOff}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ca := m.caOf(kind)
	out := &provapi.EgressInspection{State: ca.state, Reason: ca.reason}
	if out.State == "" {
		out.State = provapi.InspectionOff
	}
	if out.State == provapi.InspectionOK {
		out.Fingerprint = ca.fp
		out.Coverage = slices.Clone(ca.coverage)
	}
	wanted := s.policy.NeedsCA(i.Env, i.Machine)
	if kind == provapi.CertCAEnvironment {
		wanted = s.authStatus(i.Env).Enabled
	}
	if out.State == provapi.InspectionOff && wanted {
		if !i.Running {
			out.Reason = "the machine is not running: " + caWhat(kind) + " is put in when it starts"
		} else {
			out.State, out.Reason = provapi.InspectionPending, "waiting for the next look at the machines"
		}
	}
	// Inspection fails closed with no certificate manager: the machine may trust the root and still be refused. The environment CA is not a gate:
	// a machine that trusts it keeps trusting it while the plugin is down.
	if kind == provapi.CertCAInspection && i.Running && s.policy.NeedsCA(i.Env, i.Machine) {
		if st := s.authStatus(i.Env); !st.Ready() {
			out.State, out.Reason = provapi.InspectionDown, authorityWhy(st)+": "+s.outageNote(i.Env, st)+" until it runs"
			if !st.Enabled {
				out.Fingerprint = ""
			}
		}
	}
	return out
}

// MachineInspection is the state of one machine's trust of the environment's root, as the egress service has it.
type MachineInspection struct {
	Machine string
	// State, Reason and Fingerprint are those of the inspection CA; the Environment ones those of the environment CA.
	State                  string
	Reason                 string
	Fingerprint            string
	EnvironmentState       string
	EnvironmentReason      string
	EnvironmentFingerprint string
	Coverage               []provapi.EgressCoverage
}

// InspectionOf lists the trust of every machine of an environment (isolated or not; the inspection CA is put in the isolated ones only), by name. It is what the agents reported, cut and made plain text by coverageOf; plugins' containers are not listed.
func (s *Service) InspectionOf(env string) []MachineInspection {
	s.mu.Lock()
	var infos []MachineInfo
	for _, i := range s.infos {
		if i.Env == env && !provapi.IsPluginSubject(i.Machine) {
			infos = append(infos, i)
		}
	}
	for _, m := range s.plain {
		m.mu.Lock()
		if m.info.Env == env {
			infos = append(infos, m.info)
		}
		m.mu.Unlock()
	}
	s.mu.Unlock()
	sort.Slice(infos, func(a, b int) bool { return infos[a].Machine < infos[b].Machine })
	out := make([]MachineInspection, 0, len(infos))
	for _, i := range infos {
		v, e := s.inspectionView(i), s.environmentTrustView(i)
		mi := MachineInspection{Machine: i.Machine, State: string(v.State), Reason: v.Reason, Fingerprint: v.Fingerprint, Coverage: v.Coverage}
		if e != nil {
			mi.EnvironmentState, mi.EnvironmentReason, mi.EnvironmentFingerprint = string(e.State), e.Reason, e.Fingerprint
			if len(mi.Coverage) == 0 {
				mi.Coverage = e.Coverage // the report covers both CAs: it is on whichever the agent was last asked about
			}
		}
		out = append(out, mi)
	}
	return out
}

// CA is GET .../egress/ca: the environment's inspection CA certificate (never its key), which is a root of its certificate manager's authority. One is
// made by the plugin when it first answers and the environment has none; with no plugin running there is only what was last seen.
func (s *Service) CA(env string) provapi.EgressCA {
	// The machines have the inspection CA while a rule inspects.
	need := s.policy.envInspects(env)
	st := s.authStatus(env)
	if !st.Ready() {
		s.rootMu.Lock()
		cur, ok := s.roots[env]
		s.rootMu.Unlock()
		if ok && st.Enabled {
			return inspectionCAView(cur.ca, need)
		}
		return provapi.EgressCA{InUse: need && st.Enabled}
	}
	ctx, cancel := context.WithTimeout(context.Background(), leafAskTimeout)
	defer cancel()
	ri, err := s.rootOf(ctx, env, need)
	if err != nil || ri.insp.fp == "" {
		return provapi.EgressCA{InUse: need}
	}
	return inspectionCAView(ri.ca, need)
}

func inspectionCAView(a provapi.CertAuthority, inUse bool) provapi.EgressCA {
	r := a.Inspection
	if !a.Present || r == nil {
		return provapi.EgressCA{InUse: inUse}
	}
	nb, na := r.NotBefore, r.NotAfter
	return provapi.EgressCA{Present: true, InUse: inUse, Fingerprint: r.Fingerprint, Subject: r.Subject, NotBefore: &nb, NotAfter: &na, Certificate: r.Certificate}
}

// RotateCA makes the environment's inspection CA and issuer again (`wei egress ca rotate`); the machines that have the old root get the new one, and the
// old one is taken out.
func (s *Service) RotateCA(env, by string) (provapi.EgressCA, error) {
	a, err := s.RotateAuthority(env, provapi.CertCAInspection, by)
	if err != nil {
		return provapi.EgressCA{}, err
	}
	return inspectionCAView(a, s.policy.envInspects(env)), nil
}

// RotateAuthority makes one of the environment's two CAs (kind: provapi.CertCAEnvironment or CertCAInspection) and its issuer again. The machines that
// have the old root get the new one (replaced in place) and the daemon forgets the leaves it had of the old inspection CA. Rotating the environment CA
// revokes the machines' certificates for reissue (the plugin marks them; the agents make them again).
func (s *Service) RotateAuthority(env, kind, by string) (provapi.CertAuthority, error) {
	if !s.cfg().Enabled {
		return provapi.CertAuthority{}, errors.New("the feature is off")
	}
	if s.o.Authority == nil {
		return provapi.CertAuthority{}, ErrAuthorityOff
	}
	ctx, cancel := context.WithTimeout(context.Background(), leafAskTimeout)
	defer cancel()
	a, err := s.o.Authority.Rotate(ctx, env, kind, by)
	if err != nil {
		return provapi.CertAuthority{}, err
	}
	if kind == provapi.CertCAInspection {
		s.leaves.forget(env)
	}
	ri := rootInfoOf(a, s.now())
	s.setRoot(env, ri)
	fp := ri.of(kind).fp
	if len(fp) > 12 {
		fp = fp[:12]
	}
	s.audit.Change(env, "rotate_ca", "", "", by, provapi.OutcomeOK, fmt.Sprintf("%s was made again (%s)", caWhat(kind), fp))
	s.rulesChanged()
	return a, nil
}

// AuthorityOf is the state of the environment's certificate manager for the API: absent (nil) when no rule of the environment inspects.
func (s *Service) AuthorityOf(env string) *provapi.EgressAuthority {
	if !s.policy.envInspects(env) {
		return nil
	}
	st := s.authStatus(env)
	return &provapi.EgressAuthority{Environment: provapi.Name(env), Ready: st.Ready(), State: st.State, Reason: authorityWhy(st), ServingCached: !st.Ready() && s.outageServes(env, st)}
}

// InspectUnavailable says why a rule that inspects can't be made in the environment, or "" when it can: the certificate manager is not turned
// on. (A plugin that is turned on and not running yet is not a reason: the rule is the person's wish, and inspection is refused while it
// does not run.)
func (s *Service) InspectUnavailable(env string) string {
	if st := s.authStatus(env); !st.Enabled {
		return authorityWhy(st)
	}
	return ""
}

// InspectionSettings is what the environment's inspected connections do while its certificate manager is not running.
func (s *Service) InspectionSettings(env string) provapi.EgressInspectionSettings {
	return provapi.EgressInspectionSettings{ServeCachedLeaves: !s.policy.StrictInspection(env)}
}

// SetInspectionSettings is a person's choice to serve cached leaves while the certificate manager is not running (the default), or to refuse every
// inspected connection then. Choosing strict drops nothing: the cache is still used while the plugin runs.
func (s *Service) SetInspectionSettings(env string, serve bool, by string) (provapi.EgressInspectionSettings, error) {
	changed, err := s.policy.SetStrictInspection(env, !serve)
	if err != nil {
		return s.InspectionSettings(env), err
	}
	if changed {
		detail := "while the certificate manager is not running, inspected connections are refused, the ones whose certificate the daemon holds included"
		if serve {
			detail = "while the certificate manager is not running, inspected connections to names whose certificate the daemon holds, still valid, are carried"
		}
		s.audit.Change(env, "inspection_cache", "", "", by, provapi.OutcomeOK, detail)
		s.noteAuthorities()
		s.notify()
	}
	return s.InspectionSettings(env), nil
}

// Authorities lists the environments where a rule inspects and the certificate manager is not running.
func (s *Service) Authorities() []provapi.EgressAuthority {
	out := []provapi.EgressAuthority{}
	for _, env := range s.policy.inspectingEnvs() {
		if st := s.authStatus(env); !st.Ready() {
			out = append(out, provapi.EgressAuthority{Environment: provapi.Name(env), Ready: false, State: st.State, Reason: authorityWhy(st), ServingCached: s.outageServes(env, st)})
		}
	}
	return out
}

func (p *Policy) envInspects(env string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.rules {
		if r.Env == env && r.Inspect && r.Action == Allow {
			return true
		}
	}
	return false
}

// inspectingEnvs lists the environments with a rule that inspects.
func (p *Policy) inspectingEnvs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, r := range p.rules {
		if r.Inspect && r.Action == Allow && !seen[r.Env] {
			seen[r.Env] = true
			out = append(out, r.Env)
		}
	}
	sort.Strings(out)
	return out
}

// envsOf lists the environments of the machines, each once.
func envsOf(infos []MachineInfo) []string {
	var out []string
	seen := map[string]bool{}
	for _, i := range infos {
		if !seen[i.Env] {
			seen[i.Env] = true
			out = append(out, i.Env)
		}
	}
	return out
}

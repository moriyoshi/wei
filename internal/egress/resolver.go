package egress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/certauth"
	mach "github.com/moriyoshi/wei/internal/machine"
)

// The machines' resolvers (api/resolver.go in the agent, .agents/docs/design/agent-resolver.md, phase 1). The daemon computes, for each running
// machine of each environment, the records of the machines it can reach, and pushes them to the machine's agent, which answers the zone from them
// on the machine's loopback. Everything in a record is the daemon's own knowledge (the instance's Incus configuration and state, the grants of
// the certificates plugin); nothing a guest said enters one.
//
// Every isolated machine is given a resolver, the transparent way out's too (phase 2): its resolv.conf points at its agent, which answers the zone
// itself and sends every other name to the host over the resolver's control session (resolve.go), where it is judged exactly as the gateway's DNS
// judges it. The gateway's DNS still runs, now unused (phase 3 removes it).

// ResolverMachine is a machine as the resolver loop needs to know it.
type ResolverMachine struct {
	Env, Machine string
	// ID is what the machine is apart from its name.
	ID      string
	Running bool
	// Isolation and Via are what the machine was made with (isolation none: not isolated).
	Isolation provapi.Isolation
	Via       provapi.EgressVia
	Hostname  string
	// Address is where the machine's peers reach it ("" when it has none: `alone`, or not up yet).
	Address string
}

// ResolverHost is what the resolver loop needs of the engine. A Host that is not one gives the machines no resolver.
type ResolverHost interface {
	ResolverMachines(ctx context.Context) ([]ResolverMachine, error)
	// ResolverSet sets the resolver up in a running machine (idempotent). host.ErrAgentTooOld and host.ErrResolverUnsupported are the answers of a
	// machine that can't.
	ResolverSet(ctx context.Context, env, machine string, cfg api.ResolverConfig) (*api.ResolverStatus, error)
	ResolverStatus(ctx context.Context, env, machine string) (*api.ResolverStatus, error)
	ResolverRemove(ctx context.Context, env, machine string) error
}

// A ResolverHost that is also a ResolverAttacher (resolve.go) has the machines' control sessions kept open.

const (
	resolverEvery   = time.Second      // how often the machines are looked at (a list read from the engine's own view)
	resolverRefresh = 15 * time.Second // how often a machine's resolver is asked how it is, while it is not well (state other than ok)
	// A machine whose resolver is well is asked this many times less often. Each question is a command run in the machine through Incus (a
	// request, four websockets and a read of the instance with its disk usage), and 20 idle machines asked every
	// 15 s cost incusd 5% of a processor (found by idle_metrics_sampler on a real Incus). A change is not waited for: a new configuration is pushed at once, and the agent
	// puts back what it finds displaced by itself (every 30 s).
	resolverQuietFactor = 4
	resolverWorkers     = 8 // calls to agents at once
)

// resolverEntry is what the service knows of one machine's resolver.
type resolverEntry struct {
	id      string
	hash    string // of the configuration that was set last, without its generation
	gen     uint64
	state   string
	reason  string
	status  *api.ResolverStatus
	checked time.Time
	nextTry time.Time
	backoff time.Duration
	busy    bool
	via     provapi.EgressVia
	// ctl is the machine's control session: the loop that keeps it, and what it knows.
	ctl       context.CancelFunc
	ctlUp     bool
	ctlReason string
	// displaced is the agent's count of displacements that the audit log has been told of (phase 4).
	displaced uint64
}

// wantResolver says in which mode a machine is given a resolver: an isolated machine's resolver answers every name (mode all), and one that is not
// isolated has the zone only.
func wantResolver(m ResolverMachine) (mode string, ok bool) {
	if m.Isolation == "" || m.Isolation == provapi.IsolationNone {
		return api.ResolverModeZone, true
	}
	return api.ResolverModeAll, true
}

// reaches says whether the asking machine can reach another, and so is given its name: `peers` machines reach each other over the environment's
// isolated network; machines that are not isolated reach each other over what Incus gave them; an `alone` machine reaches nobody.
func reaches(self, other ResolverMachine) bool {
	if !other.Running || other.Address == "" {
		return false
	}
	if _, err := api.CheckResolverAddr(other.Address); err != nil {
		return false
	}
	switch {
	case self.Isolation == provapi.IsolationPeers:
		return other.Isolation == provapi.IsolationPeers
	case self.Isolation == "" || self.Isolation == provapi.IsolationNone:
		return other.Isolation == "" || other.Isolation == provapi.IsolationNone
	}
	return false
}

// ResolverConfigFor is the configuration of one machine's resolver: the records of every machine it reaches, and the names the environment's
// certificate grants give them. all is every machine of the environment. A name asked for a machine that exists but is not reachable is a name that
// does not exist: the asker learns nothing of the other networks.
func ResolverConfigFor(env string, self ResolverMachine, all []ResolverMachine, grants []provapi.CertGrant) api.ResolverConfig {
	zone := mach.Zone(env)
	mode, _ := wantResolver(self)
	cfg := api.ResolverConfig{Listen: api.ResolverListenDefault, Mode: mode, Zone: zone}
	if mode == api.ResolverModeAll {
		cfg.Search = true
		switch self.Via {
		case provapi.EgressProxy:
			cfg.Outward = api.ResolverOutwardProxy
		case provapi.EgressTransparent:
			cfg.Outward = api.ResolverOutwardTransparent
		default:
			cfg.Outward = api.ResolverOutwardNone
		}
	}
	var reach []ResolverMachine
	for _, m := range all {
		if m.Env == env && reaches(self, m) {
			reach = append(reach, m)
		}
	}
	byName := map[string]ResolverRecordSet{}
	taken := map[string]bool{}
	// A grant's names first: they win over a machine's own label, as they did in the host's DNS.
	for _, g := range grants {
		var target *ResolverMachine
		for i := range reach {
			if reach[i].Machine == string(g.Machine) {
				target = &reach[i]
			}
		}
		if target == nil {
			continue
		}
		for _, n := range g.Names {
			if api.ValidResolverName(n) != nil || !strings.HasSuffix(n, "."+zone) || taken[n] {
				continue
			}
			taken[n] = true
			byName[n] = ResolverRecordSet{rec: api.ResolverRecord{Name: n, Addrs: []string{target.Address}}}
		}
	}
	for _, m := range reach {
		label := certauth.MachineLabel(m.Machine)
		if label == "" {
			continue // a machine whose name is not a DNS label owns no name; it has the names of its grant
		}
		hosts := []string{}
		for _, h := range []string{m.Machine, m.Hostname} {
			if h != "" && api.ValidHostname(h) == nil && !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		own := label + "." + zone
		if !taken[own] {
			taken[own] = true
			byName[own] = ResolverRecordSet{rec: api.ResolverRecord{Name: own, Subtree: true, Addrs: []string{m.Address}, Hosts: hosts}}
		}
		// The host name too, when it differs: `<hostname>.<zone>` is the machine's.
		if hl := certauth.MachineLabel(m.Hostname); hl != "" && hl != label {
			if hn := hl + "." + zone; !taken[hn] {
				taken[hn] = true
				byName[hn] = ResolverRecordSet{rec: api.ResolverRecord{Name: hn, Subtree: true, Addrs: []string{m.Address}}}
			}
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if len(cfg.Records) == api.MaxResolverRecords {
			break
		}
		cfg.Records = append(cfg.Records, byName[n].rec)
	}
	return cfg
}

// ResolverRecordSet is a record on its way into a configuration (it keeps room for what a record may later carry).
type ResolverRecordSet struct{ rec api.ResolverRecord }

// resolverHash is what says that a configuration is the same one: the configuration without its generation.
func resolverHash(cfg api.ResolverConfig) string {
	cfg.Generation = 0
	b, _ := json.Marshal(cfg)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// ---- the loop ----

func (s *Service) runResolvers(ctx context.Context) {
	every := s.o.ResolverEvery
	if every <= 0 {
		every = resolverEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	sem := make(chan struct{}, resolverWorkers)
	for {
		s.resolverTick(ctx, sem)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// resolverTick looks at every machine once and starts the calls that are due.
func (s *Service) resolverTick(ctx context.Context, sem chan struct{}) {
	rh, ok := s.o.Host.(ResolverHost)
	if !ok {
		return
	}
	ms, err := rh.ResolverMachines(ctx)
	if err != nil {
		return // the engine is not ready; the next look tries again
	}
	byEnv := map[string][]ResolverMachine{}
	for _, m := range ms {
		byEnv[m.Env] = append(byEnv[m.Env], m)
	}
	now := s.now()
	refresh := s.o.ResolverRefresh
	if refresh <= 0 {
		refresh = resolverRefresh
	}
	grants := map[string][]provapi.CertGrant{}
	seen := map[string]bool{}
	type job struct {
		m       ResolverMachine
		cfg     api.ResolverConfig
		hash    string
		set     bool // set the configuration (otherwise ask how it is)
		entry   *resolverEntry
		mode    string
		prevGen uint64
	}
	var jobs []job
	for _, m := range ms {
		k := mkey(m.Env, m.Machine)
		seen[k] = true
		s.rmu.Lock()
		e := s.res[k]
		if e == nil || e.id != m.ID {
			if e != nil && e.ctl != nil {
				e.ctl() // another machine under the same name: nothing of the old one carries over
			}
			e = &resolverEntry{id: m.ID}
			if s.res == nil {
				s.res = map[string]*resolverEntry{}
			}
			s.res[k] = e
		}
		e.via = m.Via
		mode, _ := wantResolver(m)
		if !m.Running {
			if e.ctl != nil {
				e.ctl()
				e.ctl, e.ctlUp, e.ctlReason = nil, false, ""
			}
			e.hash, e.status, e.state, e.reason = "", nil, provapi.ResolverStopped, ""
			s.rmu.Unlock()
			continue
		}
		s.controlLocked(ctx, m, e, mode)
		if e.busy || now.Before(e.nextTry) {
			s.rmu.Unlock()
			continue
		}
		prevHash, prevGen := e.hash, e.gen
		s.rmu.Unlock()

		g, ok := grants[m.Env]
		if !ok {
			g = s.grantsOf(ctx, m.Env)
			grants[m.Env] = g
		}
		cfg := ResolverConfigFor(m.Env, m, byEnv[m.Env], g)
		if cfg.Mode == api.ResolverModeAll {
			cfg.Hold = s.cfg().HoldSeconds
		}
		h := resolverHash(cfg)
		s.rmu.Lock()
		if e.busy {
			s.rmu.Unlock()
			continue
		}
		switch {
		case h != prevHash:
			// A change: the generation is the SOA's serial, and only grows (a restart of the daemon starts it from the clock).
			gen := max(prevGen+1, uint64(now.Unix()))
			cfg.Generation = gen
			e.busy = true
			s.rmu.Unlock()
			jobs = append(jobs, job{m: m, cfg: cfg, hash: h, set: true, entry: e, mode: mode, prevGen: prevGen})
		case now.Sub(e.checked) >= refreshOf(e.state, refresh):
			e.busy = true
			s.rmu.Unlock()
			jobs = append(jobs, job{m: m, entry: e, mode: mode})
		default:
			s.rmu.Unlock()
		}
	}
	// What the engine no longer lists is gone.
	s.rmu.Lock()
	for k, e := range s.res {
		if !seen[k] {
			if e.ctl != nil {
				e.ctl()
			}
			delete(s.res, k)
		}
	}
	s.rmu.Unlock()
	for _, j := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			s.rmu.Lock()
			j.entry.busy = false
			s.rmu.Unlock()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-sem }()
			s.resolverCall(ctx, rh, j.m, j.entry, j.set, j.cfg, j.hash)
		}()
	}
	if len(jobs) > 0 {
		s.notify()
	}
}

// refreshOf is how long a resolver is left alone before it is asked how it is: the interval while it has a problem, and longer while it is well.
func refreshOf(state string, refresh time.Duration) time.Duration {
	if state == provapi.ResolverOK {
		return refresh * resolverQuietFactor
	}
	return refresh
}

// controlLocked starts or stops the loop that keeps a machine's control session (resolve.go): a machine whose resolver answers every name has one,
// once its configuration was set (the agent refuses the session before). Called with s.rmu held.
func (s *Service) controlLocked(ctx context.Context, m ResolverMachine, e *resolverEntry, mode string) {
	ra, ok := s.o.Host.(ResolverAttacher)
	if !ok || mode != api.ResolverModeAll {
		if e.ctl != nil {
			e.ctl()
			e.ctl, e.ctlUp, e.ctlReason = nil, false, ""
		}
		return
	}
	if e.ctl != nil || e.hash == "" {
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	e.ctl = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runResolverControl(cctx, ra, m.Env, m.Machine, e)
	}()
}

// runResolverControl keeps the machine's control session attached while the machine runs: the agent opens a stream for every question about a name
// outside the zone, and ServeResolver answers them.
func (s *Service) runResolverControl(ctx context.Context, ra ResolverAttacher, env, machine string, e *resolverEntry) {
	backoff := time.Second
	set := func(up bool, why string) {
		s.rmu.Lock()
		changed := e.ctlUp != up || e.ctlReason != why
		e.ctlUp, e.ctlReason = up, why
		s.rmu.Unlock()
		if changed {
			s.notify()
		}
	}
	for ctx.Err() == nil {
		actx, cancel := context.WithTimeout(ctx, 60*time.Second)
		sess, err := ra.ResolverAttach(actx, env, machine)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			wait := backoff
			switch {
			case errors.Is(err, host.ErrAgentTooOld):
				set(false, "the agent in the machine has no control session for the resolver; `wei up` updates it. Names outside the zone get SERVFAIL meanwhile")
				wait = 30 * time.Second
			case errors.Is(err, host.ErrResolverUnsupported):
				set(false, "this machine can't have the resolver's control session ("+briefErr(err)+")")
				wait = 60 * time.Second
			default:
				set(false, "the host is not attached to the machine's resolver yet: "+briefErr(err))
				backoff = min(backoff*2, 15*time.Second)
			}
			if !sleep(ctx, wait) {
				return
			}
			continue
		}
		backoff = time.Second
		set(true, "")
		s.audit.Note(Entry{Kind: LogAttach, Env: env, Machine: machine, Proto: "dns", Detail: "the resolver's control session is attached"})
		sctx, scancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-sess.Done():
			case <-sctx.Done():
			}
			_ = sess.Close()
		}()
		s.ServeResolver(sctx, env, machine, sess)
		scancel()
		_ = sess.Close()
		if ctx.Err() != nil {
			return
		}
		set(false, "the host lost the machine's resolver session; attaching again. Names outside the zone get SERVFAIL meanwhile")
		if !sleep(ctx, time.Second) {
			return
		}
	}
}

// resolverCall sets a machine's resolver, or asks how it is, and records the answer.
func (s *Service) resolverCall(ctx context.Context, rh ResolverHost, m ResolverMachine, e *resolverEntry, set bool, cfg api.ResolverConfig, hash string) {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var st *api.ResolverStatus
	var err error
	switch {
	case set:
		st, err = rh.ResolverSet(cctx, m.Env, m.Machine, cfg)
	default:
		st, err = rh.ResolverStatus(cctx, m.Env, m.Machine)
		if err == nil && (st.State == api.ResolverStateOff || st.Generation != e.gen) {
			// The agent lost it (an older agent that was put back, a state directory that was emptied): set it again at the next look.
			s.rmu.Lock()
			e.hash = ""
			s.rmu.Unlock()
		}
	}
	now := s.now()
	s.rmu.Lock()
	e.busy = false
	if ctx.Err() != nil {
		s.rmu.Unlock()
		return
	}
	if err != nil {
		var state, why string
		wait := e.backoff
		switch {
		case errors.Is(err, host.ErrAgentTooOld):
			state, why, wait = provapi.ResolverUnsupported, "the agent in the machine is too old for the resolver (resolver/1); `wei up` updates it. Meanwhile the machine's names come from the hosts block of its network configuration, if its agent has one", 30*time.Second
		case errors.Is(err, host.ErrResolverUnsupported):
			state, why, wait = provapi.ResolverUnsupported, "this machine can't have the resolver ("+briefErr(err)+")", 60*time.Second
		default:
			state, why = provapi.ResolverPending, "the agent of the machine can't be reached yet: "+briefErr(err)
			if wait == 0 {
				wait = time.Second
			}
		}
		e.state, e.reason, e.backoff, e.nextTry = state, why, min(wait*2, 30*time.Second), now.Add(wait)
		if state == provapi.ResolverUnsupported {
			e.backoff = wait
		}
		s.rmu.Unlock()
		s.notify()
		return
	}
	e.backoff, e.nextTry, e.checked = 0, time.Time{}, now
	if set {
		e.hash, e.gen = hash, cfg.Generation
	}
	e.status = st
	e.state, e.reason = resolverStateOf(st)
	var displaced uint64
	if d := st.Counters.Displaced; d > e.displaced {
		displaced = d - e.displaced
	}
	e.displaced = st.Counters.Displaced // an agent that was restarted counts from zero again
	s.rmu.Unlock()
	if displaced > 0 {
		// Something in the machine rewrites the files that point its resolution at the agent (a network manager, a DHCP client, cloud-init): the
		// agent wrote them again, and a person who reads the log hears of it.
		warn := ""
		if len(st.Warnings) > 0 {
			warn = ": " + cleanLog(st.Warnings[len(st.Warnings)-1], 300)
		}
		s.audit.Note(Entry{Kind: LogAttach, Env: m.Env, Machine: m.Machine, Proto: "dns",
			Detail: fmt.Sprintf("something in the machine changed a file of the resolver's pointing and the agent wrote it again (%d time(s) since last looked at%s)", displaced, warn)})
	}
	s.notify()
}

// resolverStateOf is the state and the reason the host shows for what the agent reports.
func resolverStateOf(st *api.ResolverStatus) (state, reason string) {
	switch st.State {
	case api.ResolverStateOK:
		return provapi.ResolverOK, ""
	case api.ResolverStateFallback:
		reason = "the machine's resolution can't be pointed at the resolver, so its names are lines of /etc/hosts (no aliases or subdomains)"
		for _, c := range st.Coverage {
			if c.State == api.CoverageNot && !strings.HasPrefix(c.Target, "Programs with") && !strings.HasPrefix(c.Target, "Containers") && c.Detail != "" {
				reason += ": " + cleanLog(c.Detail, 240)
				break
			}
		}
		return provapi.ResolverFallback, reason
	case api.ResolverStateDown:
		return provapi.ResolverDown, cleanLog(st.Problem, 240)
	}
	return provapi.ResolverOff, ""
}

// resolverView is the machine's resolver as the API says it (nil: the service has nothing on it).
func (s *Service) resolverView(env, machine string) *provapi.EgressResolver {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	e := s.res[mkey(env, machine)]
	if e == nil {
		return nil
	}
	out := &provapi.EgressResolver{State: e.state, Reason: e.reason}
	if out.State == "" {
		out.State = provapi.ResolverPending
		out.Reason = "not set up yet"
	}
	// An isolated machine's names outside the zone are the host's: the resolver is only `away` while the host is not attached to it.
	if (out.State == provapi.ResolverOK || out.State == provapi.ResolverFallback) && e.ctl != nil && !e.ctlUp {
		out.State, out.Reason = provapi.ResolverAway, e.ctlReason
		if out.Reason == "" {
			out.Reason = "the host is not attached to the machine's resolver yet. Names outside the zone get SERVFAIL until it is"
		}
	}
	if st := e.status; st != nil && out.State != provapi.ResolverStopped && out.State != provapi.ResolverOff && out.State != provapi.ResolverUnsupported {
		out.Mode, out.Listen, out.Pointed, out.Verified = st.Mode, cleanLog(st.Listen, 80), cleanLog(st.Pointed, 40), st.Verified
		out.Generation, out.Records, out.RecordsAgeSeconds = st.Generation, st.Records, st.RecordsAgeSeconds
		for _, c := range st.Coverage {
			if len(out.Coverage) == api.MaxResolverCoverage {
				break
			}
			switch c.State {
			case api.CoverageCovered, api.CoverageNot, api.CoverageUnknown:
			default:
				c.State = api.CoverageUnknown
			}
			out.Coverage = append(out.Coverage, provapi.EgressCoverage{Target: cleanLog(c.Target, 100), State: c.State, Detail: cleanLog(c.Detail, 300)})
		}
		for _, w := range st.Warnings {
			if len(out.Warnings) == 8 {
				break
			}
			out.Warnings = append(out.Warnings, cleanLog(w, 300))
		}
		out.Counters = &provapi.EgressResolverCounters{ZoneAnswered: st.Counters.ZoneAnswered, Outward: st.Counters.Outward, DroppedRate: st.Counters.DroppedRate,
			Malformed: st.Counters.Malformed, RefusedType: st.Counters.RefusedType, ForeignSource: st.Counters.ForeignSource,
			Forwarded: st.Counters.Forwarded, Coalesced: st.Counters.Coalesced, DaemonAway: st.Counters.DaemonAway, Held: st.Counters.Held,
			PTRAnswered: st.Counters.PTRAnswered, Displaced: st.Counters.Displaced}
	}
	return out
}

// resolverOnly is the view of a machine that has a resolver and is not isolated (so the service has no egress record of it, only the trust of the environment CA in it).
func (s *Service) resolverOnly(env, name string) (provapi.EgressMachine, bool) {
	rv := s.resolverView(env, name)
	if rv == nil {
		return provapi.EgressMachine{}, false
	}
	out := provapi.EgressMachine{Environment: provapi.Name(env), Machine: provapi.Name(name), Isolation: provapi.IsolationNone, Via: provapi.EgressNone, State: "off",
		Lookups: []provapi.EgressLookup{}, Resolver: rv}
	s.mu.Lock()
	pm := s.plain[mkey(env, name)]
	s.mu.Unlock()
	if pm != nil {
		pm.mu.Lock()
		i := pm.info
		pm.mu.Unlock()
		out.EnvironmentTrust = s.environmentTrustView(i)
	}
	return out, true
}

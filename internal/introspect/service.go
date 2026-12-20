package introspect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/relay"
	"github.com/moriyoshi/wei/internal/service"
)

// Spec policies: what the daemon does with a Vagrantfile's requests.
const (
	SpecPropose = "propose"
	SpecHonor   = "honor"
	SpecIgnore  = "ignore"
)

// Config is the daemon's configuration of the feature (introspection: in config.yaml).
type Config struct {
	// Enabled is the switch of the feature (default true in the daemon's configuration; machines still opt in one by one).
	Enabled bool
	// SpecPolicy is propose (default), honor or ignore.
	SpecPolicy string
	// AllowTools and MaxScope cap what any grant can be.
	AllowTools []string
	MaxScope   catalog.Scope
	// LogEntries is how many calls the audit keeps in memory (default 2000).
	LogEntries int
	Limits     Limits
}

// Options configure a Service.
type Options struct {
	// Dir is the daemon's state directory: introspection.json is kept there. Empty: nothing is kept.
	Dir    string
	Config Config
	// Engine is the engine of the machines; nil: the service answers about grants and attaches nothing.
	Engine engine.Introspecter
	// Providers are the sources of tools (the host's MCP server, later plugins).
	Providers []Provider
	Version   string
	Log       *slog.Logger
	Now       func() time.Time
	// ReconcileEvery is how often machines are looked at again (default 3 s); Mux tunes the control sessions (tests).
	ReconcileEvery time.Duration
	Mux            mux.Config
}

// Errors of the service.
var (
	// ErrOff: the daemon's feature is switched off.
	ErrOff = errors.New("introspection is switched off in the daemon (introspection.enabled: false)")
	// ErrNoMachine: no such machine.
	ErrNoMachine = errors.New("no such machine")
	// ErrNoProposal: no such proposal.
	ErrNoProposal = errors.New("no such proposal")
)

// CapError is a grant that the daemon's configuration does not allow.
type CapError struct{ Why string }

func (e *CapError) Error() string { return e.Why }

// FieldError is a request that is wrong in one field, named by its JSON pointer.
type FieldError struct {
	Pointer, Reason string
	// Never is set when the tool is one that can never be granted.
	Never bool
}

func (e *FieldError) Error() string { return e.Pointer + ": " + e.Reason }

// GrantFieldError judges a grant and says which field is wrong, or returns nil.
func GrantFieldError(g api.IntrospectionGrant) *FieldError {
	if err := catalog.CheckName(g.Tool); err != nil {
		_, never := catalog.Never(g.Tool)
		return &FieldError{Pointer: "/tool", Reason: err.Error(), Never: never}
	}
	if !catalog.Scope(g.Scope).Valid() {
		return &FieldError{Pointer: "/scope", Reason: fmt.Sprintf("scope %q is not one of self, environment, machines", string(g.Scope))}
	}
	if err := g.Check(); err != nil {
		max, _ := catalog.MaxScope(g.Tool)
		if catalog.Scope(g.Scope).Rank() > max.Rank() {
			return &FieldError{Pointer: "/scope", Reason: err.Error()}
		}
		return &FieldError{Pointer: "/machines", Reason: err.Error()}
	}
	return nil
}

// machineState is what the service holds of one machine.
type machineState struct {
	id   Ident
	m    engine.IntrospectMachine
	gate *Gate
	// relay takes the connections of the machine's MCP endpoint (the generic relay, internal/relay).
	relay *relay.Server

	// run is the attachment (nil: none wanted or none yet).
	run      *runner
	state    string // waiting, connected, unsupported, error
	reason   string
	socket   string
	counters api.IntrospectionCounters
}

type runner struct {
	instance string
	cancel   context.CancelFunc
	done     chan struct{}
}

// Service is the daemon's side of the machines' MCP endpoints.
type Service struct {
	o   Options
	log *slog.Logger
	gw  *Gateway
	aud *ring
	now func() time.Time

	mu       sync.Mutex
	recs     map[string]record
	machines map[string]*machineState
	snapAt   time.Time
	subs     map[chan struct{}]struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	closed   bool
}

func key(env, machine string) string { return env + "/" + machine }

// New makes a service. It attaches nothing until Start.
func New(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ReconcileEvery <= 0 {
		o.ReconcileEvery = 3 * time.Second
	}
	if o.Config.SpecPolicy == "" {
		o.Config.SpecPolicy = SpecPropose
	}
	recs, err := loadRecords(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("introspection: %s: %w", storeFile, err)
	}
	s := &Service{o: o, log: o.Log, aud: newRing(o.Config.LogEntries), now: o.Now, recs: recs, machines: map[string]*machineState{}, subs: map[chan struct{}]struct{}{}}
	s.gw = &Gateway{Providers: o.Providers, Effective: s.effective, Limits: o.Config.Limits, Audit: s.audit, Version: o.Version, Log: o.Log, Now: o.Now}
	return s, nil
}

// Gateway is the gateway the service answers connections with (tests use it directly).
func (s *Service) Gateway() *Gateway { return s.gw }

func (s *Service) caps() Caps {
	return Caps{AllowTools: s.o.Config.AllowTools, MaxScope: s.o.Config.MaxScope}
}

// audit records a request: in the ring, in the machine's counters and in the daemon's log.
func (s *Service) audit(e api.IntrospectionLogEntry) {
	s.aud.add(e)
	s.mu.Lock()
	if ms := s.machines[key(e.Environment, e.Machine)]; ms != nil {
		if e.Method == "tools/call" {
			ms.counters.Calls++
			ms.counters.LastAt = e.Time
		}
		switch e.Result {
		case "refused", "limited", "invalid", "too_large":
			ms.counters.Refused++
		case "error", "timeout":
			ms.counters.Errors++
		}
	}
	s.mu.Unlock()
	lvl := slog.LevelInfo
	if e.Method != "tools/call" {
		lvl = slog.LevelDebug
	}
	s.log.Log(context.Background(), lvl, "introspection", "environment", e.Environment, "machine", e.Machine, "method", e.Method, "tool", e.Tool,
		"scope", e.Scope, "result", e.Result, "detail", e.Detail, "ms", e.Ms, "in_bytes", e.InBytes, "out_bytes", e.OutBytes)
}

// ---- grants in force ----

// specRequests are the requests of the machine's Vagrantfile.
func (s *Service) specRequests(m engine.IntrospectMachine) []api.IntrospectionGrant {
	if m.Spec == nil || s.o.Config.SpecPolicy == SpecIgnore {
		return nil
	}
	return m.Spec.Requests
}

// grantsFor are the grants in force for a machine: a person's, and under honor the Vagrantfile's that nobody revoked.
func (s *Service) grantsLocked(env, machine string) []api.IntrospectionGrant {
	if !s.o.Config.Enabled {
		return nil
	}
	rec := s.recs[key(env, machine)]
	var out []api.IntrospectionGrant
	for _, g := range rec.Grants {
		out = append(out, g.IntrospectionGrant)
	}
	if s.o.Config.SpecPolicy == SpecHonor {
		if ms := s.machines[key(env, machine)]; ms != nil {
			for _, g := range s.specRequests(ms.m) {
				if !slices.Contains(rec.Denied, g.Key()) {
					out = append(out, g)
				}
			}
		}
	}
	return out
}

func (s *Service) effective(id Ident) Effective {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Resolve(id, s.grantsLocked(id.Env, id.Machine), s.caps())
}

// ---- keeping machines in view ----

// refresh reads the machines from the engine (at most every second unless force).
func (s *Service) refresh(ctx context.Context, force bool) error {
	s.mu.Lock()
	if !force && s.now().Sub(s.snapAt) < time.Second {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if s.o.Engine == nil {
		return nil
	}
	ms, err := s.o.Engine.IntrospectMachines(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapAt = s.now()
	seen := map[string]bool{}
	for _, m := range ms {
		k := key(m.Env, m.Machine)
		seen[k] = true
		st := s.machines[k]
		if st == nil {
			st = &machineState{id: Ident{m.Env, m.Machine}, gate: NewGate(s.o.Config.Limits, s.o.Now), state: "waiting"}
			st.relay = relay.NewServer(relay.Options{Name: agentapi.MCPRelay, Who: relay.Who{Env: m.Env, Machine: m.Machine}, Limits: relay.Limits{MaxConns: agentapi.MaxMCPConns},
				Serve: func(ctx context.Context, _ relay.Who, _ agentapi.RelayOpen, c relay.Conn) { s.serveConn(ctx, st, c) }})
			s.machines[k] = st
		}
		st.m = m
	}
	for k, st := range s.machines {
		if !seen[k] && st.run == nil {
			delete(s.machines, k)
		}
	}
	return nil
}

// endpointLocked says whether the machine's endpoint is wanted, and whose word that is.
func (s *Service) endpointLocked(m engine.IntrospectMachine) (on bool, origin string) {
	if rec, ok := s.recs[key(m.Env, m.Machine)]; ok && rec.Endpoint != nil {
		return *rec.Endpoint, "person"
	}
	if m.Spec != nil && (m.Spec.Endpoint != nil && *m.Spec.Endpoint || len(s.specRequests(m)) > 0) {
		if m.Spec.Endpoint != nil && !*m.Spec.Endpoint && len(s.specRequests(m)) == 0 {
			return false, "vagrantfile"
		}
		return true, "vagrantfile"
	}
	if m.Spec != nil && m.Spec.Endpoint != nil {
		return *m.Spec.Endpoint, "vagrantfile"
	}
	return false, "none"
}

// Start runs the loop that keeps the endpoints of the machines that want one attached.
func (s *Service) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(s.o.ReconcileEvery)
		defer t.Stop()
		for {
			s.Reconcile(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Close stops the loop and every attachment.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	cancel := s.cancel
	var runs []*runner
	for _, ms := range s.machines {
		if ms.run != nil {
			runs = append(runs, ms.run)
			ms.run = nil
		}
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, r := range runs {
		r.cancel()
	}
	for _, r := range runs {
		<-r.done
	}
	s.wg.Wait()
}

// Reconcile looks at the machines again: it attaches the endpoint of those that are running and want one, and lets go of the ones that
// stopped, were made again, or no longer want it.
func (s *Service) Reconcile(ctx context.Context) {
	if err := s.refresh(ctx, true); err != nil {
		if ctx.Err() == nil {
			s.log.Debug("introspection: the machines could not be listed", "error", err)
		}
		return
	}
	type stop struct {
		r        *runner
		detach   bool
		env, mch string
	}
	var stops []stop
	var starts []*machineState
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	for _, ms := range s.machines {
		on, _ := s.endpointLocked(ms.m)
		want := on && s.o.Config.Enabled && s.o.Engine != nil && ms.m.Running && ms.m.User != ""
		if ms.run != nil && (!want || ms.run.instance != ms.m.ID) {
			stops = append(stops, stop{ms.run, !on && ms.m.Running && ms.run.instance == ms.m.ID, ms.id.Env, ms.id.Machine})
			ms.run = nil
			ms.state, ms.reason, ms.socket = "waiting", "", ""
		}
		if want && ms.run == nil {
			starts = append(starts, ms)
		}
	}
	s.mu.Unlock()
	for _, st := range stops {
		st.r.cancel()
		<-st.r.done
		if st.detach {
			dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := s.o.Engine.RelayDetach(dctx, st.env, st.mch, agentapi.MCPRelay); err != nil {
				s.log.Debug("introspection: the endpoint could not be removed", "environment", st.env, "machine", st.mch, "error", err)
			}
			cancel()
		}
	}
	for _, ms := range starts {
		s.mu.Lock()
		if s.closed || ms.run != nil {
			s.mu.Unlock()
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		r := &runner{instance: ms.m.ID, cancel: cancel, done: make(chan struct{})}
		ms.run = r
		user := ms.m.User
		s.mu.Unlock()
		go func() {
			defer close(r.done)
			s.run(rctx, ms, user)
		}()
	}
}

func (s *Service) setState(ms *machineState, state, reason, socket string) {
	s.mu.Lock()
	ms.state, ms.reason, ms.socket = state, reason, socket
	s.mu.Unlock()
	s.notify()
}

// run keeps one machine attached until ctx ends.
func (s *Service) run(ctx context.Context, ms *machineState, user string) {
	delay := time.Second
	for ctx.Err() == nil {
		sess, err := s.o.Engine.RelayAttach(ctx, ms.id.Env, ms.id.Machine, agentapi.MCPRelay, ms.relay.Config(user, agentapi.MCPRelayProtocol))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			wait := delay
			switch {
			case errors.Is(err, host.ErrAgentTooOld):
				s.setState(ms, "unsupported", "the agent in the machine is older than the daemon and has no relay/1 (it is updated at the next `up`)", "")
				wait = 30 * time.Second
			case errors.Is(err, host.ErrRelayUnsupported):
				s.setState(ms, "unsupported", "this machine can't have an MCP endpoint ("+oneLine(err.Error(), 200)+")", "")
				wait = 60 * time.Second
			default:
				var ee *engine.Error
				if errors.As(err, &ee) {
					s.setState(ms, "waiting", oneLine(ee.Message, 200), "")
				} else {
					s.setState(ms, "error", oneLine(err.Error(), 200), "")
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			delay = min(delay*2, 30*time.Second)
			continue
		}
		delay = time.Second
		s.setState(ms, "connected", "", agentapi.DefaultMCPDir+"/"+agentapi.MCPSocketName)
		s.serveControl(ctx, ms, sess)
		_ = sess.Close()
		if ctx.Err() != nil {
			return
		}
		s.setState(ms, "waiting", "the machine's agent ended the connection", "")
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// serveControl takes the connections of the machine's endpoint until the session ends: the generic relay (internal/relay) reads and
// checks each opening and counts; what runs over the connection is the gateway's.
func (s *Service) serveControl(ctx context.Context, ms *machineState, sess *mux.Session) {
	ms.relay.Serve(ctx, sess)
}

// serveConn is one connection of the machine's AI agent. The machine is the one whose control session this is, whatever the connection
// says.
func (s *Service) serveConn(ctx context.Context, ms *machineState, c relay.Conn) {
	s.mu.Lock()
	gate := ms.gate
	s.mu.Unlock()
	s.gw.Serve(ctx, c, ms.id, gate)
}

// ---- what people see and decide ----

func (s *Service) check() error {
	if !s.o.Config.Enabled {
		return ErrOff
	}
	return nil
}

func (s *Service) machineLocked(env, name string) (*machineState, bool) {
	ms := s.machines[key(env, name)]
	return ms, ms != nil
}

func (s *Service) known(ctx context.Context, env, name string) error {
	s.mu.Lock()
	_, ok := s.machineLocked(env, name)
	s.mu.Unlock()
	if ok {
		return nil
	}
	if err := s.refresh(ctx, true); err != nil {
		return err
	}
	s.mu.Lock()
	_, ok = s.machineLocked(env, name)
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s/%s", ErrNoMachine, env, name)
	}
	return nil
}

func proposalID(g api.IntrospectionGrant) string {
	h := sha256.Sum256([]byte(g.Key()))
	return "ip_" + hex.EncodeToString(h[:6])
}

func names(ms []api.Name) []string {
	if len(ms) == 0 {
		return nil
	}
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = string(m)
	}
	return out
}

func toolsOf(name string) []string {
	var out []string
	for _, t := range catalog.Expand(name) {
		out = append(out, t.Name)
	}
	return out
}

// viewLocked is the machine as a person sees it.
func (s *Service) viewLocked(ms *machineState) api.IntrospectionMachine {
	env, name := ms.id.Env, ms.id.Machine
	rec := s.recs[key(env, name)]
	on, origin := s.endpointLocked(ms.m)
	ep := api.IntrospectionEndpoint{On: on, Origin: origin, State: "off"}
	switch {
	case !s.o.Config.Enabled:
		ep.State = "disabled"
		if on {
			ep.Reason = ErrOff.Error()
		}
	case on:
		ep.State, ep.Reason, ep.Socket = ms.state, ms.reason, ms.socket
		if ep.State == "" {
			ep.State = "waiting"
		}
		if ep.State == "waiting" && ep.Reason == "" && !ms.m.Running {
			ep.Reason = "the machine is not running"
		}
		if ep.State == "waiting" && ep.Reason == "" && ms.m.User == "" {
			ep.Reason = "the machine has not finished its setup"
		}
	}
	v := api.IntrospectionMachine{Environment: env, Machine: name, Endpoint: ep, Grants: []api.IntrospectionGrantEntry{}, Proposals: []api.IntrospectionProposal{}, Counters: ms.counters}
	caps := s.caps()
	entry := func(g api.IntrospectionGrant, origin, by string, at time.Time) api.IntrospectionGrantEntry {
		e := api.IntrospectionGrantEntry{Tool: g.Tool, Scope: g.Scope, Machines: names(g.Machines), Origin: origin, By: by, At: at, Tools: toolsOf(g.Tool)}
		if why := caps.Check(g); why != "" {
			e.Capped = why
		}
		return e
	}
	have := map[string]bool{}
	for _, g := range rec.Grants {
		v.Grants = append(v.Grants, entry(g.IntrospectionGrant, "person", g.By, g.At))
		have[g.Key()] = true
	}
	for _, g := range s.specRequests(ms.m) {
		k := g.Key()
		p := api.IntrospectionProposal{ID: proposalID(g), Tool: g.Tool, Scope: g.Scope, Machines: names(g.Machines), State: api.ProposalPending}
		switch {
		case GrantFieldError(g) != nil:
			p.State, p.Problem = api.ProposalInvalid, GrantFieldError(g).Reason
		case caps.Check(g) != "":
			p.State, p.Problem = api.ProposalCapped, caps.Check(g)
		case have[k]:
			p.State = api.ProposalAdopted
		case s.o.Config.SpecPolicy == SpecHonor:
			p.State, p.Problem = api.ProposalAdopted, "honored: the daemon takes the Vagrantfile's requests as grants (introspection.spec: honor)"
			if !slices.Contains(rec.Denied, k) {
				v.Grants = append(v.Grants, entry(g, "vagrantfile", "", time.Time{}))
			} else {
				p.State, p.Problem = api.ProposalDeclined, "revoked by a person"
			}
		case slices.Contains(rec.Declined, p.ID):
			p.State = api.ProposalDeclined
		}
		v.Proposals = append(v.Proposals, p)
	}
	if s.o.Config.SpecPolicy == SpecIgnore && ms.m.Spec != nil {
		for _, g := range ms.m.Spec.Requests {
			v.Proposals = append(v.Proposals, api.IntrospectionProposal{ID: proposalID(g), Tool: g.Tool, Scope: g.Scope, Machines: names(g.Machines), State: api.ProposalIgnored,
				Problem: "the daemon ignores the requests of Vagrantfiles (introspection.spec: ignore)"})
		}
	}
	return v
}

// Machine is one machine's introspection.
func (s *Service) Machine(ctx context.Context, env, name string) (api.IntrospectionMachine, error) {
	if err := s.known(ctx, env, name); err != nil {
		return api.IntrospectionMachine{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ms, _ := s.machineLocked(env, name)
	return s.viewLocked(ms), nil
}

// Overview is the table of what can be granted and every machine that has something to show.
func (s *Service) Overview(ctx context.Context) api.IntrospectionOverview {
	_ = s.refresh(ctx, false)
	o := api.IntrospectionOverview{Enabled: s.o.Config.Enabled, SpecPolicy: s.o.Config.SpecPolicy, AllowTools: s.o.Config.AllowTools,
		MaxScope: api.IntrospectionScope(s.o.Config.MaxScope), Groups: []api.IntrospectionGroup{}, NeverGrantable: []api.IntrospectionNever{}, Machines: []api.IntrospectionMachineSummary{}}
	for _, g := range catalog.Groups() {
		row := api.IntrospectionGroup{Name: g.Name, Description: g.Description, Acting: g.Acting, MaxScope: api.IntrospectionScope(g.MaxScope), Tools: []string{}}
		for _, t := range catalog.GroupTools(g.Name) {
			row.Tools = append(row.Tools, t.Name)
		}
		o.Groups = append(o.Groups, row)
	}
	for _, n := range catalog.NeverList() {
		o.NeverGrantable = append(o.NeverGrantable, api.IntrospectionNever{Match: n.Match, Prefix: n.Prefix, Reason: n.Reason})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for k := range s.machines {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := s.viewLocked(s.machines[k])
		pending := 0
		for _, p := range v.Proposals {
			if p.State == api.ProposalPending {
				pending++
			}
		}
		if v.Endpoint.On || len(v.Grants) > 0 || len(v.Proposals) > 0 {
			o.Machines = append(o.Machines, api.IntrospectionMachineSummary{Environment: v.Environment, Machine: v.Machine, Endpoint: v.Endpoint, Grants: len(v.Grants), Proposals: pending})
		}
	}
	return o
}

// Log is the audit, oldest first. env and machine narrow it ("" for all).
func (s *Service) Log(env, machine string, limit int) api.IntrospectionLog {
	es := s.aud.entries(func(e api.IntrospectionLogEntry) bool {
		return (env == "" || e.Environment == env) && (machine == "" || e.Machine == machine)
	}, limit)
	return api.IntrospectionLog{Entries: es}
}

func (s *Service) saveLocked() error {
	return saveRecords(s.o.Dir, s.recs)
}

// shrunk says whether a machine lost something it could do: a tool, or part of a tool's reach.
func shrunk(old, now Effective) bool {
	for t, r := range old {
		n, ok := now[t]
		if !ok {
			return true
		}
		if r.Environment && !n.Environment {
			return true
		}
		for m := range r.Machines {
			if !n.Allows(m) {
				return true
			}
		}
	}
	return false
}

// Grant gives the machine a tool or a group at a scope. It is a person's act: by says how (web, socket).
func (s *Service) Grant(ctx context.Context, env, name string, g api.IntrospectionGrant, by string) (api.IntrospectionMachine, error) {
	if err := s.check(); err != nil {
		return api.IntrospectionMachine{}, err
	}
	if err := s.known(ctx, env, name); err != nil {
		return api.IntrospectionMachine{}, err
	}
	if fe := GrantFieldError(g); fe != nil {
		return api.IntrospectionMachine{}, fe
	}
	if why := s.caps().Check(g); why != "" {
		return api.IntrospectionMachine{}, &CapError{Why: why}
	}
	// The machines named are the environment's own, and exist.
	s.mu.Lock()
	for i, m := range g.Machines {
		if _, ok := s.machines[key(env, string(m))]; !ok {
			s.mu.Unlock()
			return api.IntrospectionMachine{}, &FieldError{Pointer: fmt.Sprintf("/machines/%d", i), Reason: fmt.Sprintf("there is no machine %q in environment %q", string(m), env)}
		}
	}
	g.Machines = dedupNames(g.Machines)
	rec := s.recs[key(env, name)]
	for _, old := range rec.Grants {
		if old.Key() == g.Key() {
			ms, _ := s.machineLocked(env, name)
			v := s.viewLocked(ms)
			s.mu.Unlock()
			return v, nil
		}
	}
	rec.Grants = append(slices.Clone(rec.Grants), storedGrant{IntrospectionGrant: g, By: by, At: s.now().UTC()})
	s.recs[key(env, name)] = rec
	err := s.saveLocked()
	ms, _ := s.machineLocked(env, name)
	v := s.viewLocked(ms)
	s.mu.Unlock()
	s.log.Info("introspection: a grant", "environment", env, "machine", name, "tool", g.Tool, "scope", g.Scope, "machines", g.Machines, "by", by)
	s.notify()
	return v, err
}

func dedupNames(ms []api.Name) []api.Name {
	out := slices.Clone(ms)
	slices.Sort(out)
	return slices.Compact(out)
}

// Revoke takes grants away: every grant that names tool, or only the one at scope (not "": any). What the machine opened through its
// endpoint is closed when it lost something. Revoking what is not granted does nothing.
func (s *Service) Revoke(ctx context.Context, env, name, tool string, scope api.IntrospectionScope, by string) (api.IntrospectionMachine, error) {
	if err := s.known(ctx, env, name); err != nil {
		return api.IntrospectionMachine{}, err
	}
	id := Ident{env, name}
	old := s.effective(id)
	s.mu.Lock()
	rec := s.recs[key(env, name)]
	match := func(g api.IntrospectionGrant) bool { return g.Tool == tool && (scope == "" || g.Scope == scope) }
	var keep []storedGrant
	for _, g := range rec.Grants {
		if !match(g.IntrospectionGrant) {
			keep = append(keep, g)
		}
	}
	rec.Grants = keep
	if ms, ok := s.machineLocked(env, name); ok && s.o.Config.SpecPolicy == SpecHonor {
		for _, g := range s.specRequests(ms.m) {
			if match(g) && !slices.Contains(rec.Denied, g.Key()) {
				rec.Denied = append(slices.Clone(rec.Denied), g.Key())
			}
		}
	}
	s.recs[key(env, name)] = rec
	err := s.saveLocked()
	ms, _ := s.machineLocked(env, name)
	v := s.viewLocked(ms)
	s.mu.Unlock()
	s.log.Info("introspection: a revocation", "environment", env, "machine", name, "tool", tool, "scope", scope, "by", by)
	if shrunk(old, s.effective(id)) {
		s.gw.CloseOwner(id, "a grant of the machine's endpoint was revoked")
	}
	s.notify()
	return v, err
}

// Decide adopts or declines the Vagrantfile's proposals (one by id, or every pending one).
func (s *Service) Decide(ctx context.Context, env, name, decision, id, by string) (api.IntrospectionMachine, error) {
	if err := s.check(); err != nil {
		return api.IntrospectionMachine{}, err
	}
	v, err := s.Machine(ctx, env, name)
	if err != nil {
		return v, err
	}
	var pick []api.IntrospectionProposal
	for _, p := range v.Proposals {
		if id != "" && p.ID == id || id == "" && p.State == api.ProposalPending {
			pick = append(pick, p)
		}
	}
	if id != "" && len(pick) == 0 {
		return v, fmt.Errorf("%w: %s", ErrNoProposal, id)
	}
	for _, p := range pick {
		g := api.IntrospectionGrant{Tool: p.Tool, Scope: p.Scope}
		for _, m := range p.Machines {
			g.Machines = append(g.Machines, api.Name(m))
		}
		switch decision {
		case "adopt":
			if p.State == api.ProposalInvalid || p.State == api.ProposalCapped || p.State == api.ProposalIgnored {
				return v, &CapError{Why: fmt.Sprintf("%s can't be adopted: %s", p.ID, p.Problem)}
			}
			if p.State == api.ProposalAdopted {
				continue
			}
			if v, err = s.Grant(ctx, env, name, g, by); err != nil {
				return v, err
			}
		case "decline":
			s.mu.Lock()
			rec := s.recs[key(env, name)]
			if !slices.Contains(rec.Declined, p.ID) {
				rec.Declined = append(slices.Clone(rec.Declined), p.ID)
				s.recs[key(env, name)] = rec
				err = s.saveLocked()
			}
			s.mu.Unlock()
			if err != nil {
				return v, err
			}
		}
	}
	s.notify()
	return s.Machine(ctx, env, name)
}

// SetEndpoint is a person's say on the endpoint: on, off, or (nil) what the Vagrantfile says.
func (s *Service) SetEndpoint(ctx context.Context, env, name string, on *bool, by string) (api.IntrospectionMachine, error) {
	if err := s.check(); err != nil {
		return api.IntrospectionMachine{}, err
	}
	if err := s.known(ctx, env, name); err != nil {
		return api.IntrospectionMachine{}, err
	}
	s.mu.Lock()
	rec := s.recs[key(env, name)]
	rec.Endpoint = on
	s.recs[key(env, name)] = rec
	err := s.saveLocked()
	s.mu.Unlock()
	s.log.Info("introspection: the endpoint was set", "environment", env, "machine", name, "on", on, "by", by)
	if err != nil {
		return api.IntrospectionMachine{}, err
	}
	// The endpoint's wish is part of what people see (the overview's `endpoint.on`), whether or not the machine's state changes with it.
	s.notify()
	if s.o.Engine != nil {
		go s.Reconcile(context.WithoutCancel(ctx))
	}
	return s.Machine(ctx, env, name)
}

// Forget drops what the service keeps for a machine that is destroyed ("" machine: every machine of the environment).
func (s *Service) Forget(env, machine string) {
	s.mu.Lock()
	for k := range s.recs {
		if strings.HasPrefix(k, env+"/") && (machine == "" || k == key(env, machine)) {
			delete(s.recs, k)
		}
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	if machine == "" {
		s.gw.closeEnv(env)
	} else {
		s.gw.CloseOwner(Ident{env, machine}, "the machine was destroyed")
	}
	s.notify()
}

// ---- the daemon's service contract (internal/service) ----

var _ service.Service = (*Service)(nil)

// Name implements service.Service.
func (s *Service) Name() string { return "introspection" }

// SyncSpec implements service.Service: what a Vagrantfile asks of the endpoints is read from the engine's stored specs at the next
// reconcile, which this brings forward.
func (s *Service) SyncSpec(ctx context.Context, env string, _ *api.EnvironmentSpec) {
	if s.o.Engine != nil {
		go s.Reconcile(context.WithoutCancel(ctx))
	}
}

// MachineGone implements service.Service: the machine's connections end with it, and so does what a person decided for it (its grants,
// the endpoint choice, the proposals declined and the requests revoked): a machine made again under the name starts as a new one, and
// what its Vagrantfile asks for is a new proposal that a person confirms. (Until 2026-12-27 the grants stayed with the name.)
func (s *Service) MachineGone(env, machine string) { s.Forget(env, machine) }

// EnvironmentGone implements service.Service: the environment's grants and connections go.
func (s *Service) EnvironmentGone(env string) { s.Forget(env, "") }

// Subscribe returns a channel that has a value whenever what people see may have changed, and a function that ends the subscription.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

func (s *Service) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

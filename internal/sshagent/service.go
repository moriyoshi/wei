package sshagent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/service"
)

// Host is what the service needs of the engine: a way to the agent of a running machine.
type Host interface {
	// Attach opens the control session of the machine's agent (the host's end). host.ErrAgentTooOld and host.ErrSSHAgentUnsupported are
	// the answers of a machine that can't have an agent socket.
	Attach(ctx context.Context, env, machine string) (*mux.Session, error)
	// OpenSession has the agent make the session's socket for user and returns where it is. The same id and user again returns the same.
	OpenSession(ctx context.Context, env, machine, id, user string) (string, error)
	// CloseSession has the agent remove it. A machine that is gone or stopped is not an error.
	CloseSession(ctx context.Context, env, machine, id string) error
}

// Config is the daemon's configuration of the feature (ssh_agent: in config.yaml).
type Config struct {
	// Enabled is the switch of the feature (default true in the daemon's configuration; machines still opt in one by one).
	Enabled bool
	// Socket or Command name the daemon's global agent; at most one.
	Socket  string
	Command []string
	// KnownHosts are the files bare names of `hosts` are resolved in.
	KnownHosts []string
	// ConfirmSeconds is how long a question waits for a person; MaxGrantMinutes caps "allow for N minutes".
	ConfirmSeconds  int
	MaxGrantMinutes int
	// RefuseLeases switches off the agents that command lines offer.
	RefuseLeases bool
}

// Options configure a Service.
type Options struct {
	// Dir is the daemon's state directory: ssh-agent.json is kept there. Empty: nothing is kept.
	Dir    string
	Config Config
	Host   Host
	Log    *slog.Logger
	Now    func() time.Time
	// Mux tunes the control sessions and leases.
	Mux mux.Config
	// IdleTimeout and UpstreamTimeout tune connections (tests).
	IdleTimeout, UpstreamTimeout time.Duration
	// Global replaces the global agent (tests); nil: the one the configuration names.
	Global Upstream
}

type stored struct {
	Policy   provapi.SSHAgentPolicy `json:"policy"`
	Hosts    []HostEntry            `json:"hosts,omitempty"`
	Problems []string               `json:"problems,omitempty"`
}

type fileRec struct {
	Spec   *stored `json:"spec,omitempty"`
	Person *stored `json:"person,omitempty"`
	By     string  `json:"by,omitempty"`
}

type fileFormat struct {
	Version  int                `json:"version"`
	Machines map[string]fileRec `json:"machines"`
}

// session is an agent socket of a machine that the service asked for.
type session struct {
	id     string
	user   string
	leaseA atomic.Pointer[string] // the lease that the session's connections use
}

// mstate is what the service keeps of one machine.
type mstate struct {
	env, name string
	key       string

	ctrMu    sync.Mutex
	ctr      provapi.SSHAgentCounters
	mu       sync.Mutex
	sessions map[string]*session
	ctrl     *mux.Session
	conns    int
	// last is how the last Begin went; agentErr is why the agent behind failed the last time a program of the machine asked it
	// something (empty: it answered). Both are the daemon's own words.
	last     *lastSession
	agentErr string
	attachMu sync.Mutex
}

// lastSession is what Begin noted of one attempt to make a session's socket (SSHAgentLastSession; viaGlobal says that the daemon's
// own agent is what the socket reaches).
type lastSession struct {
	at        time.Time
	socket    bool
	why, msg  string
	viaGlobal bool
}

type lease struct {
	id, env, machine string
	// sess is set before ready is closed: the lease is known to the command line (it can be named) a moment before the multiplexed
	// session on its connection is up.
	sess  *mux.Session
	ready chan struct{}
}

// Service is the daemon's side of ssh-agent forwarding.
type Service struct {
	o       Options
	kh      KnownHosts
	global  Upstream
	pending *Pending

	mu     sync.Mutex
	recs   map[string]*fileRec
	ms     map[string]*mstate
	leases map[string]*lease
	logs   map[string][]provapi.SSHAgentLogEntry
	subs   map[chan struct{}]struct{}

	probeMu   sync.Mutex
	probeAt   time.Time
	probeErr  error
	probeDone bool

	closed atomic.Bool
}

// ErrOff and ErrNotEnabled are the answers for a machine that has no forwarding.
var (
	ErrOff        = errors.New("the ssh-agent feature is off in this daemon (ssh_agent.enabled)")
	ErrNotEnabled = errors.New("the machine has no agent forwarding")
	ErrNoLease    = errors.New("no such agent offer for this machine (it ended, or was made for another machine)")
)

// New starts the service and reads what it kept.
func New(o Options) (*Service, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Config.ConfirmSeconds <= 0 {
		o.Config.ConfirmSeconds = 60
	}
	if o.Config.MaxGrantMinutes <= 0 {
		o.Config.MaxGrantMinutes = 60
	}
	s := &Service{o: o, recs: map[string]*fileRec{}, ms: map[string]*mstate{}, leases: map[string]*lease{}, logs: map[string][]provapi.SSHAgentLogEntry{}, subs: map[chan struct{}]struct{}{}}
	s.kh = KnownHosts{Files: o.Config.KnownHosts}
	switch {
	case o.Global != nil:
		s.global = o.Global
	case o.Config.Socket != "" && len(o.Config.Command) > 0:
		return nil, errors.New("ssh_agent: socket and command are both set; name one")
	case o.Config.Socket != "":
		s.global = SocketUpstream{Path: o.Config.Socket}
	case len(o.Config.Command) > 0:
		s.global = CommandUpstream{Argv: o.Config.Command}
	}
	s.pending = NewPending(o.Now, time.Duration(o.Config.ConfirmSeconds)*time.Second, time.Duration(o.Config.MaxGrantMinutes)*time.Minute, s.notify, s.logEntry)
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close ends every lease and control session.
func (s *Service) Close() {
	if s.closed.Swap(true) {
		return
	}
	s.mu.Lock()
	var sessions []*mux.Session
	for _, l := range s.leases {
		if l.sess != nil {
			sessions = append(sessions, l.sess)
		}
	}
	for _, m := range s.ms {
		m.mu.Lock()
		if m.ctrl != nil {
			sessions = append(sessions, m.ctrl)
		}
		m.mu.Unlock()
	}
	s.mu.Unlock()
	for _, x := range sessions {
		_ = x.Close()
	}
}

// Enabled says that the feature is on.
func (s *Service) Enabled() bool { return s.o.Config.Enabled }

// ---- persistence ----

func (s *Service) path() string {
	if s.o.Dir == "" {
		return ""
	}
	return filepath.Join(s.o.Dir, "ssh-agent.json")
}

func (s *Service) load() error {
	p := s.path()
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ssh-agent: %w", err)
	}
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("ssh-agent: %s: %w", p, err)
	}
	for k, r := range f.Machines {
		r := r
		s.recs[k] = &r
	}
	return nil
}

// saveLocked writes the policies; s.mu is held.
func (s *Service) saveLocked() {
	p := s.path()
	if p == "" {
		return
	}
	f := fileFormat{Version: 1, Machines: map[string]fileRec{}}
	for k, r := range s.recs {
		if r.Spec != nil || r.Person != nil {
			f.Machines[k] = *r
		}
	}
	b, _ := json.MarshalIndent(f, "", " ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		s.o.Log.Warn("ssh-agent: the policies could not be saved", "error", err)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		s.o.Log.Warn("ssh-agent: the policies could not be saved", "error", err)
	}
}

// ---- notifications and the log ----

// Subscribe returns a channel that has a value whenever the overview may have changed, and a function that ends the subscription.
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
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
}

const logKeep = 200

func (s *Service) logEntry(env, machine string, e provapi.SSHAgentLogEntry) {
	if e.Time.IsZero() {
		e.Time = s.o.Now()
	}
	e.Machine = machine
	s.mu.Lock()
	l := append(s.logs[env], e)
	if len(l) > logKeep {
		l = append([]provapi.SSHAgentLogEntry(nil), l[len(l)-logKeep:]...)
	}
	s.logs[env] = l
	s.mu.Unlock()
	s.o.Log.Info("ssh-agent: "+e.Kind, "environment", env, "machine", machine, "outcome", e.Outcome, "reason", e.Reason, "key", e.Key, "purpose", e.Purpose.Kind, "by", e.By)
}

// Log returns the audit entries kept for an environment, oldest first.
func (s *Service) Log(env string) provapi.SSHAgentLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	return provapi.SSHAgentLog{Entries: append([]provapi.SSHAgentLogEntry{}, s.logs[env]...)}
}

// ---- policies ----

func mkey(env, machine string) string { return env + "/" + machine }

func (s *Service) mstateLocked(env, machine string) *mstate {
	k := mkey(env, machine)
	m := s.ms[k]
	if m == nil {
		m = &mstate{env: env, name: machine, key: k, sessions: map[string]*session{}}
		s.ms[k] = m
	}
	return m
}

func (s *Service) mstateOf(env, machine string) *mstate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mstateLocked(env, machine)
}

// compile makes the filter's policy of a stored one: the entries are the ones that were resolved when it was set.
func compile(st *stored) Policy {
	hosts := st.Policy.Hosts
	p := st.Policy
	p.Hosts = nil
	pol, _ := ParsePolicy(p, KnownHosts{})
	pol.Hosts = st.Hosts
	pol.HostsSet = len(hosts) > 0
	pol.Problems = st.Problems
	return pol
}

// effectiveLocked is the policy in force and whose it is ("off", "vagrantfile", "person").
func (s *Service) effectiveLocked(key string) (*stored, string) {
	r := s.recs[key]
	switch {
	case r != nil && r.Person != nil:
		return r.Person, "person"
	case r != nil && r.Spec != nil:
		return r.Spec, "vagrantfile"
	}
	return nil, "off"
}

// policyOf is the policy in force for a machine; a disabled one when nobody turned it on.
func (s *Service) policyOf(key string) Policy {
	s.mu.Lock()
	st, _ := s.effectiveLocked(key)
	s.mu.Unlock()
	if st == nil || !s.o.Config.Enabled {
		return Policy{}
	}
	return compile(st)
}

// resolve compiles an API policy for storing: the entries are resolved now. A fatal error names the field.
func (s *Service) resolve(p provapi.SSHAgentPolicy) (*stored, []error) {
	p = Normalize(p)
	pol, problems := ParsePolicy(p, s.kh)
	return &stored{Policy: p, Hosts: pol.Hosts, Problems: pol.Problems}, problems
}

// SetPerson is a person's policy for a machine (PUT). Errors name the field.
func (s *Service) SetPerson(env, machine string, p provapi.SSHAgentPolicy, by string) (provapi.SSHAgentMachine, error) {
	if !s.o.Config.Enabled {
		return provapi.SSHAgentMachine{}, ErrOff
	}
	st, problems := s.resolve(p)
	if len(problems) > 0 {
		return provapi.SSHAgentMachine{}, &FieldError{Errs: problems}
	}
	k := mkey(env, machine)
	s.mu.Lock()
	r := s.recs[k]
	if r == nil {
		r = &fileRec{}
		s.recs[k] = r
	}
	before := s.policyLocked(k)
	r.Person, r.By = st, by
	s.saveLocked()
	after := s.policyLocked(k)
	s.mu.Unlock()
	s.policyChanged(env, machine, before, after)
	s.logEntry(env, machine, provapi.SSHAgentLogEntry{Kind: "policy", Outcome: "set", Reason: policyLine(p), By: by})
	return s.Machine(env, machine), nil
}

// FieldError is a policy that has problems the caller can name.
type FieldError struct{ Errs []error }

func (e *FieldError) Error() string {
	var l []string
	for _, x := range e.Errs {
		l = append(l, x.Error())
	}
	return strings.Join(l, "; ")
}

func policyLine(p provapi.SSHAgentPolicy) string {
	return fmt.Sprintf("enabled=%v keys=%d hosts=%d confirm=%s source=%s", p.Enabled, len(p.Keys), len(p.Hosts), p.Confirm, p.Source)
}

// ClearPerson goes back to the Vagrantfile's policy (DELETE).
func (s *Service) ClearPerson(env, machine, by string) provapi.SSHAgentMachine {
	k := mkey(env, machine)
	s.mu.Lock()
	before := s.policyLocked(k)
	if r := s.recs[k]; r != nil {
		r.Person = nil
		if r.Spec == nil {
			delete(s.recs, k)
		}
	}
	s.saveLocked()
	after := s.policyLocked(k)
	s.mu.Unlock()
	s.policyChanged(env, machine, before, after)
	s.logEntry(env, machine, provapi.SSHAgentLogEntry{Kind: "policy", Outcome: "reset", By: by})
	return s.Machine(env, machine)
}

func (s *Service) policyLocked(key string) string {
	st, origin := s.effectiveLocked(key)
	if st == nil {
		return "off"
	}
	b, _ := json.Marshal(struct {
		O string
		S *stored
	}{origin, st})
	return string(b)
}

// policyChanged drops what depended on the old policy: grants, and the sockets of a machine that no longer has forwarding.
func (s *Service) policyChanged(env, machine, before, after string) {
	if before == after {
		return
	}
	s.pending.Forget(env, machine)
	// What the last session found was under the old policy.
	ms := s.mstateOf(env, machine)
	ms.mu.Lock()
	ms.last, ms.agentErr = nil, ""
	ms.mu.Unlock()
	if st := s.policyOf(mkey(env, machine)); !st.Enabled {
		s.closeSessions(env, machine)
	}
	s.notify()
}

// SyncPolicies makes the Vagrantfile's policies the service's: per machine of the environment. A machine that the spec leaves out, or that
// has forwarding off, loses its spec policy. Problems are the entries that could not be used (they are in the machine's `problems` too).
func (s *Service) SyncPolicies(env string, machines map[string]provapi.SSHAgentPolicy) []error {
	var out []error
	type chg struct{ machine, before, after string }
	var changes []chg
	s.mu.Lock()
	prefix := env + "/"
	for k, r := range s.recs {
		if !strings.HasPrefix(k, prefix) || r.Spec == nil {
			continue
		}
		if _, ok := machines[strings.TrimPrefix(k, prefix)]; !ok {
			before := s.policyLocked(k)
			r.Spec = nil
			if r.Person == nil {
				delete(s.recs, k)
			}
			changes = append(changes, chg{strings.TrimPrefix(k, prefix), before, s.policyLocked(k)})
		}
	}
	for name, p := range machines {
		k := mkey(env, name)
		before := s.policyLocked(k)
		r := s.recs[k]
		if !p.Enabled {
			if r != nil {
				r.Spec = nil
				if r.Person == nil {
					delete(s.recs, k)
				}
			}
		} else {
			st, problems := s.resolve(p)
			for _, e := range problems {
				out = append(out, fmt.Errorf("%s: %w", k, e))
			}
			if r == nil {
				r = &fileRec{}
				s.recs[k] = r
			}
			r.Spec = st
		}
		if after := s.policyLocked(k); after != before {
			changes = append(changes, chg{name, before, after})
		}
	}
	s.saveLocked()
	s.mu.Unlock()
	for _, c := range changes {
		s.policyChanged(env, c.machine, c.before, c.after)
	}
	return out
}

// ForgetMachine drops what a person decided or was asked for a machine that was destroyed: their policy, the grants and questions, and the
// machine's sockets. A machine made again under the name starts as a new one. The Vagrantfile's own policy is not a decision about the
// instance: it is derived from the environment's spec, which a destroy leaves, so it stays (and is replaced at the next `up`).
func (s *Service) ForgetMachine(env, machine string) {
	k := mkey(env, machine)
	s.mu.Lock()
	had := false
	if r := s.recs[k]; r != nil && r.Person != nil {
		had = true
		r.Person, r.By = nil, ""
		if r.Spec == nil {
			delete(s.recs, k)
		}
		s.saveLocked()
	}
	s.mu.Unlock()
	s.pending.Forget(env, machine)
	s.closeSessions(env, machine)
	ms := s.mstateOf(env, machine)
	ms.mu.Lock()
	ms.last, ms.agentErr = nil, ""
	ms.mu.Unlock()
	if had {
		s.logEntry(env, machine, provapi.SSHAgentLogEntry{Kind: "policy", Outcome: "reset", Reason: "the machine was destroyed", By: "daemon"})
	}
	s.notify()
}

// Forget drops everything of a machine, the Vagrantfile's policy too (or of a whole environment when machine is empty).
func (s *Service) Forget(env, machine string) {
	s.mu.Lock()
	var gone []string
	for k := range s.recs {
		if k == mkey(env, machine) || (machine == "" && strings.HasPrefix(k, env+"/")) {
			delete(s.recs, k)
			gone = append(gone, k)
		}
	}
	s.saveLocked()
	s.mu.Unlock()
	for _, k := range gone {
		env, m, _ := strings.Cut(k, "/")
		s.pending.Forget(env, m)
		s.closeSessions(env, m)
	}
	if machine == "" {
		s.mu.Lock()
		delete(s.logs, env)
		s.mu.Unlock()
	}
	if len(gone) > 0 {
		s.notify()
	}
}

// ---- the daemon's service contract (internal/service) ----

var _ service.Service = (*Service)(nil)

// Name implements service.Service.
func (s *Service) Name() string { return "ssh-agent" }

// SyncSpec implements service.Service: the policies that the spec's machines ask for (forward_agent and its `agent` block) become the
// service's spec policies.
func (s *Service) SyncSpec(_ context.Context, env string, spec *provapi.EnvironmentSpec) {
	ms := map[string]provapi.SSHAgentPolicy{}
	for _, m := range spec.Machines {
		if m.SSH.ForwardAgent {
			ms[string(m.Name)] = PolicyOfSpec(true, m.SSH.Agent)
		}
	}
	for _, err := range s.SyncPolicies(env, ms) {
		s.o.Log.Warn("ssh-agent: an entry of the spec's policy can't be used; what it would have allowed is refused", "environment", env, "error", err)
	}
}

// MachineGone implements service.Service: a destroyed machine's policy of a person, grants and sockets are forgotten (ForgetMachine).
func (s *Service) MachineGone(env, machine string) { s.ForgetMachine(env, machine) }

// EnvironmentGone implements service.Service: everything of the environment goes.
func (s *Service) EnvironmentGone(env string) { s.Forget(env, "") }

// ---- views ----

func (s *Service) globalState(ctx context.Context) provapi.SSHAgentGlobal {
	if s.global == nil {
		return provapi.SSHAgentGlobal{State: "absent"}
	}
	g := provapi.SSHAgentGlobal{Configured: true, Kind: "socket"}
	if _, ok := s.global.(CommandUpstream); ok {
		g.Kind = "command"
	}
	s.probeMu.Lock()
	if !s.probeDone || s.o.Now().Sub(s.probeAt) > 10*time.Second {
		s.probeMu.Unlock()
		err := Probe(ctx, s.global)
		s.probeMu.Lock()
		s.probeErr, s.probeAt, s.probeDone = err, s.o.Now(), true
	}
	err := s.probeErr
	s.probeMu.Unlock()
	if err != nil {
		g.State, g.Message = "down", cleanText(err.Error(), 200)
	} else {
		g.State = "ok"
	}
	return g
}

// Overview is GET /ssh-agent.
func (s *Service) Overview(ctx context.Context) provapi.SSHAgentOverview {
	o := provapi.SSHAgentOverview{Enabled: s.o.Config.Enabled, ConfirmSeconds: s.o.Config.ConfirmSeconds, MaxGrantMin: s.o.Config.MaxGrantMinutes, Pending: s.pending.List("")}
	o.Global = s.globalState(ctx)
	return o
}

// Machine is one machine's forwarding.
func (s *Service) Machine(env, machine string) provapi.SSHAgentMachine {
	k := mkey(env, machine)
	s.mu.Lock()
	st, origin := s.effectiveLocked(k)
	m := s.ms[k]
	leases := 0
	for _, l := range s.leases {
		if l.env == env && l.machine == machine {
			leases++
		}
	}
	s.mu.Unlock()
	v := provapi.SSHAgentMachine{Environment: env, Machine: machine, Origin: origin, Leases: leases}
	if st != nil {
		v.Policy = st.Policy
		pol := compile(st)
		v.Enabled = st.Policy.Enabled && s.o.Config.Enabled
		v.Problems = pol.Problems
		v.Hosts = pol.Resolved()
	} else {
		v.Policy = Normalize(provapi.SSHAgentPolicy{})
	}
	if m != nil {
		m.mu.Lock()
		v.Sessions = len(m.sessions)
		m.mu.Unlock()
		m.ctrMu.Lock()
		v.Counters = m.ctr
		m.ctrMu.Unlock()
	}
	g := s.globalState(context.Background())
	v.Global = g.State
	if m != nil {
		m.mu.Lock()
		if l := m.last; l != nil {
			ls := &provapi.SSHAgentLastSession{At: l.at, Socket: l.socket, Why: l.why, Message: l.msg}
			if l.socket && l.viaGlobal {
				// The socket was made; whether the agent behind it answers is what the machine's programs and the probe found since.
				switch {
				case m.agentErr != "":
					ls.Why, ls.Message = provapi.SSHAgentWhyAgentDown, m.agentErr
				case g.State == "down":
					ls.Why, ls.Message = provapi.SSHAgentWhyAgentDown, g.Message
				}
			}
			v.LastSession = ls
		}
		m.mu.Unlock()
	}
	return v
}

// Pending lists the questions of an environment.
func (s *Service) Pending(env string) []provapi.SSHAgentAsked { return s.pending.List(env) }

// Decide answers a question; by says who.
func (s *Service) Decide(env, id string, d provapi.SSHAgentDecision, by string) (provapi.SSHAgentAsked, error) {
	return s.pending.Decide(env, id, d, by)
}

// ---- sessions (what the engine asks for) ----

// Session is an agent socket for something the engine starts in a machine.
type Session struct {
	ID string
	// Env is what to add to the environment of what runs (SSH_AUTH_SOCK).
	Env map[string]string
	// Close removes the socket.
	Close func()
}

type leaseKey struct{}

// WithLease says that what the engine starts is for a command line that offered the agent lease.
func WithLease(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, leaseKey{}, id)
}

// LeaseFrom is the lease a context carries.
func LeaseFrom(ctx context.Context) string {
	id, _ := ctx.Value(leaseKey{}).(string)
	return id
}

// Begin makes the socket of a session that the engine is about to start in a machine, for user. It returns nil (and no error) when the
// machine has no forwarding, or no agent could be reached through it: the session then starts without a socket, and the machine's
// last_session says why (a web terminal or a provisioner carries no command-line agent, so with no agent of the daemon's own it has none).
// idHint, when it is a valid session name, is used as the session's name (the same hint again gives the same session: jobs that a
// resumed run starts again).
func (s *Service) Begin(ctx context.Context, env, machine, user, idHint string) (*Session, error) {
	if !s.o.Config.Enabled || s.closed.Load() {
		return nil, nil
	}
	k := mkey(env, machine)
	pol := s.policyOf(k)
	if !pol.Enabled {
		return nil, nil
	}
	ms := s.mstateOf(env, machine)
	leaseID := LeaseFrom(ctx)
	if leaseID != "" && !s.leaseOK(leaseID, env, machine) {
		leaseID = ""
	}
	src := s.sourceFor(pol, leaseID)
	if src == nil {
		why, msg := noSourceWhy(pol.Source, leaseID != "")
		s.noteSession(ms, lastSession{socket: false, why: why, msg: msg})
		return nil, nil
	}
	if s.o.Host == nil {
		s.noteSession(ms, lastSession{socket: false, why: provapi.SSHAgentWhyMachineFailed, msg: "the engine can't make agent sockets in machines"})
		return nil, nil
	}
	_, offered := src.(leaseUpstream)
	viaGlobal := !offered
	fail := func(err error) (*Session, error) {
		s.noteSession(ms, lastSession{socket: false, why: provapi.SSHAgentWhyMachineFailed, msg: cleanText(err.Error(), 200)})
		return nil, err
	}
	if err := s.ensureControl(ctx, ms); err != nil {
		return fail(err)
	}
	id := idHint
	if !api.ValidSSHAgentSessionID(id) {
		var b [8]byte
		_, _ = rand.Read(b[:])
		id = "s" + hex.EncodeToString(b[:])
	}
	path, err := s.o.Host.OpenSession(ctx, env, machine, id, user)
	if err != nil {
		return fail(err)
	}
	ms.mu.Lock()
	sess := ms.sessions[id]
	if sess == nil {
		sess = &session{id: id, user: user}
		ms.sessions[id] = sess
	}
	if leaseID != "" {
		sess.leaseA.Store(&leaseID)
	}
	ms.mu.Unlock()
	s.noteSession(ms, lastSession{socket: true, viaGlobal: viaGlobal})
	return &Session{ID: id, Env: map[string]string{"SSH_AUTH_SOCK": path}, Close: func() { s.endSession(env, machine, id) }}, nil
}

// noSourceWhy says in the daemon's words why a session with (or without) a command-line agent has no source under source.
func noSourceWhy(source string, hasLease bool) (why, msg string) {
	switch source {
	case provapi.SSHAgentSourceCLI:
		return provapi.SSHAgentWhyNoLease, "the machine takes only the agent of a command line (source: cli), and this session has none: web terminals and provisioners never do; use wei ssh from a shell that has an agent"
	case provapi.SSHAgentSourceDaemon:
		return provapi.SSHAgentWhyNoDaemonAgent, "the machine takes only the daemon's agent (source: daemon), and the daemon has none: set ssh_agent.socket or ssh_agent.command"
	}
	return provapi.SSHAgentWhyNoAgent, "this session carries no command-line agent (web terminals and provisioners never do) and the daemon has none: set ssh_agent.socket or ssh_agent.command, or use wei ssh from a shell that has an agent"
}

// noteSession keeps how a Begin went, and tells the watchers when that is news.
func (s *Service) noteSession(ms *mstate, l lastSession) {
	l.at = s.o.Now()
	ms.mu.Lock()
	changed := ms.last == nil || ms.last.socket != l.socket || ms.last.why != l.why || ms.last.msg != l.msg
	ms.last = &l
	if l.socket {
		changed = true // a session opened: the number of sessions changed
	}
	ms.mu.Unlock()
	if changed {
		s.notify()
	}
}

func (s *Service) endSession(env, machine, id string) {
	ms := s.mstateOf(env, machine)
	ms.mu.Lock()
	delete(ms.sessions, id)
	ms.mu.Unlock()
	if s.o.Host != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.o.Host.CloseSession(ctx, env, machine, id)
		cancel()
	}
	s.notify()
}

// EndSession removes a session by name (the provisioners' sessions are named after their jobs).
func (s *Service) EndSession(env, machine, id string) { s.endSession(env, machine, id) }

func (s *Service) closeSessions(env, machine string) {
	ms := s.mstateOf(env, machine)
	ms.mu.Lock()
	var ids []string
	for id := range ms.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	ms.mu.Unlock()
	for _, id := range ids {
		s.endSession(env, machine, id)
	}
}

func (s *Service) leaseOK(id, env, machine string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.leases[id]
	return l != nil && l.env == env && l.machine == machine
}

// sourceFor is the upstream a session with leaseID gets under pol, or nil.
func (s *Service) sourceFor(pol Policy, leaseID string) Upstream {
	var lu Upstream
	if leaseID != "" {
		s.mu.Lock()
		l := s.leases[leaseID]
		s.mu.Unlock()
		if l != nil {
			lu = leaseUpstream{l}
		}
	}
	switch pol.Source {
	case provapi.SSHAgentSourceCLI:
		return lu
	case provapi.SSHAgentSourceDaemon:
		return s.global
	}
	if lu != nil {
		return lu
	}
	return s.global
}

type leaseUpstream struct{ l *lease }

func (u leaseUpstream) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	select {
	case <-u.l.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if u.l.sess == nil {
		return nil, errors.New("the offered agent is gone")
	}
	st, err := u.l.sess.Open(ctx, "agent")
	if err != nil {
		return nil, err
	}
	return st, nil
}

// ---- the control session ----

func (s *Service) ensureControl(ctx context.Context, ms *mstate) error {
	ms.attachMu.Lock()
	defer ms.attachMu.Unlock()
	ms.mu.Lock()
	cur := ms.ctrl
	ms.mu.Unlock()
	if cur != nil {
		select {
		case <-cur.Done():
		default:
			return nil
		}
	}
	sess, err := s.o.Host.Attach(ctx, ms.env, ms.name)
	if err != nil {
		return err
	}
	ms.mu.Lock()
	ms.ctrl = sess
	ms.mu.Unlock()
	go s.serveControl(ms, sess)
	return nil
}

func (s *Service) serveControl(ms *mstate, sess *mux.Session) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-sess.Done(); cancel() }()
	for {
		st, _, err := sess.Accept(ctx)
		if err != nil {
			break
		}
		go s.handleStream(ctx, ms, st)
	}
	// The machine's agent is gone (a stop, an update): its sockets went with it, and what was granted is over.
	ms.mu.Lock()
	if ms.ctrl == sess {
		ms.ctrl = nil
		ms.sessions = map[string]*session{}
	}
	ms.mu.Unlock()
	s.pending.Forget(ms.env, ms.name)
	s.notify()
}

func writeOpened(w io.Writer, o api.SSHAgentOpened) error {
	b, _ := json.Marshal(o)
	_, err := w.Write(append(b, '\n'))
	return err
}

func (s *Service) handleStream(ctx context.Context, ms *mstate, st *mux.Stream) {
	defer func() { _ = st.Close() }()
	refuse := func(why string) {
		if writeOpened(st, api.SSHAgentOpened{Reason: why}) == nil && st.CloseWrite() == nil {
			_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(io.Discard, st)
		}
	}
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := api.ReadSSHAgentLine(st)
	if err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	var open api.SSHAgentOpen
	if json.Unmarshal(line, &open) != nil || !api.ValidSSHAgentSessionID(open.Session) {
		refuse("the opening line is not understood")
		return
	}
	ms.mu.Lock()
	sess := ms.sessions[open.Session]
	over := ms.conns >= api.MaxSSHAgentConns
	if sess != nil && !over {
		ms.conns++
	}
	ms.mu.Unlock()
	switch {
	case sess == nil:
		refuse("no such session")
		return
	case over:
		refuse("too many connections")
		return
	}
	defer func() { ms.mu.Lock(); ms.conns--; ms.mu.Unlock() }()
	leaseID := ""
	if p := sess.leaseA.Load(); p != nil {
		leaseID = *p
	}
	var prog *provapi.SSHAgentProgram
	if open.Program != nil {
		prog = &provapi.SSHAgentProgram{Name: cleanText(open.Program.Name, 64), PID: open.Program.PID, User: cleanText(open.Program.User, 32)}
	}
	if err := writeOpened(st, api.SSHAgentOpened{OK: true}); err != nil {
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-st.Done(); cancel() }()
	_ = s.conn(ms, leaseID, prog).Serve(cctx, st)
}

// conn makes the filter of one connection.
func (s *Service) conn(ms *mstate, leaseID string, prog *provapi.SSHAgentProgram) *Conn {
	return &Conn{
		Policy: func() Policy { return s.policyOf(ms.key) },
		Upstream: func() Upstream {
			return s.sourceFor(s.policyOf(ms.key), leaseID)
		},
		Confirm: s.pending.For(ms.env, ms.name),
		Audit:   func(e Event) { s.record(ms, e) },
		Program: prog, IdleTimeout: s.o.IdleTimeout, UpstreamTimeout: s.o.UpstreamTimeout,
	}
}

// record counts what a connection did and logs what a person may want to look at.
func (s *Service) record(ms *mstate, e Event) {
	ms.ctrMu.Lock()
	switch {
	case e.Kind == "list":
		ms.ctr.Listed++
	case e.Kind == "sign" && e.Outcome == "allowed":
		ms.ctr.Signed++
	case e.Kind == "ask":
		ms.ctr.Asked++
	case e.Kind == "refuse":
		ms.ctr.Refused++
		if e.Outcome == "denied" {
			ms.ctr.Denied++
		}
	}
	ms.ctrMu.Unlock()
	if e.Kind == "list" {
		// A list that came back refused is how the agent's failing shows (the command exited, the socket is gone); one that came back
		// allowed says it answers.
		ms.mu.Lock()
		if e.Outcome == "refused" {
			ms.agentErr = cleanText(strings.TrimPrefix(e.Reason, "the agent gave no list: "), 200)
		} else {
			ms.agentErr = ""
		}
		ms.mu.Unlock()
	}
	if e.Kind == "list" || (e.Kind == "bind" && e.Outcome == "allowed") {
		return
	}
	s.logEntry(ms.env, ms.name, provapi.SSHAgentLogEntry{Kind: e.Kind, Outcome: e.Outcome, Reason: e.Reason, Key: e.Key, Purpose: purposeAPI(e.Purpose, e.HostNames)})
}

// ---- leases: the agent that a command line offers ----

// CheckConnect says whether a lease or a connection may be made for the machine now.
func (s *Service) CheckOffer(env, machine string) error {
	if !s.o.Config.Enabled {
		return ErrOff
	}
	if s.o.Config.RefuseLeases {
		return errors.New("this daemon takes no agent from a command line (ssh_agent.refuse_leases)")
	}
	if !s.policyOf(mkey(env, machine)).Enabled {
		return ErrNotEnabled
	}
	return nil
}

const maxLeasesPerMachine = 8

// ServeLease takes the agent a command line offers on conn: it tells the client the lease's name (one JSON line), runs a mux session
// with itself as the client, and returns when the session ends or ctx does. The lease's streams are opened by the daemon, one for each
// connection to the real agent that it needs; the client connects each to its own SSH_AUTH_SOCK.
func (s *Service) ServeLease(ctx context.Context, env, machine string, conn net.Conn) error {
	if err := s.CheckOffer(env, machine); err != nil {
		return err
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	id := "ls_" + hex.EncodeToString(b[:])
	s.mu.Lock()
	n := 0
	for _, l := range s.leases {
		if l.env == env && l.machine == machine {
			n++
		}
	}
	s.mu.Unlock()
	if n >= maxLeasesPerMachine {
		return errors.New("too many agents are offered for this machine")
	}
	l := &lease{id: id, env: env, machine: machine, ready: make(chan struct{})}
	s.mu.Lock()
	s.leases[id] = l
	s.mu.Unlock()
	drop := func() {
		s.mu.Lock()
		delete(s.leases, id)
		s.mu.Unlock()
		close(l.ready)
	}
	if _, err := fmt.Fprintf(conn, "{\"lease\":%q}\n", id); err != nil {
		drop()
		return err
	}
	cfg := s.o.Mux
	cfg.Agent = "wei"
	sess, err := mux.Client(bufio.NewReader(conn), conn, conn, cfg)
	if err != nil {
		drop()
		return err
	}
	s.mu.Lock()
	l.sess = sess
	s.mu.Unlock()
	close(l.ready)
	s.logEntry(env, machine, provapi.SSHAgentLogEntry{Kind: "lease", Outcome: "offered"})
	s.notify()
	select {
	case <-sess.Done():
	case <-ctx.Done():
	}
	_ = sess.Close()
	s.mu.Lock()
	delete(s.leases, id)
	s.mu.Unlock()
	s.logEntry(env, machine, provapi.SSHAgentLogEntry{Kind: "lease", Outcome: "ended"})
	s.notify()
	return nil
}

// ServeConnect serves one connection as if a program of the machine had made it, for a command line that relays what its own ssh
// client forwards (the machine has sshd). The lease says which agent the command line offered.
func (s *Service) ServeConnect(ctx context.Context, env, machine, leaseID string, rw io.ReadWriteCloser) error {
	if err := s.CheckOffer(env, machine); err != nil {
		return err
	}
	if leaseID != "" && !s.leaseOK(leaseID, env, machine) {
		return ErrNoLease
	}
	defer rw.Close()
	ms := s.mstateOf(env, machine)
	return s.conn(ms, leaseID, nil).Serve(ctx, rw)
}

// Leases is how many agents are offered for a machine now.
func (s *Service) Leases(env, machine string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, l := range s.leases {
		if l.env == env && l.machine == machine {
			n++
		}
	}
	return n
}

var _ = host.ErrAgentTooOld

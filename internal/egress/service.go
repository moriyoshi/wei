// Package egress is the host side of isolated machines that reach the internet only through their guest agent: the policy (the
// rules, the questions for a person, the audit), the proxy's control sessions, and the dialing that is the only way out
// (docs/egress.md, .agents/docs/design/egress.md).
package egress

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/changelog"
	"golang.org/x/net/idna"
)

// MachineInfo is what the service asks the engine about a machine that has isolation.
type MachineInfo struct {
	Env, Machine string
	// ID is what the machine is apart from its name: another one under the same name has another.
	ID      string
	Running bool
	// Isolation and Via are what the machine was made with; ProxyPort the proxy's port.
	Isolation provapi.Isolation
	Via       provapi.EgressVia
	ProxyPort int
	// ViaDefault: Via is the default of the isolation, not what the spec said.
	ViaDefault bool
	// PeerNetwork is the level of the peers' network the machine was made with (peers only).
	PeerNetwork provapi.PeerNetwork
	// Address is the machine's address on the isolated network of its environment ("" for alone), and Gateway the host's address
	// there, where the transparent way out listens.
	Address string
	Gateway string
	// NoProxy lists what the machine's programs must not send to the proxy (its peers' network).
	NoProxy []string
}

// Host is what the service needs of the engine: the machines, and the agent of one.
type Host interface {
	// Machines lists every machine that is isolated, running or not.
	Machines(ctx context.Context) ([]MachineInfo, error)
	// Attach sets the proxy up in the machine and opens the control session. host.ErrAgentTooOld and host.ErrEgressUnsupported
	// are the answers of a machine that can't.
	Attach(ctx context.Context, env, machine string, p api.EgressProxy) (*mux.Session, *api.EgressStatus, error)
	// Detach takes the proxy away and puts the machine's settings back. A machine that is gone or stopped is not an error.
	Detach(ctx context.Context, env, machine string) error
	// Transparent has the machine's agent set its route and resolver to the gateway (idempotent) and returns what the agent made of
	// it. host.ErrAgentTooOld is an agent that can't.
	Transparent(ctx context.Context, env, machine string) (*api.NetworkStatus, error)
	// TransparentUnavailable says why the host can't carry the transparent way out (the firewall program, a part of the kernel), or
	// "" when it can.
	TransparentUnavailable(ctx context.Context) string
	// PeerFilterUnavailable says why the host can't filter the ports of an isolated network (the firewall program, a part of the
	// kernel), or "" when it can.
	PeerFilterUnavailable(ctx context.Context) string
	// PeerRoutedUnavailable says why the host can't route between the machines of an isolated network (what filtered needs, the forwarding
	// setting of the bridge, the Incus that isolates ports), or "" when it can.
	PeerRoutedUnavailable(ctx context.Context) string
	// InstallCA has the machine's agent put an environment's CA certificate in the machine's trust store (idempotent); kind is agent api's EgressCAInspection or
	// EgressCAEnvironment. For HTTPS
	// inspection. host.ErrAgentTooOld and host.ErrEgressUnsupported are the answers of a machine that can't.
	InstallCA(ctx context.Context, env, machine, kind string, ca api.EgressCAConfig) (*api.EgressCAStatus, error)
	// RemoveCA has the agent take the CA out again. A machine that has none is not an error; one that is gone is ErrMachineGone.
	RemoveCA(ctx context.Context, env, machine, kind string) error
}

// ErrMachineGone is the answer of Host.RemoveCA for a machine that does not exist (any more): there is nothing to take out.
var ErrMachineGone = errors.New("the machine is gone")

// Options configure a Service.
type Options struct {
	// Dir is the daemon's state directory: egress.json and egress-audit.jsonl are kept there. Empty: nothing is kept.
	Dir    string
	Config Config
	Host   Host
	Log    *slog.Logger
	Now    func() time.Time
	// GrantsTTL is how long the certificate manager's grants are kept (default 5 s): a grant takes this long to reach the zone's DNS.
	GrantsTTL time.Duration
	// Refuser, Dialer: the refusal table and the dialing; tests replace them (the daemon never does).
	Refuser *Refuser
	Dialer  *Dialer
	// Changes is the change log, where the changes of rules go (nil: none is kept).
	Changes *changelog.Log
	// Mux tunes the control sessions.
	Mux mux.Config
	// ReconcileEvery is how often machines are looked at again (default 5 s).
	ReconcileEvery time.Duration
	// ResolverEvery is how often the machines' resolvers are looked at (default 1 s), and ResolverRefresh how often each is asked how it is
	// (default 15 s). Tests make them short.
	ResolverEvery, ResolverRefresh time.Duration
	// ForceIsolation and AllowVia are the daemon's, for the overview.
	ForceIsolation provapi.Isolation
	AllowVia       []string
	// ForbidOpenPeers is egress.allow_open_peers: false.
	ForbidOpenPeers bool
	// TransparentPort and TransparentDNSPort are where the daemon listens on a gateway address, for the connections and for the DNS
	// that the host's firewall redirects (0: DefaultTransparentPort, DefaultTransparentDNSPort).
	TransparentPort    int
	TransparentDNSPort int
	// OrigDst reads where a redirected connection was going (nil: SO_ORIGINAL_DST). A seam of the tests.
	OrigDst func(*net.TCPConn) (netip.AddrPort, error)
	// UpstreamRoots are what the real servers of inspected connections are verified against. nil: the host's own roots. The daemon
	// never sets it; tests do, with the root of the server they started (a build for end-to-end tests can add the roots of
	// its origins: internal/egress/seam_on.go).
	UpstreamRoots *x509.CertPool
	// Authority is the environments' certificate manager, which HTTPS inspection needs: the `certs` plugin. nil: no environment has one, and an
	// inspected connection is refused saying so.
	Authority Authority
}

// machine is one machine the service keeps a proxy attached to.
type machine struct {
	svc       *Service
	env, name string
	info      MachineInfo

	mu       sync.Mutex
	state    string
	reason   string
	guest    *api.EgressStatus
	conns    int
	cancel   context.CancelFunc
	mode     provapi.EgressVia // the way out cancel's goroutine serves
	wasRun   bool
	attached bool

	// HTTPS inspection: whether the machine trusts its environment's CA (inspection.go)
	ca caState
	// envCA is the machine's trust of the environment CA (ca is that of the inspection CA).
	envCA caState

	// the lookups of the transparent way out
	dnsMu       sync.Mutex
	dnsLim      dnsLimiter
	dnsInflight atomic.Int32
	// the budgets of the names that no rule covers (dnsbudget.go)
	names nameBudget

	nAllowed, nDenied, nRefused, nLimit, nFailed, nRestricted, nBad atomic.Uint64
	bytes                                                           counters
}

func (m *machine) add(c *atomic.Uint64) { c.Add(1) }

func (m *machine) ask() bool { return m.svc.policy.Asks(m.env, m.name) }

// applyRate gives the machine's buckets the rate that is in force now (limits.bytes_per_second and the spec's own).
func (m *machine) applyRate() int64 {
	r := m.svc.policy.Rate(m.env, m.name)
	m.bytes.limIn.setRate(r)
	m.bytes.limOut.setRate(r)
	return r
}

// Service is the egress feature of the daemon.
type Service struct {
	o       Options
	log     *slog.Logger
	policy  *Policy
	pending *pendingSet
	names   *Names
	audit   *Audit
	dialer  *Dialer
	now     func() time.Time
	// secrets are the values of the headers that rules add (R7). Inspection (R6) has no CA of the daemon's: the environment's `certs` plugin keeps
	// it (authority.go). installed is the machines that were given its root; leaves the leaves made for it; roots, trusts and cards what the
	// service knows of the plugin's answers and of what servers showed.
	secrets   *Secrets
	clients   *ClientCerts
	installed *installedStore
	// installedEnv is the machines that were given the environment CA (installed is those given the inspection CA).
	installedEnv *installedStore
	leaves       *leafCache
	rootMu       sync.Mutex
	roots        map[string]rootInfo
	trustMu      sync.Mutex
	trusts       map[string]trustView
	grants       grantsCache
	// res is what is known of the machines' resolvers (resolver.go), by env/machine.
	rmu      sync.Mutex
	res      map[string]*resolverEntry
	cards    upstreamSet
	authMu   sync.Mutex
	authSeen map[string]string
	// kick has the next look at the machines made at once (a rule that inspects was saved).
	kick chan struct{}
	// peerMu serialises the changes to the rules between machines (each is sent to the host before it is kept); peerSentAt is what the host was last
	// told, by environment (peers.go).
	peerMu     sync.Mutex
	peerSentMu sync.Mutex
	peerSentAt map[string]string
	// peerApplyErr is why the host did not take what the store says for an environment (the retry of the reconcile clears it); peerHits and peerSeen are
	// what was last seen of the host's counters and of what it listed as denied (peers_denied.go). All under peerSentMu.
	peerApplyErr map[string]string
	peerHits     map[string]map[string]*hitTrack
	peerSeen     map[string]*deniedTrack
	// caGone: machines no longer isolated, or gone, that were told to take the CA out (by env/machine, when it was last tried).
	caGone map[string]time.Time

	mu       sync.Mutex
	machines map[string]*machine // by env/machine
	// plain holds the machines that are not isolated, by env/machine: only the state of the environment CA in them (inspection.go).
	plain    map[string]*machine
	infos    map[string]MachineInfo
	envSeen  map[string]time.Time // environments that had isolated machines: when one was last seen (zero: now)
	detached map[string]string    // by env/machine: the instance that was told to take the proxy out, since it last started
	prov     map[string]int
	total    int
	subs     map[chan struct{}]struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	closed   bool

	// the gateways that the transparent way out listens on, and why one could not be opened
	gwMu     sync.Mutex
	gwClosed bool // Close has closed the gateways: a reconcile that was running then opens none (nobody would close them)
	gateways map[netip.Addr]*gateway
	gwErr    map[netip.Addr]error
	// the answer of Host.TransparentUnavailable, and when it was asked
	why, filterWhy, routedWhy string
	whyAt                     time.Time
}

// New starts the service: it reads the rules and keeps the machines attached until Close.
func New(o Options) (*Service, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.ReconcileEvery <= 0 {
		o.ReconcileEvery = 5 * time.Second
	}
	if o.Refuser == nil {
		o.Refuser = NewRefuser(nil)
	}
	s := &Service{o: o, log: o.Log, now: o.Now, machines: map[string]*machine{}, plain: map[string]*machine{}, infos: map[string]MachineInfo{}, gateways: map[netip.Addr]*gateway{}, gwErr: map[netip.Addr]error{}, detached: map[string]string{}, envSeen: map[string]time.Time{}, caGone: map[string]time.Time{}, prov: map[string]int{}, subs: map[chan struct{}]struct{}{}, kick: make(chan struct{}, 1), peerSentAt: map[string]string{}, peerApplyErr: map[string]string{}, peerHits: map[string]map[string]*hitTrack{}, peerSeen: map[string]*deniedTrack{}}
	s.leaves, s.roots, s.trusts, s.authSeen = newLeafCache(), map[string]rootInfo{}, map[string]trustView{}, map[string]string{}
	var rulesPath, auditPath, secretsPath, clientsPath string
	if o.Dir != "" {
		rulesPath, auditPath = pathJoin(o.Dir, "egress.json"), pathJoin(o.Dir, "egress-audit.jsonl")
		secretsPath = pathJoin(o.Dir, "egress-secrets.json")
		clientsPath = pathJoin(o.Dir, "egress-clientcerts.json")
	}
	var err error
	if s.secrets, err = OpenSecrets(secretsPath); err != nil {
		o.Log.Error("egress: " + err.Error())
	}
	if s.clients, err = OpenClientCerts(clientsPath); err != nil {
		o.Log.Error("egress: " + err.Error())
	}
	var migrated int
	if s.installed, migrated, err = openInstalled(o.Dir); err != nil {
		o.Log.Error("egress: " + err.Error())
	}
	if s.installedEnv, _, err = openInstalledIn(o.Dir, installedEnvFile, false); err != nil {
		o.Log.Error("egress: " + err.Error())
	}
	if migrated > 0 {
		o.Log.Info("egress: the daemon's own CA of HTTPS inspection (egress-ca.json) was removed: the environment's certs plugin keeps the CA now, and the machines that trusted the old one are given its root", "machines", migrated)
	}
	p, err := OpenPolicy(rulesPath, o.Config, o.Refuser, o.Now)
	if err != nil && p == nil {
		return nil, err
	}
	if err != nil {
		o.Log.Error("egress: " + err.Error())
	}
	s.policy = p
	p.onSave = func(ids map[string]bool) { s.secrets.Prune(ids) }
	p.setValues = s.secrets.Set
	s.audit = NewAudit(auditPath, o.Log, o.Now)
	s.audit.changes = o.Changes
	s.names = NewNames(o.Now)
	p.inspectOK = s.InspectUnavailable
	p.clientCertOK = s.clients.Has
	s.pending = newPendingSet(p, s.audit, o.Now, s.notify)
	s.dialer = o.Dialer
	if s.dialer == nil {
		s.dialer = &Dialer{Refuser: o.Refuser}
		applySeam(s.dialer, o.Log)
	}
	s.dialer.Refuser = o.Refuser
	return s, nil
}

func pathJoin(a, b string) string { return strings.TrimRight(a, "/") + "/" + b }

// Start begins keeping machines attached (a Service made for tests of the policy alone need not).
func (s *Service) Start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx)
	// Rules that last until a machine stops: the daemon can't know what happened to the machines while it was away.
	if n := s.policy.EndAllUntilStop(); n > 0 {
		s.audit.Note(Entry{Kind: LogExpire, Detail: fmt.Sprintf("%d rule(s) that last until a machine stops ended with the daemon's restart", n)})
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runResolvers(ctx)
	}()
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
			case <-s.kick:
			case <-t.C:
				s.policy.Sweep()
				s.policy.Flush()
				s.audit.Flush()
			}
		}
	}()
}

// Close stops the service. The agents keep their proxies; they answer "away" until the daemon is back.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for _, m := range s.machines {
		if m.cancel != nil {
			m.cancel()
		}
	}
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	s.gwMu.Lock()
	s.gwClosed = true
	for a, g := range s.gateways {
		g.close()
		delete(s.gateways, a)
	}
	s.gwMu.Unlock()
	s.wg.Wait()
	s.policy.Flush()
	s.audit.Close()
}

// Policy returns the rules (for tests and the daemon's wiring).
func (s *Service) Policy() *Policy { return s.policy }

// Names returns the table of recent lookups.
func (s *Service) Names() *Names { return s.names }

// ---- the safety caps ----

func (s *Service) cfg() Config { return s.policy.Config() }

func (s *Service) acquire(m *machine) bool {
	lim := s.cfg().Limits
	s.mu.Lock()
	defer s.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns >= connMax(m.name, lim) || s.total >= lim.ConnectionsTotal {
		return false
	}
	m.conns++
	s.total++
	return true
}

// connMax is how many connections one subject may have through the host at once: a machine's limit, or a plugin's own, which is lower.
func connMax(subject string, lim Limits) int {
	if provapi.IsPluginSubject(subject) {
		return min(PluginConnections, lim.ConnectionsPerMachine)
	}
	return lim.ConnectionsPerMachine
}

func (s *Service) release(m *machine) {
	s.mu.Lock()
	s.total--
	s.mu.Unlock()
	m.mu.Lock()
	m.conns--
	m.mu.Unlock()
}

// ---- time boxes (R4) ----

// SetProvisioning says that a machine is being provisioned (or no longer is): the rules that last `during: provision` apply
// meanwhile. Calls nest.
func (s *Service) SetProvisioning(env, machine string, on bool) {
	s.mu.Lock()
	k := mkey(env, machine)
	if on {
		s.prov[k]++
	} else if s.prov[k] > 0 {
		s.prov[k]--
		if s.prov[k] == 0 {
			delete(s.prov, k)
		}
	}
	s.mu.Unlock()
	s.notify()
}

func (s *Service) isProvisioning(env, machine string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prov[mkey(env, machine)] > 0
}

// ---- machines ----

func (s *Service) isProxy(i MachineInfo) bool {
	return i.Via == provapi.EgressProxy && s.cfg().Enabled
}

// Reconcile looks at the machines again: it attaches the proxy of those that are running in proxy mode, lets go of the ones
// that stopped or changed, and takes the proxy out of machines that left proxy mode.
func (s *Service) Reconcile(ctx context.Context) {
	if s.o.Host == nil {
		return
	}
	infos, err := s.o.Host.Machines(ctx)
	if err != nil {
		return // the engine is not ready; the next look tries again
	}
	s.syncPeers(ctx, infos)
	seen := map[string]bool{}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	for _, i := range infos {
		k := mkey(i.Env, i.Machine)
		seen[k] = true
		s.infos[k] = i
		m := s.machines[k]
		if m != nil && m.info.ID != i.ID {
			// Another machine under the same name: nothing of the old one carries over.
			if m.cancel != nil {
				m.cancel()
			}
			delete(s.machines, k)
			m = nil
		}
		if m == nil {
			m = &machine{svc: s, env: i.Env, name: i.Machine, info: i}
			m.applyRate()
			s.machines[k] = m
		}
		m.mu.Lock()
		was := m.wasRun
		m.info = i
		m.wasRun = i.Running
		m.mu.Unlock()
		if was && !i.Running {
			// The machine stopped: what was allowed until it stops ends, and the attachment with it.
			if n := s.policy.MachineStopped(i.Env, i.Machine); n > 0 {
				s.audit.Note(Entry{Kind: LogExpire, Env: i.Env, Machine: i.Machine, Detail: fmt.Sprintf("%d rule(s) that last until the machine stops ended", n)})
			}
		}
		wantMode := provapi.EgressNone
		switch {
		case s.isProxy(i):
			wantMode = provapi.EgressProxy
		case s.isTransparent(i):
			wantMode = provapi.EgressTransparent
		}
		want := wantMode != provapi.EgressNone && i.Running
		if m.cancel != nil && (!want || m.mode != wantMode) {
			m.cancel()
			m.cancel = nil
			m.mu.Lock()
			m.attached = false
			m.mu.Unlock()
		}
		if want && m.cancel == nil {
			cctx, cancel := context.WithCancel(ctx)
			m.cancel, m.mode = cancel, wantMode
			s.wg.Add(1)
			if wantMode == provapi.EgressProxy {
				go func() { defer s.wg.Done(); s.run(cctx, m) }()
			} else {
				go func() { defer s.wg.Done(); s.runTransparent(cctx, m) }()
			}
		}
		// A machine that does not use the proxy (any more) has its agent take the settings out, once each time it starts: the
		// agent restores what it was last told when it boots, which is a proxy the machine no longer has.
		if !i.Running {
			delete(s.detached, k)
		} else if !s.isProxy(i) && s.detached[k] != i.ID {
			s.detached[k] = i.ID
			go s.detach(ctx, i)
		}
	}
	for k, m := range s.machines {
		if !seen[k] {
			if m.cancel != nil {
				m.cancel()
			}
			delete(s.machines, k)
			delete(s.infos, k)
			delete(s.detached, k)
		}
	}
	// An environment whose last machine has been gone for a while was destroyed (a minute is long enough for an operation that
	// takes a machine out of the engine's view for a moment): what was said about it goes.
	now := s.now()
	present := map[string]bool{}
	for _, i := range infos {
		if provapi.IsPluginSubject(i.Machine) {
			continue // a plugin's container says nothing of whether the person's environment is still there
		}
		present[i.Env] = true
		s.envSeen[i.Env] = now
	}
	var gone []string
	for env, t := range s.envSeen {
		if !present[env] && now.Sub(t) > time.Minute {
			gone = append(gone, env)
			delete(s.envSeen, env)
		}
	}
	s.mu.Unlock()
	for _, env := range gone {
		s.ForgetEnvironment(env)
	}
	s.syncGateways(ctx, infos)
	s.syncCAs(ctx, infos, seen)
	s.notify()
}

func (s *Service) detach(ctx context.Context, i MachineInfo) {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.o.Host.Detach(dctx, i.Env, i.Machine); err != nil {
		s.mu.Lock()
		if s.detached[mkey(i.Env, i.Machine)] == i.ID {
			delete(s.detached, mkey(i.Env, i.Machine)) // try again at the next look
		}
		s.mu.Unlock()
		s.log.Debug("egress: could not take the proxy out of a machine", "environment", i.Env, "machine", i.Machine, "error", err)
	}
}

func (m *machine) set(state, reason string, st *api.EgressStatus) {
	m.mu.Lock()
	m.state, m.reason = state, reason
	if st != nil {
		m.guest = st
	}
	m.mu.Unlock()
}

// run keeps one machine's proxy attached while the machine runs in proxy mode.
func (s *Service) run(ctx context.Context, m *machine) {
	backoff := time.Second
	for ctx.Err() == nil {
		m.mu.Lock()
		info := m.info
		m.mu.Unlock()
		port := info.ProxyPort
		if port == 0 {
			port = api.DefaultProxyPort
		}
		p := api.EgressProxy{Port: port, NoProxy: info.NoProxy, HoldSeconds: s.cfg().HoldSeconds, ListenOnly: provapi.IsPluginSubject(m.name)}
		actx, cancel := context.WithTimeout(ctx, 60*time.Second)
		sess, st, err := s.o.Host.Attach(actx, m.env, m.name, p)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			switch {
			case errors.Is(err, host.ErrAgentTooOld):
				if provapi.IsPluginSubject(m.name) {
					m.set("down", "the agent in the plugin's container is too old to carry its way out (egress-listen/1): the image of the plugin has to be made again", nil)
				} else {
					m.set("down", "update the agent in the machine: it has no proxy yet (`wei up` updates it, or `wei update-agent`)", nil)
				}
				backoff = 30 * time.Second
			case errors.Is(err, host.ErrEgressUnsupported):
				m.set("unsupported", "this machine can't have the proxy: "+briefErr(err), nil)
				backoff = 60 * time.Second
			default:
				m.set("away", "the agent of the machine can't be reached yet: "+briefErr(err), nil)
			}
			s.notify()
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		if st != nil && st.State == api.EgressStateDown {
			m.set("down", st.Problem, st)
			_ = sess.Close()
			s.notify()
			if !sleep(ctx, 15*time.Second) {
				return
			}
			continue
		}
		m.mu.Lock()
		m.attached = true
		m.mu.Unlock()
		m.set("ok", "", st)
		s.audit.Note(Entry{Kind: LogAttach, Env: m.env, Machine: m.name, Detail: "the proxy is attached"})
		s.notify()
		sctx, scancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-sess.Done():
			case <-sctx.Done():
			}
			_ = sess.Close()
		}()
		s.serveControl(sctx, m, sess)
		scancel()
		_ = sess.Close()
		m.mu.Lock()
		m.attached = false
		m.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		// The machine's end of the stream went away (the machine stopped, or its agent did, and a stop of a few seconds is
		// no less a stop): what was allowed until it stops ends.
		if n := s.policy.MachineStopped(m.env, m.name); n > 0 {
			s.audit.Note(Entry{Kind: LogExpire, Env: m.env, Machine: m.name, Detail: fmt.Sprintf("%d rule(s) that last until the machine stops ended", n)})
		}
		m.set("away", "the control stream of the machine ended; attaching again", nil)
		s.notify()
		if !sleep(ctx, time.Second) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func briefErr(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ---- change events ----

// Subscribe returns a channel that has a value whenever the overview may have changed, and a function that ends the
// subscription.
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

// ---- spec rules ----

// RuleFromSpec makes a rule of a spec's rule (the machine's name is empty for a rule of the environment).
func RuleFromSpec(r provapi.EgressRuleSpec, machine string) Rule {
	out := Rule{Machine: machine, Action: r.Action, Host: r.Host, Proto: r.Proto, Ports: slices.Clone(r.Ports), Protocol: r.Protocol, ECH: r.ECH,
		Methods: slices.Clone(r.Methods), PathPrefixes: slices.Clone(r.PathPrefixes), Inspect: r.Inspect, ClientCert: string(r.ClientCert), During: r.During, UntilStop: r.UntilStop, Duration: r.ExpiresIn}
	if out.Action == "" {
		out.Action = Allow
	}
	if out.Proto == "" {
		out.Proto = "tcp"
	}
	return out
}

// SetRates records the byte rate each machine's spec asks for (`bytes_per_second`; 0 or absent: none) and applies it to the
// connections that are open. Machines of the environment that are not named lose theirs.
func (s *Service) SetRates(env string, bps map[string]int64) {
	s.policy.SyncRates(env, bps)
	s.mu.Lock()
	ms := make([]*machine, 0, len(s.machines))
	for _, m := range s.machines {
		if m.env == env {
			ms = append(ms, m)
		}
	}
	s.mu.Unlock()
	for _, m := range ms {
		m.applyRate()
	}
	s.notify()
}

// NoteTraffic writes an entry of the traffic audit as the proxy does. It is for tests of the clients of the audit (the CLI), which have no
// traffic to make one.
func (s *Service) NoteTraffic(e Entry) { s.audit.Note(e) }

// SyncSpec replaces the rules the Vagrantfile gives, as a set per machine: machines lists the rules of each machine that the
// spec has, and the rules of a machine that it no longer has are dropped. It returns the problems of rules that were not kept.
func (s *Service) SyncSpec(env string, machines map[string][]provapi.EgressRuleSpec, ask map[string]bool) []error {
	var problems []error
	before := s.specRules(env)
	for name, a := range ask {
		if was := s.policy.Asks(env, name); was != a {
			if a {
				s.audit.Change(env, "ask", name, name, provapi.ByVagrantfile, provapi.OutcomeOK, "the Vagrantfile asks about this machine's new destinations again")
			} else {
				s.audit.Change(env, "ask", name, name, provapi.ByVagrantfile, provapi.OutcomeOK, "the Vagrantfile says nobody is asked about this machine's destinations (ask: false)")
			}
		}
		s.policy.SetAsk(env, name, a)
	}
	for name, rules := range machines {
		var rs []Rule
		for _, r := range rules {
			rs = append(rs, RuleFromSpec(r, name))
		}
		problems = append(problems, s.policy.SyncSpec(env, name, rs)...)
	}
	// machines that have left the spec
	for _, r := range s.policy.List(env) {
		if r.Source == SourceSpec {
			if _, ok := machines[r.Machine]; !ok {
				s.policy.SyncSpec(env, r.Machine, nil)
			}
		}
	}
	// The difference is what is logged, not the whole list: a Vagrantfile that is the same as last time says nothing.
	after := s.specRules(env)
	for _, k := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[k]; !ok {
			r := after[k]
			s.audit.Rule(env, "sync_add", r, provapi.ByVagrantfile, describeRule(r))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[k]; !ok {
			r := before[k]
			s.audit.Rule(env, "sync_remove", r, provapi.ByVagrantfile, describeRule(r))
		}
	}
	s.pending.Reevaluate(env)
	s.rulesChanged()
	return problems
}

// SyncDaemon gives a machine the rules that the daemon itself has for it, and says nobody is asked about anything else (a
// destination that no rule covers is refused). It replaces the machine's earlier ones as a set and returns the problems of
// rules that were not kept. Nothing is written to the audit: what a build machine does is the build's business.
func (s *Service) SyncDaemon(env, machine string, rules []provapi.EgressRuleSpec) []error {
	s.policy.SetAsk(env, machine, false)
	var rs []DaemonRule
	for _, r := range rules {
		rs = append(rs, DaemonRule{Rule: RuleFromSpec(r, machine)})
	}
	problems := s.policy.SyncDaemonOwned(env, machine, "", rs, "catalog")
	s.pending.Reevaluate(env)
	s.rulesChanged()
	return problems
}

// SyncPluginDaemon gives a plugin the rules that the daemon makes for one of the plugin's features (a Gossip remote's host), as a set for the owner
// (`remote:origin`). label says it in the rule's `created_by`. A rule keeps its id while the owner and the position stay, and so the values
// of its headers; Values of a rule that are nil keep the values it has. The change goes in the person's change log as the daemon's; the values
// are in no line. The errors are of rules that were not kept (the cap, a destination that is never reachable).
func (s *Service) SyncPluginDaemon(env, plugin, owner, label string, rules []DaemonRule, what string) []error {
	subject := provapi.PluginSubject(plugin)
	for i := range rules {
		rules[i].Machine = subject
	}
	before := s.policy.DaemonRules(env, subject, owner)
	problems := s.policy.SyncDaemonOwned(env, subject, owner, rules, label)
	after := s.policy.DaemonRules(env, subject, owner)
	if len(problems) == 0 {
		switch {
		case len(before) == 0 && len(after) > 0:
			s.audit.Change(env, "daemon_add", after[0].Host, subject, provapi.ByDaemon, provapi.OutcomeOK, what+": "+describeRule(after[0])+" [rule "+after[0].ID+"]")
		case len(after) == 0 && len(before) > 0:
			s.audit.Change(env, "daemon_remove", before[0].Host, subject, provapi.ByDaemon, provapi.OutcomeOK, what+": the rule for "+before[0].Host+" was removed [rule "+before[0].ID+"]")
		case len(after) > 0 && describeRule(before[0]) != describeRule(after[0]):
			s.audit.Change(env, "daemon_change", after[0].Host, subject, provapi.ByDaemon, provapi.OutcomeOK, what+": "+describeRule(after[0])+" [rule "+after[0].ID+"]")
		}
	} else {
		s.audit.Change(env, "daemon_add", "", subject, provapi.ByDaemon, provapi.OutcomeFailed, what+": the rule was not kept: "+problems[0].Error())
	}
	s.pending.Reevaluate(env)
	s.rulesChanged()
	return problems
}

// DaemonHasValues says whether the rules the daemon made for an owner of a plugin have every header value they name (the values live in the secrets file
// only: a plugin whose data was deleted lost them with its rules, and the feature that made the rule learns it here).
func (s *Service) DaemonHasValues(env, plugin, owner string) bool {
	rules := s.policy.DaemonRules(env, provapi.PluginSubject(plugin), owner)
	n := 0
	for _, r := range rules {
		for _, h := range r.Credentials {
			if !s.secrets.Has(r.ID, h) {
				return false
			}
			n++
		}
	}
	return n > 0
}

// DaemonRuleOf is the first rule of an owner of a plugin: its id, and why it is not in force ("" when it is).
func (s *Service) DaemonRuleOf(env, plugin, owner string) (id, state string, ok bool) {
	rules := s.policy.DaemonRules(env, provapi.PluginSubject(plugin), owner)
	if len(rules) == 0 {
		return "", "", false
	}
	return rules[0].ID, s.policy.RuleState(rules[0]), true
}

// DropPluginDaemon removes the rules of an owner of a plugin (a remote was removed).
func (s *Service) DropPluginDaemon(env, plugin, owner, what string) {
	subject := provapi.PluginSubject(plugin)
	before := s.policy.DaemonRules(env, subject, owner)
	if s.policy.DropDaemon(env, subject, owner) > 0 {
		s.audit.Change(env, "daemon_remove", before[0].Host, subject, provapi.ByDaemon, provapi.OutcomeOK, what+": the rule for "+before[0].Host+" was removed [rule "+before[0].ID+"]")
		s.pending.Reevaluate(env)
		s.rulesChanged()
	}
}

// ForgetPlugin removes everything the service holds of a plugin's way out: its rules, its declared set, its questions and what it counted. The
// plugin's own data is the plugin service's.
func (s *Service) ForgetPlugin(env, plugin string) {
	subject := provapi.PluginSubject(plugin)
	if n := s.policy.DropSubject(env, subject); n > 0 {
		s.audit.Change(env, "forget_plugin", "", subject, provapi.ByDaemon, provapi.OutcomeOK, fmt.Sprintf("the plugin %s is gone: its %d rule(s) were removed", plugin, n))
	}
	s.pending.ForgetSubject(env, subject)
	s.names.Forget(env, subject)
	s.mu.Lock()
	k := mkey(env, subject)
	if m := s.machines[k]; m != nil && m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	delete(s.machines, k)
	delete(s.infos, k)
	s.mu.Unlock()
	s.rulesChanged()
}

// ForgetQuietly drops the rules, questions and lookups of an environment of the daemon's own making, without a line in the
// log of changes (ForgetEnvironment is for an environment that a person had).
func (s *Service) ForgetQuietly(env string) {
	s.policy.Forget(env)
	s.pending.Forget(env)
	s.names.Forget(env, "")
	s.audit.Forget(env)
	s.notify()
}

// specRules is the rules that the Vagrantfile of an environment gives, by machine and key.
func (s *Service) specRules(env string) map[string]Rule {
	out := map[string]Rule{}
	for _, r := range s.policy.List(env) {
		if r.Source == SourceSpec {
			out[r.Machine+"\x1f"+r.Key()] = r
		}
	}
	return out
}

// ForgetEnvironment drops everything about an environment: its rules, questions and lookups (its last machine is gone).
func (s *Service) ForgetEnvironment(env string) {
	// A daemon-owned environment (the catalog's build machines) is not one a person had: it has no line in the log of changes.
	if n := len(s.policy.List(env)); n > 0 && !provapi.IsDaemonOwned(env) {
		s.audit.Change(env, "forget_environment", "", "", "daemon", provapi.OutcomeOK, fmt.Sprintf("the environment is gone: its %d rule(s) were removed", n))
	}
	s.policy.Forget(env)
	s.peerSentMu.Lock()
	delete(s.peerSentAt, env)
	delete(s.peerApplyErr, env)
	delete(s.peerHits, env)
	delete(s.peerSeen, env)
	s.peerSentMu.Unlock()
	s.clients.dropEnv(env)
	s.leaves.forget(env)
	s.rootMu.Lock()
	delete(s.roots, env)
	s.rootMu.Unlock()
	s.trustMu.Lock()
	delete(s.trusts, env)
	s.trustMu.Unlock()
	s.forgetGrants(env)
	s.cards.mu.Lock()
	s.cards.cards = slices.DeleteFunc(s.cards.cards, func(c *upstreamCard) bool { return c.env == env })
	s.cards.mu.Unlock()
	s.pending.Forget(env)
	s.names.Forget(env, "")
	s.audit.Forget(env)
	s.notify()
}

// ---- the API's view ----

func idnaUnicode(name string) string {
	if name == "" || !strings.Contains(name, "xn--") {
		return ""
	}
	u, err := idna.Lookup.ToUnicode(name)
	if err != nil || u == name {
		return ""
	}
	return cleanLog(u, 253)
}

// apiRule is a rule as the API says it: what is set of its credentials, never their values.
func (s *Service) apiRule(r Rule) provapi.EgressRule {
	out := toAPIRule(s.policy, r)
	for _, h := range r.Credentials {
		out.Credentials = append(out.Credentials, provapi.EgressCredential{Header: h, Set: s.secrets.Has(r.ID, h)})
	}
	out.ClientCertMissing = r.ClientCert != "" && !s.clients.Has(r.Env, r.ClientCert)
	return out
}

func toAPIRule(p *Policy, r Rule) provapi.EgressRule {
	out := provapi.EgressRule{ID: r.ID, Environment: provapi.Name(r.Env), Machine: provapi.Name(r.Machine), Action: r.Action, Host: r.Host, Proto: r.Proto,
		Ports: r.Ports, Protocol: r.Protocol, ECH: r.ECH, Methods: r.Methods, PathPrefixes: r.PathPrefixes, Inspect: r.Inspect, ClientCert: provapi.Name(r.ClientCert), During: r.During, UntilStop: r.UntilStop,
		Source: r.Source, Once: r.Once, CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, Hits: r.Hits}
	if out.Ports == nil {
		out.Ports = []int{}
	}
	if n, ok := provapi.PluginOfSubject(r.Machine); ok {
		out.Machine, out.Plugin = "", provapi.Name(n)
	}
	if !r.Expires.IsZero() {
		t := r.Expires
		out.ExpiresAt = &t
	}
	if !r.LastHit.IsZero() {
		t := r.LastHit
		out.LastHit = &t
	}
	out.State, _, _ = strings.Cut(p.RuleState(r), ":")
	if out.State == "" && !r.Expires.IsZero() && !p.now().Before(r.Expires) {
		out.State = "expired"
	}
	return out
}

func (s *Service) toAPIPending(p Pending) provapi.EgressPending {
	out := provapi.EgressPending{ID: p.ID, Environment: provapi.Name(p.Env), Machines: p.Machines, Destination: p.Dest, Unicode: idnaUnicode(p.Dest),
		Names: p.Names, ClaimedName: p.Claimed, Port: p.Port, Proto: p.Proto, Via: string(orVia(p.Via)), Kind: p.Kind, State: p.State, Attempts: p.Attempts,
		FirstAt: p.FirstAt, LastAt: p.LastAt, ExpiresAt: p.ExpiresAt, Decision: p.Decision, Scope: p.Scope, DecidedBy: p.By, Suggestions: []provapi.EgressSuggestion{}}
	var machines []string
	for _, m := range out.Machines {
		if n, ok := provapi.PluginOfSubject(m); ok {
			out.Plugins = append(out.Plugins, n)
		} else {
			machines = append(machines, m)
		}
	}
	out.Machines = machines
	if out.Machines == nil {
		out.Machines = []string{}
	}
	if p.Addr.IsValid() {
		out.Address = p.Addr.String()
	}
	if p.Program != nil {
		out.Program = &provapi.EgressProgram{Name: p.Program.Name, PID: p.Program.PID, User: p.Program.User}
	}
	if p.State != StateMuted {
		for _, r := range Suggestions(p) {
			label := r.Host
			if len(r.Ports) == 1 {
				label += fmt.Sprintf(":%d", r.Ports[0])
			} else {
				label += " (any port)"
			}
			out.Suggestions = append(out.Suggestions, provapi.EgressSuggestion{Host: r.Host, Ports: orEmpty(r.Ports), Label: label})
		}
	} else {
		out.Destination = p.Dest
	}
	return out
}

func orVia(v provapi.EgressVia) provapi.EgressVia {
	if v == "" {
		return provapi.EgressProxy
	}
	return v
}

func orEmpty(p []int) []int {
	if p == nil {
		return []int{}
	}
	return p
}

// Overview is GET /egress.
func (s *Service) Overview() provapi.EgressOverview {
	cfg := s.cfg()
	pend := []provapi.EgressPending{}
	for _, p := range s.pending.List("") {
		pend = append(pend, s.toAPIPending(p))
	}
	via := slices.Clone(s.o.AllowVia)
	if via == nil {
		via = []string{"proxy", "transparent"}
	}
	return provapi.EgressOverview{
		Enabled: cfg.Enabled,
		Helper:  s.helper(),
		Settings: provapi.EgressSettings{ForceIsolation: nz(s.o.ForceIsolation), AllowVia: via, AllowOpenPeers: !s.o.ForbidOpenPeers, Ask: cfg.Ask, HoldSeconds: cfg.HoldSeconds,
			OnceSeconds: cfg.OnceSeconds, InspectWaitSeconds: int(cfg.InspectWait() / time.Second), SpecRules: cfg.SpecRules, CapSet: cfg.Cap.Set(),
			BytesPerSecond: int64(cfg.Limits.BytesPerSecond), DNSGate: cfg.DNSGate},
		Pending: pend, RulesRevision: s.policy.Revision(), Authorities: s.Authorities(), UpstreamRequests: s.UpstreamRequests(""),
	}
}

// helper says whether the host can carry the transparent way out: the program that holds its firewall rules (wei-isolate) and the
// kernel's parts. The proxy needs nothing of the kind.
func (s *Service) helper() provapi.EgressHelper {
	if s.o.Host == nil {
		return provapi.EgressHelper{State: "unsupported", Message: "this daemon has no engine to isolate machines with; the proxy needs no helper program"}
	}
	if why := s.transparentWhy(context.Background()); why != "" {
		return provapi.EgressHelper{State: "unsupported", Message: "the transparent way out is not available: " + why + ". Machines with isolation alone, and `via: proxy`, are not affected"}
	}
	msg := "wei-isolate holds the transparent way out's firewall rules (redirect, resolver, source binding)"
	if why := s.peerFilterWhy(context.Background()); why != "" {
		msg += ". Filtered peers are not available: " + why + "; a machine with isolation peers needs peer_network open, or isolation alone"
	} else {
		msg += " and pins the ports of filtered peers"
		if why := s.peerRoutedWhy(context.Background()); why != "" {
			msg += ". Routed peers are not available: " + why
		} else {
			msg += ", and routes between the machines of routed peers"
		}
	}
	return provapi.EgressHelper{State: "ok", Message: msg}
}

func nz(i provapi.Isolation) provapi.Isolation {
	if i == "" {
		return provapi.IsolationNone
	}
	return i
}

// Environment is GET /environments/{env}/egress.
func (s *Service) Environment(env string) provapi.EgressEnvironment {
	out := provapi.EgressEnvironment{Environment: provapi.Name(env), Rules: []provapi.EgressRule{}, Pending: []provapi.EgressPending{}, Machines: []provapi.EgressMachine{}, Plugins: []provapi.EgressPlugin{}, UpstreamRequests: s.UpstreamRequests(env)}
	out.Authority = s.AuthorityOf(env)
	out.Inspection = s.InspectionSettings(env)
	for _, r := range s.policy.List(env) {
		out.Rules = append(out.Rules, s.apiRule(r))
	}
	for _, p := range s.pending.List(env) {
		out.Pending = append(out.Pending, s.toAPIPending(p))
	}
	s.mu.Lock()
	var infos []MachineInfo
	for _, i := range s.infos {
		if i.Env == env {
			infos = append(infos, i)
		}
	}
	s.mu.Unlock()
	sort.Slice(infos, func(i, j int) bool { return infos[i].Machine < infos[j].Machine })
	for _, i := range infos {
		if provapi.IsPluginSubject(i.Machine) {
			out.Plugins = append(out.Plugins, s.pluginView(i, false))
			continue
		}
		out.Machines = append(out.Machines, s.machineView(i))
	}
	if ca := s.CA(env); ca.Present || ca.InUse {
		out.CA = &ca
	}
	return out
}

// MachineEgress is GET .../machines/{machine}/egress. ok is false for a machine that is not isolated or not known to the
// service yet (the caller says "not found" only when the machine does not exist at all).
func (s *Service) MachineEgress(env, name string) (provapi.EgressMachine, bool) {
	s.mu.Lock()
	i, ok := s.infos[mkey(env, name)]
	s.mu.Unlock()
	if !ok {
		return s.resolverOnly(env, name) // a machine that is not isolated has a resolver, and no more of this
	}
	return s.machineView(i), true
}

func (s *Service) machineView(i MachineInfo) provapi.EgressMachine {
	out := provapi.EgressMachine{Environment: provapi.Name(i.Env), Machine: provapi.Name(i.Machine), Isolation: i.Isolation, Via: i.Via, ViaDefault: i.ViaDefault, PeerNetwork: i.PeerNetwork,
		ProxyPort: i.ProxyPort, Address: i.Address, Gateway: i.Gateway, State: "off", Lookups: []provapi.EgressLookup{}}
	if out.ProxyPort == 0 && i.Via == provapi.EgressProxy {
		out.ProxyPort = api.DefaultProxyPort
	}
	out.Inspection = s.inspectionView(i)
	out.EnvironmentTrust = s.environmentTrustView(i)
	out.Resolver = s.resolverView(i.Env, i.Machine)
	out.BytesPerSecond = s.policy.Rate(i.Env, i.Machine)
	for _, l := range s.names.Recent(i.Env, i.Machine) {
		out.Lookups = append(out.Lookups, provapi.EgressLookup{Name: l.Name, Answers: addrList(l.Answers), At: l.At})
	}
	if until, ok := s.pending.Muted(i.Env, i.Machine); ok {
		out.Muted = true
		out.MutedUntil = &until
	}
	s.mu.Lock()
	m := s.machines[mkey(i.Env, i.Machine)]
	s.mu.Unlock()
	switch {
	case i.Via != provapi.EgressProxy && i.Via != provapi.EgressTransparent:
		out.State = "off"
		return out
	case !s.cfg().Enabled:
		out.State, out.Reason = "off", "the daemon's configuration turns the feature off (egress.enabled)"
		return out
	case !i.Running:
		out.State = "stopped"
	}
	if m == nil {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out.Connections = m.conns
	out.Counters = provapi.EgressCounters{Allowed: m.nAllowed.Load(), Denied: m.nDenied.Load(), Refused: m.nRefused.Load(), Limited: m.nLimit.Load(),
		Failed: m.nFailed.Load(), Restricted: m.nRestricted.Load(), BytesIn: m.bytes.in.Load(), BytesOut: m.bytes.out.Load()}
	if i.Running {
		out.State, out.Reason = m.state, m.reason
		if out.State == "" {
			out.State = "away"
			out.Reason = "not attached yet"
		}
	}
	if m.guest != nil {
		out.Settings, out.Warnings = m.guest.Settings, m.guest.Warnings
	}
	return out
}

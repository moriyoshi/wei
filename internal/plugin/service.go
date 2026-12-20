package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	agenthost "github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	machinepkg "github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/plugin/diskwatch"
	"github.com/moriyoshi/wei/internal/plugin/fetch"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
	"github.com/moriyoshi/wei/internal/relay"
	"github.com/moriyoshi/wei/internal/service"
)

// Volumes is what the plugin service needs of the volumes service (internal/volumes): the plugin's data is a volume of the environment.
type Volumes interface {
	EnsurePluginVolume(ctx context.Context, env, name, plugin string, quota int64) (pool, source string, err error)
	RemovePluginVolume(ctx context.Context, env, name, plugin string) error
	// PluginVolume says whether the volume exists (made by that plugin and ready).
	PluginVolume(env, name, plugin string) (pool, source string, ok bool)
	// EnsurePluginShare is EnsurePluginVolume for a volume of a template: mode is the octal mode of its root folder when it is made ("" for Incus's).
	EnsurePluginShare(ctx context.Context, env, name, plugin string, quota int64, mode string) (pool, source string, err error)
	// SetPluginMembers makes exactly these machines the members of a volume of the plugin's (the daemon's rule; no one else gives members to it). The
	// machines that can't have it are returned with the reason.
	SetPluginMembers(ctx context.Context, env, name, plugin string, members []api.VolumeMemberSpec) (unsupported map[string]string, err error)
	// ListPluginVolumes lists the names of the volumes of the environment that the plugin made.
	ListPluginVolumes(env, plugin string) []string
	// SyncPluginSkills makes the environment's skill volumes of the plugin exactly the skills in tree (skill, file, bytes): the daemon's own copy of the
	// plugin's package, given read-only to every machine of the environment (skills.go). RemovePluginSkills takes them all away.
	SyncPluginSkills(ctx context.Context, env, plugin string, tree map[string]map[string][]byte) error
	RemovePluginSkills(ctx context.Context, env, plugin string) error
}

// Specs is where the plugin service reads the specs of the environments from, to replay them at start (service.Service.SyncSpec): the engine.
type Specs interface {
	ListEnvironments(ctx context.Context) ([]api.Environment, error)
	GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error)
}

// Options configure a Service.
type Options struct {
	// Dir is the daemon's state directory: plugins.json is kept there. Empty: nothing is kept.
	Dir      string
	Engine   engine.Plugger
	Registry *Registry
	Volumes  Volumes
	// Specs, when set, is read at Start: every environment's spec is told to SyncSpec again (a spec accepted before a restart is not forgotten).
	Specs   Specs
	Changes *changelog.Log
	Log     *slog.Logger
	Now     func() time.Time
	// ReconcileEvery is how often the plugins are looked at again (default 2 s).
	ReconcileEvery time.Duration
	// Grace is how long a plugin's container runs on after the last running machine of its environment stopped (default 20 s): the plugin
	// runs for the machines, and a machine that restarts at once finds it there.
	Grace time.Duration
	// MaxFastFailures is how many starts in a row that fail within FastFailure end the retrying (default 5); the plugin is then in the state
	// error until a person enables it again.
	MaxFastFailures int
	FastFailure     time.Duration
	// HealthEvery is how often a running plugin's health is asked for (default 10 s; it is looked at every ReconcileEvery, so no more often than
	// that), and HealthTimeout how long the plugin has to answer (default 3 s). The plugin is also asked right after it starts, and on demand.
	HealthEvery   time.Duration
	HealthTimeout time.Duration
	// HostArch is the architecture of this computer as Go says it ("amd64"); the box of a plugin's image must be for it. Default: this process's (runtime.GOARCH).
	HostArch string
	// HostMiB, when set, says how much memory this computer has, in MiB (0: it can't say). A plugin that ships with the daemon is given it as WEI_HOST_MEMORY_MIB.
	HostMiB func() int64
	// StartTimeout is how long a started process may take to answer (default 60 s).
	StartTimeout time.Duration
	// Backoff is the wait before a start after a failure: Backoff * 2^(failures-1), at most BackoffMax (defaults 1 s and 30 s). The daemon
	// takes the four numbers (MaxFastFailures, FastFailure, Backoff, BackoffMax) from the configuration's plugins.restart.
	Backoff    time.Duration
	BackoffMax time.Duration
	Mux        mux.Config
	// DiskGuessEvery is how often the pool's use is read for the guess of a soft disk limit (default 2 s).
	DiskGuessEvery time.Duration
	// PackageDir is where third-party packages are kept (<state>/plugin-packages); empty: the daemon takes none. ThirdParty is the policy
	// (config `plugins.third_party`), read each time it is needed so that a reload takes effect. Program returns the daemon's static program, which
	// a package's image is given twice (as init and as shim).
	PackageDir string
	ThirdParty func() ThirdParty
	Program    func() ([]byte, error)
	// Egress is the egress service, through which a plugin that has a way out is judged (nil: none has one). EgressWait is how long a plugin's job waits
	// for its proxy to be attached before it starts anyway (default 15 s).
	Egress     Egress
	EgressWait time.Duration
	// GossipSigner returns what answers the callback sign.sshsig of the Gossip plugin (internal/gossipremote); nil, or one that returns nil: the callback
	// is refused. A function, since the service that signs is made after this one.
	GossipSigner func() GossipSigner
	// TrustCoverage returns what answers the callback egress.trust-coverage of the `certs` plugin (the egress service); nil, or one that returns nil: the
	// callback says the report is not available. A function, since the egress service is made after this one.
	TrustCoverage func() TrustCoverageSource
	// Fetcher is how the daemon downloads a package from an address (plugins.third_party.url_allow); nil: it fetches nothing.
	Fetcher *fetch.Fetcher
	// SinkStats says what the daemon's router delivered to a sink plugin (the card shows it); nil: nothing to show.
	SinkStats func(env, plugin string) []api.TelemetrySinkCounters
}

func (o *Options) defaults() {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ReconcileEvery <= 0 {
		o.ReconcileEvery = 2 * time.Second
	}
	if o.Grace <= 0 {
		o.Grace = 20 * time.Second
	}
	if o.MaxFastFailures <= 0 {
		o.MaxFastFailures = 5
	}
	if o.FastFailure <= 0 {
		o.FastFailure = 30 * time.Second
	}
	if o.HealthEvery <= 0 {
		o.HealthEvery = 10 * time.Second
	}
	if o.HealthTimeout <= 0 {
		o.HealthTimeout = 3 * time.Second
	}
	if o.EgressWait <= 0 {
		o.EgressWait = 15 * time.Second
	}
	if o.StartTimeout <= 0 {
		o.StartTimeout = 60 * time.Second
	}
	if o.Backoff <= 0 {
		o.Backoff = time.Second
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = 30 * time.Second
	}
	o.BackoffMax = max(o.BackoffMax, o.Backoff)
}

// wait is the time before the next start after the fast-th failure in a row.
func (o *Options) wait(fast int) time.Duration {
	d := o.Backoff
	for i := 1; i < fast && d < o.BackoffMax; i++ {
		d *= 2
	}
	return min(d, o.BackoffMax)
}

// Service runs the plugins of the environments.
type Service struct {
	service.Nop
	o   Options
	log *slog.Logger

	// mounts is, for each environment, the machines whose spec asks for the plugins' shared mount (shares.go); under mu. It is made from the specs
	// (SyncSpec, and again at Start), so a daemon that restarts has it back.
	mounts map[string][]string

	// op serializes the changes people make (enable, disable) and the steps that touch one plugin's container.
	op sync.Mutex

	mu      sync.Mutex
	data    stored
	rts     map[string]*rt // env + "/" + plugin
	closed  bool
	cancel  context.CancelFunc
	base    context.Context // the service's, for what outlives one step (the build of a box)
	subs    map[chan struct{}]struct{}
	wg      sync.WaitGroup
	jobSeq  atomic.Uint64
	started time.Time

	// pk is the store of third-party packages (packages.go); nil when the daemon keeps none. trust is the list of publishers' keys (signing.go).
	pk    *packages
	trust *trustList
	// diskMu guards the cached answer of whether the pool enforces disk limits.
	diskMu   sync.Mutex
	diskAt   time.Time
	diskKnow bool
	diskVal  bool
}

// rt is what the service holds of one enabled plugin of one environment while the daemon runs.
type rt struct {
	env string
	p   *Plugin
	m   Manifest // normalized
	// image is the plugin's image digest ("" when this build has no binaries for it).
	digest string
	hash   string

	// Under Service.mu.
	state, reason string
	since         time.Time
	restarts      int
	fast          int
	nextTry       time.Time
	jobID         string
	jobStart      time.Time
	idleSince     time.Time
	// wakeUntil is how long a read (or a forgetting) holds a stopped store up (storecall.go); forgetting says that a pump of tombstones runs.
	wakeUntil  time.Time
	forgetting bool
	ready      bool // the container is made for this hash and its volumes are attached
	busy       bool
	links      map[string]*link // by machine name
	// shares is what the plugin's volume templates came to the last time they were applied (shares.go): the machines they were made for, and why
	// a machine that asked for the shared mount does not have it. sharesKey says which selection that was.
	sharesKey    string
	shareReasons map[string]string
	// skillsKey says which skills were last given to the environment's machines (the SHA-256 of their files, skills.go); skillsErr is why the last try
	// failed, so that a failure is said once and tried again at each pass.
	skillsKey, skillsErr string
	cb                   *runner
	gates                map[string]*gate
	running              bool // the plugin's process was seen answering since the last start
	h                    health
	img                  imageRT // a box image's state (boximage.go)

	calls, refused, errs atomic.Uint64

	// dropped is the names of the response headers that the daemon dropped from this plugin's answers and has said so of (once each, at most
	// maxDroppedNames of them: a plugin can't make the log or this map grow by naming headers).
	dropMu  sync.Mutex
	dropped map[string]bool

	// cbGate limits what a third-party plugin may ask of the daemon (60 a minute); cbRefused counts the calls it was refused since the last line of
	// the change log about them (one line at most in a minute, with the count).
	cbGate     *gate
	cbRefused  int
	cbRefusedT time.Time

	// The soft disk limit (disk.go), under Service.mu: the watch, the last status it gave, why there is no watch (the daemon can't see the folders),
	// when to look again, and the exact count that found a folder over its limit (the plugin is parked: stopped and in the state error).
	dw        *diskRT
	diskLast  *diskwatch.Status
	diskNote  string
	diskNoted bool
	diskTry   time.Time
	over      *diskwatch.Over
	overDone  bool
}

const maxDroppedNames = 32

// dropper is what forward tells when it drops a header of the plugin's answer: the first time for each name it is logged, with the plugin's name.
func (s *Service) dropper(r *rt) func(string) {
	return func(name string) {
		name = http.CanonicalHeaderKey(oneLine(name, 60))
		r.dropMu.Lock()
		defer r.dropMu.Unlock()
		if r.dropped[name] || len(r.dropped) >= maxDroppedNames {
			return
		}
		if r.dropped == nil {
			r.dropped = map[string]bool{}
		}
		r.dropped[name] = true
		s.log.Warn("plugins: the daemon does not pass on this header of a plugin's answer (only Content-Type, Content-Disposition, Cache-Control, Expires, Pragma, ETag, Last-Modified and Retry-After are)",
			"environment", r.env, "plugin", r.m.Name, "header", name)
	}
}

// link is the relays of one machine of the environment for one plugin.
type link struct {
	machine string
	id      string // the machine instance's ID: another one is a machine made again
	user    string
	servers map[string]*relay.Server
	runs    map[string]*runner
	// ports is the port each relay was started with: a relay whose port a person changed is started again.
	ports  map[string]int
	state  map[string]string
	reason map[string]string
}

type runner struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func key(env, plugin string) string { return env + "/" + plugin }

// New makes the service and reads its records. It does not start anything: Start does.
func New(o Options) (*Service, error) {
	o.defaults()
	if o.Registry == nil {
		return nil, errors.New("plugin: no registry")
	}
	data, err := load(o.Dir)
	if err != nil {
		return nil, err
	}
	s := &Service{o: o, log: o.Log, data: data, rts: map[string]*rt{}, subs: map[chan struct{}]struct{}{}, started: o.Now(), mounts: map[string][]string{}}
	if err := s.initTrust(); err != nil {
		return nil, err
	}
	if err := s.initPackages(); err != nil {
		return nil, err
	}
	// A record of a plugin this daemon no longer ships stays in the file, untouched, and is not run: its data is a volume of the environment.
	for _, k := range data.keys() {
		if p := o.Registry.Get(k[1]); p != nil {
			rec := data.Plugins[k[0]][k[1]]
			if rec.Package != "" {
				// A name may have several packages: the environment runs the one it accepted, whichever was staged last.
				p = o.Registry.ByPackage(rec.Package)
			}
			if p == nil || (rec.Package != "") != (p.Package != nil) {
				// The name is another plugin's now (one that ships since, or another package): the record is not applied to it. Its data is a
				// volume of the environment and stays; a person turns the plugin on again under the plugin's own review.
				s.log.Warn("plugins: the name of a plugin an environment has is another plugin's now (name_conflict); it is left as it is", "environment", k[0], "plugin", k[1])
				continue
			}
			s.rts[key(k[0], k[1])] = s.newRT(k[0], p)
		} else {
			s.log.Warn("plugins: an environment has a plugin this daemon does not ship; it is left as it is", "environment", k[0], "plugin", k[1])
		}
	}
	return s, nil
}

func (s *Service) newRT(env string, p *Plugin) *rt {
	digest := p.Digest()
	return &rt{env: env, p: p, m: p.Manifest.Normalize(), digest: digest, hash: p.Manifest.Hash(digest), state: api.PluginStarting,
		links: map[string]*link{}, gates: map[string]*gate{}}
}

// Name implements service.Service.
func (s *Service) Name() string { return "plugins" }

// Start runs the loop that keeps the plugins as they are enabled.
func (s *Service) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel, s.base = cancel, ctx
	s.mu.Unlock()
	s.replaySpecs(ctx)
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

// Close stops the loop and every attachment. The plugins' containers are left running: they belong to the environment, and the daemon that
// starts next adopts them.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	cancel := s.cancel
	var runs []*runner
	for _, r := range s.rts {
		runs = append(runs, r.takeRunnersLocked()...)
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
	s.mu.Lock()
	var rts []*rt
	for _, r := range s.rts {
		rts = append(rts, r)
	}
	s.mu.Unlock()
	for _, r := range rts {
		s.stopDisk(r)
	}
	s.wg.Wait()
}

// takeRunnersLocked detaches every runner of the plugin and returns them; the caller cancels them and waits.
func (r *rt) takeRunnersLocked() []*runner {
	var out []*runner
	if r.cb != nil {
		out = append(out, r.cb)
		r.cb = nil
	}
	for _, l := range r.links {
		for n, ru := range l.runs {
			out = append(out, ru)
			delete(l.runs, n)
		}
	}
	return out
}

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

// Active says whether the plugin is enabled in the environment (the volumes service refuses a person's delete of its data then).
func (s *Service) Active(env, plugin string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Plugins[env][plugin] != nil
}

// HasPlugins says whether any plugin is on in the environment: a launched environment with one is not forgotten when its last machine is
// destroyed (the plugin and its data go with the environment's removal).
func (s *Service) HasPlugins(env string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data.Plugins[env]) > 0
}

// SyncSpec implements service.Service: the plugins the spec lists (`config.wei.plugins`) are proposals for a person, and a spec that came with
// running machines may bring the plugin's lifetime forward. It never turns a plugin on. It is idempotent, and it is replayed at start.
func (s *Service) SyncSpec(ctx context.Context, env string, spec *api.EnvironmentSpec) {
	if spec != nil {
		s.syncProposals(env, spec.Plugins)
		s.syncMounts(env, spec)
	}
	s.reconcileSoon(ctx)
}

// MachineGone implements service.Service: the machine's links go with it, and a plugin that has no machine left to run for follows.
func (s *Service) MachineGone(env, machine string) {
	s.reconcileSoon(context.Background())
}

// EnvironmentGone implements service.Service: the environment's plugin records go. The containers were removed before, by RemoveEnvironment
// (a volume can't be removed while a container has it, so the handler of the environment's deletion asks for that first).
func (s *Service) EnvironmentGone(env string) {
	s.mu.Lock()
	delete(s.data.Plugins, env)
	delete(s.data.Proposals, env)
	s.dropForgetsLocked(env, "")
	delete(s.mounts, env)
	for k, r := range s.rts {
		if r.env == env {
			delete(s.rts, k)
		}
	}
	_ = s.data.save(s.o.Dir)
	s.mu.Unlock()
	s.notify()
}

// now is the clock.
func (s *Service) now() time.Time { return s.o.Now() }

func (s *Service) note(env, action, plugin, by, outcome, detail string) {
	if s.o.Changes == nil {
		return
	}
	s.o.Changes.Add(api.ChangeEntry{Time: s.now().UTC(), Environment: env, Kind: api.ChangePlugin, Action: action, Subject: plugin, By: by, Outcome: outcome, Detail: detail})
}

// ---- the loop ----

// Reconcile looks at every enabled plugin once: it attaches the relays of the environment's running machines, and starts a step for each
// plugin that has something to do.
func (s *Service) Reconcile(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	ms, err := s.o.Engine.IntrospectMachines(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Debug("plugins: the machines could not be listed", "error", err)
		}
		return
	}
	type stop struct {
		env, machine, relay string
		r                   *runner
		detach              bool
	}
	var stops []stop
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	var steps []*rt
	var probes []*rt
	var starts []func()
	for _, r := range s.rts {
		seen := map[string]bool{}
		for _, m := range ms {
			if m.Env != r.env || !m.Running {
				continue
			}
			seen[m.Machine] = true
			l := r.links[m.Machine]
			if l != nil && l.id != m.ID {
				// The machine was made again under its name: its relays were of the old instance.
				for n, ru := range l.runs {
					stops = append(stops, stop{r.env, m.Machine, n, ru, false})
				}
				delete(r.links, m.Machine)
				l = nil
			}
			if l == nil {
				l = &link{machine: m.Machine, id: m.ID, user: m.User, servers: map[string]*relay.Server{}, runs: map[string]*runner{}, ports: map[string]int{}, state: map[string]string{}, reason: map[string]string{}}
				r.links[m.Machine] = l
			}
			l.user = m.User
			inScope := s.machineInScopeLocked(r, m.Machine)
			if !inScope {
				// The person did not accept the plugin for this machine (or took it back): it has no socket there.
				for n, ru := range l.runs {
					stops = append(stops, stop{r.env, m.Machine, n, ru, false})
					delete(l.runs, n)
				}
			}
			if m.User != "" && inScope {
				for _, rl := range s.relaysOfLocked(r) {
					if ru := l.runs[rl.Name]; ru != nil && l.ports[rl.Name] != rl.Listener.Port {
						// A person changed the port of the endpoint: the relay is made again on the new one.
						stops = append(stops, stop{r.env, m.Machine, rl.Name, ru, false})
						delete(l.runs, rl.Name)
					}
					if l.runs[rl.Name] == nil && !s.closed {
						starts = append(starts, s.startRelay(ctx, r, l, rl))
					}
				}
			}
		}
		for name, l := range r.links {
			if seen[name] {
				continue
			}
			// The machine stopped or is gone: its relays end with it (the agent removes a socket whose session ended).
			for n, ru := range l.runs {
				stops = append(stops, stop{r.env, name, n, ru, false})
			}
			delete(r.links, name)
		}
		if !r.busy {
			r.busy = true
			steps = append(steps, r)
		}
		if r.state == api.PluginRunning && !r.h.probing && !s.now().Before(r.h.nextProbe) {
			probes = append(probes, r)
		}
	}
	s.mu.Unlock()
	s.pumpForgets(ctx)
	for _, r := range probes {
		s.kickProbe(ctx, r)
	}
	for _, st := range stops {
		st.r.cancel()
	}
	for _, st := range stops {
		<-st.r.done
	}
	for _, f := range starts {
		f()
	}
	for _, r := range steps {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				r.busy = false
				s.mu.Unlock()
			}()
			s.step(ctx, r, ms)
		}()
	}
}

// reconcileSoon runs one Reconcile in the background, for a change a person made or that the daemon saw (the loop would find it at its next
// turn; this is sooner). The run belongs to the service: it is counted, so that Close waits for it, and it ends when the service does, though
// it keeps the values of ctx (the request's) and not its end. Called after Close, it does nothing. The count is taken under s.mu, with the check
// of closed, since a WaitGroup may not be added to from zero while Close waits on it.
func (s *Service) reconcileSoon(ctx context.Context) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	// The context ends with the service and not with this run: the relays that the run starts are attached under it and must outlive the run.
	ctx = context.WithoutCancel(ctx)
	if s.base != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		context.AfterFunc(s.base, cancel)
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		s.Reconcile(ctx)
	}()
}

// startRelay returns the function that starts the attachment of one relay of one machine (called outside the lock).
func (s *Service) startRelay(ctx context.Context, r *rt, l *link, rl Relay) func() {
	srv := l.servers[rl.Name]
	if srv == nil {
		srv = s.newRelayServer(r, relay.Who{Env: r.env, Machine: l.machine}, rl)
		l.servers[rl.Name] = srv
	}
	rctx, cancel := context.WithCancel(ctx)
	ru := &runner{cancel: cancel, done: make(chan struct{})}
	l.runs[rl.Name] = ru
	l.ports[rl.Name] = rl.Listener.Port
	machine, user := l.machine, l.user
	return func() {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer close(ru.done)
			s.runRelay(rctx, r, machine, user, rl, srv)
		}()
	}
}

func (s *Service) setLink(r *rt, machine, relayName, state, reason string) {
	s.mu.Lock()
	if l := r.links[machine]; l != nil {
		l.state[relayName], l.reason[relayName] = state, reason
	}
	s.mu.Unlock()
	s.notify()
}

// runRelay keeps one relay of one machine attached until ctx ends: the control session first, then the agent's socket, and again when the
// session ends (a machine whose agent restarted).
func (s *Service) runRelay(ctx context.Context, r *rt, machine, user string, rl Relay, srv *relay.Server) {
	delay := time.Second
	cfg := srv.Config(user, relayProtocol(rl))
	cfg.Port = rl.Listener.Port
	if rl.ZoneName {
		cfg.Host = r.m.Name + "." + machinepkg.Zone(r.env)
	}
	for ctx.Err() == nil {
		sess, err := s.o.Engine.RelayAttach(ctx, r.env, machine, rl.Name, cfg)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			wait := delay
			switch {
			case errors.Is(err, agenthost.ErrAgentTooOld):
				s.setLink(r, machine, rl.Name, api.PluginLinkUnsupported, "the agent in the machine is older than the daemon and has no relay/1 (it is updated at the next `up`)")
				wait = 30 * time.Second
			case errors.Is(err, agenthost.ErrRelayUnsupported):
				s.setLink(r, machine, rl.Name, api.PluginLinkUnsupported, "this machine can't have a relay ("+oneLine(err.Error(), 160)+")")
				wait = 60 * time.Second
			default:
				var ee *engine.Error
				if errors.As(err, &ee) {
					s.setLink(r, machine, rl.Name, api.PluginLinkWaiting, oneLine(ee.Message, 200))
				} else {
					s.setLink(r, machine, rl.Name, api.PluginLinkError, oneLine(err.Error(), 200))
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
		s.setLink(r, machine, rl.Name, api.PluginLinkConnected, "")
		srv.Serve(ctx, sess)
		_ = sess.Close()
		if ctx.Err() != nil {
			return
		}
		s.setLink(r, machine, rl.Name, api.PluginLinkWaiting, "the machine's agent ended the connection")
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func relayProtocol(rl Relay) string {
	if rl.Stream {
		return "stream"
	}
	return "http"
}

// ---- the step: the plugin's container and process ----

func (s *Service) setState(r *rt, state, reason string) {
	s.mu.Lock()
	changed := r.state != state || r.reason != reason
	if r.state != state {
		r.since = s.now()
	}
	r.state, r.reason = state, reason
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// step does what one plugin needs now: nothing, when it is running as it should.
func (s *Service) step(ctx context.Context, r *rt, ms []engine.IntrospectMachine) {
	if ctx.Err() != nil {
		return
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	if s.data.Plugins[r.env][r.m.Name] == nil || s.rts[key(r.env, r.m.Name)] != r {
		s.mu.Unlock() // disabled meanwhile
		return
	}
	state := r.state
	s.mu.Unlock()
	if r.p.Package != nil && (s.thirdPartyParked(ctx, r) || s.diskParked(ctx, r)) {
		return
	}
	s.syncEgress(r)
	s.syncSkills(ctx, r)
	want := slices.ContainsFunc(ms, func(m engine.IntrospectMachine) bool { return m.Env == r.env && m.Running }) || s.woken(r)
	if !want {
		s.stepIdle(ctx, r)
		return
	}
	s.mu.Lock()
	r.idleSince = time.Time{}
	nextTry := r.nextTry
	s.mu.Unlock()
	if state == api.PluginError {
		return
	}
	if s.now().Before(nextTry) {
		return
	}
	if r.digest == "" {
		s.setState(r, api.PluginError, "this build of the daemon has no image for the plugin ("+noImageWhy(r.p)+")")
		return
	}
	// Answering already (a daemon that restarted adopts what runs): nothing to do.
	if s.probe(ctx, r) {
		s.ensureCallback(ctx, r)
		s.syncShares(ctx, r)
		s.markRunning(r)
		return
	}
	s.mu.Lock()
	wasReady, jobID, jobStart := r.ready, r.jobID, r.jobStart
	if state == api.PluginRunning {
		// It answered and does not now: the process ended, or the container did.
		r.ready = false
	}
	s.mu.Unlock()
	if state != api.PluginRunning && !s.buildingBox(r) {
		s.setState(r, api.PluginStarting, "")
	}
	if !wasReady || state == api.PluginRunning {
		if err := s.ensure(ctx, r); err != nil {
			if errors.Is(err, errPluginGone) {
				return
			}
			var pe *permissionError
			if errors.As(err, &pe) {
				// Not a failure to retry: a person has to accept what the manifest requires now.
				s.setState(r, api.PluginError, pe.Error())
				return
			}
			if s.imageFailure(r, err) {
				return
			}
			s.failStart(ctx, r, "the container could not be made: "+oneLine(err.Error(), 200), false)
			return
		}
		if s.probe(ctx, r) {
			s.syncShares(ctx, r)
			s.markRunning(r)
			return
		}
	}
	if jobID != "" {
		js, err := s.o.Engine.PluginJobState(ctx, r.env, r.m.Name, jobID)
		if err == nil && js.State == "running" {
			if s.now().Sub(jobStart) > s.o.StartTimeout {
				s.failStart(ctx, r, "the plugin's process runs and does not answer on its port", true)
			}
			return
		}
		if err != nil && ctx.Err() == nil {
			s.log.Debug("plugins: the job could not be looked at", "environment", r.env, "plugin", r.m.Name, "error", err)
		}
		why := "the plugin's process ended"
		if err == nil && js.State == "exited" {
			why = fmt.Sprintf("the plugin's process ended (exit status %d)", js.ExitCode)
		}
		s.failStart(ctx, r, why, true)
		return
	}
	id := fmt.Sprintf("plugin-%s-%x", r.m.Name, s.now().UnixNano()/1e6+int64(s.jobSeq.Add(1)))
	argv := slices.Clone(r.m.Command)
	if r.p.Package != nil {
		argv = SandboxArgv(r.m, s.settingsOf(r.env, r.m.Name))
	}
	s.syncEgress(r)
	s.waitEgress(ctx, r)
	if err := s.o.Engine.PluginRun(ctx, r.env, r.m.Name, id, argv, s.jobEnvOf(r)); err != nil {
		s.failStart(ctx, r, "the plugin's process could not be started: "+oneLine(err.Error(), 200), false)
		return
	}
	s.mu.Lock()
	r.jobID, r.jobStart = id, s.now()
	s.mu.Unlock()
}

// markRunning records that the plugin answers.
func (s *Service) markRunning(r *rt) {
	s.mu.Lock()
	first := !r.running
	r.running = true
	r.ready = true
	if r.jobStart.IsZero() {
		r.jobStart = s.now()
	}
	// A plugin that has run for a while is not on its way to the error state: the failures it had before no longer count.
	if s.now().Sub(r.jobStart) > s.o.FastFailure {
		r.fast = 0
	}
	s.mu.Unlock()
	s.setState(r, api.PluginRunning, "")
	s.ensureDiskWatch(context.Background(), r)
	if first {
		s.note(r.env, "running", r.m.Name, "daemon", api.OutcomeOK, "")
		s.mu.Lock()
		r.h.nextProbe = time.Time{}
		s.mu.Unlock()
		s.kickProbe(context.Background(), r) // its health, right after it starts
	}
}

// failStart counts a start that did not work: the next one waits, and the MaxFastFailures-th in a row that fails fast ends the retrying.
func (s *Service) failStart(ctx context.Context, r *rt, why string, ended bool) {
	s.mu.Lock()
	ran := s.now().Sub(r.jobStart)
	if r.jobStart.IsZero() || ran < s.o.FastFailure {
		r.fast++
	} else {
		r.fast = 1
	}
	fast := r.fast
	r.jobID, r.running = "", false
	if ended || r.restarts > 0 || !r.jobStart.IsZero() {
		r.restarts++
	}
	r.jobStart = time.Time{}
	r.nextTry = s.now().Add(s.o.wait(fast))
	s.mu.Unlock()
	if fast >= s.o.MaxFastFailures {
		s.setState(r, api.PluginError, fmt.Sprintf("%s; it failed %d times in a row, so it is not started again until you enable it again", why, fast))
		s.note(r.env, "failed", r.m.Name, "daemon", api.OutcomeFailed, why)
		return
	}
	s.setState(r, api.PluginStarting, why+"; it is started again")
	s.note(r.env, "restart", r.m.Name, "daemon", api.OutcomeFailed, why)
}

// buildingBox says whether the plugin is starting because its box is being built (the reason says so, and stays while it does).
func (s *Service) buildingBox(r *rt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.state == api.PluginStarting && r.img.building
}

// imageFailure handles what ensure says about a box image. A box that is being built is a wait, not a failure; anything else about the image
// is the plugin's state error, with the code in front of the reason, and the plugin is not tried again until a person acts. It reports whether
// err was about the image.
func (s *Service) imageFailure(r *rt, err error) bool {
	var ie *imageError
	var ps imagecheck.Problems
	switch {
	case errors.As(err, &ie):
	case errors.As(err, &ps):
		ie = &imageError{state: api.PluginImageInvalid, detail: ps.Error()}
	default:
		return false
	}
	// The state first: whoever sees the image's state sees the plugin's reason with it.
	if ie.pending {
		s.setState(r, api.PluginStarting, ie.detail)
		s.setImage(r, ie.state, ie.detail)
		return true
	}
	s.setState(r, api.PluginError, cleanText(ie.reason(), api.MaxPluginReason))
	s.setImage(r, ie.state, ie.detail)
	s.note(r.env, "image", r.m.Name, "daemon", api.OutcomeFailed, cleanText(ie.reason(), api.MaxPluginReason))
	return true
}

// stepIdle is the step of a plugin with no running machine to run for: after the grace the container is stopped.
func (s *Service) stepIdle(ctx context.Context, r *rt) {
	s.mu.Lock()
	if r.idleSince.IsZero() {
		r.idleSince = s.now()
	}
	over := s.now().Sub(r.idleSince) >= s.o.Grace
	state := r.state
	s.mu.Unlock()
	if !over || state == api.PluginStopped {
		if state != api.PluginStopped && state != api.PluginRunning {
			s.setState(r, api.PluginStopped, "no machine of the environment is running")
		}
		return
	}
	if err := s.stopContainer(ctx, r); err != nil {
		s.log.Debug("plugins: the container could not be stopped", "environment", r.env, "plugin", r.m.Name, "error", err)
		return
	}
	s.stopDisk(r)
	s.mu.Lock()
	r.ready, r.running, r.jobID, r.jobStart = false, false, "", time.Time{}
	r.fast, r.nextTry = 0, time.Time{}
	var runs []*runner
	if r.cb != nil {
		runs = append(runs, r.cb)
		r.cb = nil
	}
	s.mu.Unlock()
	for _, ru := range runs {
		ru.cancel()
		<-ru.done
	}
	s.setState(r, api.PluginStopped, "no machine of the environment is running")
	s.note(r.env, "stop", r.m.Name, "daemon", api.OutcomeOK, "no machine of the environment is running")
}

func (s *Service) stopContainer(ctx context.Context, r *rt) error {
	insts, err := s.o.Engine.PluginInstances(ctx)
	if err != nil {
		return err
	}
	for _, in := range insts {
		if in.Env == r.env && in.Name == r.m.Name && in.Running {
			_, err := s.o.Engine.PluginEnsure(ctx, s.makeOf(r, nil, false))
			return err
		}
	}
	return nil
}

// makeOf is the instance the plugin is to have. disks may be nil for a stop.
func (s *Service) makeOf(r *rt, disks []engine.PluginDisk, run bool) engine.PluginMake {
	mk := engine.PluginMake{Env: r.env, Name: r.m.Name, Hash: s.instanceHash(r), Disks: disks, MemoryMiB: r.m.MemoryFor(s.settingsOf(r.env, r.m.Name)), CPUs: r.m.CPUs, Run: run}
	if r.p.Package != nil {
		mk.Package = r.p.Package.Digest
		mk.Sandbox = &engine.PluginSandbox{IDMapSize: IDMapSize, Processes: r.m.Processes + ProcessesForTheDaemon, RootDiskMiB: RootDiskMiB}
	}
	if r.m.Image.IsBox() {
		mk.Box = &engine.PluginBoxRef{Fingerprint: s.pinOf(r)}
	} else {
		mk.Image = s.imageOf(r)
	}
	return mk
}

func (s *Service) imageOf(r *rt) engine.PluginImage {
	if r.p.Package != nil {
		// A third party's image is the package's, rewritten (pkgfile.RewriteImage) into a file when the engine needs it: a stranger's image is not
		// held in memory. The alias is the package's digest, which the rewrite is a function of (with the daemon's program).
		return engine.PluginImage{Alias: imageAlias(r.p), Open: func() (readSeeker, error) { return s.openRewritten(r.p) }}
	}
	d := r.digest
	if len(d) > 12 {
		d = d[:12]
	}
	return engine.PluginImage{Alias: "wei-plugin/" + r.m.Name + "/" + d, Digest: r.digest, Open: func() (readSeeker, error) {
		b, _, err := r.p.Image()
		if err != nil {
			return nil, err
		}
		return newBytesReader(b), nil
	}}
}

// ensure makes the volumes and the container, and has the agent in it and the callback attached.
func (s *Service) ensure(ctx context.Context, r *rt) error {
	disks, err := s.disksOf(ctx, r)
	if err != nil {
		return err
	}
	return s.ensureWith(ctx, r, disks)
}

// disksOf makes the volumes the plugin's container is to have and says how: its data, and the volumes of its templates for the machines that ask
// for the shared mount.
func (s *Service) disksOf(ctx context.Context, r *rt) ([]engine.PluginDisk, error) {
	var disks []engine.PluginDisk
	for i, v := range r.m.Volumes {
		if !s.granted(r, permVolume(v.Name)) {
			return nil, &permissionError{permVolume(v.Name)}
		}
		pool, src, err := s.o.Volumes.EnsurePluginVolume(ctx, r.env, r.m.VolumeName(v), r.m.Name, v.QuotaBytes)
		if err != nil {
			return nil, err
		}
		disks = append(disks, engine.PluginDisk{Device: fmt.Sprintf("data%d", i), Pool: pool, Source: src, Path: v.Path})
	}
	return s.shareDisks(ctx, r, disks)
}

func (s *Service) ensureWith(ctx context.Context, r *rt, disks []engine.PluginDisk) error {
	var box *engine.PluginBoxRef
	if r.m.Image.IsBox() {
		var err error
		if box, err = s.boxRef(ctx, r); err != nil {
			return err
		}
	}
	mk := s.makeOf(r, disks, true)
	mk.Box = box
	if _, err := s.o.Engine.PluginEnsure(ctx, mk); err != nil {
		return err
	}
	if r.m.Image.IsBox() {
		if err := s.afterContainer(ctx, r); err != nil {
			return err
		}
	}
	s.mu.Lock()
	r.ready = true
	s.mu.Unlock()
	s.ensureCallback(ctx, r)
	return nil
}

// ensureCallback starts the callback relay of the plugin's container when its manifest has callbacks that were granted and it is not running (it
// is not after a daemon restart: the socket in the container went with the old daemon's control session, and a plugin that is found running is
// not started again).
func (s *Service) ensureCallback(ctx context.Context, r *rt) {
	s.mu.Lock()
	needCB := r.cb == nil && !s.closed && slices.ContainsFunc(r.m.Callbacks, func(c string) bool { return s.grantedLocked(r.env, r.m.Name, permCallback(c)) })
	var start func()
	if needCB {
		start = s.startCallback(ctx, r)
	}
	s.mu.Unlock()
	if start != nil {
		start()
	}
}

// probe says whether the plugin's API answers: one connection to its port through the agent in its container.
func (s *Service) probe(ctx context.Context, r *rt) bool {
	port := r.m.Port
	if port == 0 {
		for _, e := range r.m.Endpoints {
			if e.PluginPort != 0 {
				port = e.PluginPort
				break
			}
		}
	}
	if port == 0 {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := s.o.Engine.PluginDial(pctx, r.env, r.m.Name, port)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// dialPlugin opens a connection to a port of the plugin's container.
func (s *Service) dialPlugin(r *rt, port int) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) { return s.o.Engine.PluginDial(ctx, r.env, r.m.Name, port) }
}

var _ = agentapi.CheckRelayName

// thirdPartyOffReason is why a third-party plugin that is on is not run while the configuration has them off.
const thirdPartyOffReason = "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)"

// thirdPartyParked stops a third-party plugin while the policy says `off` (a daemon that started with it, or a reload that narrowed it): the
// container is stopped and the plugin is in the state error, with the reason. When the mode is turned on again it is started again. It reports
// whether the plugin is parked.
func (s *Service) thirdPartyParked(ctx context.Context, r *rt) bool {
	why := s.policyWhy(r.p)
	off := why != ""
	s.mu.Lock()
	parked := r.state == api.PluginError && (r.reason == thirdPartyOffReason || strings.HasPrefix(r.reason, policyParkPrefix))
	if !off && parked {
		r.fast, r.nextTry, r.restarts = 0, time.Time{}, 0
		r.state, r.reason, r.since = api.PluginStarting, "", s.now()
		s.mu.Unlock()
		s.notify()
		return false
	}
	s.mu.Unlock()
	if !off {
		return false
	}
	if !parked {
		s.stopDisk(r)
		_ = s.stopContainer(ctx, r)
		s.mu.Lock()
		runs := r.takeRunnersLocked()
		r.ready, r.running, r.jobID = false, false, ""
		s.mu.Unlock()
		for _, ru := range runs {
			ru.cancel()
			<-ru.done
		}
		s.setState(r, api.PluginError, why)
		s.note(r.env, "refuse", r.m.Name, "daemon", api.OutcomeFailed, why)
	}
	return true
}

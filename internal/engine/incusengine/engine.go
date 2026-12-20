// Package incusengine is the real engine: it implements engine.Engine on an
// Incus server. Incus is the source of truth. Everything the engine needs to
// remember about a machine lives on its instance as user.wei.* keys
// (see package machine), so the daemon can be restarted, or its state
// directory lost, without losing track of what exists. The only things kept
// elsewhere are environment specs and operation logs (package state) and the
// SSH keys of machines (a private key can't live in instance config).
package incusengine

import (
	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/internal/agentupdate"
	"net/netip"

	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/catalog/build"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/obihost"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/otlprouter"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winbuild"
)

// Options configures an Engine.
type Options struct {
	Incus  incus.API
	Agents incus.AgentProvider
	Ops    *operation.Manager
	Store  *state.Store
	Config config.Config
	Log    *slog.Logger

	// Reserved reports host ports no machine may forward: the web UI's and
	// Incus's own API port.
	Reserved func(ip string, port int, proto string) bool
	// SSHPortBase is where the search for the SSH forward's host port starts (0: 2222, Vagrant's). Tests
	// set another, so that they don't depend on what listens on the computer they run on.
	SSHPortBase int
	// PortInUse reports whether something on the host already listens. The
	// default tries to bind.
	PortInUse func(ip string, port int, proto string) bool
	// HostRoutes lists the host's IPv4 routes and interface addresses, to keep
	// private networks off subnets the host uses. Nil checks nothing.
	HostRoutes func() ([]machine.HostRoute, error)
	// PrepareFolder checks or creates a synced folder's host directory. It is
	// replaceable so tests don't depend on the host.
	PrepareFolder func(f api.SyncedFolder, owner api.Owner) error

	// Timing; zero values are the production defaults.
	StopTimeout  time.Duration // clean shutdown before the stop is forced
	PollInterval time.Duration // agent and readiness polling
	// FreeSpace reads free disk space for box downloads; nil means the real
	// file system.
	FreeSpace box.FreeSpace
	// WindowsBuilder builds boxes from Windows installation ISOs. Nil is the
	// real builder (package winbuild); tests and the fake engine bring their own.
	WindowsBuilder winbox.Builder
	ResyncEvery    time.Duration // full resynchronisation with Incus
	ServerEvery    time.Duration // usage refresh for server events
	RetryInterval  time.Duration // reconnecting to Incus
	// UndoWait and UndoPoll: how long, and how often, undoing a snapshot
	// retries removing a partial copy Incus still refuses to delete.
	UndoWait, UndoPoll time.Duration
	// RebootGrace is how long a machine may stay stopped, with Incus having
	// said nothing about a stop, before it is taken to have stopped for good
	// instead of rebooting (see life.go).
	RebootGrace time.Duration
	// UpgradeRetry is the pause before the first look at a guest agent that is
	// older than the daemon's, and the base of the pauses between the next
	// ones (agentupgrade.go). UpgradeHoldoff is how long an instance whose
	// upgrade kept failing is left alone.
	// UpgradeCheckEvery: how often the agent of a machine recorded as current
	// is asked what it is.
	UpgradeRetry, UpgradeHoldoff, UpgradeCheckEvery time.Duration
	// NetUpdate is the endpoint from which guest agents fetch their own update (internal/agentupdate); nil: none. The engine
	// keeps it listening on the bridges this daemon made, looking again every NetUpdateEvery (30 s).
	// Isolator makes the networks of isolated machines isolated on the host (the program wei-isolate; internal/isolate). Nil:
	// a machine that needs it is refused.
	Isolator isolate.Controller
	// PeerPolicy is the rules between the machines of an environment that the daemon keeps (internal/egress), sent to the host's firewall at each
	// start of a machine of a routed environment. nil: none.
	PeerPolicy func(env string) engine.PeerPolicy
	// USBSerial reads a USB device's serial number from the host (sysfs) by bus and device number: Incus's resources API reports every serial
	// number as empty. Nil: usbhost.SysfsSerial.
	USBSerial func(bus, addr uint64) string
	// Provisioning is told when a machine's provisioners start and end running (egress rules that last `during: provision`
	// apply meanwhile). Calls nest. Nil: nobody is told.
	Provisioning func(env, machine string, on bool)
	// MachineGone is told when a machine was destroyed (internal/service: the features that keep something for it let go). Nil: nobody.
	MachineGone func(env, machine string)
	// KeepsLaunched says whether an environment has something that only its removal may delete: a plugin that is on, or a plugin's data. A
	// launched environment whose last machine is destroyed is forgotten, unless this says yes: it stays, with no machine created, until a
	// person removes it (which stops the plugins and deletes their data). Nil: nothing is kept.
	KeepsLaunched func(env string) bool
	// SSHAgent gives the terminals and the provisioners of a machine an agent socket when the machine forwards its agent
	// (internal/sshagent). Nil: none.
	SSHAgent engine.SSHAgentHook
	// Volumes is the volume service (internal/volumes): the machines' disk devices for the volumes they are members of at build
	// time, and a word when a machine is gone. Nil: no volumes.
	Volumes machine.VolumeProvider
	// Credentials makes the credentials volume of a service machine and says when its agent has the files (internal/volumes). Nil: a
	// machine from a box of the catalog that is a service is refused at `up`.
	Credentials engine.ServiceCredentials
	// IncusConfig decides which keys of a machine's incus_config the instance gets (internal/incuscfg). Nil: all of them.
	IncusConfig engine.IncusConfigGate
	// Changes is the change log (internal/changelog): the engine writes what the guests tell it that changes a machine, such as the
	// state of its SSH server. Nil writes nothing.
	Changes *changelog.Log

	NetUpdate      *agentupdate.Service
	NetUpdateEvery time.Duration

	// Catalog is the catalog of boxes this engine builds from; nil is the one that ships with the daemon (catalog.Builtin).
	Catalog *catalog.Set
	// CatalogArch is the architecture the catalog builds for: amd64 or arm64; empty is this computer's.
	CatalogArch string
	// CatalogLimits are the time limits of the stages of a build of the catalog; nil is build.DefaultLimits.
	CatalogLimits map[build.Stage]time.Duration
	// BuildEgress isolates the machines that build the catalog's boxes (the egress service). Nil: such a build is refused.
	BuildEgress engine.BuildEgress

	// MetricsEvery is the time between samples of what the machines use
	// (default 15 seconds, longer with many machines; negative: no sampling).
	// MetricsMaxMachines bounds the memory the figures take (default 256).
	MetricsEvery       time.Duration
	MetricsMaxMachines int
	// LogStore keeps the logs of machines (nil: the daemon keeps none and the
	// API answers 501). The caller owns it and closes it after the engine.
	LogStore logstore.Store
	// OTLP is the router of the machines' OpenTelemetry to the OTLP sink plugins of their environments (internal/otlprouter): each request an
	// application of a machine with telemetry on made is handed to it, unread. nil: no sink (the daemon's own store, when there is one, keeps it).
	// The caller owns it and binds it to the plugin service, which is made after the engine.
	OTLP *otlprouter.Router
	// OBI is the helper that runs OpenTelemetry eBPF Instrumentation for containers on the host (internal/obihost; the program wei-obi). nil: this daemon has none,
	// and a container whose eBPF tracing is on says it is unsupported.
	OBI obihost.Controller
	// MinResyncGap is the least time between two full reads of Incus.
	MinResyncGap time.Duration
	// BusyWait and BusyPoll: how long, and how often, a change to an instance
	// is repeated while Incus says another operation holds it.
	BusyWait, BusyPoll time.Duration
}

func (o *Options) defaults() {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Config.ForwardAddress == "" {
		o.Config.ForwardAddress = "127.0.0.1"
	}
	if o.PortInUse == nil {
		probe := machine.HostProbe(nil)
		o.PortInUse = probe.InUse
	}
	if o.PrepareFolder == nil {
		o.PrepareFolder = machine.PrepareHostFolder
	}
	if o.StopTimeout <= 0 {
		o.StopTimeout = 30 * time.Second
	}
	if o.PollInterval <= 0 {
		o.PollInterval = time.Second
	}
	if o.ResyncEvery <= 0 {
		o.ResyncEvery = 30 * time.Second
	}
	if o.ServerEvery <= 0 {
		o.ServerEvery = 10 * time.Second
	}
	if o.UndoWait <= 0 {
		o.UndoWait = 30 * time.Second
	}
	if o.UndoPoll <= 0 {
		o.UndoPoll = 2 * time.Second
	}
	if o.MinResyncGap <= 0 {
		o.MinResyncGap = time.Second
	}
	if o.RebootGrace <= 0 {
		o.RebootGrace = 30 * time.Second
	}
	if o.BusyWait <= 0 {
		o.BusyWait = 60 * time.Second
	}
	if o.BusyPoll <= 0 {
		o.BusyPoll = 500 * time.Millisecond
	}
	if o.RetryInterval <= 0 {
		o.RetryInterval = 3 * time.Second
	}
	if o.UpgradeRetry <= 0 {
		o.UpgradeRetry = 10 * time.Second
	}
	if o.UpgradeCheckEvery <= 0 {
		o.UpgradeCheckEvery = 2 * time.Minute
	}
	if o.UpgradeHoldoff <= 0 {
		o.UpgradeHoldoff = time.Hour
	}
}

// Engine implements engine.Engine.
type Engine struct {
	hnMu        sync.Mutex // the hostnames of the specs (resolver.go)
	hnCache     map[string]hostnameEntry
	hnReads     atomic.Int64 // reads of a spec file for them, for tests
	cat         catalogEngine
	winGate     winbox.Gate
	winOnce     sync.Once
	winReal     *winbuild.Builder
	reclaimOnce sync.Once
	o           Options
	sampler     *sampler     // what the machines use (metrics.go)
	logs        *logMgr      // the logs of machines; nil without a store (logs.go)
	tel         *telMgr      // the OpenTelemetry of machines (telemetry.go); its store is the log store's when there is one, and sinks take it besides
	sshw        *sshWatchMgr // the SSH servers of machines (sshwatch.go)
	svcw        *serviceMgr  // the services of machines (service.go)
	log         *slog.Logger
	bus         *engine.StateBus
	pubMu       sync.Mutex        // guards pubLast
	pubLast     map[string][]byte // the last view of each environment that was published (publishEnv): an equal one is not sent again
	fwd         *machine.Forwarder

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// shutdown is set before the operation manager stops. Operations that end
	// because of it must leave their work as it is, so that they resume after
	// the restart; operations the user cancelled clean up after themselves.
	shutdown atomic.Bool
	// reconciling is set while a pass over leftovers of finished operations
	// is under way (see reconcile.go).
	reconciling atomic.Bool
	// boxTemps are the temporary copies the running operations make boxes from (boxfrom.go).
	boxTemps boxTemps
	// reconcileAgain asks the running pass for another one, for a leftover
	// that appeared after it had looked.
	reconcileAgain atomic.Bool

	// hooks are for tests that need to put something between two steps.
	hooks struct {
		afterLaunchStored func(env string)
		beforeForget      func(env string)
	}

	mu      sync.Mutex
	cache   map[string]*iapi.InstanceFull // our instances only
	ready   bool
	reason  string
	info    incus.ServerInfo
	pool    incus.PoolInfo
	lastSrv api.Server
	synced  bool
	issue   string // a host problem reported by the daemon

	// claims are host ports that planned machines will listen on but don't
	// yet, so two machines starting at once can't choose the same port.
	claims map[string]string
	// isoClaims are the addresses that machines being planned will have on their environment's isolated network
	// (environment, then instance), for the same reason.
	isoClaims map[string]map[string]netip.Addr

	// transMu makes working out an environment's transparent way out and sending it to the host's firewall one step, so that two
	// machines starting together can't each send a list that lacks the other's card.
	transMu sync.Mutex
	// portsMu is the same for the ports of filtered peers: the list of an environment's ports is made from the engine's view of its
	// instances and sent in one step.
	portsMu sync.Mutex

	portMu      sync.Mutex // makes choosing and claiming host ports one step
	netMu       sync.Mutex // serialises changes to managed networks
	pendingNets map[string]int

	// seq numbers reads of Incus; applied is the newest read stored per instance.
	seq     uint64
	applied map[string]uint64

	// guestAddrs is the address to dial for each running VM, from vmAddress.
	guestAddrs map[string]netip.Addr
	// bridges caches managed bridges' addresses; cleared on every full read.
	bridges  map[string]netip.Prefix
	lastSoon map[string]time.Time
	// life remembers what reads and events said of each instance (life.go).
	life map[string]*lifeInfo

	// fullMu serialises full reads and remembers when the last one began
	// (spaceFullReads).
	fullMu         sync.Mutex
	lastFull       time.Time
	lastFullWarned time.Time
	keyMu          sync.Mutex // serialises SSH key creation

	up agentUpgrades // agentupgrade.go
}

var _ engine.Engine = (*Engine)(nil)
var _ engine.LeavingReporter = (*Engine)(nil)

// New starts an engine. It returns at once; the connection to Incus is made
// in the background and may not exist yet.
func New(o Options) (*Engine, error) {
	o.defaults()
	if o.Incus == nil || o.Agents == nil || o.Ops == nil || o.Store == nil {
		return nil, errors.New("incusengine: Incus, Agents, Ops and Store are required")
	}
	if err := os.MkdirAll(keysDir(o.Store.Root()), 0o700); err != nil {
		return nil, err
	}
	o.Incus = incus.WithBusyRetry(incus.WithoutGuestContact(o.Incus), o.BusyWait, o.BusyPoll)
	e := &Engine{
		o: o, log: o.Log, bus: engine.NewStateBus(), fwd: machine.NewForwarder(o.Log),
		cache: map[string]*iapi.InstanceFull{}, claims: map[string]string{}, isoClaims: map[string]map[string]netip.Addr{}, pendingNets: map[string]int{},
		applied: map[string]uint64{}, guestAddrs: map[string]netip.Addr{}, bridges: map[string]netip.Prefix{}, pubLast: map[string][]byte{}, lastSoon: map[string]time.Time{},
		life: map[string]*lifeInfo{}, up: newAgentUpgrades(),
	}
	e.o.Agents = agentWatch{AgentProvider: o.Agents, e: e}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	o.Ops.SetResumeHook(e.resumeHook)
	o.Ops.Observe(e.onOperation)
	e.sshw = newSSHWatchMgr(e)
	e.svcw = newServiceMgr(e)
	e.wg.Add(4)
	go func() { defer e.wg.Done(); e.svcw.loop() }()
	go func() { defer e.wg.Done(); e.watch() }()
	go func() { defer e.wg.Done(); e.serverLoop() }()
	go func() { defer e.wg.Done(); e.sshw.loop() }()
	if o.LogStore != nil {
		e.logs = newLogMgr(e)
		e.wg.Add(1)
		go func() { defer e.wg.Done(); e.logs.loop() }()
	}
	// The OpenTelemetry of machines goes to the OTLP sinks of their environments, which need no log store.
	e.tel = newTelMgr(e, e.logs)
	e.wg.Add(1)
	go func() { defer e.wg.Done(); e.tel.loop() }()
	if o.NetUpdate != nil {
		every := o.NetUpdateEvery
		if every <= 0 {
			every = 30 * time.Second
		}
		e.wg.Add(1)
		go func() { defer e.wg.Done(); o.NetUpdate.Run(e.ctx, o.Incus.ListNetworks, every) }()
	}
	e.sampler = newSampler(e)
	if e.sampler.enabled() {
		e.wg.Add(1)
		go func() { defer e.wg.Done(); e.sampler.run() }()
	}
	return e, nil
}

// BeginShutdown tells the engine the daemon is stopping. Call it before
// stopping the operation manager.
func (e *Engine) BeginShutdown() { e.shutdown.Store(true) }

// Close stops the background work and the port forwards. Machines keep
// running; their forwarded ports for containers are Incus's, and VM forwards
// return when the daemon does.
func (e *Engine) Close() {
	e.cancel()
	e.wg.Wait()
	e.up.stop()
	// The sessions to the guests end on purpose: the daemon comes back (or is
	// stopped for good), and a guest must not take the loss for a fault.
	if w, ok := e.o.Agents.(agentWatch); ok {
		if s, ok := w.AgentProvider.(interface{ Shutdown(int, string) }); ok {
			s.Shutdown(mux.ByeRestart, "the daemon is stopping")
		}
	}
	e.fwd.Close()
	if e.winReal != nil {
		e.winReal.Close()
	}
}

// Bus returns the state bus, for tests.
func (e *Engine) Bus() *engine.StateBus { return e.bus }

// WaitSynced blocks until the engine has read Incus once and says it is
// connected, or ctx ends. (The cache is stored first and the connection is
// announced when the full read ends, a moment later: a request that comes in
// between is answered "not connected yet", the 503 that clients retry.)
func (e *Engine) WaitSynced(ctx context.Context) error {
	for {
		e.mu.Lock()
		ok := e.synced && e.ready
		e.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// requireReady fails with a 503-class error while Incus can't be used.
func (e *Engine) requireReady() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.ready {
		reason := e.reason
		if reason == "" {
			reason = "not connected yet"
		}
		return engine.Unavailable("Incus is not available: %s", reason)
	}
	return nil
}

// wrap turns a lost connection into the error the API reports as 503.
func wrap(err error) error {
	var ee *engine.Error
	if err != nil && !errors.As(err, &ee) && incus.IsUnavailable(err) {
		return engine.Unavailable("%s", err.Error())
	}
	return err
}

// uploads gives the provisioner access to uploaded files.
type uploads struct{ s *state.Store }

type readSeekCloser struct{ *os.File }

func (u uploads) Open(id string) (io.ReadSeekCloser, error) {
	f, _, err := u.s.OpenUpload(id)
	if err != nil {
		return nil, err
	}
	return readSeekCloser{f}, nil
}

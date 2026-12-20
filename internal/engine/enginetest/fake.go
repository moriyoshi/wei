// Package enginetest provides an in-memory engine.Engine that behaves
// plausibly without Incus: machines move through Vagrant's states, operations
// emit steps and provisioner output, and delays and failures are
// configurable. It backs the REST, client and end-to-end tests and the
// daemon's `--fake-engine` developer mode, so the web UI can be built without
// an Incus host.
package enginetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/otlprouter"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/screen/screentest"
	"github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winboxtest"
)

// Options configures a Fake.
type Options struct {
	// Operations runs the fake's operations. Required.
	Operations *operation.Manager
	// StepDelay is how long each simulated step takes (default none).
	StepDelay time.Duration
	// ForwardAddress is the default host IP of forwarded ports.
	ForwardAddress string
	Now            func() time.Time
	// LogStore keeps the records of machines' logs; the fake makes a memory store
	// when there is none (logs.go).
	LogStore logstore.Store
}

// Fake implements engine.Engine in memory.
type Fake struct {
	obiMissing atomic.Bool // SetOBIInstalled(false)
	opts       Options
	mgr        *operation.Manager
	bus        *engine.StateBus
	now        func() time.Time

	// keepsLaunched says whether a launched environment is kept when its last machine is destroyed (SetKeepsLaunched).
	keepsLaunched atomic.Pointer[func(env string) bool]
	// machineGone is told when a machine was destroyed, as the real engine's option of that name is (SetMachineGone).
	machineGone atomic.Pointer[func(env, machine string)]
	// otlp is the daemon's router of OpenTelemetry to the OTLP sink plugins (SetOTLPRouter, telemetry.go): what WriteOTLP takes goes to it unread.
	otlp atomic.Pointer[otlprouter.Router]

	// The logs of machines (logs.go), under their own lock.
	lmu    sync.Mutex
	lg     map[string]*fakeLog
	lstore logstore.Store
	lhub   *logintake.Hub
	// The telemetry of machines (telemetry.go).
	tmu sync.Mutex
	tl  map[string]*fakeTel

	usb      usbState // the host's USB devices (usb.go)
	mu       sync.Mutex
	signins  map[string]*fakeSignIn        // by "env/machine" (signin.go)
	licenses map[string]api.WindowsLicense // by "env/machine" (SetWindowsLicense)
	stateLag time.Duration                 // see SetStateLag
	slowStop time.Duration                 // see SetSlowStop
	leaving  map[string]engine.Leaving     // see SetLeaving; by "env/machine"
	delay    time.Duration
	envs     map[string]*fakeEnv
	boxes    []api.Box
	said     map[api.BoxName][]string // what people said boxes suggest (SetBoxSuggestedPlugins), by name
	failures []failure
	usedPort map[string]string // "ip:port/proto" -> "env/machine"
	nextSSH  int
	resizes  map[string][]api.TerminalSize

	// Screens (screens.go): the open consoles by machine, the desktops that
	// run, every screen not yet closed.
	consoles map[string]*fakeScreen
	desktops map[string]*fakeDesktop
	// consoleWindows: consoles report windows (SetConsoleWindows).
	consoleWindows bool
	// arrangeErr: what ArrangeDesktopWindow answers, per "env/machine" (ArrangeAnswers).
	arrangeErr map[string]error
	// clipOff: machines whose agent can't do the clipboard (NoClipboard); guards: what the
	// daemon asked of the guard, per "env/machine" (ClipboardGuards).
	clipOff map[string]bool
	guards  map[string][]GuardCall
	// guardErr: what GuardDesktopClipboard answers when it is to bar (GuardFails).
	guardErr map[string]error
	// consoleSeats says who is signed in on each console, consoleLaunched what
	// was started there (SetConsoleSeat).
	consoleSeats    map[string]screentest.ConsoleSeat
	consoleLaunched map[string][]agentapi.DesktopOpen
	// desktopOn is the machines whose desktop is enabled (set by opening it,
	// cleared by stopping it); lacking is what a machine is missing for it.
	desktopOn   map[string]bool
	lastKeymap  map[string]string // the layout a stopped desktop had
	lacking     map[string][]string
	openScreens map[*fakeScreen]struct{}
	screens     int
	screenConns atomic.Int64

	// Windows boxes (windowsbox.go).
	winGate    winbox.Gate
	winBuilder *winboxtest.Fake

	// The catalog of boxes (catalog.go).
	cat fakeCatalog

	// creds is the volume service that keeps the credentials of the services of the catalog (service.go).
	creds engine.ServiceCredentials
	// incus decides which keys of a machine's incus_config the machine gets (SetIncusConfig); nil: all of them.
	incus engine.IncusConfigGate
}

type failure struct {
	action  api.OpAction
	machine string // "" matches any
	step    string // "" matches the first step
	err     error
}

type fakeEnv struct {
	spec api.EnvironmentSpec
	// launchedFrom is set by LaunchBox. Destroying the machine forgets the
	// environment; a PutEnvironment makes it an ordinary one.
	launchedFrom api.BoxName
	updated      time.Time
	order        []string
	machines     map[string]*fakeMachine
}

type fakeMachine struct {
	state     api.MachineState
	err       string
	applied   *api.MachineSpec // spec the machine was created or reloaded with
	createdAt time.Time
	addresses []string
	ports     []api.PortMapping
	provs     map[string]*api.ProvisionerInfo
	snapshots []api.Snapshot
	sshPort   int
	// noSSH: the guest has no SSH server (SetSSHServer); the fake's agent watches, so the machine says so at once.
	noSSH bool
	// update is the state of the guest agent's update (nil: current); termOpen is a terminal on a Windows machine.
	update   *api.AgentUpdate
	termOpen bool
	updates  []bool // the force of each UpdateAgent
	// svc is the service of a machine made from a box of the catalog that is one (service.go).
	svc *fakeService
	// usb are the host's USB devices the machine has (usb.go); a destroy makes a new fakeMachine and forgets them.
	usb []api.USBAttachment
}

var _ engine.Engine = (*Fake)(nil)
var _ engine.LeavingReporter = (*Fake)(nil)

// New returns a fake with no environments.
func New(opts Options) *Fake {
	if opts.Operations == nil {
		panic("enginetest: Options.Operations is required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ForwardAddress == "" {
		opts.ForwardAddress = product.DefaultForwardAddress
	}
	f := &Fake{
		opts: opts, mgr: opts.Operations, bus: engine.NewStateBus(), now: opts.Now,
		delay: opts.StepDelay, envs: map[string]*fakeEnv{}, usedPort: map[string]string{}, nextSSH: 2200,
		resizes:  map[string][]api.TerminalSize{},
		consoles: map[string]*fakeScreen{}, desktops: map[string]*fakeDesktop{}, openScreens: map[*fakeScreen]struct{}{},
		lg: map[string]*fakeLog{}, tl: map[string]*fakeTel{},
	}
	f.lstore = opts.LogStore
	if f.lstore == nil {
		f.lstore = memstore.New(logstore.Options{Now: opts.Now})
	}
	f.lhub = logintake.NewHub(f.lstore)
	f.winBuilder = &winboxtest.Fake{Now: f.now, Hook: func(st winbox.Stage) error {
		return f.takeFailure(api.ActionBoxCreate, "", winbox.StepPrefix+string(st))
	}}
	f.mgr.Observe(func(op api.Operation) {
		f.bus.Publish(api.StateEvent{Kind: api.StateKindOperation, Operation: &op})
		// Machine views carry the operation that holds them.
		if op.Environment != "" {
			f.publishEnv(string(op.Environment))
		}
	})
	return f
}

// Bus exposes the state bus, for tests that publish or count subscribers.
func (f *Fake) Bus() *engine.StateBus { return f.bus }

// SetMachineGone sets what is told that a machine was destroyed, the way the real engine tells the daemon's services
// (internal/service): after a destroy that worked, and also for a machine that was not created.
func (f *Fake) SetMachineGone(fn func(env, machine string)) { f.machineGone.Store(&fn) }

// SetKeepsLaunched sets what says whether a launched environment has a plugin on or a plugin's data: such an environment is not forgotten with
// its last machine, as the real engine's option of that name has it (KeepsLaunched).
func (f *Fake) SetKeepsLaunched(fn func(env string) bool) { f.keepsLaunched.Store(&fn) }

func (f *Fake) tellMachineGone(env, machine string) {
	if fn := f.machineGone.Load(); fn != nil && *fn != nil {
		(*fn)(env, machine)
	}
}

// SetStepDelay changes the simulated step duration.
func (f *Fake) SetStepDelay(d time.Duration) {
	f.mu.Lock()
	f.delay = d
	f.mu.Unlock()
}

// FailOn makes the next matching action fail with err (once). An empty
// machine matches any machine. The failure happens at the machine's first
// step for that action.
func (f *Fake) FailOn(action api.OpAction, machine string, err error) {
	f.mu.Lock()
	f.failures = append(f.failures, failure{action: action, machine: machine, err: err})
	f.mu.Unlock()
}

// FailAt is FailOn for a specific step, named by the step message (for
// example "Waiting for the network").
func (f *Fake) FailAt(action api.OpAction, machine, step string, err error) {
	f.mu.Lock()
	f.failures = append(f.failures, failure{action: action, machine: machine, step: step, err: err})
	f.mu.Unlock()
}

// Resizes returns the terminal sizes a machine's shells were given, in order.
func (f *Fake) Resizes(env, machine string) []api.TerminalSize {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]api.TerminalSize(nil), f.resizes[env+"/"+machine]...)
}

func (f *Fake) takeFailure(action api.OpAction, machine, step string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, fl := range f.failures {
		if fl.action == action && (fl.machine == "" || fl.machine == machine) && (fl.step == "" || fl.step == step) {
			f.failures = append(f.failures[:i], f.failures[i+1:]...)
			return fl.err
		}
	}
	return nil
}

// step reports a step, waits for the simulated delay, and applies any failure
// configured for it.
func (f *Fake) step(ctx context.Context, op *operation.Op, action api.OpAction, machine, msg string) error {
	op.Step(machine, msg)
	f.mu.Lock()
	d := f.delay
	f.mu.Unlock()
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	} else if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if err := f.takeFailure(action, machine, msg); err != nil {
		return err
	}
	return nil
}

// --- Views ----------------------------------------------------------------

func machineSpec(e *fakeEnv, name string) (api.MachineSpec, bool) {
	for _, m := range e.spec.Machines {
		if string(m.Name) == name {
			return m, true
		}
	}
	return api.MachineSpec{}, false
}

func sameSpec(a, b *api.MachineSpec) bool {
	// What a machine's Vagrantfile asks of the tailnet (Funnel) is held for a person and changes nothing about the machine: the real
	// engine's spec hash (machine.SpecHash) leaves it out, so a changed ask does not make the machine out of date.
	a2, b2 := *a, *b
	a2.Tailnet, b2.Tailnet = nil, nil
	x, _ := json.Marshal(&a2)
	y, _ := json.Marshal(&b2)
	return bytes.Equal(x, y)
}

// machineView builds the API view. Caller holds f.mu.
func (f *Fake) machineView(env string, e *fakeEnv, name string) api.Machine {
	fm := e.machines[name]
	spec, inSpec := machineSpec(e, name)
	v := api.Machine{Name: api.Name(name), State: fm.state, Error: fm.err, Orphaned: !inSpec, Operation: f.mgr.Holder(env, name)}
	switch {
	case inSpec:
		v.Type, v.Box, v.SyncedFolder, v.Autostart = spec.Type, spec.Box, spec.SyncedFolders, spec.Autostart
	case fm.applied != nil:
		v.Type, v.Box, v.SyncedFolder = fm.applied.Type, fm.applied.Box, fm.applied.SyncedFolders
	}
	if v.Type == "" {
		v.Type = api.MachineContainer
	}
	if spec.EffectiveIsolation() != api.IsolationNone && inSpec {
		v.Isolation, v.EgressVia = spec.EffectiveIsolation(), spec.EffectiveVia()
	}
	if inSpec {
		_, v.IncusConfig = f.gated(env, spec)
	}
	if fm.state != api.StateNotCreated {
		t := fm.createdAt
		v.CreatedAt = &t
		v.Instance = env + "-" + name
		eff, _ := f.gated(env, spec)
		v.SpecPending = inSpec && fm.applied != nil && !sameSpec(fm.applied, &eff)
	}
	if fm.state == api.StateRunning {
		v.Agent = &api.AgentInfo{Version: product.Version, Current: fm.update == nil, Update: &api.AgentUpdate{State: api.AgentUpdateCurrent}}
		if fm.update != nil {
			u := *fm.update
			v.Agent.Update = &u
		}
		v.Addresses = append([]string(nil), fm.addresses...)
		v.Ports = append([]api.PortMapping(nil), fm.ports...)
		v.SSH = &api.SSHStatus{Server: !fm.noSSH, State: api.SSHRunning, Watching: true}
		if fm.noSSH {
			v.SSH.State = api.SSHAbsent
			v.SSH.Detail = "the guest has no SSH server (sshd is not installed). Install one in the machine, for example `apt-get install -y openssh-server` in a shell provisioner; wei finds it by itself once it runs"
		}
	}
	v.Service = serviceView(fm)
	v.Lifecycle = f.lifecycleView(fm)
	v.Parameters = f.parametersView(fm)
	if len(fm.usb) > 0 {
		v.USB = append([]api.USBAttachment(nil), fm.usb...)
	}
	v.SignIn = f.signInView(env, e, name)
	if l, ok := f.licenses[env+"/"+name]; ok {
		v.WindowsLicense = &l
	}
	if inSpec {
		for _, p := range spec.Provisioners {
			info := api.ProvisionerInfo{Name: p.Name(), Type: p.Type(), Run: p.RunPolicy(), Status: api.ProvPending}
			if r, ok := fm.provs[string(p.Name())]; ok {
				info = *r
				info.Run = p.RunPolicy()
			}
			v.Provisioners = append(v.Provisioners, info)
		}
	}
	return v
}

func (f *Fake) envView(name string, e *fakeEnv) api.Environment {
	out := api.Environment{Name: api.Name(name), ProjectPath: e.spec.ProjectPath, LaunchedFrom: e.launchedFrom, SpecUpdatedAt: e.updated,
		HostSteps: len(e.spec.HostSteps) > 0, Machines: []api.Machine{}}
	for _, mn := range e.order {
		out.Machines = append(out.Machines, f.machineView(name, e, mn))
	}
	return out
}

// SetStateLag makes the fake behave as the real engine does when a machine
// stops: the connections of its screens end at once, and the screens' own end
// and the state event follow d later (the real watcher is that much behind).
// GetMachine tells the new state at once, as the real one reads it afresh.
// Zero, the default, ends everything together.
func (f *Fake) SetStateLag(d time.Duration) {
	f.mu.Lock()
	f.stateLag = d
	f.mu.Unlock()
}

// SetSlowStop makes a halt behave as one of a guest that takes d to shut
// down: the connections of the machine's screens end at once (the guest's
// agent and desktop go first), the machine reads as running and Leaving says
// Stopping for d, and only then does the machine stop.
func (f *Fake) SetSlowStop(d time.Duration) {
	f.mu.Lock()
	f.slowStop = d
	f.mu.Unlock()
}

// SetLeaving sets what Leaving says of a machine that runs, "" to clear it:
// the way to try the words for a restart or an agent that is being replaced.
func (f *Fake) SetLeaving(env, machine string, l engine.Leaving) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leaving == nil {
		f.leaving = map[string]engine.Leaving{}
	}
	if l == engine.NotLeaving {
		delete(f.leaving, env+"/"+machine)
		return
	}
	f.leaving[env+"/"+machine] = l
}

// Leaving implements engine.LeavingReporter.
func (f *Fake) Leaving(env, machine string) engine.Leaving {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leaving[env+"/"+machine]
}

// DropScreenConns closes the connections of the screens of a machine, as the
// end of a guest's agent or desktop does, whatever the machine's state.
func (f *Fake) DropScreenConns(env, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for s := range f.openScreens {
		if s.key != env+"/"+machine {
			continue
		}
		s.mu.Lock()
		for c := range s.channels {
			_ = c.Close()
		}
		s.mu.Unlock()
	}
}

func (f *Fake) publishEnv(name string) {
	f.mu.Lock()
	lag := f.stateLag
	f.mu.Unlock()
	if lag > 0 && f.dropStoppedScreenConns(name) {
		time.AfterFunc(lag, func() { f.publishEnvNow(name) })
		return
	}
	f.publishEnvNow(name)
}

// dropStoppedScreenConns closes the connections of the screens of env's
// machines that don't run, and says whether there were any.
func (f *Fake) dropStoppedScreenConns(env string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.envs[env]
	any := false
	for s := range f.openScreens {
		mn, found := strings.CutPrefix(s.key, env+"/")
		if !found {
			continue
		}
		if ok {
			if m, has := e.machines[mn]; has && m.state == api.StateRunning {
				continue
			}
		}
		any = true
		s.mu.Lock()
		for c := range s.channels {
			_ = c.Close()
		}
		s.mu.Unlock()
	}
	return any
}

func (f *Fake) publishEnvNow(name string) {
	f.mu.Lock()
	f.endScreensOfStoppedLocked(name)
	e, ok := f.envs[name]
	var v api.Environment
	if ok {
		v = f.envView(name, e)
	}
	f.mu.Unlock()
	if ok {
		f.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironment, Environment: &v})
	}
}

func (f *Fake) snapshot() api.StateEvent {
	f.mu.Lock()
	names := make([]string, 0, len(f.envs))
	for n := range f.envs {
		names = append(names, n)
	}
	sort.Strings(names)
	envs := make([]api.Environment, 0, len(names))
	for _, n := range names {
		envs = append(envs, f.envView(n, f.envs[n]))
	}
	f.mu.Unlock()
	srv, _ := f.Server(context.Background())
	return api.StateEvent{Kind: api.StateKindSnapshot, Server: &srv, Environments: envs, Operations: f.mgr.Running()}
}

// WatchState implements engine.Engine.
func (f *Fake) WatchState(ctx context.Context) (engine.StateStream, error) {
	return f.bus.Subscribe(f.snapshot), nil
}

// --- Reads ----------------------------------------------------------------

// Server implements engine.Engine.
func (f *Fake) Server(ctx context.Context) (api.Server, error) {
	return api.Server{
		Version: product.Version, APIVersion: api.Version,
		Features: api.ServerFeatures{VM: true},
		Host: api.ServerHost{OSName: "Fake Engine (no Incus)", IncusVersion: "fake", IncusReady: true,
			CPUs: runtime.NumCPU(), MemoryTotalBytes: 16 << 30, MemoryUsedBytes: 4 << 30,
			Storage: &api.ServerStorage{Pool: "fake", Driver: "dir", TotalBytes: 100 << 30, UsedBytes: 10 << 30}},
	}, nil
}

// ListEnvironments implements engine.Engine.
func (f *Fake) ListEnvironments(ctx context.Context) ([]api.Environment, error) {
	s := f.snapshot()
	return s.Environments, nil
}

func (f *Fake) env(name string) (*fakeEnv, error) {
	e, ok := f.envs[name]
	if !ok {
		return nil, engine.NotFound("no environment named %q", name)
	}
	return e, nil
}

func (f *Fake) machine(envName, machine string) (*fakeEnv, *fakeMachine, error) {
	e, err := f.env(envName)
	if err != nil {
		return nil, nil, err
	}
	fm, ok := e.machines[machine]
	if !ok {
		return nil, nil, engine.NotFound("no machine named %q in environment %q", machine, envName)
	}
	return e, fm, nil
}

// GetEnvironment implements engine.Engine.
func (f *Fake) GetEnvironment(ctx context.Context, name string) (api.Environment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, err := f.env(name)
	if err != nil {
		return api.Environment{}, err
	}
	return f.envView(name, e), nil
}

// GetEnvironmentSpec implements engine.Engine.
func (f *Fake) GetEnvironmentSpec(ctx context.Context, name string) (api.EnvironmentSpec, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, err := f.env(name)
	if err != nil {
		return api.EnvironmentSpec{}, err
	}
	return e.spec, nil
}

// GetMachine implements engine.Engine.
func (f *Fake) GetMachine(ctx context.Context, env, machine string) (api.Machine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _, err := f.machine(env, machine)
	if err != nil {
		return api.Machine{}, err
	}
	return f.machineView(env, e, machine), nil
}

// SetSSHServer says whether the guest of a machine has an SSH server (the fake's agent finds one that appears, as the real
// one's watch does) and tells the watchers of the machine.
func (f *Fake) SetSSHServer(env, machine string, present bool) error {
	f.mu.Lock()
	_, fm, err := f.machine(env, machine)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	changed := fm.noSSH == present
	fm.noSSH = !present
	f.mu.Unlock()
	if changed {
		f.publishEnv(env)
	}
	return nil
}

// sshMachine returns the machine's spec and fake when it runs with an SSH server; Conflict otherwise.
func (f *Fake) sshMachine(env, machine string) (api.MachineSpec, *fakeMachine, error) {
	e, fm, err := f.machine(env, machine)
	if err != nil {
		return api.MachineSpec{}, nil, err
	}
	if fm.state != api.StateRunning {
		return api.MachineSpec{}, nil, engine.Conflict("machine %q is not running", machine)
	}
	if fm.noSSH {
		return api.MachineSpec{}, nil, engine.Conflict("machine %q has no SSH server: the guest has no SSH server (sshd is not installed)", machine)
	}
	spec, _ := machineSpec(e, machine)
	return spec, fm, nil
}

// GetSSHConfig implements engine.Engine.
func (f *Fake) GetSSHConfig(ctx context.Context, env, machine string) (api.SSHConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	spec, fm, err := f.sshMachine(env, machine)
	if err != nil {
		return api.SSHConfig{}, err
	}
	user := spec.SSH.User
	if user == "" {
		user = api.DefaultSSHUser
	}
	return api.SSHConfig{
		Host: f.opts.ForwardAddress, Port: fm.sshPort, User: user, ForwardAgent: spec.SSH.ForwardAgent,
		HostKeys: []string{"ssh-ed25519 AAAAFAKEHOSTKEYFAKEHOSTKEYFAKEHOSTKEY"},
	}, nil
}

// GetSSHKey implements engine.Engine.
func (f *Fake) GetSSHKey(ctx context.Context, env, machine string) (api.SSHKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.sshMachine(env, machine); err != nil {
		return api.SSHKey{}, err
	}
	return api.SSHKey{PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nTHIS-IS-A-FAKE-KEY-FROM-THE-FAKE-ENGINE\n-----END OPENSSH PRIVATE KEY-----\n"}, nil
}

// ListSnapshots implements engine.Engine.
func (f *Fake) ListSnapshots(ctx context.Context, env, machine string) ([]api.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, fm, err := f.machine(env, machine)
	if err != nil {
		return nil, err
	}
	return append([]api.Snapshot{}, fm.snapshots...), nil
}

// ListBoxes implements engine.Engine.
func (f *Fake) ListBoxes(ctx context.Context) ([]api.Box, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listBoxesLocked(), nil
}

// listBoxesLocked is the boxes with what they suggest: what a person said for the name, else what the catalog entry says.
func (f *Fake) listBoxesLocked() []api.Box {
	out := make([]api.Box, 0, len(f.boxes))
	for _, b := range f.boxes {
		b.SuggestedPlugins = nil
		if b.Catalog != nil {
			if en, ok := f.catalogSet().Get(b.Catalog.Entry); ok && en.BoxName() == string(b.Name) {
				b.SuggestedPlugins = slices.Clone(en.SuggestedPlugins)
			}
		}
		if list, ok := f.said[b.Name]; ok {
			b.SuggestedPlugins = slices.Clone(list)
		}
		if len(b.SuggestedPlugins) == 0 {
			b.SuggestedPlugins = nil
		}
		out = append(out, b)
	}
	return out
}

// SetBoxSuggestedPlugins implements engine.Engine.
func (f *Fake) SetBoxSuggestedPlugins(ctx context.Context, id string, plugins []string) (api.Box, error) {
	f.mu.Lock()
	var names []api.BoxName
	for _, b := range f.boxes {
		if strings.HasPrefix(b.ID, id) {
			names = append(names, b.Name)
		}
	}
	if len(names) == 0 {
		f.mu.Unlock()
		return api.Box{}, engine.NotFound("no box with id %q", id)
	}
	if f.said == nil {
		f.said = map[api.BoxName][]string{}
	}
	for _, n := range names {
		f.said[n] = append([]string{}, plugins...)
	}
	var out api.Box
	for _, b := range f.listBoxesLocked() {
		if strings.HasPrefix(b.ID, id) {
			out = b
			break
		}
	}
	f.mu.Unlock()
	f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
	return out, nil
}

// --- Environments ---------------------------------------------------------

// PutEnvironment implements engine.Engine.
func (f *Fake) PutEnvironment(ctx context.Context, name string, spec api.EnvironmentSpec) (api.Environment, error) {
	if errs := f.catalogSpecErrors(spec); len(errs) > 0 {
		return api.Environment{}, engine.Invalid(errs, "the spec has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	f.mu.Lock()
	e := f.installLocked(name, spec, "")
	v := f.envView(name, e)
	f.mu.Unlock()
	f.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironment, Environment: &v})
	return v, nil
}

// installLocked stores spec as the environment's, creating the environment if
// needed. Caller holds f.mu.
func (f *Fake) installLocked(name string, spec api.EnvironmentSpec, from api.BoxName) *fakeEnv {
	e, ok := f.envs[name]
	if !ok {
		e = &fakeEnv{machines: map[string]*fakeMachine{}}
		f.envs[name] = e
	}
	e.spec, e.updated, e.launchedFrom = spec, f.now().UTC(), from
	// Spec order first, then machines that exist but left the spec.
	var order []string
	inSpec := map[string]bool{}
	for _, m := range spec.Machines {
		n := string(m.Name)
		inSpec[n] = true
		order = append(order, n)
		if _, ok := e.machines[n]; !ok {
			e.machines[n] = &fakeMachine{state: api.StateNotCreated, provs: map[string]*api.ProvisionerInfo{}}
		}
	}
	for _, n := range e.order {
		if inSpec[n] {
			continue
		}
		if e.machines[n].state == api.StateNotCreated {
			delete(e.machines, n) // nothing left to destroy
		} else {
			order = append(order, n)
		}
	}
	e.order = order
	return e
}

// LaunchBox implements engine.Engine.
func (f *Fake) LaunchBox(ctx context.Context, id string, req api.BoxLaunch) (api.Operation, error) {
	name := string(req.Name)
	f.mu.Lock()
	var b *api.Box
	for i := range f.boxes {
		if f.boxes[i].ID == id {
			b = &f.boxes[i]
			break
		}
	}
	if b == nil {
		f.mu.Unlock()
		return api.Operation{}, engine.NotFound("no box with id %q", id)
	}
	if _, taken := f.envs[name]; taken {
		f.mu.Unlock()
		return api.Operation{}, engine.Conflict("environment %q already exists", name)
	}
	spec := req.LaunchSpec(*b)
	if errs := f.catalogSpecErrors(spec); len(errs) > 0 {
		f.mu.Unlock()
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the launch has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	f.installLocked(name, spec, b.Name)
	f.mu.Unlock()

	if hook := engine.LaunchHookOf(ctx); hook != nil {
		if err := hook(ctx, name); err != nil {
			f.mu.Lock()
			delete(f.envs, name)
			f.mu.Unlock()
			return api.Operation{}, err
		}
	}
	op, err := f.Up(ctx, name, api.NewProvisioningRequest())
	if err != nil {
		// Nothing was started, so nothing may stay.
		f.mu.Lock()
		delete(f.envs, name)
		f.mu.Unlock()
		return api.Operation{}, err
	}
	return op, nil
}

// AddMachine implements engine.Engine: the machine goes into the spec of the launched environment (which stays launched) and is brought up alone.
// It stays in the spec when its `up` fails, as the real engine's does.
func (f *Fake) AddMachine(ctx context.Context, env string, req api.MachineAdd) (api.Operation, error) {
	f.mu.Lock()
	e, ok := f.envs[env]
	if !ok {
		f.mu.Unlock()
		return api.Operation{}, engine.NotFound("no environment %q", env)
	}
	if err := engine.CheckAddable(env, e.spec, e.launchedFrom != "", req); err != nil {
		f.mu.Unlock()
		return api.Operation{}, err
	}
	var b *api.Box
	for i := range f.boxes {
		if f.boxes[i].ID == req.Box {
			b = &f.boxes[i]
			break
		}
	}
	if b == nil {
		f.mu.Unlock()
		return api.Operation{}, engine.NotFound("no box with id %q", req.Box)
	}
	m := req.MachineSpec(*b)
	one := api.EnvironmentSpec{Owner: e.spec.Owner, Machines: []api.MachineSpec{m}}
	if errs := f.catalogSpecErrors(one); len(errs) > 0 {
		f.mu.Unlock()
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the machine has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	name := string(req.Name)
	if _, left := e.machines[name]; left {
		// A machine that left the spec but still exists.
		f.mu.Unlock()
		return api.Operation{}, engine.Conflict("a machine named %q from an earlier machine still exists; destroy it first", name)
	}
	e.spec.Machines = append(slices.Clone(e.spec.Machines), m)
	e.updated = f.now().UTC()
	e.order = append(slices.Clone(e.order), name)
	e.machines[name] = &fakeMachine{state: api.StateNotCreated, provs: map[string]*api.ProvisionerInfo{}}
	f.mu.Unlock()
	undo := func() {
		f.mu.Lock()
		if e, ok := f.envs[env]; ok {
			e.spec.Machines = slices.DeleteFunc(slices.Clone(e.spec.Machines), func(x api.MachineSpec) bool { return x.Name == req.Name })
			e.order = removeString(e.order, name)
			delete(e.machines, name)
		}
		f.mu.Unlock()
		f.publishEnv(env)
	}
	if hook := engine.AddMachineHookOf(ctx); hook != nil {
		if err := hook(ctx, env, name); err != nil {
			undo()
			return api.Operation{}, err
		}
	}
	f.publishEnv(env)
	op, err := f.Up(ctx, env, api.ProvisioningRequest{Machines: []api.Name{req.Name}, Provision: api.ProvisionAuto, Parallel: true})
	if err != nil {
		undo()
		return api.Operation{}, err
	}
	return op, nil
}

// DeleteEnvironment implements engine.Engine.
func (f *Fake) DeleteEnvironment(ctx context.Context, name string) error {
	f.mu.Lock()
	e, err := f.env(name)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	for n, m := range e.machines {
		if m.state != api.StateNotCreated {
			f.mu.Unlock()
			return engine.Conflict("machine %q still exists; destroy it first", n)
		}
	}
	delete(f.envs, name)
	f.mu.Unlock()
	f.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironmentRemoved, Name: api.Name(name)})
	return nil
}

// --- Operations -----------------------------------------------------------

func (f *Fake) candidates(env string, specOnly bool) ([]engine.Candidate, *fakeEnv, error) {
	e, err := f.env(env)
	if err != nil {
		return nil, nil, err
	}
	var out []engine.Candidate
	for _, n := range e.order {
		spec, inSpec := machineSpec(e, n)
		if specOnly && !inSpec {
			continue
		}
		out = append(out, engine.Candidate{Name: n, Autostart: !inSpec || spec.Autostart})
	}
	return out, e, nil
}

type perMachine func(ctx context.Context, op *operation.Op, machine string) error

// start resolves the selection, locks it and runs work for each machine.
func (f *Fake) start(env string, action api.OpAction, names []api.Name, forUp, specOnly, parallel bool, params any, work perMachine) (api.Operation, error) {
	f.mu.Lock()
	cands, _, err := f.candidates(env, specOnly)
	f.mu.Unlock()
	if err != nil {
		return api.Operation{}, err
	}
	targets, err := engine.SelectMachines(cands, names, forUp)
	if err != nil {
		return api.Operation{}, err
	}
	return f.mgr.Start(operation.Spec{
		Action: action, Environment: env, Machines: targets, Params: params,
		Run: func(ctx context.Context, op *operation.Op) error {
			if len(targets) == 0 {
				op.Step("", "Nothing to do")
				return nil
			}
			return forEach(ctx, targets, parallel, func(m string) error { return work(ctx, op, m) })
		},
	})
}

// forEach runs fn for every machine, at once or in order, and returns the
// first error. In order, the first error stops the rest.
func forEach(ctx context.Context, machines []string, parallel bool, fn func(string) error) error {
	if !parallel || len(machines) == 1 {
		for _, m := range machines {
			if err := fn(m); err != nil {
				return err
			}
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, len(machines))
	for i, m := range machines {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fn(m) }()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (f *Fake) setMachine(env, machine string, fn func(e *fakeEnv, m *fakeMachine)) {
	f.mu.Lock()
	if e, ok := f.envs[env]; ok {
		if m, ok := e.machines[machine]; ok {
			fn(e, m)
		}
	}
	f.mu.Unlock()
	f.publishEnv(env)
}

// Up implements engine.Engine.
func (f *Fake) Up(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error) {
	if err := f.requiredParameters(env, req.Machines); err != nil {
		return api.Operation{}, err
	}
	return f.start(env, api.ActionUp, req.Machines, true, true, req.Parallel, req, func(ctx context.Context, op *operation.Op, m string) error {
		return f.up(ctx, op, env, m, api.ActionUp, req.Provision, req.Only, req.RestartApp)
	})
}

// requiredParameters is what the real engine's Up says before it makes a machine whose box has a required parameter nobody answered.
func (f *Fake) requiredParameters(env string, names []api.Name) error {
	f.mu.Lock()
	cands, _, err := f.candidates(env, true)
	var spec api.EnvironmentSpec
	states := map[string]api.MachineState{}
	if e := f.envs[env]; e != nil {
		spec = e.spec
		for n, m := range e.machines {
			states[n] = m.state
		}
	}
	f.mu.Unlock()
	if err != nil {
		return nil // `start` says what is wrong
	}
	targets, err := engine.SelectMachines(cands, names, true)
	if err != nil {
		return nil
	}
	exists := func(name string) bool { st, ok := states[name]; return ok && st != api.StateNotCreated }
	if errs := f.catalogSet().MissingForUp(spec, targets, exists); len(errs) > 0 {
		return engine.Invalid(errs, "%d required parameter(s) have no answer: %s", len(errs), errs.Error())
	}
	return nil
}

// Reload implements engine.Engine.
func (f *Fake) Reload(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error) {
	return f.start(env, api.ActionReload, req.Machines, false, true, req.Parallel, req, func(ctx context.Context, op *operation.Op, m string) error {
		if err := f.halt(ctx, op, env, m, api.ActionReload, false); err != nil {
			return err
		}
		return f.up(ctx, op, env, m, api.ActionReload, req.Provision, req.Only, false)
	})
}

func (f *Fake) up(ctx context.Context, op *operation.Op, env, machine string, action api.OpAction, mode api.ProvisionMode, only []string, restartApp bool) error {
	fail := func(err error) error {
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) { m.state, m.err = api.StateError, err.Error() })
		return fmt.Errorf("%s: %w", machine, err)
	}
	f.mu.Lock()
	e := f.envs[env]
	spec, _ := machineSpec(e, machine)
	state := e.machines[machine].state
	f.mu.Unlock()
	f.applyLogsSpec(env, machine, spec)
	f.applyTelemetrySpec(env, machine, spec)
	svc, svcEntry, err := f.serviceOf(env, spec)
	if err != nil {
		return fail(err)
	}

	if svc != nil && state == api.StateNotCreated {
		if err := missingParameter(svcEntry, spec); err != nil {
			return fail(err)
		}
	}
	if svc != nil && state != api.StateNotCreated {
		// As the real engine does before it looks at the machine's state: the parameters a service was set up with are not changed by a later up.
		f.mu.Lock()
		cur := f.envs[env].machines[machine].svc
		f.mu.Unlock()
		if cur != nil {
			if err := f.checkParameterChanges(cur, svcEntry, spec, state == api.StateRunning); err != nil {
				return fail(err)
			}
		}
	}
	var prevParams map[string]string
	startedHere := state != api.StateRunning && state != api.StateNotCreated
	if svc != nil && state != api.StateNotCreated {
		f.mu.Lock()
		cur := f.envs[env].machines[machine].svc
		f.mu.Unlock()
		if cur != nil {
			prevParams, _ = f.recordParameterChanges(cur, svcEntry, spec)
		}
	}

	if state == api.StateRunning {
		if err := f.step(ctx, op, action, machine, "Machine is already running"); err != nil {
			return fail(err)
		}
		if svc != nil {
			f.mu.Lock()
			cur := f.envs[env].machines[machine].svc
			f.mu.Unlock()
			if cur != nil {
				// The files of the parameters volume follow the answers (the machine runs, so the volume service pushes them to it).
				if err := f.serviceCredentials(ctx, op, env, machine, spec, cur, svcEntry); err != nil {
					return fail(err)
				}
			}
		}
	} else {
		if state == api.StateNotCreated {
			if err := f.ensureBox(ctx, op, spec); err != nil {
				return fail(err)
			}
			if err := f.step(ctx, op, action, machine, "Creating machine from "+string(spec.Box)); err != nil {
				return fail(err)
			}
			f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
				sp, _ := f.gated(env, spec)
				m.applied, m.createdAt, m.err, m.state = &sp, f.now().UTC(), "", api.StatePoweroff
				m.svc = svc
			})
		}
		if svc != nil {
			f.mu.Lock()
			cur := f.envs[env].machines[machine].svc // a machine made before has its own record, and its first boot
			f.mu.Unlock()
			if cur != nil {
				if err := f.serviceCredentials(ctx, op, env, machine, spec, cur, svcEntry); err != nil {
					return fail(err)
				}
			}
		}
		if state == api.StateSaved {
			if err := f.step(ctx, op, action, machine, "Resuming machine"); err != nil {
				return fail(err)
			}
		} else if err := f.step(ctx, op, action, machine, "Starting machine"); err != nil {
			return fail(err)
		}
		ports, err := f.forwardPorts(env, machine, spec)
		if err != nil {
			return fail(err)
		}
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			sp, _ := f.gated(env, spec)
			m.applied, m.err, m.state, m.ports = &sp, "", api.StateRunning, ports
			m.addresses = fakeAddresses(spec, f.sshIndex(m))
		})
		f.machineBooted(env, machine)
		for _, s := range []string{"Waiting for the network", "Waiting for the agent"} {
			if err := f.step(ctx, op, action, machine, s); err != nil {
				return fail(err)
			}
		}
	}
	if svc != nil {
		f.mu.Lock()
		cur := f.envs[env].machines[machine].svc
		f.mu.Unlock()
		if cur != nil {
			if err := f.serviceFirstBoot(ctx, op, action, env, machine, cur, svcEntry); err != nil {
				return fail(err)
			}
			f.mu.Lock()
			set := cur.bootDone
			f.mu.Unlock()
			if set {
				if err := f.serviceApply(ctx, op, action, env, machine, cur, svcEntry, prevParams, startedHere, restartApp); err != nil {
					return fail(err)
				}
			}
		}
	}
	for _, p := range spec.Provisioners {
		if run, _ := shouldRun(p, mode, only, f.provStatus(env, machine, string(p.Name()))); !run {
			continue
		}
		if err := f.provision(ctx, op, env, machine, action, p, spec); err != nil {
			return err
		}
	}
	return nil
}

func (f *Fake) sshIndex(m *fakeMachine) int {
	if m.sshPort == 0 {
		f.nextSSH++
		m.sshPort = f.nextSSH
	}
	return m.sshPort - 2200
}

// fakeAddresses invents addresses, honouring fixed private-network ones.
func fakeAddresses(spec api.MachineSpec, idx int) []string {
	out := []string{fmt.Sprintf("10.77.0.%d", 10+idx)}
	for _, n := range spec.Networks {
		if n.Private != nil && n.Private.IP != "" {
			out = append(out, n.Private.IP)
		}
	}
	return out
}

func (f *Fake) ensureBox(ctx context.Context, op *operation.Op, spec api.MachineSpec) error {
	if catalog.IsCatalogName(string(spec.Box)) {
		return f.ensureCatalogBox(ctx, op, spec)
	}
	name := spec.Box
	typ := spec.Type
	if typ == "" {
		typ = api.MachineContainer
	}
	f.mu.Lock()
	for _, b := range f.boxes {
		if b.Name == name && b.Type == typ && b.Version == spec.BoxVersion {
			f.mu.Unlock()
			return nil
		}
	}
	f.mu.Unlock()
	for _, pct := range []int{0, 50, 100} {
		op.Progress("", "Downloading "+string(name), pct)
	}
	f.addBox(api.Box{Name: name, Version: spec.BoxVersion, Type: typ, SizeBytes: 120 << 20})
	return nil
}

func (f *Fake) addBox(b api.Box) {
	sum := sha256.Sum256([]byte(string(b.Name) + string(b.Type) + b.Version))
	b.ID = hex.EncodeToString(sum[:])[:12]
	b.AddedAt = f.now().UTC()
	f.mu.Lock()
	replaced := false
	for i := range f.boxes {
		if f.boxes[i].ID == b.ID {
			f.boxes[i], replaced = b, true
		}
	}
	if !replaced {
		f.boxes = append(f.boxes, b)
	}
	f.mu.Unlock()
	f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
}

func (f *Fake) forwardPorts(env, machine string, spec api.MachineSpec) ([]api.PortMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	owner := env + "/" + machine
	// Release this machine's earlier ports so a reload can keep them.
	for k, v := range f.usedPort {
		if v == owner {
			delete(f.usedPort, k)
		}
	}
	var out []api.PortMapping
	for _, n := range spec.Networks {
		p := n.Forwarded
		if p == nil {
			continue
		}
		proto, ip := p.Protocol, p.HostIP
		if proto == "" {
			proto = api.ProtocolTCP
		}
		if ip == "" {
			ip = f.opts.ForwardAddress
		}
		host := p.Host
		key := func(h int) string { return fmt.Sprintf("%s:%d/%s", ip, h, proto) }
		if _, taken := f.usedPort[key(host)]; taken {
			if !p.AutoCorrect {
				err := fmt.Errorf("host port %d/%s is already in use by %s", host, proto, f.usedPort[key(host)])
				for k, v := range f.usedPort { // don't keep this attempt's earlier ports
					if v == owner {
						delete(f.usedPort, k)
					}
				}
				return nil, err
			}
			for h := host + 1; h <= 65535; h++ {
				if _, taken := f.usedPort[key(h)]; !taken {
					host = h
					break
				}
			}
		}
		f.usedPort[key(host)] = owner
		out = append(out, api.PortMapping{Guest: p.Guest, Host: host, HostIP: ip, Protocol: proto, RequestedHost: p.Host, Corrected: host != p.Host})
	}
	return out, nil
}

func (f *Fake) releasePorts(env, machine string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	owner := env + "/" + machine
	for k, v := range f.usedPort {
		if v == owner {
			delete(f.usedPort, k)
		}
	}
}

func (f *Fake) provStatus(env, machine, name string) api.ProvStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.envs[env].machines[machine].provs[name]; ok {
		return p.Status
	}
	return api.ProvPending
}

// shouldRun applies the contract's `provision` and `only` semantics.
func shouldRun(p api.ProvisionerSpec, mode api.ProvisionMode, only []string, last api.ProvStatus) (run, forced bool) {
	if len(only) > 0 {
		for _, o := range only {
			if o == string(p.Name()) || o == p.Type() {
				return true, true
			}
		}
		return false, false
	}
	if mode == api.ProvisionNever {
		return false, false
	}
	switch p.RunPolicy() {
	case api.RunNever:
		return false, false
	case api.RunAlways:
		return true, false
	}
	return mode == api.ProvisionAlways || last != api.ProvSucceeded, false
}

func (f *Fake) provision(ctx context.Context, op *operation.Op, env, machine string, action api.OpAction, p api.ProvisionerSpec, spec api.MachineSpec) error {
	name := string(p.Name())
	setInfo := func(fn func(i *api.ProvisionerInfo)) {
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			i, ok := m.provs[name]
			if !ok {
				i = &api.ProvisionerInfo{Name: p.Name(), Type: p.Type(), Run: p.RunPolicy()}
				m.provs[name] = i
			}
			fn(i)
		})
	}
	setInfo(func(i *api.ProvisionerInfo) {
		i.Status, i.ExitCode, i.FinishedAt, i.Operation = api.ProvRunning, nil, nil, op.ID()
	})
	if err := f.step(ctx, op, action, machine, fmt.Sprintf("Running %s provisioner %q", p.Type(), name)); err != nil {
		setInfo(func(i *api.ProvisionerInfo) { i.Status = api.ProvCancelled })
		return fmt.Errorf("%s: %w", machine, err)
	}
	exit := 0
	switch {
	case p.Shell != nil:
		exit = f.runShell(op, env, machine, p.Shell)
	case p.File != nil:
		op.Output(machine, name, api.StreamStdout, []byte("unpacked upload "+string(p.File.Upload)[:12]+" to "+string(p.File.Destination)+"\n"))
	case p.Ansible != nil:
		op.Output(machine, name, api.StreamStdout, []byte("PLAY [all] ***\nok: [localhost]\nPLAY RECAP: ok=1 changed=0 failed=0\n"))
	}
	now := f.now().UTC()
	status := api.ProvSucceeded
	if exit != 0 {
		status = api.ProvFailed
	}
	setInfo(func(i *api.ProvisionerInfo) { i.Status, i.ExitCode, i.FinishedAt = status, &exit, &now })
	if exit != 0 {
		return fmt.Errorf("%s: provisioner %q failed with exit status %d", machine, name, exit)
	}
	return nil
}

// runShell pretends to run a script: it echoes the script's lines (also into the machine's journal, with
// sensitive variables masked) and fails if a line is `exit N` with N != 0.
func (f *Fake) runShell(op *operation.Op, env, machine string, sh *api.ShellProvisioner) int {
	name := string(sh.Name)
	sensitive := map[string]bool{}
	for _, n := range sh.SensitiveEnv {
		sensitive[n] = true
	}
	keys := make([]string, 0, len(sh.Env))
	for k := range sh.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := sh.Env[k]
		if sensitive[k] {
			v = api.RedactedValue
		}
		fmt.Fprintf(&b, "env %s=%s\n", k, v)
	}
	if b.Len() > 0 {
		op.Output(machine, name, api.StreamStdout, []byte(b.String()))
	}
	exit := 0
	for _, line := range strings.Split(sh.Script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var code int
		if _, err := fmt.Sscanf(line, "exit %d", &code); err == nil && code != 0 {
			op.Output(machine, name, api.StreamStderr, []byte(fmt.Sprintf("script exited with status %d\n", code)))
			f.journalLine(env, machine, 3, "provision.service", name, fmt.Sprintf("script exited with status %d", code))
			exit = code
			break
		}
		op.Output(machine, name, api.StreamStdout, []byte("+ "+line+"\n"))
		// What a script prints goes to the machine's journal, as a service's output does.
		f.journalLine(env, machine, 6, "provision.service", name, line)
	}
	return exit
}

// Provision implements engine.Engine.
func (f *Fake) Provision(ctx context.Context, env string, req api.ProvisionRequest) (api.Operation, error) {
	return f.start(env, api.ActionProvision, req.Machines, false, true, req.Parallel, req, func(ctx context.Context, op *operation.Op, m string) error {
		f.mu.Lock()
		e := f.envs[env]
		spec, _ := machineSpec(e, m)
		state := e.machines[m].state
		f.mu.Unlock()
		if state != api.StateRunning {
			return fmt.Errorf("%s: machine is not running", m)
		}
		for _, p := range spec.Provisioners {
			if run, _ := shouldRun(p, api.ProvisionAlways, req.Only, api.ProvPending); !run {
				continue
			}
			// Without `only`, `:provision` skips `never` and runs the rest.
			if err := f.provision(ctx, op, env, m, api.ActionProvision, p, spec); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *Fake) halt(ctx context.Context, op *operation.Op, env, machine string, action api.OpAction, force bool) error {
	f.mu.Lock()
	state := f.envs[env].machines[machine].state
	f.mu.Unlock()
	switch state {
	case api.StateNotCreated:
		op.Step(machine, "Machine is not created")
		return nil
	case api.StatePoweroff:
		op.Step(machine, "Machine is already stopped")
		return nil
	}
	msg := "Shutting down"
	if force {
		msg = "Powering off"
	}
	if err := f.step(ctx, op, action, machine, msg); err != nil {
		return fmt.Errorf("%s: %w", machine, err)
	}
	f.mu.Lock()
	slow := f.slowStop
	f.mu.Unlock()
	if slow > 0 {
		f.SetLeaving(env, machine, engine.Stopping)
		f.DropScreenConns(env, machine)
		t := time.NewTimer(slow)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			f.SetLeaving(env, machine, engine.NotLeaving)
			return context.Cause(ctx)
		}
	}
	f.releasePorts(env, machine)
	f.journalLine(env, machine, 6, "init.scope", "systemd", "Reached target Power-Off.")
	f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) { m.state, m.ports, m.addresses = api.StatePoweroff, nil, nil })
	f.SetLeaving(env, machine, engine.NotLeaving)
	return nil
}

// Halt implements engine.Engine.
func (f *Fake) Halt(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error) {
	return f.start(env, api.ActionHalt, req.Machines, false, false, req.Parallel, req, func(ctx context.Context, op *operation.Op, m string) error {
		return f.halt(ctx, op, env, m, api.ActionHalt, req.Force)
	})
}

// Suspend implements engine.Engine.
func (f *Fake) Suspend(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error) {
	return f.start(env, api.ActionSuspend, req.Machines, false, false, true, req, func(ctx context.Context, op *operation.Op, m string) error {
		f.mu.Lock()
		state := f.envs[env].machines[m].state
		f.mu.Unlock()
		if state != api.StateRunning {
			return fmt.Errorf("%s: machine is not running", m)
		}
		if err := f.step(ctx, op, api.ActionSuspend, m, "Suspending"); err != nil {
			return err
		}
		f.releasePorts(env, m)
		f.setMachine(env, m, func(e *fakeEnv, fm *fakeMachine) { fm.state, fm.ports = api.StateSaved, nil })
		return nil
	})
}

// Resume implements engine.Engine.
func (f *Fake) Resume(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error) {
	return f.start(env, api.ActionResume, req.Machines, false, true, true, req, func(ctx context.Context, op *operation.Op, m string) error {
		f.mu.Lock()
		e := f.envs[env]
		spec, _ := machineSpec(e, m)
		state := e.machines[m].state
		f.mu.Unlock()
		if state != api.StateSaved {
			return fmt.Errorf("%s: machine is not suspended", m)
		}
		if err := f.step(ctx, op, api.ActionResume, m, "Resuming"); err != nil {
			return err
		}
		ports, err := f.forwardPorts(env, m, spec)
		if err != nil {
			return fmt.Errorf("%s: %w", m, err)
		}
		f.setMachine(env, m, func(e *fakeEnv, fm *fakeMachine) { fm.state, fm.ports = api.StateRunning, ports })
		return nil
	})
}

// Destroy implements engine.Engine.
func (f *Fake) Destroy(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error) {
	return f.start(env, api.ActionDestroy, req.Machines, false, false, req.Parallel, req, func(ctx context.Context, op *operation.Op, m string) error {
		f.mu.Lock()
		state := f.envs[env].machines[m].state
		f.mu.Unlock()
		if state == api.StateNotCreated {
			op.Step(m, "Machine is not created")
			f.tellMachineGone(env, m)
			return nil
		}
		if err := f.step(ctx, op, api.ActionDestroy, m, "Deleting machine, its snapshots and unused networks"); err != nil {
			return fmt.Errorf("%s: %w", m, err)
		}
		f.releasePorts(env, m)
		f.forgetLogs(env, m)
		f.forgetTelemetry(env, m)
		f.dropParameters(ctx, env, m)
		f.mu.Lock()
		e := f.envs[env]
		e.machines[m] = &fakeMachine{state: api.StateNotCreated, provs: map[string]*api.ProvisionerInfo{}}
		if _, inSpec := machineSpec(e, m); !inSpec {
			delete(e.machines, m)
			e.order = removeString(e.order, m)
		}
		forget := e.launchedFrom != ""
		for _, fm := range e.machines {
			forget = forget && fm.state == api.StateNotCreated
		}
		f.mu.Unlock()
		if forget {
			// Asked outside the lock: the plugin and volume services have their own. A plugin that is on, or a plugin's data, keeps the
			// environment until it is removed.
			if fn := f.keepsLaunched.Load(); fn != nil && *fn != nil && (*fn)(env) {
				op.Step("", "Kept the environment "+env+": a plugin of it is on, or has data. Remove the environment to delete them.")
				forget = false
			}
		}
		f.mu.Lock()
		if forget {
			delete(f.envs, env)
		}
		f.mu.Unlock()
		f.tellMachineGone(env, m)
		if forget {
			f.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironmentRemoved, Name: api.Name(env)})
			return nil
		}
		f.publishEnv(env)
		return nil
	})
}

func removeString(s []string, v string) []string {
	out := s[:0:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// requireMachine returns NotFound unless the machine exists, and runs check.
func (f *Fake) requireMachine(env, machine string, check func(m *fakeMachine) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, fm, err := f.machine(env, machine)
	if err != nil {
		return err
	}
	if check != nil {
		return check(fm)
	}
	return nil
}

func (f *Fake) startOne(env, machine string, action api.OpAction, params any, run func(ctx context.Context, op *operation.Op) error) (api.Operation, error) {
	return f.mgr.Start(operation.Spec{Action: action, Environment: env, Machines: []string{machine}, Params: params, Run: run})
}

// Upload implements engine.Engine.
func (f *Fake) Upload(ctx context.Context, env, machine string, req api.UploadRequest) (api.Operation, error) {
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		if m.state != api.StateRunning {
			return engine.Conflict("machine %q is not running", machine)
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionUpload, req, func(ctx context.Context, op *operation.Op) error {
		return f.step(ctx, op, api.ActionUpload, machine, "Copying upload to "+string(req.Destination))
	})
}

// Package implements engine.Engine.
func (f *Fake) Package(ctx context.Context, env, machine string, req api.PackageRequest) (api.Operation, error) {
	var typ api.MachineType
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		switch m.state {
		case api.StatePoweroff:
		case api.StateRunning:
			if !req.Live && !req.StopFirst {
				return engine.Conflict("machine %q is running: stop it first (stop_first), or make the box from a snapshot of it (live), which is crash-consistent", machine)
			}
		default:
			return engine.Conflict("machine %q must be halted or running to be packaged; it is %s", machine, m.state)
		}
		if m.applied != nil {
			typ = m.applied.Type
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionPackage, req, func(ctx context.Context, op *operation.Op) error {
		f.mu.Lock()
		running := f.envs[env].machines[machine].state == api.StateRunning
		f.mu.Unlock()
		if running && req.StopFirst {
			if err := f.halt(ctx, op, env, machine, api.ActionPackage, false); err != nil {
				return err
			}
			running = false
		}
		if running {
			op.Step(machine, "Taking a snapshot of the running machine (crash-consistent)")
		}
		for _, pct := range []int{0, 40, 80, 100} {
			if err := f.step(ctx, op, api.ActionPackage, machine, "Packaging"); err != nil {
				return err
			}
			op.Progress(machine, "Packaging", pct)
		}
		f.addBox(api.Box{Name: req.Box, Type: typ, SizeBytes: 300 << 20})
		if len(req.SuggestedPlugins) > 0 {
			f.mu.Lock()
			if f.said == nil {
				f.said = map[api.BoxName][]string{}
			}
			f.said[req.Box] = append([]string{}, req.SuggestedPlugins...)
			f.mu.Unlock()
			f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		}
		return nil
	})
}

// SaveSnapshot implements engine.Engine.
func (f *Fake) SaveSnapshot(ctx context.Context, env, machine, name string, req api.SnapshotSaveRequest) (api.Operation, error) {
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		if m.state == api.StateNotCreated {
			return engine.Conflict("machine %q has not been created", machine)
		}
		for _, s := range m.snapshots {
			if string(s.Name) == name && !req.Force {
				return engine.Conflict("snapshot %q already exists", name)
			}
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionSnapshotSave, req, func(ctx context.Context, op *operation.Op) error {
		if err := f.step(ctx, op, api.ActionSnapshotSave, machine, "Saving snapshot "+name); err != nil {
			return err
		}
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			snap := api.Snapshot{Name: api.Name(name), CreatedAt: f.now().UTC(), Stateful: false}
			for i := range m.snapshots {
				if string(m.snapshots[i].Name) == name {
					m.snapshots = append(m.snapshots[:i], m.snapshots[i+1:]...)
					break
				}
			}
			m.snapshots = append(m.snapshots, snap)
		})
		return nil
	})
}

func hasSnapshot(m *fakeMachine, name string) bool {
	for _, s := range m.snapshots {
		if string(s.Name) == name {
			return true
		}
	}
	return false
}

// RestoreSnapshot implements engine.Engine.
func (f *Fake) RestoreSnapshot(ctx context.Context, env, machine, name string, req api.SnapshotRestoreRequest) (api.Operation, error) {
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		if !hasSnapshot(m, name) {
			return engine.NotFound("no snapshot named %q", name)
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionSnapshotRestore, req, func(ctx context.Context, op *operation.Op) error {
		if err := f.step(ctx, op, api.ActionSnapshotRestore, machine, "Restoring snapshot "+name); err != nil {
			return err
		}
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			m.state = api.StatePoweroff
			if req.Start {
				m.state = api.StateRunning
				if len(m.addresses) == 0 {
					m.addresses = []string{"10.77.0.50"}
				}
			}
		})
		return nil
	})
}

// DeleteSnapshot implements engine.Engine.
func (f *Fake) DeleteSnapshot(ctx context.Context, env, machine, name string) (api.Operation, error) {
	if err := f.requireMachine(env, machine, func(m *fakeMachine) error {
		if !hasSnapshot(m, name) {
			return engine.NotFound("no snapshot named %q", name)
		}
		return nil
	}); err != nil {
		return api.Operation{}, err
	}
	return f.startOne(env, machine, api.ActionSnapshotDelete, nil, func(ctx context.Context, op *operation.Op) error {
		if err := f.step(ctx, op, api.ActionSnapshotDelete, machine, "Deleting snapshot "+name); err != nil {
			return err
		}
		f.setMachine(env, machine, func(e *fakeEnv, m *fakeMachine) {
			for i := range m.snapshots {
				if string(m.snapshots[i].Name) == name {
					m.snapshots = append(m.snapshots[:i], m.snapshots[i+1:]...)
					return
				}
			}
		})
		return nil
	})
}

// AddBox implements engine.Engine.
func (f *Fake) AddBox(ctx context.Context, req api.BoxAdd) (api.Operation, error) {
	if err := box.CheckReserved(string(req.Name)); err != nil {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: err.Error()}}, "%s", err.Error())
	}
	typ := req.Type
	if typ == "" {
		typ = api.MachineContainer
	}
	f.mu.Lock()
	for _, b := range f.boxes {
		if b.Name == req.Name && b.Version == req.Version && b.Type == typ && !req.Force {
			f.mu.Unlock()
			return api.Operation{}, engine.Conflict("box %q is already added; use force to replace it", req.Name)
		}
	}
	f.mu.Unlock()
	return f.mgr.Start(operation.Spec{Action: api.ActionBoxAdd, Params: req, Run: func(ctx context.Context, op *operation.Op) error {
		for _, pct := range []int{0, 25, 50, 75, 100} {
			if err := f.step(ctx, op, api.ActionBoxAdd, "", "Adding "+string(req.Name)); err != nil {
				return err
			}
			op.Progress("", "Downloading "+string(req.Name), pct)
		}
		f.addBox(api.Box{Name: req.Name, Version: req.Version, Type: typ, SizeBytes: 200 << 20})
		if len(req.SuggestedPlugins) > 0 {
			f.mu.Lock()
			if f.said == nil {
				f.said = map[api.BoxName][]string{}
			}
			f.said[req.Name] = append([]string{}, req.SuggestedPlugins...)
			f.mu.Unlock()
			f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		}
		return nil
	}})
}

// RemoveBox implements engine.Engine.
func (f *Fake) RemoveBox(ctx context.Context, id string) (api.Operation, error) {
	f.mu.Lock()
	found := false
	for _, b := range f.boxes {
		found = found || b.ID == id
	}
	f.mu.Unlock()
	if !found {
		return api.Operation{}, engine.NotFound("no box with id %q", id)
	}
	return f.mgr.Start(operation.Spec{Action: api.ActionBoxRemove, Params: map[string]string{"id": id}, Run: func(ctx context.Context, op *operation.Op) error {
		if err := f.step(ctx, op, api.ActionBoxRemove, "", "Removing box "+id); err != nil {
			return err
		}
		f.mu.Lock()
		for i, b := range f.boxes {
			if b.ID == id {
				f.boxes = append(f.boxes[:i], f.boxes[i+1:]...)
				// The name's suggestions go with its last box.
				if !slices.ContainsFunc(f.boxes, func(o api.Box) bool { return o.Name == b.Name }) {
					delete(f.said, b.Name)
				}
				break
			}
		}
		f.mu.Unlock()
		f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		return nil
	}})
}

// exitLine says whether a typed line is the shell's `exit` or `exit N`, and
// with which status, as a real shell takes it.
func exitLine(line string) (int, bool) {
	rest, ok := strings.CutPrefix(line, "exit")
	if !ok {
		return 0, false
	}
	if rest = strings.TrimSpace(rest); rest == "" {
		return 0, true
	}
	n, err := strconv.Atoi(rest)
	return n & 0xff, err == nil
}

// Terminal implements engine.Engine with a tiny echo shell: it prints a
// prompt, echoes what is typed, answers a line with a new prompt, and exits
// on the line "exit" or "exit N" with that status.
func (f *Fake) Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	key := env + "/" + machine
	f.mu.Lock()
	f.resizes[key] = append(f.resizes[key], size)
	f.mu.Unlock()

	fmt.Fprintf(stream, "fake terminal for %s/%s (%dx%d)\r\n$ ", env, machine, size.Cols, size.Rows)
	input := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stream.Read(buf)
			if n > 0 {
				input <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				readErr <- err
				return
			}
		}
	}()
	var line []byte
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case s := <-resize:
			f.mu.Lock()
			f.resizes[key] = append(f.resizes[key], s)
			f.mu.Unlock()
			fmt.Fprintf(stream, "\r\n[resized to %dx%d]\r\n$ ", s.Cols, s.Rows)
		case data := <-input:
			for _, c := range data {
				if c == '\r' || c == '\n' {
					if code, ok := exitLine(string(line)); ok {
						fmt.Fprint(stream, "\r\nlogout\r\n")
						return code, nil
					}
					line = line[:0]
					fmt.Fprint(stream, "\r\n$ ")
					continue
				}
				line = append(line, c)
				if _, err := stream.Write([]byte{c}); err != nil {
					return 0, err
				}
			}
		case err := <-readErr:
			if errors.Is(err, io.EOF) {
				return 0, nil
			}
			return 0, err
		}
	}
}

// SetWindowsLicense makes a machine say it is a Windows machine with this licence.
func (f *Fake) SetWindowsLicense(env, machine string, l api.WindowsLicense) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.licenses == nil {
		f.licenses = map[string]api.WindowsLicense{}
	}
	f.licenses[env+"/"+machine] = l
}

// Package bootstrap does first-time Incus setup for hosts that want it (the
// WSL distro): a btrfs storage pool, the incusbr0 bridge, the default
// profile's root disk and eth0, and a loopback HTTPS listener.
//
// The rules, in order of importance:
//
//   - It only ever adds. A pool, network or device that already exists, under
//     the name it would have used, is left exactly as it is, whatever its
//     settings, and the step says so.
//   - Every step looks before it acts, so a run can be interrupted at any
//     point, by a crash or a shutdown, and repeated; the next run finishes the
//     rest.
//   - Failures are named. A bridge name held by something that isn't an Incus
//     network, or a pool path that isn't on btrfs, is an error that says so,
//     not a retry loop.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	incus "github.com/lxc/incus/v7/client"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/legacy"
)

// Incus is the part of the Incus client bootstrap uses.
// incus.InstanceServer implements it.
type Incus interface {
	GetServer() (*incusapi.Server, string, error)
	UpdateServer(server incusapi.ServerPut, etag string) error
	GetStoragePool(name string) (*incusapi.StoragePool, string, error)
	CreateStoragePool(pool incusapi.StoragePoolsPost) error
	GetNetwork(name string) (*incusapi.Network, string, error)
	CreateNetwork(network incusapi.NetworksPost) error
	GetProfile(name string) (*incusapi.Profile, string, error)
	CreateProfile(profile incusapi.ProfilesPost) error
	UpdateProfile(name string, profile incusapi.ProfilePut, etag string) error
	Disconnect()
}

var _ Incus = incus.InstanceServer(nil)

// HostNet tells bootstrap what the host's network already uses.
// *system.Host implements it.
type HostNet interface {
	UsedIPv4Prefixes() ([]netip.Prefix, error)
	InterfaceNames() ([]string, error)
}

// Options configures a Bootstrapper.
type Options struct {
	// PoolPath is the btrfs path used as the pool's source. Required, and
	// chosen by the caller (it depends on where the package mounts btrfs).
	PoolPath string
	// PoolName defaults to "local".
	PoolName string
	// BridgeName pins the bridge's name; setting it means "this one or
	// nothing", so a taken name fails the network step. Left empty, bootstrap
	// prefers "incusbr0" and falls back to incusbr1, incusbr2 and so on when
	// that name belongs to something else (see ensureNetwork).
	BridgeName string
	// ListenAddress is set as core.https_address if that is unset. Default
	// "127.0.0.1:8443".
	ListenAddress string

	// Host supplies used subnets and interface names. Required.
	Host HostNet
	// Socket is incusd's local socket. Empty uses the Incus client's default.
	Socket string
	// Connect overrides the Incus client (tests).
	Connect func(ctx context.Context) (Incus, error)
	// FS overrides path inspection (tests).
	FS FS

	// WaitTimeout bounds waiting for Incus to answer (default 5 minutes);
	// PollInterval is the gap between tries (default 1 s).
	WaitTimeout  time.Duration
	PollInterval time.Duration
	// MaxAttempts and RetryDelay govern repeating a pass that hit a transient
	// error (defaults 5 and 3 s). Permanent errors are never retried.
	MaxAttempts int
	RetryDelay  time.Duration

	// OnChange, if set, is called with a copy of the status after every
	// change. It must not block.
	OnChange func(Status)
	Log      *slog.Logger
}

// StepState is the outcome of one step.
type StepState string

// Step outcomes.
const (
	StepPending StepState = "pending"
	StepRunning StepState = "running"
	StepCreated StepState = "created" // this run made it
	StepExists  StepState = "exists"  // already there; left alone
	StepSkipped StepState = "skipped" // couldn't run because an earlier step failed
	StepFailed  StepState = "failed"
)

// Step is one unit of work and what happened to it.
type Step struct {
	Name    string    `json:"name"`
	State   StepState `json:"state"`
	Message string    `json:"message,omitempty"`
}

// State is the overall state.
type State string

// Overall states.
const (
	StateIdle        State = "idle"
	StateWaiting     State = "waiting" // for Incus to answer
	StateRunning     State = "running"
	StateDone        State = "done"
	StateFailed      State = "failed"
	StateInterrupted State = "interrupted" // context cancelled; run again to finish
)

// Status is a snapshot for display.
type Status struct {
	State State `json:"state"`
	// Bridge is the network the setup settled on, once it has.
	Bridge     string    `json:"bridge,omitempty"`
	Attempt    int       `json:"attempt"`
	Steps      []Step    `json:"steps"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// Step names.
const (
	StepWait    = "wait"
	StepPool    = "storage-pool"
	StepNetwork = "network"
	StepRoot    = "profile-root-disk"
	StepNIC     = "profile-nic"
	StepAddress = "https-address"
)

var stepOrder = []string{StepWait, StepPool, StepNetwork, StepRoot, StepNIC, StepAddress}

// ErrRunning is returned by Run while another Run is in progress.
var ErrRunning = errors.New("bootstrap is already running")

// permanent marks an error no retry will fix.
type permanent struct{ err error }

func (p *permanent) Error() string { return p.err.Error() }
func (p *permanent) Unwrap() error { return p.err }

func perm(format string, a ...any) error { return &permanent{fmt.Errorf(format, a...)} }

// Bootstrapper performs and reports the setup.
type Bootstrapper struct {
	o Options

	mu      sync.Mutex
	running bool
	st      Status

	// bridge is the network chosen by the last ensureNetwork, used by the NIC
	// step. Only the run goroutine touches it.
	bridge string
}

// New returns a Bootstrapper. PoolPath and Host are required.
func New(o Options) (*Bootstrapper, error) {
	if o.PoolPath == "" {
		return nil, errors.New("bootstrap: PoolPath is required")
	}
	if o.Host == nil {
		return nil, errors.New("bootstrap: Host is required")
	}
	if o.PoolName == "" {
		o.PoolName = "local"
	}
	if len(o.BridgeName) > maxIfName {
		return nil, fmt.Errorf("bootstrap: bridge name %q is longer than the %d characters Linux allows", o.BridgeName, maxIfName)
	}
	if o.ListenAddress == "" {
		o.ListenAddress = "127.0.0.1:8443"
	}
	if o.WaitTimeout <= 0 {
		o.WaitTimeout = 5 * time.Minute
	}
	if o.PollInterval <= 0 {
		o.PollInterval = time.Second
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.RetryDelay <= 0 {
		o.RetryDelay = 3 * time.Second
	}
	if o.FS == nil {
		o.FS = osFS{}
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Connect == nil {
		sock := o.Socket
		o.Connect = func(ctx context.Context) (Incus, error) {
			return incus.ConnectIncusUnixWithContext(ctx, sock, nil)
		}
	}
	b := &Bootstrapper{o: o}
	b.st = b.freshStatus()
	return b, nil
}

func (b *Bootstrapper) freshStatus() Status {
	s := Status{State: StateIdle}
	for _, n := range stepOrder {
		s.Steps = append(s.Steps, Step{Name: n, State: StepPending})
	}
	return s
}

// Status returns a copy of the current status.
func (b *Bootstrapper) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.copyLocked()
}

func (b *Bootstrapper) copyLocked() Status {
	s := b.st
	s.Steps = slices.Clone(b.st.Steps)
	return s
}

// update changes the status under the lock and notifies outside it.
func (b *Bootstrapper) update(f func(*Status)) {
	b.mu.Lock()
	f(&b.st)
	snap := b.copyLocked()
	b.mu.Unlock()
	if b.o.OnChange != nil {
		b.o.OnChange(snap)
	}
}

func (b *Bootstrapper) setStep(name string, state StepState, msg string) {
	b.update(func(s *Status) {
		for i := range s.Steps {
			if s.Steps[i].Name == name {
				s.Steps[i].State, s.Steps[i].Message = state, msg
			}
		}
	})
	if msg != "" {
		b.o.Log.Info("bootstrap", "step", name, "state", string(state), "detail", msg)
	}
}

// Run waits for Incus, then creates whatever is missing. It returns nil when
// every step is done or found already in place.
func (b *Bootstrapper) Run(ctx context.Context) error {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return ErrRunning
	}
	b.running = true
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.running = false; b.mu.Unlock() }()

	b.update(func(s *Status) {
		*s = b.freshStatus()
		s.State, s.StartedAt = StateWaiting, time.Now()
	})
	err := b.run(ctx)
	b.update(func(s *Status) {
		s.FinishedAt = time.Now()
		switch {
		case err == nil:
			s.State = StateDone
		case ctx.Err() != nil:
			s.State, s.Error = StateInterrupted, "interrupted: "+ctx.Err().Error()
		default:
			s.State, s.Error = StateFailed, err.Error()
		}
	})
	return err
}

func (b *Bootstrapper) run(ctx context.Context) error {
	c, err := b.waitForIncus(ctx)
	if err != nil {
		b.setStep(StepWait, StepFailed, err.Error())
		return err
	}
	b.setStep(StepWait, StepExists, "Incus answers")
	b.update(func(s *Status) { s.State = StateRunning })

	var last error
	for attempt := 1; attempt <= b.o.MaxAttempts; attempt++ {
		b.update(func(s *Status) { s.Attempt = attempt })
		last = b.pass(ctx, c)
		if last == nil || ctx.Err() != nil || !transient(last) {
			c.Disconnect()
			return last
		}
		b.o.Log.Warn("bootstrap pass hit a transient error", "attempt", attempt, "error", last)
		c.Disconnect()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(b.o.RetryDelay):
		}
		// The connection may have gone with the error (Incus restarting).
		if c, err = b.waitForIncus(ctx); err != nil {
			return err
		}
	}
	c.Disconnect()
	return fmt.Errorf("giving up after %d attempts: %w", b.o.MaxAttempts, last)
}

func (b *Bootstrapper) waitForIncus(ctx context.Context) (Incus, error) {
	deadline := time.NewTimer(b.o.WaitTimeout)
	defer deadline.Stop()
	var lastErr error
	for {
		c, err := b.o.Connect(ctx)
		if err == nil {
			if _, _, err = c.GetServer(); err == nil {
				return c, nil
			}
			c.Disconnect()
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("Incus didn't answer within %s: %w", b.o.WaitTimeout, lastErr)
		case <-time.After(b.o.PollInterval):
		}
	}
}

// transient reports whether trying again could help.
func transient(err error) bool {
	var p *permanent
	if errors.As(err, &p) {
		return false
	}
	var se incusapi.StatusError
	if errors.As(err, &se) {
		switch c := se.Status(); {
		case c >= 500, c == http.StatusConflict, c == http.StatusPreconditionFailed,
			c == http.StatusRequestTimeout, c == http.StatusTooManyRequests:
			return true
		default:
			return false
		}
	}
	return true // connection-level failures
}

// pass runs every step once. A failed step doesn't stop independent ones: a
// taken bridge name must not prevent the root disk or the listen address.
func (b *Bootstrapper) pass(ctx context.Context, c Incus) error {
	var errs []error
	poolOK, netOK := false, false

	step := func(name string, f func() (StepState, string, error)) bool {
		if ctx.Err() != nil {
			return false
		}
		b.setStep(name, StepRunning, "")
		state, msg, err := f()
		if err != nil {
			b.setStep(name, StepFailed, err.Error())
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return false
		}
		b.setStep(name, state, msg)
		return true
	}
	skip := func(name, why string) {
		if ctx.Err() == nil {
			b.setStep(name, StepSkipped, why)
		}
	}

	poolOK = step(StepPool, func() (StepState, string, error) { return b.ensurePool(c) })
	netOK = step(StepNetwork, func() (StepState, string, error) { return b.ensureNetwork(c) })
	if poolOK {
		step(StepRoot, func() (StepState, string, error) { return b.ensureProfileDevice(c, "root") })
	} else {
		skip(StepRoot, "the storage pool step failed")
	}
	if netOK {
		step(StepNIC, func() (StepState, string, error) { return b.ensureProfileDevice(c, "eth0") })
	} else {
		skip(StepNIC, "the network step failed")
	}
	step(StepAddress, func() (StepState, string, error) { return b.ensureAddress(c) })

	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(errs...)
}

func notFound(err error) bool { return incusapi.StatusErrorCheck(err, http.StatusNotFound) }

func (b *Bootstrapper) ensurePool(c Incus) (StepState, string, error) {
	p, _, err := c.GetStoragePool(b.o.PoolName)
	if err == nil {
		switch p.Status {
		case "", "Created":
		case "Pending":
			// A creation we or someone else started a moment ago; look again.
			return "", "", fmt.Errorf("storage pool %q is still being created", b.o.PoolName)
		default:
			return "", "", perm("storage pool %q exists but is %s; fix or remove it, bootstrap won't touch it", b.o.PoolName, p.Status)
		}
		return StepExists, fmt.Sprintf("pool %q (%s) already exists; left as it is", b.o.PoolName, p.Driver), nil
	}
	if !notFound(err) {
		return "", "", err
	}
	if err := validatePoolPath(b.o.FS, b.o.PoolPath); err != nil {
		return "", "", &permanent{err}
	}
	err = c.CreateStoragePool(incusapi.StoragePoolsPost{
		Name:           b.o.PoolName,
		Driver:         "btrfs",
		StoragePoolPut: incusapi.StoragePoolPut{Config: map[string]string{"source": b.o.PoolPath}},
	})
	if err != nil {
		return "", "", err
	}
	return StepCreated, fmt.Sprintf("created btrfs pool %q at %s", b.o.PoolName, b.o.PoolPath), nil
}

// Names and limits for the bridge.
const (
	defaultBridge = "incusbr"
	// maxIfName is the longest Linux interface name.
	maxIfName = 15
	// maxBridgeCandidates bounds the fallback: incusbr0 to incusbr9. More would
	// mean something is creating bridges in a loop.
	maxBridgeCandidates = 10
	// bridgeMarker tags networks bootstrap made, so a later start finds its own
	// network under a fallback name instead of making another one.
	bridgeMarker = "user.wei.bootstrap"
)

// bridgeCandidates are the names bootstrap tries when none is configured, in
// order of preference.
func bridgeCandidates() []string {
	var out []string
	for i := 0; i < maxBridgeCandidates; i++ {
		if n := fmt.Sprintf("%s%d", defaultBridge, i); len(n) <= maxIfName {
			out = append(out, n)
		}
	}
	return out
}

const sharedNamespaceHint = "WSL distributions share one network namespace, so another distribution or Docker may own it"

// ensureNetwork finds or makes the bridge for the default profile.
//
// With a configured name that is the only candidate and a taken name is an
// error. Without one, the candidates incusbr0..incusbr9 are all looked at on
// every run, because the name this Incus used last time may not be the first
// free one now (a neighbouring distribution that held incusbr0 may be gone,
// or a later one may have taken incusbr1). The first candidate that is a
// bridge of this Incus and either is incusbr0 (what earlier versions made) or
// carries our marker is reused; only if there is none is the first free name
// created. Foreign interfaces are never touched: they may belong to a running
// distribution, and the firewall chains Incus makes are named after the
// bridge, so two Incus daemons must not share a bridge name.
func (b *Bootstrapper) ensureNetwork(c Incus) (StepState, string, error) {
	explicit := b.o.BridgeName != ""
	candidates := bridgeCandidates()
	if explicit {
		candidates = []string{b.o.BridgeName}
	}
	var (
		reuse, free string
		taken       []string // why a name was passed over
	)
	var pending string
	for _, name := range candidates {
		n, _, err := c.GetNetwork(name)
		switch {
		case err == nil && !n.Managed:
			taken = append(taken, fmt.Sprintf("%s is an interface Incus doesn't manage (type %s)", name, n.Type))
		case err == nil:
			if n.Type != "bridge" || !(explicit || name == candidates[0] || (n.Config[bridgeMarker] == "true" || n.Config[legacy.BootstrapKey] == "true")) {
				taken = append(taken, fmt.Sprintf("%s is a network of this Incus that bootstrap didn't make", name))
				continue
			}
			switch n.Status {
			case "Pending":
				pending = name
			case "Errored":
				return "", "", perm("network %q exists but its creation failed; fix or delete it, bootstrap won't touch it", name)
			}
			if reuse == "" {
				reuse = name
			}
		case !notFound(err):
			return "", "", err
		default:
			// Incus doesn't know it, but the kernel might: an interface of that
			// name would make the bridge creation fail with a confusing error.
			names, err := b.o.Host.InterfaceNames()
			if err != nil {
				return "", "", fmt.Errorf("list host interfaces: %w", err)
			}
			if slices.Contains(names, name) {
				taken = append(taken, fmt.Sprintf("%s is an existing host interface that Incus doesn't manage", name))
			} else if free == "" {
				free = name
			}
		}
	}

	if reuse != "" {
		if reuse == pending {
			return "", "", fmt.Errorf("network %q is still being created", reuse)
		}
		b.chose(reuse)
		return StepExists, fmt.Sprintf("network %q already exists; left as it is%s", reuse, b.fallbackNote(reuse, taken)), nil
	}
	if free == "" {
		if explicit {
			return "", "", perm("the name %q is taken: %s; %s. Pick another bridge name or remove that interface",
				b.o.BridgeName, strings.Join(taken, "; "), sharedNamespaceHint)
		}
		return "", "", perm("no free bridge name among %s..%s (%s); %s",
			candidates[0], candidates[len(candidates)-1], strings.Join(taken, "; "), sharedNamespaceHint)
	}

	used, err := b.o.Host.UsedIPv4Prefixes()
	if err != nil {
		return "", "", fmt.Errorf("read host networks: %w", err)
	}
	subnet, err := PickSubnet(used, hostSeed(free))
	if err != nil {
		return "", "", &permanent{err}
	}
	err = c.CreateNetwork(incusapi.NetworksPost{
		Name: free,
		Type: "bridge",
		NetworkPut: incusapi.NetworkPut{Config: map[string]string{
			"ipv4.address": gatewayCIDR(subnet),
			"ipv4.nat":     "true",
			// WSL's NAT network carries no IPv6 to the guests' NAT; leaving it off
			// avoids a half-working default route inside machines.
			"ipv6.address": "none",
			bridgeMarker:   "true",
		}},
	})
	if err != nil {
		// Another distribution may have taken the name since we looked: the next
		// pass sees it and moves on.
		return "", "", err
	}
	b.chose(free)
	return StepCreated, fmt.Sprintf("created bridge %q on %s with NAT%s", free, subnet, b.fallbackNote(free, taken)), nil
}

// chose records the bridge the setup uses.
func (b *Bootstrapper) chose(name string) {
	b.bridge = name
	b.update(func(s *Status) { s.Bridge = name })
}

// fallbackNote explains, when the preferred name wasn't used, why not. The
// note is part of the step's message and goes to the log.
func (b *Bootstrapper) fallbackNote(name string, taken []string) string {
	if b.o.BridgeName != "" || name == defaultBridge+"0" || len(taken) == 0 {
		return ""
	}
	note := fmt.Sprintf(" instead of %s0 (%s)", defaultBridge, strings.Join(taken, "; "))
	b.o.Log.Warn("the default bridge name is taken, using another", "bridge", name, "because", strings.Join(taken, "; "), "hint", sharedNamespaceHint)
	return note
}

func hostSeed(bridge string) string {
	h, _ := os.Hostname()
	return h + "/" + bridge
}

// ensureProfileDevice adds the root disk ("root") or the NIC ("eth0") to the
// default profile, if the profile has none of that kind. Any existing device of
// the kind counts, whatever it is called and wherever it points: replacing
// someone's root disk would move every new instance.
func (b *Bootstrapper) ensureProfileDevice(c Incus, which string) (StepState, string, error) {
	const profile = "default"
	for try := 0; try < 3; try++ {
		p, etag, err := c.GetProfile(profile)
		missing := notFound(err)
		if err != nil && !missing {
			return "", "", err
		}
		var devices map[string]map[string]string
		if !missing {
			devices = p.Devices
		}
		dev, name := b.device(which)
		if existing := findDevice(devices, which); existing != "" {
			return StepExists, fmt.Sprintf("profile %q already has %s %q; left as it is", profile, deviceKind(which), existing), nil
		}
		nd := make(map[string]map[string]string, len(devices)+1)
		for k, v := range devices {
			nd[k] = v
		}
		nd[name] = dev
		if missing {
			err = c.CreateProfile(incusapi.ProfilesPost{Name: profile, ProfilePut: incusapi.ProfilePut{Devices: nd}})
		} else {
			put := p.Writable()
			put.Devices = nd
			err = c.UpdateProfile(profile, put, etag)
		}
		if incusapi.StatusErrorCheck(err, http.StatusPreconditionFailed) {
			continue // someone changed the profile between our read and write; look again
		}
		if err != nil {
			return "", "", err
		}
		return StepCreated, fmt.Sprintf("added %s %q to profile %q", deviceKind(which), name, profile), nil
	}
	return "", "", errors.New("the default profile kept changing underneath us")
}

func deviceKind(which string) string {
	if which == "root" {
		return "a root disk"
	}
	return "a network device"
}

func (b *Bootstrapper) device(which string) (map[string]string, string) {
	if which == "root" {
		return map[string]string{"type": "disk", "path": "/", "pool": b.o.PoolName}, "root"
	}
	return map[string]string{"type": "nic", "name": "eth0", "network": b.bridge}, "eth0"
}

func findDevice(devices map[string]map[string]string, which string) string {
	names := make([]string, 0, len(devices))
	for n := range devices {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		d := devices[n]
		switch which {
		case "root":
			if d["type"] == "disk" && d["path"] == "/" {
				return n
			}
		default:
			if d["type"] == "nic" {
				return n
			}
		}
	}
	return ""
}

func (b *Bootstrapper) ensureAddress(c Incus) (StepState, string, error) {
	const key = "core.https_address"
	srv, etag, err := c.GetServer()
	if err != nil {
		return "", "", err
	}
	if cur := strings.TrimSpace(srv.Config[key]); cur != "" {
		return StepExists, fmt.Sprintf("%s is already %q; left as it is", key, cur), nil
	}
	put := srv.Writable()
	cfg := make(map[string]string, len(put.Config)+1)
	for k, v := range put.Config {
		cfg[k] = v
	}
	cfg[key] = b.o.ListenAddress
	put.Config = cfg
	if err := c.UpdateServer(put, etag); err != nil {
		return "", "", err
	}
	return StepCreated, fmt.Sprintf("set %s to %s", key, b.o.ListenAddress), nil
}

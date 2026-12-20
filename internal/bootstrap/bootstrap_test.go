package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	incusapi "github.com/lxc/incus/v7/shared/api"
)

// fakeIncus is an in-memory Incus holding only what bootstrap touches. It
// follows Incus's behaviour where bootstrap depends on it: 404 for unknown
// pools, networks and profiles; ETag checks on profile and server updates;
// the default profile exists from the start.
type fakeIncus struct {
	mu       sync.Mutex
	pools    map[string]*incusapi.StoragePool
	networks map[string]*incusapi.Network
	profiles map[string]*incusapi.Profile
	config   map[string]string
	version  int // bumped on every mutation; used as the ETag

	// Fault injection. Mutating calls are numbered from 1.
	mutations   int
	failOn      int  // the call that fails (0 = none)
	applyOnFail bool // the failing call still takes effect (a reply lost on the way back)
	onFail      func()
	failErr     error

	calls []string

	// Cancel-at-any-call injection: the cancelAt-th call of any kind (reads
	// too) cancels the run's context and fails without taking effect.
	allCalls int
	cancelAt int
	cancel   func()
}

// pre runs at the start of every method, with f.mu held.
func (f *fakeIncus) pre() error {
	f.allCalls++
	if f.cancelAt != 0 && f.allCalls == f.cancelAt {
		f.cancel()
		return context.Canceled
	}
	return nil
}

func newFake() *fakeIncus {
	return &fakeIncus{
		pools:    map[string]*incusapi.StoragePool{},
		networks: map[string]*incusapi.Network{},
		profiles: map[string]*incusapi.Profile{"default": {Name: "default", ProfilePut: incusapi.ProfilePut{Devices: map[string]map[string]string{}, Config: map[string]string{}}}},
		config:   map[string]string{},
	}
}

func (f *fakeIncus) etag() string { return fmt.Sprint(f.version) }

// mutate numbers a mutating call and decides whether it fails. apply runs
// when the call takes effect.
func (f *fakeIncus) mutate(name string, apply func() error) error {
	f.calls = append(f.calls, name)
	f.mutations++
	if f.failOn != 0 && f.mutations == f.failOn {
		if f.applyOnFail {
			_ = apply()
			f.version++
		}
		if f.onFail != nil {
			f.onFail()
		}
		if f.failErr != nil {
			return f.failErr
		}
		return context.Canceled
	}
	if err := apply(); err != nil {
		return err
	}
	f.version++
	return nil
}

func (f *fakeIncus) GetServer() (*incusapi.Server, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return nil, "", err
	}
	cfg := map[string]string{}
	for k, v := range f.config {
		cfg[k] = v
	}
	return &incusapi.Server{ServerPut: incusapi.ServerPut{Config: cfg}}, f.etag(), nil
}

func (f *fakeIncus) UpdateServer(s incusapi.ServerPut, etag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return err
	}
	return f.mutate("UpdateServer", func() error {
		if etag != f.etag() {
			return incusapi.StatusErrorf(http.StatusPreconditionFailed, "etag")
		}
		f.config = map[string]string{}
		for k, v := range s.Config {
			f.config[k] = v
		}
		return nil
	})
}

func (f *fakeIncus) GetStoragePool(name string) (*incusapi.StoragePool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return nil, "", err
	}
	p, ok := f.pools[name]
	if !ok {
		return nil, "", incusapi.StatusErrorf(http.StatusNotFound, "not found")
	}
	cp := *p
	return &cp, f.etag(), nil
}

func (f *fakeIncus) CreateStoragePool(p incusapi.StoragePoolsPost) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return err
	}
	return f.mutate("CreateStoragePool", func() error {
		if _, ok := f.pools[p.Name]; ok {
			return incusapi.StatusErrorf(http.StatusConflict, "exists")
		}
		f.pools[p.Name] = &incusapi.StoragePool{Name: p.Name, Driver: p.Driver, Status: "Created", StoragePoolPut: p.StoragePoolPut}
		return nil
	})
}

func (f *fakeIncus) GetNetwork(name string) (*incusapi.Network, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return nil, "", err
	}
	n, ok := f.networks[name]
	if !ok {
		return nil, "", incusapi.StatusErrorf(http.StatusNotFound, "not found")
	}
	cp := *n
	return &cp, f.etag(), nil
}

func (f *fakeIncus) CreateNetwork(n incusapi.NetworksPost) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return err
	}
	return f.mutate("CreateNetwork", func() error {
		if _, ok := f.networks[n.Name]; ok {
			return incusapi.StatusErrorf(http.StatusConflict, "exists")
		}
		f.networks[n.Name] = &incusapi.Network{Name: n.Name, Type: n.Type, Managed: true, Status: "Created", NetworkPut: n.NetworkPut}
		return nil
	})
}

func (f *fakeIncus) GetProfile(name string) (*incusapi.Profile, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return nil, "", err
	}
	p, ok := f.profiles[name]
	if !ok {
		return nil, "", incusapi.StatusErrorf(http.StatusNotFound, "not found")
	}
	cp := *p
	cp.Devices = cloneDevices(p.Devices)
	return &cp, f.etag(), nil
}

func (f *fakeIncus) CreateProfile(p incusapi.ProfilesPost) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return err
	}
	return f.mutate("CreateProfile", func() error {
		if _, ok := f.profiles[p.Name]; ok {
			return incusapi.StatusErrorf(http.StatusConflict, "exists")
		}
		f.profiles[p.Name] = &incusapi.Profile{Name: p.Name, ProfilePut: incusapi.ProfilePut{Devices: cloneDevices(p.Devices), Config: p.Config}}
		return nil
	})
}

func (f *fakeIncus) UpdateProfile(name string, put incusapi.ProfilePut, etag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.pre(); err != nil {
		return err
	}
	return f.mutate("UpdateProfile", func() error {
		p, ok := f.profiles[name]
		if !ok {
			return incusapi.StatusErrorf(http.StatusNotFound, "not found")
		}
		if etag != f.etag() {
			return incusapi.StatusErrorf(http.StatusPreconditionFailed, "etag")
		}
		p.ProfilePut = incusapi.ProfilePut{Description: put.Description, Config: put.Config, Devices: cloneDevices(put.Devices)}
		return nil
	})
}

func (f *fakeIncus) Disconnect() {}

func cloneDevices(d map[string]map[string]string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for k, v := range d {
		m := map[string]string{}
		for a, b := range v {
			m[a] = b
		}
		out[k] = m
	}
	return out
}

// snapshot is everything observable, for equality checks.
func (f *fakeIncus) snapshot() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	pools := map[string]incusapi.StoragePool{}
	for k, v := range f.pools {
		pools[k] = *v
	}
	nets := map[string]incusapi.Network{}
	for k, v := range f.networks {
		nets[k] = *v
	}
	profs := map[string]map[string]map[string]string{}
	for k, v := range f.profiles {
		profs[k] = cloneDevices(v.Devices)
	}
	return map[string]any{"pools": pools, "networks": nets, "profiles": profs, "config": f.config}
}

type fakeFS map[string]PathInfo

func (f fakeFS) Inspect(p string) (PathInfo, error) { return f[p], nil }

var btrfsParent = fakeFS{"/pool": {Exists: true, IsDir: true, Btrfs: true}}

type fakeHost struct {
	used  []netip.Prefix
	names []string
	err   error
}

func (h fakeHost) UsedIPv4Prefixes() ([]netip.Prefix, error) { return h.used, h.err }
func (h fakeHost) InterfaceNames() ([]string, error)         { return h.names, h.err }

func newBoot(t *testing.T, f *fakeIncus, mod func(*Options)) *Bootstrapper {
	t.Helper()
	o := Options{
		PoolPath: "/pool/local",
		Host:     fakeHost{names: []string{"lo", "eth0"}},
		FS:       btrfsParent,
		Connect: func(context.Context) (Incus, error) {
			return f, nil
		},
		PollInterval: time.Millisecond, WaitTimeout: time.Second,
		RetryDelay: time.Millisecond, MaxAttempts: 3,
	}
	if mod != nil {
		mod(&o)
	}
	b, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func stepStates(s Status) map[string]StepState {
	m := map[string]StepState{}
	for _, st := range s.Steps {
		m[st.Name] = st.State
	}
	return m
}

func TestFreshSetupCreatesEverything(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := b.Status()
	if st.State != StateDone {
		t.Fatalf("state = %s (%s)", st.State, st.Error)
	}
	want := map[string]StepState{StepWait: StepExists, StepPool: StepCreated, StepNetwork: StepCreated,
		StepRoot: StepCreated, StepNIC: StepCreated, StepAddress: StepCreated}
	if got := stepStates(st); !reflect.DeepEqual(got, want) {
		t.Fatalf("steps = %v", got)
	}
	pool := f.pools["local"]
	if pool == nil || pool.Driver != "btrfs" || pool.Config["source"] != "/pool/local" {
		t.Fatalf("pool = %+v", pool)
	}
	net := f.networks["incusbr0"]
	if net == nil || net.Config["ipv4.nat"] != "true" || !strings.HasSuffix(net.Config["ipv4.address"], ".1/24") || net.Config["ipv6.address"] != "none" {
		t.Fatalf("network = %+v", net)
	}
	dev := f.profiles["default"].Devices
	if dev["root"]["pool"] != "local" || dev["root"]["path"] != "/" || dev["root"]["type"] != "disk" {
		t.Fatalf("root = %v", dev["root"])
	}
	if dev["eth0"]["network"] != "incusbr0" || dev["eth0"]["type"] != "nic" || dev["eth0"]["name"] != "eth0" {
		t.Fatalf("eth0 = %v", dev["eth0"])
	}
	if f.config["core.https_address"] != "127.0.0.1:8443" {
		t.Fatalf("config = %v", f.config)
	}
}

func TestSecondRunChangesNothing(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, n := f.snapshot(), f.mutations
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.mutations != n || !reflect.DeepEqual(before, f.snapshot()) {
		t.Fatalf("second run mutated state: %v", f.calls[n:])
	}
	for _, name := range []string{StepPool, StepNetwork, StepRoot, StepNIC, StepAddress} {
		if got := stepStates(b.Status())[name]; got != StepExists {
			t.Errorf("%s = %s, want exists", name, got)
		}
	}
}

// Everything that exists is left alone, however different it is from what
// bootstrap would have made.
func TestExistingResourcesAreNeverModified(t *testing.T) {
	f := newFake()
	f.pools["local"] = &incusapi.StoragePool{Name: "local", Driver: "zfs", Status: "Created",
		StoragePoolPut: incusapi.StoragePoolPut{Config: map[string]string{"source": "tank/incus"}}}
	f.networks["incusbr0"] = &incusapi.Network{Name: "incusbr0", Type: "bridge", Managed: true, Status: "Created",
		NetworkPut: incusapi.NetworkPut{Config: map[string]string{"ipv4.address": "192.168.77.1/24", "ipv4.nat": "false"}}}
	f.profiles["default"].Devices = map[string]map[string]string{
		"root": {"type": "disk", "path": "/", "pool": "other"},
		"net0": {"type": "nic", "network": "somebr"},
	}
	f.config["core.https_address"] = "[::]:8444"
	before := f.snapshot()
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.mutations != 0 || !reflect.DeepEqual(before, f.snapshot()) {
		t.Fatalf("existing setup was modified: %v", f.calls)
	}
}

func TestExistingDeviceOfAnotherNameCounts(t *testing.T) {
	f := newFake()
	f.profiles["default"].Devices = map[string]map[string]string{"disk0": {"type": "disk", "path": "/", "pool": "x"}}
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.profiles["default"].Devices["root"]; ok {
		t.Fatal("added a second root disk")
	}
	if _, ok := f.profiles["default"].Devices["eth0"]; !ok {
		t.Fatal("did not add eth0")
	}
}

func TestMissingDefaultProfileIsCreated(t *testing.T) {
	f := newFake()
	delete(f.profiles, "default")
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	dev := f.profiles["default"].Devices
	if dev["root"] == nil || dev["eth0"] == nil {
		t.Fatalf("devices = %v", dev)
	}
}

func TestOtherDevicesInTheProfileSurvive(t *testing.T) {
	f := newFake()
	f.profiles["default"].Devices = map[string]map[string]string{"gpu": {"type": "gpu"}}
	f.profiles["default"].Config = map[string]string{"limits.cpu": "2"}
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.profiles["default"].Devices["gpu"]["type"] != "gpu" || f.profiles["default"].Config["limits.cpu"] != "2" {
		t.Fatalf("profile = %+v", f.profiles["default"])
	}
}

// A configured name is "this one or nothing": the fallback is only for the
// default.
func TestBridgeNameConflicts(t *testing.T) {
	tests := []struct {
		name string
		prep func(*fakeIncus)
		host fakeHost
		want string
	}{
		{"unmanaged network in Incus", func(f *fakeIncus) {
			f.networks["incusbr0"] = &incusapi.Network{Name: "incusbr0", Type: "bridge", Managed: false}
		}, fakeHost{names: []string{"incusbr0"}}, "doesn't manage"},
		{"host interface Incus doesn't list", func(*fakeIncus) {}, fakeHost{names: []string{"lo", "incusbr0"}}, "an existing host interface"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			tt.prep(f)
			b := newBoot(t, f, func(o *Options) { o.Host = tt.host; o.BridgeName = "incusbr0" })
			err := b.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "WSL") || !strings.Contains(err.Error(), `"incusbr0"`) {
				t.Fatalf("err = %v", err)
			}
			if _, ok := f.networks["incusbr0"]; ok && tt.name != "unmanaged network in Incus" {
				t.Fatal("created the bridge anyway")
			}
			st := stepStates(b.Status())
			if st[StepNetwork] != StepFailed || st[StepNIC] != StepSkipped {
				t.Fatalf("steps = %v", st)
			}
			// Independent work still happened.
			if st[StepPool] != StepCreated || st[StepRoot] != StepCreated || st[StepAddress] != StepCreated {
				t.Fatalf("independent steps didn't run: %v", st)
			}
			if f.mutations > 4 {
				t.Fatalf("a permanent error was retried: %v", f.calls)
			}
			if b.Status().State != StateFailed {
				t.Fatalf("state = %s", b.Status().State)
			}
		})
	}
}

func TestSubnetAvoidsHostRoutes(t *testing.T) {
	f := newFake()
	// Occupy the whole search start: everything in 10.0.0.0/9 and 10.128.0.0/10,
	// leaving only 10.192.0.0/10 free.
	used := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/9"), netip.MustParsePrefix("10.128.0.0/10")}
	b := newBoot(t, f, func(o *Options) { o.Host = fakeHost{used: used, names: []string{"lo"}} })
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	gw := netip.MustParsePrefix(f.networks["incusbr0"].Config["ipv4.address"])
	if !netip.MustParsePrefix("10.192.0.0/10").Contains(gw.Addr()) {
		t.Fatalf("picked %s, inside a used range", gw)
	}
}

func TestSubnetExhausted(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, func(o *Options) {
		o.Host = fakeHost{used: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, names: []string{"lo"}}
	})
	err := b.Run(context.Background())
	if !errors.Is(err, ErrNoSubnet) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := f.networks["incusbr0"]; ok {
		t.Fatal("created a network")
	}
}

func TestPickSubnetTable(t *testing.T) {
	tests := []struct {
		name string
		used []netip.Prefix
		ok   func(netip.Prefix) bool
	}{
		{"no routes", nil, func(p netip.Prefix) bool { return p.Bits() == 24 && p.Addr().As4()[0] == 10 }},
		{"large overlapping range", []netip.Prefix{netip.MustParsePrefix("10.0.0.0/9")}, func(p netip.Prefix) bool {
			return !p.Overlaps(netip.MustParsePrefix("10.0.0.0/9"))
		}},
		{"invalid prefixes ignored", []netip.Prefix{{}}, func(p netip.Prefix) bool { return p.IsValid() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := PickSubnet(tt.used, "seed")
			if err != nil || !tt.ok(p) {
				t.Fatalf("p=%v err=%v", p, err)
			}
			again, _ := PickSubnet(tt.used, "seed")
			if again != p {
				t.Fatal("not deterministic")
			}
		})
	}
	if got := gatewayCIDR(netip.MustParsePrefix("10.7.8.0/24")); got != "10.7.8.1/24" {
		t.Fatalf("gateway = %s", got)
	}
}

func TestPoolPathValidation(t *testing.T) {
	tests := []struct {
		name string
		path string
		fs   fakeFS
		want string // "" = ok
	}{
		{"new path on btrfs", "/pool/local", btrfsParent, ""},
		{"relative", "pool/local", btrfsParent, "absolute"},
		{"unclean", "/pool/../pool/local", btrfsParent, "clean"},
		{"inside incus dir", "/var/lib/incus/pool", fakeFS{"/var/lib/incus": {Exists: true, IsDir: true, Btrfs: true}}, "inside"},
		{"parent missing", "/pool/local", fakeFS{}, "doesn't exist"},
		{"parent not btrfs", "/pool/local", fakeFS{"/pool": {Exists: true, IsDir: true}}, "isn't on a btrfs"},
		{"existing subvolume", "/pool/local", fakeFS{"/pool/local": {Exists: true, IsDir: true, Btrfs: true, Subvolume: true}}, ""},
		{"existing plain directory", "/pool/local", fakeFS{"/pool/local": {Exists: true, IsDir: true, Btrfs: true}}, "subvolume"},
		{"existing on ext4", "/pool/local", fakeFS{"/pool/local": {Exists: true, IsDir: true}}, "subvolume"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePoolPath(tt.fs, tt.path)
			switch {
			case tt.want == "" && err != nil:
				t.Fatal(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestBadPoolPathFailsWithoutCreatingAnything(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, func(o *Options) { o.FS = fakeFS{"/pool": {Exists: true, IsDir: true}} })
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "btrfs") {
		t.Fatalf("err = %v", err)
	}
	if len(f.pools) != 0 {
		t.Fatal("created a pool")
	}
	if st := stepStates(b.Status()); st[StepPool] != StepFailed || st[StepRoot] != StepSkipped || st[StepNetwork] != StepCreated {
		t.Fatalf("steps = %v", st)
	}
	// An existing pool needs no valid path at all.
	f.pools["local"] = &incusapi.StoragePool{Name: "local", Driver: "dir", Status: "Created"}
	if err := b.Run(context.Background()); err != nil {
		t.Fatalf("existing pool: %v", err)
	}
}

func TestErroredPoolIsPermanentPendingIsTransient(t *testing.T) {
	f := newFake()
	f.pools["local"] = &incusapi.StoragePool{Name: "local", Status: "Errored"}
	b := newBoot(t, f, nil)
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Errored") {
		t.Fatalf("err = %v", err)
	}
	if b.Status().Attempt != 1 {
		t.Fatalf("errored pool retried %d times", b.Status().Attempt)
	}

	f = newFake()
	f.pools["local"] = &incusapi.StoragePool{Name: "local", Status: "Pending"}
	b = newBoot(t, f, nil)
	calls := 0
	b.o.Connect = func(context.Context) (Incus, error) {
		calls++
		if calls == 3 { // became ready between attempts
			f.pools["local"].Status = "Created"
		}
		return f, nil
	}
	if err := b.Run(context.Background()); err != nil {
		t.Fatalf("pending pool never resolved: %v", err)
	}
}

func TestWaitsForIncus(t *testing.T) {
	f := newFake()
	n := 0
	b := newBoot(t, f, func(o *Options) {
		o.Connect = func(context.Context) (Incus, error) {
			n++
			if n < 4 {
				return nil, errors.New("connection refused")
			}
			return f, nil
		}
	})
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("connect tried %d times", n)
	}
}

func TestWaitTimeout(t *testing.T) {
	b := newBoot(t, newFake(), func(o *Options) {
		o.WaitTimeout = 20 * time.Millisecond
		o.Connect = func(context.Context) (Incus, error) { return nil, errors.New("connection refused") }
	})
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "didn't answer") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v", err)
	}
	if st := b.Status(); st.State != StateFailed || stepStates(st)[StepWait] != StepFailed {
		t.Fatalf("status = %+v", st)
	}
}

func TestTransientErrorIsRetried(t *testing.T) {
	f := newFake()
	f.failOn, f.failErr = 2, incusapi.StatusErrorf(http.StatusInternalServerError, "database is locked") // the network create
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(); st.Attempt != 2 || st.State != StateDone {
		t.Fatalf("status = %+v", st)
	}
	if f.networks["incusbr0"] == nil || f.profiles["default"].Devices["eth0"] == nil {
		t.Fatal("setup incomplete after retry")
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	f := newFake()
	f.failOn = 0
	b := newBoot(t, f, func(o *Options) {
		o.Connect = func(context.Context) (Incus, error) { return &alwaysFails{f}, nil }
	})
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "giving up after 3 attempts") {
		t.Fatalf("err = %v", err)
	}
}

type alwaysFails struct{ *fakeIncus }

func (a *alwaysFails) CreateStoragePool(incusapi.StoragePoolsPost) error {
	return incusapi.StatusErrorf(http.StatusServiceUnavailable, "starting")
}

func TestConcurrentRunRefused(t *testing.T) {
	f := newFake()
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	b := newBoot(t, f, func(o *Options) {
		o.Connect = func(ctx context.Context) (Incus, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return f, nil
		}
	})
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	<-entered
	if err := b.Run(context.Background()); !errors.Is(err, ErrRunning) {
		t.Fatalf("err = %v", err)
	}
	if b.Status().State != StateWaiting {
		t.Fatalf("state = %s", b.Status().State)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStatusNotifications(t *testing.T) {
	var mu sync.Mutex
	var seen []Status
	f := newFake()
	b := newBoot(t, f, func(o *Options) {
		o.OnChange = func(s Status) { mu.Lock(); seen = append(seen, s); mu.Unlock() }
	})
	if st := b.Status(); st.State != StateIdle || len(st.Steps) != len(stepOrder) {
		t.Fatalf("initial status = %+v", st)
	}
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 8 || seen[0].State != StateWaiting || seen[len(seen)-1].State != StateDone {
		t.Fatalf("%d notifications; first %s, last %s", len(seen), seen[0].State, seen[len(seen)-1].State)
	}
	// Snapshots are copies: mutating one must not change the next.
	seen[0].Steps[0].State = "tampered"
	if b.Status().Steps[0].State == "tampered" {
		t.Fatal("status shares memory with snapshots")
	}
	if b.Status().FinishedAt.IsZero() || b.Status().StartedAt.IsZero() {
		t.Fatal("missing timestamps")
	}
}

// The core safety claim: stop the run at every mutating call, in both ways a
// request can be cut short (it never happened; it happened but the answer was
// lost), then run again. The end state must equal an uninterrupted run, with
// nothing created twice and nothing replaced.
func TestInterruptionAtEveryStep(t *testing.T) {
	ref := newFake()
	if err := newBoot(t, ref, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want, total := ref.snapshot(), ref.mutations
	// pool, network, root disk, eth0, listen address
	if total != 5 {
		t.Fatalf("reference run made %d mutating calls: %v", total, ref.calls)
	}

	for k := 1; k <= total; k++ {
		for _, applied := range []bool{false, true} {
			t.Run(fmt.Sprintf("call %d applied=%v", k, applied), func(t *testing.T) {
				f := newFake()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f.failOn, f.applyOnFail, f.onFail = k, applied, cancel
				b := newBoot(t, f, nil)

				err := b.Run(ctx)
				if err == nil {
					t.Fatal("interrupted run reported success")
				}
				if st := b.Status(); st.State != StateInterrupted {
					t.Fatalf("state = %s (%s)", st.State, st.Error)
				}

				f.failOn = 0
				if err := b.Run(context.Background()); err != nil {
					t.Fatalf("resume: %v", err)
				}
				if got := f.snapshot(); !reflect.DeepEqual(got, want) {
					t.Fatalf("end state differs from an uninterrupted run:\n got %v\nwant %v", got, want)
				}
				// A third run is a no-op.
				n := f.mutations
				if err := b.Run(context.Background()); err != nil || f.mutations != n {
					t.Fatalf("third run: err=%v mutations %d -> %d", err, n, f.mutations)
				}
			})
		}
	}
}

func TestInterruptionBeforeAnyMutationLeavesNothing(t *testing.T) {
	f := newFake()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := newBoot(t, f, nil)
	if err := b.Run(ctx); err == nil {
		t.Fatal("expected an error")
	}
	if f.mutations != 0 {
		t.Fatalf("mutated after cancel: %v", f.calls)
	}
	if b.Status().State != StateInterrupted {
		t.Fatalf("state = %s", b.Status().State)
	}
}

func TestProfileEtagConflictIsRetried(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, nil)
	// Someone else edits the profile between our read and write, once.
	racer := &racingIncus{fakeIncus: f}
	b.o.Connect = func(context.Context) (Incus, error) { return racer, nil }
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	dev := f.profiles["default"].Devices
	if dev["root"] == nil || dev["eth0"] == nil || dev["other"] == nil {
		t.Fatalf("devices = %v (the racing change must survive)", dev)
	}
}

type racingIncus struct {
	*fakeIncus
	raced bool
}

func (r *racingIncus) UpdateProfile(name string, put incusapi.ProfilePut, etag string) error {
	if !r.raced {
		r.raced = true
		r.fakeIncus.mu.Lock()
		r.fakeIncus.profiles["default"].Devices["other"] = map[string]string{"type": "gpu"}
		r.fakeIncus.version++
		r.fakeIncus.mu.Unlock()
	}
	return r.fakeIncus.UpdateProfile(name, put, etag)
}

func TestOptionsValidation(t *testing.T) {
	tests := []struct {
		name string
		o    Options
	}{
		{"no pool path", Options{Host: fakeHost{}}},
		{"no host", Options{PoolPath: "/p"}},
	}
	for _, tt := range tests {
		if _, err := New(tt.o); err == nil {
			t.Errorf("%s: want an error", tt.name)
		}
	}
	b, err := New(Options{PoolPath: "/p", Host: fakeHost{}})
	if err != nil {
		t.Fatal(err)
	}
	if b.o.PoolName != "local" || b.o.BridgeName != "" || b.o.ListenAddress != "127.0.0.1:8443" {
		t.Fatalf("defaults = %+v", b.o)
	}
}

func TestStepNamesAreUnique(t *testing.T) {
	s := slices.Clone(stepOrder)
	slices.Sort(s)
	if len(slices.Compact(s)) != len(stepOrder) {
		t.Fatal("duplicate step names")
	}
}

func TestOSFSInspect(t *testing.T) {
	dir := t.TempDir()
	info, err := osFS{}.Inspect(dir)
	if err != nil || !info.Exists || !info.IsDir || info.Subvolume {
		t.Fatalf("dir: %+v %v", info, err)
	}
	// /tmp is not btrfs on any machine this runs on, but don't depend on that:
	// only that a missing path is reported as missing, without error.
	info, err = osFS{}.Inspect(dir + "/nope")
	if err != nil || info.Exists {
		t.Fatalf("missing: %+v %v", info, err)
	}
}

// Cancelling on any call, reads included, at every position of a clean run.
func TestCancellationAtEveryCall(t *testing.T) {
	ref := newFake()
	if err := newBoot(t, ref, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want, total := ref.snapshot(), ref.allCalls
	if total < 10 {
		t.Fatalf("a clean run made only %d calls", total)
	}
	for k := 1; k <= total; k++ {
		t.Run(fmt.Sprintf("call %d of %d", k, total), func(t *testing.T) {
			f := newFake()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.cancelAt, f.cancel = k, cancel
			b := newBoot(t, f, nil)
			if err := b.Run(ctx); err == nil {
				t.Fatal("interrupted run reported success")
			}
			if st := b.Status().State; st != StateInterrupted {
				t.Fatalf("state = %s", st)
			}
			f.cancelAt = 0
			if err := b.Run(context.Background()); err != nil {
				t.Fatalf("resume: %v", err)
			}
			if got := f.snapshot(); !reflect.DeepEqual(got, want) {
				t.Fatalf("end state differs:\n got %v\nwant %v", got, want)
			}
		})
	}
}

// foreignBridge is what another WSL distribution leaves behind: Incus lists
// the interface but doesn't manage it.
func foreignBridge(f *fakeIncus, name string) {
	f.networks[name] = &incusapi.Network{Name: name, Type: "bridge", Managed: false}
}

func TestDefaultBridgeNameTakenFallsBack(t *testing.T) {
	f := newFake()
	foreignBridge(f, "incusbr0")
	foreign := *f.networks["incusbr0"]
	// The leftover bridge is DOWN, so it has an address but no route.
	host := fakeHost{names: []string{"lo", "eth0", "incusbr0"}, used: []netip.Prefix{netip.MustParsePrefix("10.132.23.0/24")}}
	b := newBoot(t, f, func(o *Options) { o.Host = host })
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := b.Status()
	if st.State != StateDone || st.Bridge != "incusbr1" {
		t.Fatalf("state %s, bridge %q (%s)", st.State, st.Bridge, st.Error)
	}
	if n := f.networks["incusbr1"]; n == nil || !n.Managed || n.Config[bridgeMarker] != "true" {
		t.Fatalf("incusbr1 = %+v", n)
	}
	if nic := f.profiles["default"].Devices["eth0"]; nic["network"] != "incusbr1" {
		t.Fatalf("the NIC points at %v", nic)
	}
	if !reflect.DeepEqual(*f.networks["incusbr0"], foreign) {
		t.Fatal("the foreign interface was changed")
	}
	gw := netip.MustParsePrefix(f.networks["incusbr1"].Config["ipv4.address"])
	if netip.MustParsePrefix("10.132.23.0/24").Contains(gw.Addr()) {
		t.Fatalf("the new bridge %s overlaps the leftover one", gw)
	}
	for _, s := range st.Steps {
		if s.Name == StepNetwork && !strings.Contains(s.Message, "incusbr1") && !strings.Contains(s.Message, "instead of incusbr0") {
			t.Fatalf("the step doesn't say what happened: %q", s.Message)
		}
	}
	if st := stepStates(st); st[StepNetwork] != StepCreated || st[StepNIC] != StepCreated {
		t.Fatalf("steps = %v", st)
	}
}

// The name can be taken by a host interface that Incus never heard of.
func TestDefaultBridgeNameTakenByHostInterface(t *testing.T) {
	f := newFake()
	b := newBoot(t, f, func(o *Options) { o.Host = fakeHost{names: []string{"lo", "incusbr0", "incusbr1"}} })
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.Status().Bridge != "incusbr2" || f.networks["incusbr2"] == nil || f.networks["incusbr0"] != nil || f.networks["incusbr1"] != nil {
		t.Fatalf("bridge %q, networks %v", b.Status().Bridge, f.networks)
	}
}

// Every start finds the network it made before, whichever name it has, and
// makes no second one.
func TestFallbackNetworkIsReusedAcrossRestarts(t *testing.T) {
	f := newFake()
	foreignBridge(f, "incusbr0")
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := f.snapshot()
	for i, host := range []fakeHost{
		{names: []string{"lo"}},                  // the other distribution went away: incusbr0 is free again
		{names: []string{"lo", "incusbr0"}},      // it came back
		{names: []string{"lo", "incusbr0", "x"}}, // and again
	} {
		foreignGone := i == 0
		if foreignGone {
			delete(f.networks, "incusbr0")
			before = f.snapshot()
		}
		b := newBoot(t, f, func(o *Options) { o.Host = host })
		if err := b.Run(context.Background()); err != nil {
			t.Fatalf("restart %d: %v", i, err)
		}
		if got := b.Status().Bridge; got != "incusbr1" {
			t.Fatalf("restart %d chose %q", i, got)
		}
		if st := stepStates(b.Status()); st[StepNetwork] != StepExists {
			t.Fatalf("restart %d: steps %v", i, st)
		}
		if !reflect.DeepEqual(f.snapshot(), before) {
			t.Fatalf("restart %d changed something", i)
		}
	}
	var managed []string
	for n, v := range f.networks {
		if v.Managed {
			managed = append(managed, n)
		}
	}
	if len(managed) != 1 {
		t.Fatalf("managed networks: %v", managed)
	}
}

// An Incus-managed incusbr0 from an earlier version stays the choice even when
// a marked fallback network exists too.
func TestManagedPreferredNameWins(t *testing.T) {
	f := newFake()
	f.networks["incusbr0"] = &incusapi.Network{Name: "incusbr0", Type: "bridge", Managed: true, Status: "Created"}
	f.networks["incusbr1"] = &incusapi.Network{Name: "incusbr1", Type: "bridge", Managed: true, Status: "Created",
		NetworkPut: incusapi.NetworkPut{Config: map[string]string{bridgeMarker: "true"}}}
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.Status().Bridge; got != "incusbr0" {
		t.Fatalf("chose %q", got)
	}
}

// A network of the user's own under a fallback name isn't ours to use.
func TestUnmarkedManagedFallbackNameIsSkipped(t *testing.T) {
	f := newFake()
	foreignBridge(f, "incusbr0")
	f.networks["incusbr1"] = &incusapi.Network{Name: "incusbr1", Type: "bridge", Managed: true, Status: "Created"}
	mine := *f.networks["incusbr1"]
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.Status().Bridge; got != "incusbr2" {
		t.Fatalf("chose %q", got)
	}
	if !reflect.DeepEqual(*f.networks["incusbr1"], mine) {
		t.Fatal("changed the user's network")
	}
}

// A setup that failed because of the taken name repairs itself at the next
// start: root disk and listen address are there, the NIC and network are not.
func TestEarlierFailedSetupRepairs(t *testing.T) {
	f := newFake()
	foreignBridge(f, "incusbr0")
	f.pools["local"] = &incusapi.StoragePool{Name: "local", Driver: "btrfs", Status: "Created"}
	f.profiles["default"].Devices = map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "local"}}
	f.config["core.https_address"] = "127.0.0.1:8443"
	b := newBoot(t, f, nil)
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if nic := f.profiles["default"].Devices["eth0"]; nic["type"] != "nic" || nic["network"] != "incusbr1" {
		t.Fatalf("devices = %v", f.profiles["default"].Devices)
	}
	if f.profiles["default"].Devices["root"]["pool"] != "local" {
		t.Fatal("the root disk changed")
	}
}

func TestFallbackIsBounded(t *testing.T) {
	names := bridgeCandidates()
	if len(names) != maxBridgeCandidates || names[0] != "incusbr0" {
		t.Fatalf("candidates = %v", names)
	}
	for _, n := range names {
		if len(n) > maxIfName {
			t.Fatalf("%q is longer than an interface name may be", n)
		}
	}
	f := newFake()
	var taken []string
	for _, n := range names {
		foreignBridge(f, n)
		taken = append(taken, n)
	}
	b := newBoot(t, f, func(o *Options) { o.Host = fakeHost{names: taken} })
	err := b.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no free bridge name") || !strings.Contains(err.Error(), "WSL") {
		t.Fatalf("err = %v", err)
	}
	if f.mutations > 4 {
		t.Fatalf("a permanent error was retried: %v", f.calls)
	}
	if got := len(f.networks); got != maxBridgeCandidates {
		t.Fatalf("created a network: %d", got)
	}
	if st := stepStates(b.Status()); st[StepNetwork] != StepFailed || st[StepNIC] != StepSkipped {
		t.Fatalf("steps = %v", st)
	}
}

// Another distribution can take the name between our look and our create. The
// pass is repeated and moves on.
func TestFallbackWhenNameIsTakenDuringCreate(t *testing.T) {
	f := newFake()
	f.failOn = 0
	var once sync.Once
	b := newBoot(t, f, func(o *Options) {
		o.Connect = func(context.Context) (Incus, error) { return &nameRaceIncus{fakeIncus: f, once: &once}, nil }
	})
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.Status().Bridge; got != "incusbr1" {
		t.Fatalf("chose %q", got)
	}
}

// nameRaceIncus makes the first network creation fail the way Incus does when
// the interface appeared in the meantime, and the interface is then visible.
type nameRaceIncus struct {
	*fakeIncus
	once *sync.Once
}

func (r *nameRaceIncus) CreateNetwork(n incusapi.NetworksPost) error {
	var err error
	r.once.Do(func() {
		r.fakeIncus.mu.Lock()
		foreignBridge(r.fakeIncus, n.Name)
		r.fakeIncus.mu.Unlock()
		err = incusapi.StatusErrorf(http.StatusInternalServerError, "Network interface %q already exists", n.Name)
	})
	if err != nil {
		return err
	}
	return r.fakeIncus.CreateNetwork(n)
}

func TestBridgeNameLength(t *testing.T) {
	if _, err := New(Options{PoolPath: "/p", Host: fakeHost{}, BridgeName: "averyveryverylongname"}); err == nil {
		t.Fatal("accepted a name Linux would refuse")
	}
	if _, err := New(Options{PoolPath: "/p", Host: fakeHost{}, BridgeName: "123456789012345"}); err != nil {
		t.Fatal(err)
	}
}

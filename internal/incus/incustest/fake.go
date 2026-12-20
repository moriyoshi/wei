// Package incustest is an in-memory Incus. It models what the engine depends
// on rather than everything Incus does: operations that take time and can be
// cancelled, lifecycle events, ETags, transitional statuses, and the errors
// Incus gives for the mistakes this daemon could make (a taken proxy port, a
// network still in use, deleting a running instance, an invalid name).
//
// Behaviour that couldn't be checked against a real Incus is marked
// "ASSUMPTION" in comments; the scenarios in e2e/ (run against a real Incus by
// `make e2e-podman`) are where those get confirmed.
package incustest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// Fake implements incus.API.
type Fake struct {
	holdGet         map[string]chan struct{}
	partialOnCancel bool
	snapLate        bool
	profileCfg      map[string]string
	guestAddr       string
	bridgeAddr      string // the default bridge's ipv4.address
	mu              sync.Mutex

	latency      time.Duration
	down         string
	insts        map[string]*finst
	nets         map[string]*api.Network
	usb          []api.ResourcesUSBDevice      // the host's USB bus (usb.go)
	vols         map[string]*api.StorageVolume // custom volumes, by pool|name (volumes.go)
	vused        map[string]int64              // what a volume holds, bytes (SetVolumeUsed)
	vsnaps       map[string][]vsnap            // the snapshots of custom volumes, by pool|name (volumes.go)
	vrestored    map[string]string             // the snapshot a custom volume was last restored to
	noQuota      bool                          // the pool can't hold a volume to a size (SetPoolQuotas)
	poolSource   string                        // the pool's source setting, and its driver when it is not dir (SetPoolSource)
	poolDriver   string
	idmap        bool // the host can mount a security.shifted volume (SetIdmappedMounts)
	leases       map[string][]api.NetworkLease
	noAgent      map[string]bool
	pids         map[string]int64      // SetPid: the PID of an instance's init process that its state reports
	images       map[string]*api.Image // by fingerprint
	published    map[string]string     // fingerprint of an image made from an instance -> the compression that was asked for ("" is the server's own)
	noCompressor map[string]bool       // compression algorithms the server has no program for (SetNoCompressor)
	aliases      map[string]string     // alias -> fingerprint
	aliasDesc    map[string]string     // alias -> description
	remotes      map[string]string     // server|alias|type -> fingerprint
	// incusList is what Incus has in its own, older copy of a server's list
	// (same keys; "" for an image it has no entry for at all).
	incusList  map[string]string
	remoteDown bool
	subs       map[*stream]bool
	files      map[string]map[string][]byte
	etag       int
	nextIP     int
	pool       string
	addrs      []string
	noExts     map[string]bool // API extensions the server lacks (LackExtension)

	winStall      winStall     // the Incus agent of Windows guests (windowsagent.go)
	metrics       *metricsFake // what /1.0/metrics gives (metrics.go)
	failures      []*failure
	calls         []string
	hook          func(method, name string) error
	execH         ExecHandler
	hostBusy      map[string]bool // "tcp:127.0.0.1:8080" bound by something else
	ignoreClean   map[string]bool
	vmBoot        time.Duration
	rebootOrder   []api.StatusCode
	muted         bool
	opens         int
	failStreams   int
	rebootN       int
	fbRun, fbStop time.Duration // first-boot restart of VMs; fbRun < 0 turns it off

	consoles     map[string]*vgaConsole // open vga console sessions, by instance
	consoleOps   int
	consoleConns atomic.Int64
}

type failure struct {
	method, name string
	err          error
	times        int
}

type finst struct {
	inst    api.Instance
	etag    int
	snaps   []api.InstanceSnapshot
	started time.Time
	// saved is true while a stateful stop's memory is kept.
	saved bool
	// pidSeq changes at every boot so tests can see a restart.
	boots int
	// busy names the operation lock an instance is held by while it reboots
	// ("restart"); changes to it are refused meanwhile, as Incus does.
	busy string
	// firstBoot is true from the first start of a VM until its image's own
	// restart has happened: the guest agent isn't there yet.
	firstBoot bool
	// firstBooted is set once the VM's first start has been given its restart.
	firstBooted bool
}

func (fi *finst) busyErr() error {
	if fi.busy == "" {
		return nil
	}
	return incus.Errorf(http.StatusInternalServerError, "Instance is busy running a %q operation", fi.busy)
}

// New returns an empty, available Incus with a "default" storage pool.
func New() *Fake {
	return &Fake{
		insts: map[string]*finst{}, nets: map[string]*api.Network{}, vols: map[string]*api.StorageVolume{}, vused: map[string]int64{}, vsnaps: map[string][]vsnap{}, vrestored: map[string]string{}, images: map[string]*api.Image{}, published: map[string]string{},
		aliases: map[string]string{}, aliasDesc: map[string]string{}, remotes: map[string]string{}, subs: map[*stream]bool{},
		files: map[string]map[string][]byte{}, hostBusy: map[string]bool{}, ignoreClean: map[string]bool{},
		pool: "default", addrs: []string{"127.0.0.1:8443"}, nextIP: 2,
		fbRun: 30 * time.Millisecond, fbStop: 60 * time.Millisecond,
	}
}

// --- Test controls -----------------------------------------------------------

// SetLatency makes every operation take d, so cancellation and transitional
// states can be observed.
func (f *Fake) SetLatency(d time.Duration) { f.mu.Lock(); f.latency = d; f.mu.Unlock() }

// SetVMBootDelay makes exec in a VM fail for d after it starts, like a guest
// whose incus-agent isn't up yet.
func (f *Fake) SetVMBootDelay(d time.Duration) { f.mu.Lock(); f.vmBoot = d; f.mu.Unlock() }

// DropStreams closes every open event stream, as when incusd restarts or a
// websocket breaks; nothing else changes.
func (f *Fake) DropStreams() {
	f.mu.Lock()
	f.dropStreamsLocked()
	f.mu.Unlock()
}

// FailNextStreams makes the next n event streams fail as soon as they open.
func (f *Fake) FailNextStreams(n int) { f.mu.Lock(); f.failStreams = n; f.mu.Unlock() }

// StreamsOpened counts the event streams that were opened.
func (f *Fake) StreamsOpened() int { f.mu.Lock(); defer f.mu.Unlock(); return f.opens }

// OpenStreams counts the event streams that are open now.
func (f *Fake) OpenStreams() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.subs) }

// SetEventsMuted stops the fake from emitting lifecycle events, as if they
// arrived after everything else.
func (f *Fake) SetEventsMuted(v bool) { f.mu.Lock(); f.muted = v; f.mu.Unlock() }

// SetFirstBootRestart sets how a VM's first start goes: like a cloud image it
// runs for running without an agent, restarts itself (stopped for stopped,
// held by Incus's "restart" operation, no stop event and an instance-restarted
// event at the end), and only then has its agent. The default is 30 ms and
// 60 ms; a negative running turns the restart off.
func (f *Fake) SetFirstBootRestart(running, stopped time.Duration) {
	f.mu.Lock()
	f.fbRun, f.fbStop = running, stopped
	f.mu.Unlock()
}

// Reboot makes a running instance reboot by itself, as a guest does when it
// runs "reboot": it reads as Error and then Stopped, for stopped in all, without any stop event,
// changes to it are refused as busy meanwhile, and instance-restarted
// announces it running again.
func (f *Fake) Reboot(name string, stopped time.Duration) {
	f.mu.Lock()
	fi := f.insts[name]
	if fi == nil || fi.inst.StatusCode != api.Running || fi.busy != "" {
		f.mu.Unlock()
		return
	}
	f.rebootLocked(fi, stopped)
	f.mu.Unlock()
}

// SetRebootOrder fixes the two statuses an instance shows while it restarts,
// one after the other (Stopped or Error each); the default cycles through the
// orders a real VM has been seen to show.
func (f *Fake) SetRebootOrder(first, second api.StatusCode) {
	f.mu.Lock()
	f.rebootOrder = []api.StatusCode{first, second}
	f.mu.Unlock()
}

// Wedge makes an instance read as Error (QEMU alive, its monitor silent) with
// no event, for good.
func (f *Fake) Wedge(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fi := f.insts[name]; fi != nil && fi.inst.StatusCode == api.Running {
		f.setStatusLocked(fi, api.Error)
	}
}

// StopQuietly stops an instance without any event, as if the guest rebooted
// and never came back.
func (f *Fake) StopQuietly(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fi := f.insts[name]; fi != nil && fi.inst.StatusCode != api.Stopped {
		f.setStatusLocked(fi, api.Stopped)
	}
}

// rebootLocked takes the instance down at once and brings it back after
// stopped, unless somebody stopped it meanwhile.
func (f *Fake) rebootLocked(fi *finst, stopped time.Duration) {
	// What a real VM shows while it restarts varies from boot to boot
	// (measured on Incus 7.7: Stopped; Stopped then Error; Error then
	// Stopped): QEMU being replaced answers on no monitor while its process
	// still exists, which is Error. The fake goes through each in turn unless
	// a test fixed the order.
	order := f.rebootOrder
	if order == nil {
		orders := [][]api.StatusCode{{api.Error, api.Stopped}, {api.Stopped, api.Error}, {api.Stopped, api.Stopped}}
		order = orders[f.rebootN%len(orders)]
		f.rebootN++
	}
	f.setStatusLocked(fi, order[0])
	fi.busy = "restart"
	fi.firstBoot = true
	gen := fi.boots
	name := fi.inst.Name
	go func() {
		time.Sleep(stopped / 2)
		f.mu.Lock()
		if f.insts[name] == fi && fi.boots == gen && fi.busy == "restart" && fi.inst.StatusCode == order[0] {
			f.setStatusLocked(fi, order[1])
		}
		f.mu.Unlock()
		time.Sleep(stopped - stopped/2)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.insts[name] != fi || fi.boots != gen || fi.busy != "restart" {
			return
		}
		fi.busy = ""
		if fi.inst.StatusCode != order[1] {
			return
		}
		f.setStatusLocked(fi, api.Running)
		fi.started, fi.firstBoot = time.Now(), false
		fi.boots++
		f.emitLocked(name, "instance-restarted")
	}()
}

// SetDown makes Incus unavailable with a reason; "" brings it back. Event
// streams are closed, as when incusd restarts.
func (f *Fake) SetDown(reason string) {
	f.mu.Lock()
	f.down = reason
	if reason != "" {
		f.dropStreamsLocked()
	}
	f.mu.Unlock()
}

// SetProfileConfig sets a key in the default profile: instances see it in their
// expanded config, not in their own. security.privileged usually comes so.
func (f *Fake) SetProfileConfig(key, value string) {
	f.mu.Lock()
	if f.profileCfg == nil {
		f.profileCfg = map[string]string{}
	}
	f.profileCfg[key] = value
	f.mu.Unlock()
}

// Disconnect closes every event stream without making Incus unavailable.
func (f *Fake) Disconnect() { f.mu.Lock(); f.dropStreamsLocked(); f.mu.Unlock() }

// SetHostBusy marks "tcp:127.0.0.1:8080"-style addresses as bound by another
// process, so starting an instance whose proxy wants it fails.
func (f *Fake) SetHostBusy(addr string, busy bool) {
	f.mu.Lock()
	f.hostBusy[addr] = busy
	f.mu.Unlock()
}

// IgnoreCleanStop makes an instance ignore a stop that isn't forced, so the
// timeout path can be tested.
func (f *Fake) IgnoreCleanStop(name string, v bool) {
	f.mu.Lock()
	f.ignoreClean[name] = v
	f.mu.Unlock()
}

// FailNext makes the next n calls of method (optionally only for one instance
// or object name; "" matches any) fail with err.
func (f *Fake) FailNext(method, name string, err error, n int) {
	f.mu.Lock()
	f.failures = append(f.failures, &failure{method, name, err, n})
	f.mu.Unlock()
}

// OnCall installs a hook called before each API call, outside the lock. A
// non-nil error fails the call.
func (f *Fake) OnCall(h func(method, name string) error) { f.mu.Lock(); f.hook = h; f.mu.Unlock() }

// Calls returns "Method name" for every call so far.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// CallCount counts calls whose "Method name" starts with prefix.
func (f *Fake) CallCount(prefix string) int {
	n := 0
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// Kill stops an instance behind the daemon's back and emits the event.
func (f *Fake) Kill(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fi := f.insts[name]; fi != nil && fi.inst.StatusCode != api.Stopped {
		f.setStatusLocked(fi, api.Stopped)
		fi.busy, fi.firstBoot = "", false
		f.emitLocked(name, "instance-stopped")
	}
}

// Remove deletes an instance behind the daemon's back and emits the event.
func (f *Fake) Remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insts[name] != nil {
		delete(f.insts, name)
		delete(f.files, name)
		f.emitLocked(name, "instance-deleted")
	}
}

// Seed adds an instance exactly as given, as if somebody else created it. No
// event is emitted.
func (f *Fake) Seed(inst api.Instance) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if inst.Config == nil {
		inst.Config = map[string]string{}
	}
	if inst.StatusCode == 0 {
		inst.StatusCode, inst.Status = api.Stopped, "Stopped"
	}
	if inst.CreatedAt.IsZero() {
		inst.CreatedAt = time.Now()
	}
	f.etag++
	f.insts[inst.Name] = &finst{inst: inst, etag: f.etag}
}

// Instance returns a copy of one instance.
func (f *Fake) Instance(name string) (api.InstanceFull, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return api.InstanceFull{}, false
	}
	return f.fullLocked(fi), true
}

// Names lists instance names.
func (f *Fake) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n := range f.insts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Boots returns how many times an instance has started.
func (f *Fake) Boots(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fi := f.insts[name]; fi != nil {
		return fi.boots
	}
	return 0
}

// File returns a file the engine wrote into an instance.
func (f *Fake) File(name, path string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[name][path]
	return b, ok
}

// --- Plumbing ---------------------------------------------------------------------

// begin records a call and applies unavailability, hooks and injected failures.
func (f *Fake) begin(method, name string) error {
	f.mu.Lock()
	f.calls = append(f.calls, strings.TrimSpace(method+" "+name))
	if f.down != "" {
		r := f.down
		f.mu.Unlock()
		return &incus.UnavailableError{Reason: r}
	}
	for i, fl := range f.failures {
		if fl.method == method && (fl.name == "" || fl.name == name) && fl.times > 0 {
			fl.times--
			err := fl.err
			if fl.times == 0 {
				f.failures = append(f.failures[:i], f.failures[i+1:]...)
			}
			f.mu.Unlock()
			return err
		}
	}
	if err := f.windowsContactLocked(method, name); err != nil {
		f.mu.Unlock()
		return err
	}
	h := f.hook
	f.mu.Unlock()
	if h != nil {
		return h(method, name)
	}
	return nil
}

// wait models an operation that takes time. A cancelled ctx abandons it
// before anything changed.
func (f *Fake) wait(ctx context.Context) error {
	f.mu.Lock()
	d := f.latency
	f.mu.Unlock()
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *Fake) setStatusLocked(fi *finst, code api.StatusCode) {
	fi.inst.StatusCode, fi.inst.Status = code, code.String()
	f.etag++
}

func (f *Fake) fullLocked(fi *finst) api.InstanceFull {
	in := fi.inst
	in.Config = maps.Clone(in.Config)
	in.Devices = cloneDevices(in.Devices)
	// What the default profile adds: a network card on the managed default
	// bridge. Its MAC is Incus's own record, not something the guest reports.
	in.ExpandedConfig, in.ExpandedDevices = maps.Clone(in.Config), cloneDevices(in.Devices)
	// A machine made with no profile has none of what the default profile adds.
	withDefault := slices.Contains(in.Profiles, "default")
	if withDefault {
		for k, v := range f.profileCfg {
			if _, own := in.Config[k]; !own {
				in.ExpandedConfig[k] = v
			}
		}
	}
	if in.ExpandedDevices == nil {
		in.ExpandedDevices = map[string]map[string]string{}
	}
	// A device of the instance with the profile card's name replaces it, as in Incus: with type none the machine has no
	// card (this is how a machine is made isolated), and the card has no MAC of its own.
	if own, ok := in.Devices["eth0"]; !ok {
		if withDefault {
			in.ExpandedConfig["volatile.eth0.hwaddr"] = primaryMAC
			in.ExpandedDevices["eth0"] = map[string]string{"type": "nic", "network": DefaultBridge, "name": "eth0"}
		}
	} else {
		in.ExpandedDevices["eth0"] = maps.Clone(own)
	}
	in.Stateful = fi.saved
	if !fi.started.IsZero() {
		in.LastUsedAt = fi.started
	}
	full := api.InstanceFull{Instance: in, Snapshots: append([]api.InstanceSnapshot(nil), fi.snaps...)}
	if in.StatusCode == api.Running || in.StatusCode == api.Frozen {
		full.State = f.stateLocked(fi)
	}
	return full
}

func cloneDevices(d map[string]map[string]string) map[string]map[string]string {
	out := make(map[string]map[string]string, len(d))
	for k, v := range d {
		out[k] = maps.Clone(v)
	}
	return out
}

// SetPid makes the state of the instance report this PID for its init process (the host's number; the default is one that is made up from the name).
func (f *Fake) SetPid(name string, pid int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pids == nil {
		f.pids = map[string]int64{}
	}
	f.pids[name] = pid
}

func (f *Fake) pidLocked(name string) int64 {
	if p, ok := f.pids[name]; ok {
		return p
	}
	var h int64
	for _, c := range name {
		h = (h*31 + int64(c)) % 20000
	}
	return 40000 + h
}

func (f *Fake) stateLocked(fi *finst) *api.InstanceState {
	if f.noAgent[fi.inst.Name] {
		return &api.InstanceState{Status: fi.inst.Status, StatusCode: fi.inst.StatusCode}
	}
	st := &api.InstanceState{Pid: f.pidLocked(fi.inst.Name), Status: fi.inst.Status, StatusCode: fi.inst.StatusCode, Network: map[string]api.InstanceStateNetwork{
		"lo": {Type: "loopback", Addresses: []api.InstanceStateNetworkAddress{{Family: "inet", Address: "127.0.0.1", Scope: "local"}}},
	}}
	primary := "eth0"
	if fi.inst.Type == string(api.InstanceTypeVM) {
		primary = "enp5s0"
	}
	// The profile's card, unless the instance hides it (a device named eth0 of type none).
	if own, hidden := fi.inst.Devices["eth0"]; !hidden || own["type"] == "nic" {
		st.Network[primary] = api.InstanceStateNetwork{Type: "broadcast", Hwaddr: primaryMAC, Addresses: []api.InstanceStateNetworkAddress{
			{Family: "inet", Address: f.primaryAddrLocked(fi.inst.Name), Scope: "global"},
			{Family: "inet6", Address: "fe80::1", Scope: "link"},
		}}
	}
	for dn, d := range fi.inst.Devices {
		if d["type"] != "nic" || d["network"] == "" {
			continue
		}
		// A network with no address of its own has no DHCP: the card is up, with no address until the guest sets one.
		if n := f.nets[d["network"]]; n != nil && n.Config["ipv4.address"] == "none" {
			st.Network["eth-"+dn] = api.InstanceStateNetwork{Type: "broadcast", Hwaddr: d["hwaddr"]}
			continue
		}
		ip := d["ipv4.address"]
		if ip == "" {
			ip = fmt.Sprintf("172.28.128.%d", 100+ipOf(fi.inst.Name))
		}
		st.Network["eth-"+dn] = api.InstanceStateNetwork{Type: "broadcast", Hwaddr: d["hwaddr"], Addresses: []api.InstanceStateNetworkAddress{{Family: "inet", Address: ip, Scope: "global"}}}
	}
	return st
}

// DefaultBridge is the managed bridge the default profile's network card is on.
const DefaultBridge = "incusbr0"

const primaryMAC = "00:16:3e:aa:bb:cc"

// SetBridgeSubnet sets the default bridge's address as Incus writes it, the
// gateway with the prefix length ("10.20.0.1/16").
func (f *Fake) SetBridgeSubnet(addr string) { f.mu.Lock(); f.bridgeAddr = addr; f.mu.Unlock() }

// SetGuestAddress makes every instance report ip as its primary address, so a
// test can point the daemon's port forwards at a server on loopback.
func (f *Fake) SetGuestAddress(ip string) { f.mu.Lock(); f.guestAddr = ip; f.mu.Unlock() }

func (f *Fake) primaryAddrLocked(name string) string {
	if f.guestAddr != "" {
		return f.guestAddr
	}
	return fmt.Sprintf("10.20.0.%d", 10+ipOf(name))
}

func ipOf(name string) int {
	n := 0
	for _, r := range name {
		n = (n*31 + int(r)) % 200
	}
	return n
}

func notFound(what, name string) error {
	return incus.Errorf(http.StatusNotFound, "%s %q not found", what, name)
}

// --- Events -------------------------------------------------------------------------------

type stream struct {
	f      *Fake
	ch     chan incus.Event
	closed chan struct{}
	once   sync.Once
}

func (s *stream) Next(ctx context.Context) (incus.Event, error) {
	select {
	case ev, ok := <-s.ch:
		if !ok {
			return incus.Event{}, fmt.Errorf("event stream closed")
		}
		return ev, nil
	case <-s.closed:
		// Drain anything that was queued before the close.
		select {
		case ev, ok := <-s.ch:
			if ok {
				return ev, nil
			}
		default:
		}
		return incus.Event{}, fmt.Errorf("event stream closed")
	case <-ctx.Done():
		return incus.Event{}, ctx.Err()
	}
}

func (s *stream) Close() {
	s.once.Do(func() { close(s.closed) })
	s.f.mu.Lock()
	delete(s.f.subs, s)
	s.f.mu.Unlock()
}

// Events implements incus.API.
func (f *Fake) Events(ctx context.Context) (incus.EventStream, error) {
	if err := f.begin("Events", ""); err != nil {
		return nil, err
	}
	s := &stream{f: f, ch: make(chan incus.Event, 256), closed: make(chan struct{})}
	f.mu.Lock()
	f.opens++
	if f.failStreams > 0 {
		// A stream that is lost as soon as it is open.
		f.failStreams--
		s.once.Do(func() { close(s.closed) })
	} else {
		f.subs[s] = true
	}
	f.mu.Unlock()
	return s, nil
}

func (f *Fake) emitLocked(inst, action string) {
	switch action {
	case "instance-stopped", "instance-deleted", "instance-restarted", "instance-shutdown":
		f.endConsolesLocked(inst) // Incus closes the console with the machine
	}
	if f.muted {
		return
	}
	for s := range f.subs {
		select {
		case s.ch <- incus.Event{Instance: inst, Action: action}:
		default:
			// A listener that can't keep up is dropped, like a websocket that
			// Incus gave up on; the engine resynchronises on reconnect.
			s.once.Do(func() { close(s.closed) })
			delete(f.subs, s)
		}
	}
}

func (f *Fake) dropStreamsLocked() {
	for s := range f.subs {
		s.once.Do(func() { close(s.closed) })
		delete(f.subs, s)
	}
}

var _ incus.API = (*Fake)(nil)
var _ = machine.KeyManaged

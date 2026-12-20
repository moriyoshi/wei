package incusengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/product"
)

// spaceFullReads keeps full reads of every instance at least MinResyncGap
// apart whatever calls for them. Nothing in normal operation comes close (a
// read every ResyncEvery, or after a lost stream and RetryInterval); the limit
// is for a mistake somewhere that would otherwise spin on Incus.
func (e *Engine) spaceFullReads(ctx context.Context) error {
	e.fullMu.Lock()
	defer e.fullMu.Unlock()
	if wait := e.o.MinResyncGap - time.Since(e.lastFull); wait > 0 && !e.lastFull.IsZero() {
		if time.Since(e.lastFullWarned) > time.Minute {
			e.lastFullWarned = time.Now()
			e.log.Warn("full reads of Incus are being asked for faster than they are allowed; slowing down", "gap", e.o.MinResyncGap)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e.lastFull = time.Now()
	return nil
}

// watch keeps the cache of our instances in step with Incus. Events say which
// instance changed; the stream is opened before the first full read so nothing
// that happens in between is missed, and a full read repeats periodically and
// after every reconnect because events can be lost.
func (e *Engine) watch() {
	for e.ctx.Err() == nil {
		stream, err := e.o.Incus.Events(e.ctx)
		if err == nil {
			err = e.resync(e.ctx)
			if err != nil {
				stream.Close()
			}
		}
		if err != nil {
			e.setReady(false, err)
			e.sleep(e.o.RetryInterval)
			continue
		}
		e.setReady(true, nil)
		e.reclaimWindowsBuilds()
		e.reclaimCatalogBuilds()
		err = e.consume(stream)
		stream.Close()
		if e.ctx.Err() != nil {
			return
		}
		e.log.Warn("lost the Incus event stream; reconnecting", "error", err)
		e.setReady(false, err)
		e.sleep(e.o.RetryInterval)
	}
}

func (e *Engine) sleep(d time.Duration) {
	select {
	case <-e.ctx.Done():
	case <-time.After(d):
	}
}

func (e *Engine) consume(s incus.EventStream) error {
	last := time.Now()
	for {
		wait := e.o.ResyncEvery - time.Since(last)
		ctx, cancel := context.WithTimeout(e.ctx, max(wait, time.Millisecond))
		ev, err := s.Next(ctx)
		// Read before cancel(): cancelling makes ctx.Err() non-nil whatever
		// ended the wait, and a stream that failed would pass for the timer,
		// be answered with a full read, and fail again at once, forever.
		timer := ctx.Err() != nil
		cancel()
		switch {
		case err == nil:
			if ev.Instance != "" {
				e.noteEvent(ev)
				e.refresh(e.ctx, ev.Instance)
			}
		case e.ctx.Err() != nil:
			return e.ctx.Err()
		case timer && errors.Is(err, context.DeadlineExceeded): // the resync timer, not a failure
			if err := e.resync(e.ctx); err != nil {
				return err
			}
			last = time.Now()
		default:
			return err
		}
	}
}

// setReady records whether Incus can be used and publishes a change.
func (e *Engine) setReady(ready bool, cause error) {
	reason := ""
	if cause != nil {
		reason = cause.Error()
		var u *incus.UnavailableError
		if asUnavailable(cause, &u) {
			reason = u.Reason
		}
	}
	e.mu.Lock()
	changed := e.ready != ready || e.reason != reason
	e.ready, e.reason = ready, reason
	e.mu.Unlock()
	if changed {
		if ready {
			e.log.Info("connected to Incus")
		} else {
			e.log.Warn("Incus is not available", "reason", reason)
		}
		e.refreshServer(e.ctx)
	}
}

func asUnavailable(err error, u **incus.UnavailableError) bool {
	for err != nil {
		if x, ok := err.(*incus.UnavailableError); ok {
			*u = x
			return true
		}
		un, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = un.Unwrap()
	}
	return false
}

// ticket numbers a read of Incus by when it started. An answer may be stored
// only if no newer-started read has stored one for the same instance: a slow,
// old answer must not overwrite what a newer one already put in the cache.
func (e *Engine) ticket() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	return e.seq
}

// resync replaces the cache with a full read.
func (e *Engine) resync(ctx context.Context) error {
	if err := e.spaceFullReads(ctx); err != nil {
		return err
	}
	t := e.ticket()
	all, err := e.o.Incus.ListInstances(ctx)
	if err != nil {
		return err
	}
	fresh := map[string]*iapi.InstanceFull{}
	for i := range all {
		if machine.IsManaged(&all[i].Instance) {
			fresh[all[i].Name] = &all[i]
		}
	}
	lc := e.newLeaseCache()
	for n, inst := range fresh {
		if inst.StatusCode == iapi.Running {
			e.mu.Lock()
			prev := e.cache[n]
			e.mu.Unlock()
			e.fillAddresses(ctx, inst, prev, lc)
		}
	}
	e.mu.Lock()
	old := e.cache
	merged := map[string]*iapi.InstanceFull{}
	names := map[string]bool{}
	for n := range old {
		names[n] = true
	}
	for n := range fresh {
		names[n] = true
	}
	for n := range names {
		if e.applied[n] > t {
			// A read that started after this one has already stored its
			// answer; it is newer than this list.
			if inst, ok := old[n]; ok {
				merged[n] = inst
			}
			continue
		}
		e.applied[n] = t
		if inst, ok := fresh[n]; ok {
			merged[n] = inst
		}
	}
	if len(e.applied) > 4*len(merged)+1000 {
		for n := range e.applied {
			if _, ok := merged[n]; !ok && e.applied[n] <= t {
				delete(e.applied, n)
			}
		}
	}
	e.cache, e.synced = merged, true
	for n, inst := range merged {
		e.noteStatusLocked(n, inst.StatusCode)
	}
	for n := range e.life {
		if _, ok := merged[n]; !ok {
			delete(e.life, n)
		}
	}
	e.bridges = map[string]netip.Prefix{} // a bridge may have been re-addressed
	// The cache is now written by every refresh; what follows reads a copy.
	fresh = maps.Clone(merged)
	e.mu.Unlock()

	touched := map[string]bool{}
	for n, inst := range old {
		if nw, ok := fresh[n]; !ok || !sameInstance(inst, nw) {
			touched[n] = true
		}
	}
	for n := range fresh {
		if _, ok := old[n]; !ok {
			touched[n] = true
		}
	}
	for n := range e.fwdOwners() {
		if _, ok := fresh[n]; !ok {
			touched[n] = true
		}
	}
	// Forwards are restored for everything on every full read: after a daemon
	// restart the cache starts empty, so every instance counts as new, and a
	// forward that failed to bind is retried.
	for n := range fresh {
		touched[n] = true
	}
	// Each machine is looked at, but each environment is published once: the view
	// of an environment holds all its machines, so publishing after every
	// machine built N views of N machines each (400 for 20 machines, every 30
	// seconds), and every one hashed the guest agent.
	envs := map[string]bool{}
	for n := range touched {
		if env, ok := e.reactTo(n, old[n], fresh[n]); ok {
			envs[env] = true
		}
	}
	for env := range envs {
		e.publishEnv(env)
	}
	e.startReconcile()
	e.sweepAgents()
	e.sweepBoxTemps(all)
	return nil
}

func (e *Engine) fwdOwners() map[string]bool {
	out := map[string]bool{}
	for _, o := range e.fwd.Owners() {
		out[o] = true
	}
	return out
}

func sameInstance(a, b *iapi.InstanceFull) bool {
	if a.StatusCode != b.StatusCode || a.Config[machine.KeySetup] != b.Config[machine.KeySetup] {
		return false
	}
	for _, k := range []string{machine.KeySpecHash, machine.KeyPorts, machine.KeySSH, machine.KeyProvs, machine.KeySuspend, machine.KeyGuest, machine.KeyNotes, machine.KeySignIn} {
		if a.Config[k] != b.Config[k] {
			return false
		}
	}
	return strings.Join(machine.Addresses(a.State), ",") == strings.Join(machine.Addresses(b.State), ",")
}

// refresh rereads one instance.
func (e *Engine) refresh(ctx context.Context, name string) {
	t := e.ticket()
	inst, _, err := e.o.Incus.GetInstance(ctx, name)
	if err == nil && inst != nil && inst.StatusCode == iapi.Running {
		e.mu.Lock()
		prev := e.cache[name]
		e.mu.Unlock()
		e.fillAddresses(ctx, inst, prev, nil)
	}
	e.mu.Lock()
	if err == nil || incus.IsNotFound(err) {
		if e.applied[name] > t {
			e.mu.Unlock() // a newer read has stored its answer
			return
		}
		e.applied[name] = t
	}
	old := e.cache[name]
	switch {
	case err == nil && machine.IsManaged(&inst.Instance):
		e.cache[name] = inst
		e.noteStatusLocked(name, inst.StatusCode)
	case err == nil, incus.IsNotFound(err):
		delete(e.cache, name)
		delete(e.life, name)
		inst = nil
	default:
		e.mu.Unlock()
		e.log.Debug("refreshing an instance failed", "instance", name, "error", err)
		return
	}
	e.mu.Unlock()
	if old == nil && inst == nil {
		return
	}
	e.changed(name, old, inst)
}

// changed reacts to an instance appearing, changing or vanishing: it restores
// the VM port forwards and tells watchers.
func (e *Engine) changed(name string, old, now *iapi.InstanceFull) {
	if env, ok := e.reactTo(name, old, now); ok {
		e.publishEnv(env)
	}
}

// reactTo is changed without the publishing: it restores the forwards and says
// which environment (if it is one of ours) has to be published.
func (e *Engine) reactTo(name string, old, now *iapi.InstanceFull) (env string, ok bool) {
	ref := now
	if ref == nil {
		ref = old
	}
	if ref == nil {
		e.fwd.Remove(name)
		return "", false
	}
	env, _, ok = machine.Identity(ref.Config, name)
	for _, err := range e.reconcileForwards(name, now) {
		e.log.Warn("can't forward a port", "instance", name, "error", err)
	}
	return env, ok
}

// reconcileForwards makes the daemon's forwards for a VM match what the
// instance records. Containers use Incus proxy devices instead.
func (e *Engine) reconcileForwards(name string, inst *iapi.InstanceFull) []error {
	if inst != nil && inst.Type == string(iapi.InstanceTypeVM) && e.rebooting(name) {
		return nil // the forwards stay as they are while the guest is down, and are checked again when it is back
	}
	if inst == nil || inst.Type != string(iapi.InstanceTypeVM) || machine.StateOf(&inst.Instance) != api.StateRunning {
		e.fwd.Remove(name)
		e.mu.Lock()
		delete(e.guestAddrs, name)
		e.mu.Unlock()
		return nil
	}
	actx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	addr, ok := e.vmAddress(actx, inst)
	cancel()
	e.mu.Lock()
	if ok {
		e.guestAddrs[name] = addr
	} else {
		delete(e.guestAddrs, name)
	}
	e.mu.Unlock()
	var want []machine.Forward
	var ports []machine.PortRecord
	machine.Decode(inst.Config, machine.KeyPorts, &ports)
	for _, p := range ports {
		if p.Protocol == "tcp" || p.Protocol == "" {
			want = append(want, machine.Forward{ListenIP: p.HostIP, ListenPort: p.Host, GuestPort: p.Guest})
		}
	}
	var ssh machine.SSHRecord
	if machine.Decode(inst.Config, machine.KeySSH, &ssh) && ssh.Server && ssh.HostPort > 0 {
		gp := ssh.GuestPort
		if gp == 0 {
			gp = 22
		}
		want = append(want, machine.Forward{ListenIP: sshListenIP, ListenPort: ssh.HostPort, GuestPort: gp})
	}
	return e.fwd.Set(name, want, e.dialer(name))
}

// sshListenIP is where SSH is forwarded: always loopback, whatever the
// forward address for ordinary ports is, because it is meant for this host's
// user only.
var errNoAddress = errors.New("the machine has no network address yet")

const sshListenIP = "127.0.0.1"

// dialer connects to a port in a VM at the address last worked out for it
// (see vmAddress). The connection never asks Incus: a connection per request
// would query it each time, and the address is checked once, when the instance
// changes, rather than trusted as the guest reports it at dial time.
func (e *Engine) dialer(name string) machine.DialFunc {
	return func(ctx context.Context, port int) (net.Conn, error) {
		addr, ok := e.guestAddress(name)
		if !ok {
			// No address yet (a VM that is still getting its lease): ask for
			// one refresh in the background and wait for it for a moment.
			// Refreshing here would change the forwards from inside a relay.
			e.refreshSoon(name)
			for t := time.NewTicker(50 * time.Millisecond); !ok; {
				select {
				case <-ctx.Done():
					t.Stop()
					return nil, errNoAddress
				case <-t.C:
					addr, ok = e.guestAddress(name)
				}
			}
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", machine.ListenAddr(addr.String(), port))
	}
}

func (e *Engine) guestAddress(name string) (netip.Addr, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, ok := e.guestAddrs[name]
	return a, ok
}

// refreshSoon re-reads an instance in the background, at most about once a
// second for each.
func (e *Engine) refreshSoon(name string) {
	e.mu.Lock()
	if time.Since(e.lastSoon[name]) < time.Second {
		e.mu.Unlock()
		return
	}
	e.lastSoon[name] = time.Now()
	e.mu.Unlock()
	go e.refresh(e.ctx, name)
}

// vmAddress works out the address the daemon may dial for a VM. The guest
// reports its own addresses, and the daemon dials from the host as root, so
// an address is used only if it is on a network card Incus itself recorded for
// the instance (by MAC), on a managed bridge, inside that bridge's subnet, and
// is not the bridge's own address, which is the host.
func (e *Engine) vmAddress(ctx context.Context, inst *iapi.InstanceFull) (netip.Addr, bool) {
	if inst.State == nil {
		return netip.Addr{}, false
	}
	devs := make([]string, 0, len(inst.ExpandedDevices))
	for n := range inst.ExpandedDevices {
		devs = append(devs, n)
	}
	sort.Strings(devs)
	for _, dn := range devs {
		d := inst.ExpandedDevices[dn]
		// Our private cards are skipped: the address for the host is the
		// primary card's.
		if d["type"] != "nic" || d["network"] == "" || strings.HasPrefix(dn, machine.DevNet) {
			continue
		}
		mac := d["hwaddr"]
		for _, cfg := range []map[string]string{inst.ExpandedConfig, inst.Config} {
			if mac == "" {
				mac = cfg["volatile."+dn+".hwaddr"]
			}
		}
		if mac == "" {
			continue
		}
		gw, ok := e.bridgeAddress(ctx, d["network"])
		if !ok {
			continue
		}
		subnet := gw.Masked()
		for _, name := range slices.Sorted(maps.Keys(inst.State.Network)) {
			n := inst.State.Network[name]
			if !strings.EqualFold(n.Hwaddr, mac) {
				continue
			}
			for _, a := range n.Addresses {
				ip, err := netip.ParseAddr(a.Address)
				if a.Family != "inet" || a.Scope != "global" || err != nil {
					continue
				}
				if subnet.Contains(ip) && ip != gw.Addr() {
					return ip, true
				}
			}
		}
	}
	return netip.Addr{}, false
}

// bridgeAddress returns a managed bridge's own address with its prefix.
func (e *Engine) bridgeAddress(ctx context.Context, network string) (netip.Prefix, bool) {
	e.mu.Lock()
	p, ok := e.bridges[network]
	e.mu.Unlock()
	if ok {
		return p, p.IsValid()
	}
	n, err := e.o.Incus.GetNetwork(ctx, network)
	if err != nil {
		return netip.Prefix{}, false
	}
	p = netip.Prefix{}
	if n.Managed && n.Type == "bridge" {
		p, _ = netip.ParsePrefix(n.Config["ipv4.address"])
	}
	e.mu.Lock()
	e.bridges[network] = p
	e.mu.Unlock()
	return p, p.IsValid()
}

// --- Views ------------------------------------------------------------------

// instanceFor returns the cached instance of a machine.
func (e *Engine) instanceFor(env, name string) *iapi.InstanceFull {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cache[machine.InstanceName(env, name)]
}

// publishEnv tells watchers about an environment, unless what a person sees of it is what they were told last. Reading a
// machine afresh (GetMachine does, since addresses change without an event) calls this for every read, and the tailnet's stream reads
// every member after every event: sending each time made every event cause the next, forty a second, and the page's rows were
// replaced faster than a click could land.
func (e *Engine) publishEnv(env string) {
	v, ok := e.envView(env)
	if ok {
		e.publishView(env, v)
	}
}

// RefreshEnvironment implements engine.EnvironmentRefresher.
func (e *Engine) RefreshEnvironment(env string) { e.publishEnv(env) }

// publishView sends v as the state of env if it differs from the last one sent.
func (e *Engine) publishView(env string, v api.Environment) {
	b, err := json.Marshal(v)
	e.pubMu.Lock()
	if err == nil && bytes.Equal(e.pubLast[env], b) {
		e.pubMu.Unlock()
		return
	}
	if err == nil {
		e.pubLast[env] = b
	}
	e.pubMu.Unlock()
	e.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironment, Environment: &v})
}

// forgetPublished drops what was sent for an environment that is gone, so that one made again under the name is announced.
func (e *Engine) forgetPublished(env string) {
	e.pubMu.Lock()
	delete(e.pubLast, env)
	e.pubMu.Unlock()
}

// machineView builds a machine's API form from its spec (nil when orphaned)
// and instance (nil when not created).
func (e *Engine) machineView(env, name string, spec *api.MachineSpec, inst *iapi.InstanceFull) api.Machine {
	v := api.Machine{Name: api.Name(name), State: api.StateNotCreated, Orphaned: spec == nil,
		Operation: e.o.Ops.Holder(env, name)}
	if spec != nil {
		v.Type, v.Box, v.SyncedFolder, v.Autostart = spec.Type, spec.Box, spec.SyncedFolders, spec.Autostart
	}
	if v.Type == "" {
		v.Type = api.MachineContainer // a Box has a type too, so the two can be compared
	}
	v.Isolation, v.EgressVia, v.PeerNetwork = e.isolationView(spec, inst)
	if spec != nil {
		_, v.IncusConfig, _ = e.gatedSpec(env, *spec)
	}
	if inst == nil {
		return v
	}
	if spec == nil {
		v.Type = api.MachineType(inst.Config[machine.KeyType])
		v.Box = api.BoxName(inst.Config[machine.KeyBox])
	}
	v.State = machine.StateOf(&inst.Instance)
	if (v.State == api.StatePoweroff || v.State == api.StateError) && e.rebooting(inst.Name) {
		v.State = api.StateRunning // a guest that is rebooting isn't powered off
	}
	t := inst.CreatedAt
	v.CreatedAt = &t
	v.Instance = inst.Name
	var owner api.Owner
	if spec != nil {
		eff, _, _ := e.gatedSpec(env, *spec)
		spec = &eff
		owner = ownerOf(inst, api.Owner{})
		v.SpecPending = inst.Config[machine.KeySpecHash] != machine.SpecHash(*spec, owner)
	}
	if v.State == api.StateRunning {
		v.Addresses = machine.Addresses(inst.State)
		if len(v.Addresses) > 0 {
			v.AddressSource = addrSourceOf(inst)
			if v.AddressSource == "" {
				v.AddressSource = api.AddressSourceIncus
			}
		}
		var recs []machine.PortRecord
		machine.Decode(inst.Config, machine.KeyPorts, &recs)
		for _, r := range recs {
			v.Ports = append(v.Ports, api.PortMapping{Guest: r.Guest, Host: r.Host, HostIP: r.HostIP,
				Protocol: api.ProtocolName(r.Protocol), RequestedHost: r.Requested, Corrected: r.Host != r.Requested})
		}
		v.Agent = e.agentInfo(inst, spec)
		machine.Decode(inst.Config, machine.KeyNotes, &v.Notes)
		v.SSH = e.sshView(inst)
	}
	v.Service = e.serviceView(inst)
	v.Lifecycle = e.lifecycleView(inst)
	v.Parameters = e.parametersView(inst)
	v.USB = usbView(inst)
	if machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows {
		v.WindowsLicense = e.windowsLicenseView(inst.Name, time.Now())
	}
	var si api.ConsoleSignIn
	if machine.Decode(inst.Config, machine.KeySignIn, &si) && si.User != "" {
		v.SignIn = &si
	}
	if spec != nil {
		var recs map[string]machine.ProvRecord
		machine.Decode(inst.Config, machine.KeyProvs, &recs)
		for _, p := range spec.Provisioners {
			info := api.ProvisionerInfo{Name: p.Name(), Type: p.Type(), Run: p.RunPolicy(), Status: api.ProvPending}
			if r, ok := recs[string(p.Name())]; ok {
				info.Status = api.ProvStatus(r.Status)
				info.ExitCode, info.FinishedAt, info.Operation = r.ExitCode, r.FinishedAt, r.Operation
				// A record that says running while no operation holds the
				// machine is left over from a crash.
				if info.Status == api.ProvRunning && v.Operation == "" {
					info.Status = api.ProvFailed
				}
			}
			v.Provisioners = append(v.Provisioners, info)
		}
	}
	return v
}

// isolationView says how isolated a machine is and how it gets out: what the instance was made with when it exists (an instance
// with no record is not isolated), else what its spec says with the daemon's forced level. Empty for a machine that is not isolated.
func (e *Engine) isolationView(spec *api.MachineSpec, inst *iapi.InstanceFull) (api.Isolation, api.EgressVia, api.PeerNetwork) {
	if inst != nil {
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation == "" || rec.Isolation == string(api.IsolationNone) {
			return "", "", ""
		}
		if rec.Via == "" {
			return api.Isolation(rec.Isolation), api.EgressNone, rec.PeerNetworkOf()
		}
		return api.Isolation(rec.Isolation), api.EgressVia(rec.Via), rec.PeerNetworkOf()
	}
	if spec == nil {
		return "", "", ""
	}
	eff, _ := e.effectiveSpec(*spec)
	if eff.EffectiveIsolation() == api.IsolationNone {
		return "", "", ""
	}
	return eff.EffectiveIsolation(), eff.EffectiveVia(), eff.EffectivePeerNetwork()
}

func (e *Engine) agentInfo(inst *iapi.InstanceFull, spec *api.MachineSpec) *api.AgentInfo {
	want, err := e.o.Agents.EmbeddedHashFor(agentapi.GuestOSOfConfig(inst.ExpandedConfig))
	if err != nil {
		return nil
	}
	e.up.mu.Lock()
	running := e.up.versions[inst.Name]
	e.up.mu.Unlock()
	return &api.AgentInfo{Version: product.Version, Current: inst.Config[machine.KeyAgent] == want, RunningVersion: running,
		Update: e.agentUpdateView(inst, spec)}
}

func ownerOf(inst *iapi.InstanceFull, def api.Owner) api.Owner {
	parts := strings.SplitN(inst.Config[machine.KeyOwner], ":", 2)
	if len(parts) == 2 {
		u, e1 := strconv.Atoi(parts[0])
		g, e2 := strconv.Atoi(parts[1])
		if e1 == nil && e2 == nil {
			return api.Owner{UID: u, GID: g}
		}
	}
	return def
}

// envView builds an environment's view; false when it has no spec.
func (e *Engine) envView(env string) (api.Environment, bool) {
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		return api.Environment{}, false
	}
	e.mu.Lock()
	byName := map[string]*iapi.InstanceFull{}
	for _, inst := range e.cache {
		if en, mn, ok := machine.Identity(inst.Config, inst.Name); ok && en == env {
			byName[mn] = inst
		}
	}
	e.mu.Unlock()

	out := api.Environment{Name: api.Name(env), ProjectPath: stored.Spec.ProjectPath, LaunchedFrom: stored.LaunchedFrom, SpecUpdatedAt: stored.UpdatedAt,
		HostSteps: len(stored.Spec.HostSteps) > 0, Machines: []api.Machine{}}
	seen := map[string]bool{}
	for i := range stored.Spec.Machines {
		ms := stored.Spec.Machines[i]
		seen[string(ms.Name)] = true
		out.Machines = append(out.Machines, e.machineView(env, string(ms.Name), &ms, byName[string(ms.Name)]))
	}
	var orphans []string
	for n := range byName {
		if !seen[n] {
			orphans = append(orphans, n)
		}
	}
	sort.Strings(orphans)
	for _, n := range orphans {
		out.Machines = append(out.Machines, e.machineView(env, n, nil, byName[n]))
	}
	return out, true
}

func (e *Engine) snapshot() api.StateEvent {
	specs, _ := e.o.Store.ListSpecs()
	envs := make([]api.Environment, 0, len(specs))
	for _, s := range specs {
		if v, ok := e.envView(s.Name); ok {
			envs = append(envs, v)
		}
	}
	srv := e.serverView()
	return api.StateEvent{Kind: api.StateKindSnapshot, Server: &srv, Environments: envs, Operations: e.o.Ops.Running()}
}

// WatchState implements engine.Engine.
func (e *Engine) WatchState(ctx context.Context) (engine.StateStream, error) {
	return e.bus.Subscribe(e.snapshot), nil
}

// onOperation publishes operation changes. The machine lock changes with them,
// so the environment's view changes too.
func (e *Engine) onOperation(op api.Operation) {
	e.bus.Publish(api.StateEvent{Kind: api.StateKindOperation, Operation: &op})
	if op.Status != api.OpRunning {
		e.up.poke() // a deferred agent upgrade may go on now
	}
	if op.Environment != "" {
		e.publishEnv(string(op.Environment))
	}
}

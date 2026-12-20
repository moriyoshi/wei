package incusengine

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// plan is a machine's configuration worked out and checked, before anything
// is changed in Incus.
type plan struct {
	built   machine.Built
	ports   []machine.PlannedPort
	nics    []machine.NICPlan
	ssh     machine.SSHRecord
	folders []machine.FolderPlan
}

func portKey(ip string, port int, proto string) string {
	return proto + "|" + ip + "|" + strconv.Itoa(port)
}

// taken reports whether a host port can't be used by instance self.
func (e *Engine) taken(self, ip string, port int, proto string) bool {
	if e.o.Reserved != nil && e.o.Reserved(ip, port, proto) {
		return true
	}
	e.mu.Lock()
	for _, a := range e.info.Addresses { // Incus's own listeners
		if _, p, err := net.SplitHostPort(a); err == nil && p == strconv.Itoa(port) {
			e.mu.Unlock()
			return true
		}
	}
	owner, claimed := e.claims[portKey(ip, port, proto)]
	recorded := e.recordedLocked(self, ip, port, proto)
	e.mu.Unlock()
	if (claimed && owner != self) || recorded {
		return true
	}
	return e.o.PortInUse(ip, port, proto)
}

// recordedLocked reports whether another machine that is up has the port in
// its records. Binding finds this out too, but only once the other machine's
// listener exists; the records cover the moment between.
func (e *Engine) recordedLocked(self, ip string, port int, proto string) bool {
	overlap := func(a, b string) bool { return a == b || a == "" || b == "" || a == "0.0.0.0" || b == "0.0.0.0" }
	for name, inst := range e.cache {
		if name == self || inst.StatusCode != iapi.Running && inst.StatusCode != iapi.Frozen {
			continue
		}
		var ports []machine.PortRecord
		machine.Decode(inst.Config, machine.KeyPorts, &ports)
		for _, p := range ports {
			if p.Host == port && p.Protocol == proto && overlap(p.HostIP, ip) {
				return true
			}
		}
		var ssh machine.SSHRecord
		if machine.Decode(inst.Config, machine.KeySSH, &ssh) && ssh.HostPort == port && proto == "tcp" && overlap(sshListenIP, ip) {
			return true
		}
	}
	return false
}

func (e *Engine) claim(self string, ip string, port int, proto string) {
	e.mu.Lock()
	e.claims[portKey(ip, port, proto)] = self
	e.mu.Unlock()
}

// releasePortClaims forgets the ports an instance had planned, and leaves the address it has planned on its environment's isolated
// network: that one is kept until the machine's `up` ends (the machine is in the engine's view by then), or two machines planned
// together could take the same address. Re-planning ports (below) needs this one alone.
func (e *Engine) releasePortClaims(self string) {
	e.mu.Lock()
	for k, v := range e.claims {
		if v == self {
			delete(e.claims, k)
		}
	}
	e.mu.Unlock()
}

// releaseClaims forgets an instance's planned ports once its listeners exist
// (or it failed to start), at which point binding itself reports them.
func (e *Engine) releaseClaims(self string) {
	e.releasePortClaims(self)
	e.mu.Lock()
	for env, byInst := range e.isoClaims {
		delete(byInst, self)
		if len(byInst) == 0 {
			delete(e.isoClaims, env)
		}
	}
	e.mu.Unlock()
}

// planPorts fixes the host ports of a machine's forwarded ports. A port that
// was corrected last time keeps its corrected number while it is still free,
// so a machine doesn't wander between ports across restarts.
func (e *Engine) planPorts(self string, spec api.MachineSpec, prev []machine.PortRecord) ([]machine.PlannedPort, error) {
	var reqs []machine.PortRequest
	for _, n := range spec.Networks {
		if n.Forwarded == nil {
			continue
		}
		f := n.Forwarded
		r := machine.PortRequest{Guest: f.Guest, Host: f.Host, HostIP: f.HostIP, Protocol: string(f.Protocol), AutoCorrect: f.AutoCorrect}
		if r.HostIP == "" {
			r.HostIP = e.o.Config.ForwardAddress
		}
		if r.Protocol == "" {
			r.Protocol = "tcp"
		}
		reqs = append(reqs, r)
	}
	sticky := make([]int, len(reqs)) // the earlier corrected port, or 0
	for i, r := range reqs {
		for _, p := range prev {
			if p.Guest == r.Guest && p.Protocol == r.Protocol && p.Requested == r.Host && p.Host != r.Host &&
				r.AutoCorrect && !e.taken(self, r.HostIP, p.Host, r.Protocol) {
				sticky[i] = p.Host
			}
		}
	}
	use := make([]machine.PortRequest, len(reqs))
	copy(use, reqs)
	for i := range use {
		if sticky[i] != 0 {
			use[i].Host = sticky[i]
		}
	}
	probe := machine.PortProbe{
		Reserved: e.o.Reserved,
		InUse:    func(ip string, port int, proto string) bool { return e.taken(self, ip, port, proto) },
	}
	out, err := machine.PlanPorts(use, probe)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Requested, out[i].Corrected = reqs[i].Host, out[i].Host != reqs[i].Host
		e.claim(self, out[i].HostIP, out[i].Host, out[i].Protocol)
	}
	return out, nil
}

// planSSH keeps the SSH forward on the port it had, or finds one: Vagrant's
// 2222 and up.
func (e *Engine) planSSH(self string, prev machine.SSHRecord) (machine.SSHRecord, error) {
	rec := prev
	if rec.GuestPort == 0 {
		rec.GuestPort = 22
	}
	if rec.HostPort != 0 && !e.taken(self, sshListenIP, rec.HostPort, "tcp") {
		e.claim(self, sshListenIP, rec.HostPort, "tcp")
		return rec, nil
	}
	base := e.o.SSHPortBase
	if base <= 0 {
		base = 2222
	}
	for p := base; p < 65535; p++ {
		if !e.taken(self, sshListenIP, p, "tcp") {
			rec.HostPort = p
			e.claim(self, sshListenIP, p, "tcp")
			return rec, nil
		}
	}
	return rec, fmt.Errorf("no free host port for SSH")
}

// planMachine works out everything a machine's instance needs. inst is nil for
// a machine that doesn't exist yet.
func (m *mc) planMachine(ctx context.Context, spec api.MachineSpec, owner api.Owner, inst *iapi.InstanceFull) (*plan, error) {
	e := m.e
	isVM := spec.Type == api.MachineVM
	pl := &plan{}
	var prevPorts []machine.PortRecord
	var prevSSH machine.SSHRecord
	var guest *machine.GuestRecord
	if inst != nil {
		machine.Decode(inst.Config, machine.KeyPorts, &prevPorts)
		machine.Decode(inst.Config, machine.KeySSH, &prevSSH)
		var g machine.GuestRecord
		if machine.Decode(inst.Config, machine.KeyGuest, &g) {
			guest = &g
		}
	}

	if h := m.held; h != nil {
		// The Vagrantfile's incus_config has keys that are not on the list: the machine is made without them, and a person is asked.
		var pend []string
		for _, k := range h.Held {
			if k.State == api.IncusHeldPending {
				pend = append(pend, k.Key)
			}
		}
		if len(pend) > 0 {
			m.step("Not applying incus_config %s: not on the list of safe options, so they wait for a person to allow them (the machine card in the web UI, or `incus-config` on the command line)", strings.Join(pend, ", "))
		}
	}

	traits := m.traits(inst)
	if err := machine.CheckSpecFor(spec, traits.OS); err != nil {
		return nil, err
	}
	folders, err := machine.PlanFoldersFor(spec, traits.OS)
	if err != nil {
		return nil, err
	}
	for _, f := range spec.SyncedFolders {
		if err := e.o.PrepareFolder(f, owner); err != nil {
			return nil, err
		}
	}
	// A container's folders need the guest user's uid for raw.idmap, which is
	// known only after the user exists; they are added then.
	if isVM || guest != nil {
		pl.folders = folders
	}

	var reqs []machine.PrivateRequest
	for _, n := range spec.Networks {
		if p := n.Private; p != nil {
			reqs = append(reqs, machine.PrivateRequest{IP: p.IP, Prefix: p.PrefixLength, AutoConfig: p.AutoConfig})
		}
	}
	var masks []string
	switch iso := spec.EffectiveIsolation(); iso {
	case api.IsolationNone:
		if pl.nics, err = machine.PlanNICs(m.inst, reqs); err != nil {
			return nil, err
		}
		if err := e.checkAddresses(m.inst, pl.nics); err != nil {
			return nil, err
		}
	default:
		if len(reqs) > 0 {
			why := "egress.isolation " + string(iso)
			if m.forced {
				why = "the daemon's configuration (egress.force_isolation)"
			}
			return nil, fmt.Errorf("a machine with %s has no private network: remove private_network, or its isolation", why)
		}
		if masks, err = e.isolatedMasks(ctx, inst); err != nil {
			return nil, err
		}
		if iso == api.IsolationPeers {
			nic, err := e.planIsolatedNIC(m.inst, m.env, inst, spec.EffectivePeerNetwork())
			if err != nil {
				return nil, err
			}
			pl.nics = []machine.NICPlan{nic}
		}
	}

	// Choosing a port and claiming it is one step: with two machines planning
	// at once, each seeing the port free before the other had claimed it, both
	// would take it.
	e.portMu.Lock()
	e.releasePortClaims(m.inst)
	if pl.ports, err = e.planPorts(m.inst, spec, prevPorts); err != nil {
		e.releasePortClaims(m.inst)
		e.portMu.Unlock()
		return nil, err
	}
	if pl.ssh, err = e.planSSH(m.inst, prevSSH); err != nil {
		e.releasePortClaims(m.inst)
		e.portMu.Unlock()
		return nil, err
	}
	e.portMu.Unlock()
	if prevSSH.GuestPort != 0 && !prevSSH.Server {
		pl.ssh.GuestPort = 0 // no SSH server: nothing to forward to
	}

	vols, err := m.planVolumes(ctx, traits)
	if err != nil {
		e.releaseClaims(m.inst)
		return nil, err
	}

	// A VM that saves its memory when suspended needs a root disk of its own
	// to carry the state volume's size.
	rootPool := e.o.Config.Storage.Pool
	if inst != nil {
		// An instance's storage pool can't be changed after it is created, so
		// a different configured pool applies to new machines only.
		if cur := inst.ExpandedDevices["root"]["pool"]; cur != "" && rootPool != "" && rootPool != cur {
			m.step("Keeping the storage pool %s: the configured pool %s applies to new machines only", cur, rootPool)
			rootPool = cur
		}
	}
	if rootPool == "" && (spec.DiskGiB > 0 || machine.Stateful(spec.Type, len(spec.SyncedFolders)+len(vols) > 0)) {
		if rootPool, err = e.o.Incus.DefaultPool(ctx); err != nil {
			return nil, wrap(err)
		}
	}
	pl.built, err = machine.Build(machine.BuildInput{
		Env: m.env, Spec: spec, Owner: owner, RootPool: rootPool, Ports: pl.ports, NICs: pl.nics,
		Folders: pl.folders, Volumes: vols, Guest: guest, SSH: pl.ssh, SSHHostIP: sshListenIP,
		Unmapped: inst != nil && machine.IDsUnmapped(spec.Type, inst.ExpandedConfig),
		Image:    traits, MaskNICs: masks, Forced: m.forced,
	})
	if err != nil {
		e.releaseClaims(m.inst)
		return nil, err
	}
	// The settings that the entry of a catalog box asks for, by name (docs/catalog.md, "grants"). Never a privileged container.
	if catalog.IsCatalogName(string(spec.Box)) {
		if ref, rerr := e.catalogRef(spec); rerr == nil {
			for k, v := range ref.Entry.Settings() {
				pl.built.Config[k] = v
			}
		}
	}
	return pl, nil
}

// checkAddresses refuses a fixed address another machine already has on the
// same network. Incus would accept both and the guests would fight.
func (e *Engine) checkAddresses(self string, nics []machine.NICPlan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range nics {
		if !n.IP.IsValid() {
			continue
		}
		for name, other := range e.cache {
			if name == self {
				continue
			}
			for dn, d := range other.Devices {
				if d["type"] == "nic" && d["network"] == n.Bridge && d["ipv4.address"] == n.IP.String() && len(dn) > 0 {
					env, mach, _ := machine.Identity(other.Config, name)
					return fmt.Errorf("address %s on private network %s is already used by machine %s of environment %s",
						n.IP, n.Subnet, mach, env)
				}
			}
		}
	}
	return nil
}

// ensureNetworks creates the managed bridges a machine needs. It returns the
// bridges it created, so a failure later can remove them again.
//
// The bridges are marked pending until the caller calls unpend, so a
// concurrent cleanup doesn't delete one between this check and the machine
// that needs it being created.
func (e *Engine) ensureNetworks(ctx context.Context, nics []machine.NICPlan) (used, created []string, err error) {
	e.netMu.Lock()
	defer e.netMu.Unlock()
	byBridge := map[string][]machine.NICPlan{}
	var order []string
	for _, n := range nics {
		if _, ok := byBridge[n.Bridge]; !ok {
			order = append(order, n.Bridge)
		}
		byBridge[n.Bridge] = append(byBridge[n.Bridge], n)
	}
	used = order
	for _, name := range order {
		e.pendingNets[name]++
	}
	for _, name := range order {
		ns := byBridge[name]
		if ns[0].Isolated {
			made, err := e.ensureIsolated(ctx, name, ns[0].Env)
			if err != nil {
				return order, created, err
			}
			if made {
				created = append(created, name)
			}
			continue
		}
		subnet := ns[0].Subnet
		existing, err := e.o.Incus.GetNetwork(ctx, name)
		if err == nil {
			if !machine.IsOurBridge(existing.Config, name) {
				return order, created, fmt.Errorf("a network named %s exists that this daemon didn't create; remove it or choose another subnet", name)
			}
			if gw, perr := netip.ParsePrefix(existing.Config["ipv4.address"]); perr == nil {
				for _, n := range ns {
					if n.IP == gw.Addr() {
						return order, created, fmt.Errorf("address %s is the gateway of private network %s; choose another", n.IP, subnet)
					}
				}
			}
			continue
		}
		if !incus.IsNotFound(err) {
			return order, created, wrap(err)
		}
		if err := e.checkSubnetFree(ctx, subnet); err != nil {
			return order, created, err
		}
		var wanted []netip.Addr
		for _, n := range ns {
			if n.IP.IsValid() {
				wanted = append(wanted, n.IP)
			}
		}
		gw, err := machine.GatewayFor(subnet, wanted)
		if err != nil {
			return order, created, err
		}
		post := iapi.NetworksPost{Name: name, Type: "bridge"}
		post.Config = machine.BridgeConfig(machine.Bridge{Name: name, Subnet: subnet, Gateway: gw})
		post.Description = "wei private network " + subnet.String()
		if err := e.o.Incus.CreateNetwork(ctx, post); err != nil {
			if incus.IsConflict(err) { // another operation created it first
				continue
			}
			return order, created, wrap(fmt.Errorf("create network %s for %s: %w", name, subnet, err))
		}
		created = append(created, name)
	}
	return order, created, nil
}

// checkSubnetFree refuses a subnet the host or another Incus network already
// uses. A bridge there would break routing to whatever owns it.
func (e *Engine) checkSubnetFree(ctx context.Context, subnet netip.Prefix) error {
	if e.o.HostRoutes != nil {
		routes, err := e.o.HostRoutes()
		if err != nil {
			return fmt.Errorf("read the host's routes: %w", err)
		}
		if err := machine.CheckSubnet(subnet, routes, nil); err != nil {
			return err
		}
	}
	nets, err := e.o.Incus.ListNetworks(ctx)
	if err != nil {
		return wrap(err)
	}
	for _, n := range nets {
		if machine.IsOurBridge(n.Config, n.Name) {
			continue
		}
		p, err := netip.ParsePrefix(n.Config["ipv4.address"])
		if err == nil && p.Masked().Overlaps(subnet) {
			return fmt.Errorf("private network %s overlaps the Incus network %s (%s); choose another subnet", subnet, n.Name, p.Masked())
		}
	}
	return nil
}

// holdNetworks is ensureNetworks with the bookkeeping done: call release when
// the machine no longer needs the hold. release(true) is for a failure and
// also removes the bridges this call created; the hold must be dropped first,
// or the cleanup would see the bridge as wanted and keep it.
func (e *Engine) holdNetworks(ctx context.Context, nics []machine.NICPlan) (release func(failed bool), err error) {
	used, created, err := e.ensureNetworks(ctx, nics)
	done := false
	release = func(failed bool) {
		if done {
			return
		}
		done = true
		e.unpend(used)
		if failed {
			e.cleanupNetworks(context.WithoutCancel(ctx), created)
		}
	}
	if err != nil {
		release(true)
		return func(bool) {}, err
	}
	return release, nil
}

func (e *Engine) unpend(names []string) {
	e.netMu.Lock()
	defer e.netMu.Unlock()
	for _, n := range names {
		if e.pendingNets[n]--; e.pendingNets[n] <= 0 {
			delete(e.pendingNets, n)
		}
	}
}

// cleanupNetworks removes managed bridges nothing uses any more.
func (e *Engine) cleanupNetworks(ctx context.Context, names []string) {
	e.netMu.Lock()
	defer e.netMu.Unlock()
	for _, name := range names {
		n, err := e.o.Incus.GetNetwork(ctx, name)
		isolated := err == nil && machine.IsOurIsolated(n.Config, name)
		if err != nil || !(machine.IsOurBridge(n.Config, name) || isolated) || len(n.UsedBy) > 0 || e.pendingNets[name] > 0 {
			continue
		}
		if err := e.o.Incus.DeleteNetwork(ctx, name); err != nil && !incus.IsNotFound(err) {
			e.log.Warn("couldn't remove an unused network", "network", name, "error", err)
			continue
		}
		// Its bridge is gone: the host's table drops the name (the machines are gone too, so nothing is opened).
		if isolated && e.o.Isolator != nil {
			if err := e.o.Isolator.Remove(ctx, name); err != nil {
				e.log.Warn("couldn't take the name of a removed isolated network out of the host's table", "network", name, "error", err)
			}
		}
	}
}

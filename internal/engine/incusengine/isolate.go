package incusengine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/machine"
)

// Isolation (docs/egress.md): what makes a machine `peers` or `alone`, and what makes sure it stays that way.

// effectiveSpec raises a spec to the isolation that the daemon's configuration forces (egress.force_isolation). The second
// result says that it did. A spec that asks for more is left as it is.
func (e *Engine) effectiveSpec(spec api.MachineSpec) (api.MachineSpec, bool) {
	level := e.o.Config.Egress.Level()
	if level.Rank() <= spec.EffectiveIsolation().Rank() {
		return spec, false
	}
	eg := api.EgressSpec{Isolation: level}
	if spec.Egress != nil {
		eg.Via = spec.Egress.Via
		eg.PeerNetwork = spec.Egress.PeerNetwork
	}
	spec.Egress = &eg
	return spec, true
}

// gatedSpec is the spec an instance is made from: effectiveSpec's, with the keys of incus_config that the daemon applies (the list of safe
// options, what the daemon's configuration adds, and what a person allowed). The view says what was held back. Without a gate every key
// the spec has is applied.
func (e *Engine) gatedSpec(env string, spec api.MachineSpec) (api.MachineSpec, *api.MachineIncusConfig, bool) {
	eff, forced := e.effectiveSpec(spec)
	if e.o.IncusConfig == nil || len(eff.IncusConfig) == 0 {
		return eff, nil, forced
	}
	applied, view := engine.Applied(e.o.IncusConfig, env, string(eff.Name), eff.IncusConfig, eff.EffectiveIsolation() != api.IsolationNone)
	if len(applied) == 0 {
		applied = nil // the same spec hash as a machine that had no keys
	}
	eff.IncusConfig = applied
	return eff, view, forced
}

// errNoIsolator is what a machine that needs the host's firewall program gets when there is none.
var errNoIsolator = errors.New("this daemon has no way to isolate networks on the host (the program wei-isolate); use isolation `alone`, which needs none")

// isolatedMasks lists the cards the machine must not have: those of the default profile, and any other card a profile of the
// instance gives it. A card that the instance itself has, and that is not ours, is refused: hiding it would change what
// somebody set.
func (e *Engine) isolatedMasks(ctx context.Context, inst *iapi.InstanceFull) ([]string, error) {
	cards, err := e.o.Incus.DefaultProfileCards(ctx)
	if err != nil {
		return nil, wrap(err)
	}
	if inst != nil {
		own := machine.CardsOf(inst.Devices)
		if len(own) > 0 {
			return nil, fmt.Errorf("the machine has a network card (%s) that wei didn't add, and isolation can't hide it; remove it from the instance or turn isolation off", strings.Join(own, ", "))
		}
		for _, c := range machine.CardsOf(inst.ExpandedDevices) {
			if !slices.Contains(cards, c) {
				cards = append(cards, c)
			}
		}
	}
	sort.Strings(cards)
	return slices.Compact(cards), nil
}

// planIsolatedNIC chooses the address of a `peers` machine on its environment's network: the one it had, or the lowest free.
// Choosing and claiming are one step under e.mu, so that machines planned together get different addresses.
func (e *Engine) planIsolatedNIC(self, env string, inst *iapi.InstanceFull, level api.PeerNetwork) (machine.NICPlan, error) {
	var prev netip.Addr
	if inst != nil {
		var rec machine.EgressRecord
		if machine.Decode(inst.Config, machine.KeyEgress, &rec) {
			prev, _ = netip.ParseAddr(rec.Address)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var taken []netip.Addr
	for name, other := range e.cache {
		if name == self {
			continue
		}
		if en, _, ok := machine.Identity(other.Config, name); !ok || en != env {
			continue
		}
		var rec machine.EgressRecord
		if machine.Decode(other.Config, machine.KeyEgress, &rec) {
			if a, err := netip.ParseAddr(rec.Address); err == nil {
				taken = append(taken, a)
			}
		}
	}
	for name, a := range e.isoClaims[env] {
		if name != self {
			taken = append(taken, a)
		}
	}
	nic, err := machine.PlanIsolated(self, env, taken, prev, level)
	if err != nil {
		return nic, err
	}
	if e.isoClaims[env] == nil {
		e.isoClaims[env] = map[string]netip.Addr{}
	}
	e.isoClaims[env][self] = nic.IP
	return nic, nil
}

// ensureIsolated makes the isolated network of an environment, after the host's firewall holds its bridge, and says whether it
// made it. A network of that name that is not ours is never touched, and the firewall is not asked about it.
func (e *Engine) ensureIsolated(ctx context.Context, name, env string) (created bool, err error) {
	if e.o.Isolator == nil {
		return false, errNoIsolator
	}
	existing, err := e.o.Incus.GetNetwork(ctx, name)
	if err == nil && !machine.IsOurIsolatedFor(existing.Config, name, env) {
		return false, fmt.Errorf("a network named %s exists that this daemon didn't create as the isolated network of environment %q; remove it", name, env)
	}
	if err != nil && !incus.IsNotFound(err) {
		return false, wrap(err)
	}
	// In force before the network is: no machine is on it without the rule.
	if err := e.o.Isolator.Add(ctx, name); err != nil {
		return false, fmt.Errorf("isolate network %s on the host: %w", name, err)
	}
	if err == nil {
		if !machine.IsolatedConfigCurrent(existing.Config, env) {
			// A network of an earlier version has no address: it gets the gateway (the machines on it keep running; their
			// default route comes with their next `up`).
			want := machine.IsolatedBridgeConfig(env)
			if uerr := e.o.Incus.UpdateNetworkConfig(ctx, name, func(cfg map[string]string) map[string]string {
				for k, v := range want {
					cfg[k] = v
				}
				return cfg
			}); uerr != nil {
				return false, wrap(fmt.Errorf("give the isolated network %s its address: %w", name, uerr))
			}
		}
		return false, nil
	}
	post := iapi.NetworksPost{Name: name, Type: "bridge", Config: machine.IsolatedBridgeConfig(env)}
	post.Description = "wei isolated network of environment " + env
	if err := e.o.Incus.CreateNetwork(ctx, post); err != nil {
		if incus.IsConflict(err) {
			return false, nil
		}
		return false, wrap(fmt.Errorf("create network %s for the machines of environment %q: %w", name, env, err))
	}
	return true, nil
}

// checkBeforeStart is the last look before a machine is started: its isolation is what the configuration demands, nothing
// outside it is attached, and the host's table is in force for its network. A machine that fails this is not started.
func (m *mc) checkBeforeStart(ctx context.Context) error {
	inst, _, err := m.incus().GetInstance(ctx, m.inst)
	if err != nil || inst == nil {
		return nil // starting says what is wrong
	}
	var rec machine.EgressRecord
	machine.Decode(inst.Config, machine.KeyEgress, &rec)
	have := api.Isolation(rec.Isolation)
	if want := m.e.o.Config.Egress.Level(); want.Rank() > have.Rank() {
		return fmt.Errorf("the daemon's configuration forces isolation %s (egress.force_isolation) and this machine is not isolated that far; run `up` to apply it", want)
	}
	if err := m.e.usbStartCheck(inst, have); err != nil {
		return err
	}
	if have.Rank() == 0 {
		return nil
	}
	var bridges []string
	for name, d := range inst.ExpandedDevices {
		if d["type"] != "nic" {
			continue
		}
		if name != machine.DevIso || have != api.IsolationPeers || !machine.ValidIsolatedName(d["network"]) {
			return fmt.Errorf("the machine is isolated (%s) but has the network card %s; refusing to start it", have, name)
		}
		bridges = append(bridges, d["network"])
	}
	if have == api.IsolationPeers && len(bridges) == 0 {
		return errors.New("the machine is isolated (peers) but has no card on its isolated network; run `up` to repair it")
	}
	level := rec.PeerNetworkOf()
	if have == api.IsolationPeers {
		if err := m.e.checkPeerLevel(m.env, m.inst, level); err != nil {
			return err
		}
		if level != api.PeerRouted && m.e.o.PeerPolicy != nil {
			// The rules between machines are the host's on routed peers only: a machine that is made again with another level while the environment
			// has them is not started, and the daemon says what to do first.
			if p := m.e.o.PeerPolicy(m.env); p.Restricted || len(p.Rules) > 0 {
				return errors.New("egress.peer_network: the environment has rules between its machines (or is restricted), which only routed peers can hold: delete them and open it (wei peers mode open), or keep peer_network routed")
			}
		}
		if level == api.PeerFiltered || level == api.PeerRouted {
			// The card must have the host-side name that the filter holds the port by. A machine made before the levels existed has none,
			// and its record is read as filtered: it is made again at its next `up`, which restarts it.
			if h := inst.ExpandedDevices[machine.DevIso]["host_name"]; h == "" || h != machine.HostPort(m.inst) {
				return errors.New("this machine was made before the ports of the peers' network were filtered, and its card has no host-side name for the filter to hold; run `up` to apply it (egress.peer_network is filtered by default)")
			}
			if why := m.e.PeerFilterUnavailable(ctx); why != "" {
				return fmt.Errorf("egress.peer_network: this computer cannot filter the ports of the isolated network: %s. Use isolation alone, or peer_network open and accept that the machines can spoof each other", why)
			}
		}
		if level == api.PeerRouted {
			// The card must have the isolated flag of the port (Incus sets the kernel's flag from it): without it the machines reach each other
			// without the host, which is what routed peers are not.
			if inst.ExpandedDevices[machine.DevIso]["security.port_isolation"] != "true" {
				return errors.New("egress.peer_network: this machine's card is not isolated from its peers' (security.port_isolation); run `up` to apply routed peers")
			}
			if why := m.e.PeerRoutedUnavailable(ctx); why != "" {
				return fmt.Errorf("egress.peer_network: this computer cannot route between the machines of the isolated network: %s. Use peer_network filtered (the default)", why)
			}
		}
	}
	for _, b := range bridges {
		if m.e.o.Isolator == nil {
			return errNoIsolator
		}
		if have == api.IsolationPeers {
			// The way out is made in the firewall before the machine can use it, and whatever the machine's own way out is:
			// a bridge that has machines with the transparent way out holds it for all of them (and drops what they can't send).
			if err := m.e.syncTransparent(ctx, m.env, b, m.inst, inst, api.EgressVia(rec.Via) == api.EgressTransparent); err != nil {
				return err
			}
			// The pairs that routed peers may use are in the firewall (and the bridge's forwarding on) before the machine starts; an
			// environment that is not routed any more has them taken away.
			if err := m.e.syncRouted(ctx, m.env, b, level == api.PeerRouted); err != nil {
				return err
			}
		}
		if err := m.e.o.Isolator.Verify(ctx, b); err != nil {
			return fmt.Errorf("the isolated network %s is not isolated on the host (%v); not starting the machine. Check that the unit wei-isolate runs, or use isolation `alone`", b, err)
		}
		if have == api.IsolationPeers {
			// The ports of the environment's filtered machines are the host's to hold before the first of them starts (none, for an
			// environment that has become open: what it held is let go). The chain of this machine's own port is made when its interface
			// appears, and looked at after the start (verifyPort).
			if err := m.e.syncPorts(ctx, m.env, b, m.inst, inst); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkPeerLevel refuses to start a machine whose level of the peers' network is not that of the machines of its environment that run: they
// share one network, and a machine that is not filtered can poison and read the others, whatever their own level says. The machines that
// are stopped are made again, or refused, when they start.
func (e *Engine) checkPeerLevel(env, self string, level api.PeerNetwork) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var others []string
	var other api.PeerNetwork
	for name, inst := range e.cache {
		if name == self || (inst.StatusCode != iapi.Running && inst.StatusCode != iapi.Frozen && inst.StatusCode != iapi.Starting) {
			continue
		}
		en, mn, ok := machine.Identity(inst.Config, name)
		if !ok || en != env {
			continue
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) {
			continue
		}
		if lv := rec.PeerNetworkOf(); lv != level {
			others, other = append(others, mn), lv
		}
	}
	if len(others) == 0 {
		return nil
	}
	sort.Strings(others)
	return fmt.Errorf("egress.peer_network: this machine is %s and the running machines %s of the environment are %s; the machines of an environment share one network and so have one level (/egress/peer_network). Stop them (`halt`) and run `up` for the whole environment",
		level, strings.Join(others, ", "), other)
}

// holdsPort says whether the host holds the port of a machine of this level: filtered and routed do (routed peers are filtered ones whose ports
// are isolated from each other too).
func holdsPort(l api.PeerNetwork) bool { return l == api.PeerFiltered || l == api.PeerRouted }

// portOf is the port of a machine's card as the host's firewall holds it: the name of the host's end, the card's MAC and its address. It
// is the daemon's own record and plan, never anything the guest said. ok is false for a machine that is not a filtered `peers` one.
func portOf(inst *iapi.InstanceFull) (isolate.Port, bool) {
	var rec machine.EgressRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) || !holdsPort(rec.PeerNetworkOf()) {
		return isolate.Port{}, false
	}
	d := inst.Devices[machine.DevIso]
	ip, err := netip.ParseAddr(rec.Address)
	if err != nil || !isolate.ValidPort(d["host_name"]) {
		return isolate.Port{}, false
	}
	return isolate.Port{Name: d["host_name"], MAC: strings.ToLower(d["hwaddr"]), Address: ip.String()}, true
}

// filteredPorts lists the ports of the filtered machines of an environment that exist (in the engine's view of the instances), and of self,
// which is the one being started and may be newer than the view.
func (e *Engine) filteredPorts(env, self string, selfInst *iapi.InstanceFull) []isolate.Port {
	var ports []isolate.Port
	if p, ok := portOf(selfInst); ok {
		ports = append(ports, p)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for name, inst := range e.cache {
		if name == self {
			continue
		}
		if en, _, ok := machine.Identity(inst.Config, name); !ok || en != env {
			continue
		}
		if p, ok := portOf(inst); ok {
			ports = append(ports, p)
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Name < ports[j].Name })
	return ports
}

// syncPorts makes the host hold the ports of the filtered machines of an environment's bridge: the list is made from the instances and sent
// in one step, so that two machines starting together can't each send a list that lacks the other's.
func (e *Engine) syncPorts(ctx context.Context, env, bridge, self string, selfInst *iapi.InstanceFull) error {
	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	if err := e.o.Isolator.Ports(ctx, bridge, e.filteredPorts(env, self, selfInst)); err != nil {
		return fmt.Errorf("set up the filter of the ports of %s on the host: %w", bridge, err)
	}
	return nil
}

// verifyPort is the look after a start: the chain of the machine's port is in force on the host. The interface exists a few milliseconds
// after the start returns, and the program waits for it. A machine whose port is not held is not left running.
func (m *mc) verifyPort(ctx context.Context) error {
	inst, _, err := m.incus().GetInstance(ctx, m.inst)
	if err != nil || inst == nil {
		return nil // the next look says what is wrong
	}
	var rec machine.EgressRecord
	if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) || !holdsPort(rec.PeerNetworkOf()) {
		return nil
	}
	d := inst.ExpandedDevices[machine.DevIso]
	if m.e.o.Isolator == nil {
		return errNoIsolator
	}
	return m.e.o.Isolator.VerifyPort(ctx, d["network"], d["host_name"])
}

// forgetPort sends the host the list of the ports of an environment's bridge without the machine that is gone.
func (e *Engine) forgetPort(ctx context.Context, env string, gone *iapi.InstanceFull) {
	if _, ok := portOf(gone); !ok || e.o.Isolator == nil {
		return
	}
	var rec machine.EgressRecord
	machine.Decode(gone.Config, machine.KeyEgress, &rec)
	if err := e.syncPorts(ctx, env, rec.Bridge, gone.Name, nil); err != nil {
		e.log.Warn("couldn't take the port of a destroyed machine out of the host's list", "instance", gone.Name, "error", err)
	}
}

// PeerFilterUnavailable says why this computer can't filter the ports of an isolated network ("" when it can): there is no firewall program,
// or it can't be asked, or the kernel lacks a part (named). It is the reason that the daemon refuses `peer_network: filtered`, the default
// of `peers`.
func (e *Engine) PeerFilterUnavailable(ctx context.Context) string {
	if e.o.Isolator == nil {
		return errNoIsolator.Error()
	}
	f, err := e.o.Isolator.Features(ctx)
	if err != nil {
		return fmt.Sprintf("the host's firewall program can't say what the kernel can do (is the unit wei-isolate running, and the same version as the daemon?): %v", err)
	}
	if len(f.PortsMissing) > 0 {
		return "the kernel lacks " + strings.Join(f.PortsMissing, "; ")
	}
	return ""
}

// PeerRoutedUnavailable says why this computer can't route between the machines of an isolated network ("" when it can): what filtering needs, and
// then the host's side of routing (the rules for the pairs, the forwarding setting of the bridge: the program wei-isolate and the settings of its
// unit), and an Incus that can isolate the ports of a bridge (security.port_isolation). It is the reason the daemon refuses `peer_network: routed`.
func (e *Engine) PeerRoutedUnavailable(ctx context.Context) string {
	if why := e.PeerFilterUnavailable(ctx); why != "" {
		return why
	}
	f, err := e.o.Isolator.Features(ctx)
	if err != nil {
		return fmt.Sprintf("the host's firewall program can't say what the kernel can do: %v", err)
	}
	if len(f.RoutedMissing) > 0 {
		return "the host lacks " + strings.Join(f.RoutedMissing, "; ")
	}
	if e.o.Incus != nil {
		info, err := e.o.Incus.Info(ctx)
		if err != nil {
			return fmt.Sprintf("Incus can't say which API extensions it has: %v", err)
		}
		if !info.HasExtension(incus.ExtPortIsolation) {
			return "this Incus lacks the API extension " + incus.ExtPortIsolation + " (security.port_isolation of a bridged network card); update Incus"
		}
	}
	return ""
}

// isolatedCards lists the cards of the `peers` machines of an environment (those in the engine's view of the instances, and
// those being planned) and whether any of them has the transparent way out; self is the machine that is being started, which
// the view may not have yet.
func (e *Engine) isolatedCards(env, self string, selfInst *iapi.InstanceFull, selfTransparent bool) (cards []isolate.Card, anyTransparent bool) {
	seen := map[string]bool{} // by MAC and by address: a card is listed once
	add := func(inst string, a netip.Addr) {
		mac := strings.ToLower(machine.IsolatedMAC(inst))
		if !a.IsValid() || seen[mac] || seen["a"+a.String()] {
			return
		}
		seen[mac], seen["a"+a.String()] = true, true
		cards = append(cards, isolate.Card{MAC: mac, Address: a.String()})
	}
	if selfInst != nil {
		var rec machine.EgressRecord
		if machine.Decode(selfInst.Config, machine.KeyEgress, &rec) {
			if a, err := netip.ParseAddr(rec.Address); err == nil {
				add(self, a)
			}
		}
	}
	anyTransparent = selfTransparent
	e.mu.Lock()
	defer e.mu.Unlock()
	for name, inst := range e.cache {
		if name == self {
			continue
		}
		if en, _, ok := machine.Identity(inst.Config, name); !ok || en != env {
			continue
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) {
			continue
		}
		if a, err := netip.ParseAddr(rec.Address); err == nil {
			add(name, a)
		}
		anyTransparent = anyTransparent || rec.Via == string(api.EgressTransparent)
	}
	for name, a := range e.isoClaims[env] {
		add(name, a)
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].MAC < cards[j].MAC })
	return cards, anyTransparent
}

// syncTransparent makes the host's firewall hold the transparent way out of an environment's bridge: when one of its machines
// has it, the redirect to the daemon's two ports and the cards that may send there; when none has, nothing. A machine that is
// about to start with the way out first gets the kernel asked what it lacks, and the start is refused, naming the part.
func (e *Engine) syncTransparent(ctx context.Context, env, bridge, self string, selfInst *iapi.InstanceFull, selfTransparent bool) error {
	e.transMu.Lock()
	defer e.transMu.Unlock()
	if selfTransparent {
		if err := e.transparentSupported(ctx); err != nil {
			return err
		}
	}
	cards, any := e.isolatedCards(env, self, selfInst, selfTransparent)
	var t *isolate.Transparent
	if any {
		port, dns := e.o.Config.Egress.TransparentPorts()
		t = &isolate.Transparent{Gateway: machine.IsolatedGateway(env).String(), Port: port, DNSPort: dns, Cards: cards}
	}
	if err := e.o.Isolator.Transparent(ctx, bridge, t); err != nil {
		if t == nil {
			return nil // nothing to take away that was ever asked for: an older program that does not know the call is no trouble
		}
		return fmt.Errorf("set up the transparent way out of %s on the host: %w", bridge, err)
	}
	return nil
}

// TransparentUnavailable says why this computer can't carry the transparent way out ("" when it can): there is no firewall
// program, or it can't be asked, or the kernel lacks a part (named). It is the reason that the daemon refuses `transparent`.
func (e *Engine) TransparentUnavailable(ctx context.Context) string {
	if err := e.transparentSupported(ctx); err != nil {
		return err.Error()
	}
	return ""
}

func (e *Engine) transparentSupported(ctx context.Context) error {
	if e.o.Isolator == nil {
		return errNoIsolator
	}
	f, err := e.o.Isolator.Features(ctx)
	if err != nil {
		return fmt.Errorf("the host's firewall program can't say what the kernel can do (is the unit wei-isolate running, and the same version as the daemon?): %w", err)
	}
	if len(f.Missing) > 0 {
		return fmt.Errorf("the kernel lacks %s", strings.Join(f.Missing, "; "))
	}
	return nil
}

// isolatedNICOf is the card of a `peers` machine as its instance records it.
func isolatedNICOf(instance, env string, inst *iapi.InstanceFull) (machine.NICPlan, error) {
	var rec machine.EgressRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) {
		return machine.NICPlan{}, errors.New("the machine has no record of its isolated address; run `up --reload`")
	}
	ip, err := netip.ParseAddr(rec.Address)
	if err != nil {
		return machine.NICPlan{}, errors.New("the machine's record of its isolated address is damaged; run `up --reload`")
	}
	nic := machine.IsolatedNIC(instance, env, ip, rec.PeerNetworkOf())
	return nic, nil
}

// peerHosts lists the names and addresses of the other `peers` machines of an environment, for the hosts file of one of
// them. The names are the machine's name and its host name. A machine that has no address yet is left out.
func (e *Engine) peerHosts(env, self string) []agentapi.HostEntry {
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		return nil
	}
	hostOf := map[string]string{}
	for _, ms := range stored.Spec.Machines {
		hostOf[string(ms.Name)] = machine.GuestHostname(ms.Hostname, string(ms.Name))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []agentapi.HostEntry
	for name, inst := range e.cache {
		if name == self {
			continue
		}
		en, mn, ok := machine.Identity(inst.Config, name)
		if !ok || en != env {
			continue
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) || rec.Address == "" {
			continue
		}
		if _, known := hostOf[mn]; !known {
			continue // not in the spec any more
		}
		var names []string
		for _, n := range []string{hostOf[mn], mn} {
			if n != "" && agentapi.ValidHostname(n) == nil && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		// The name the machine's certificates are for (<machine>.<zone>), so that a program that does not ask the daemon's DNS (a proxy-mode
		// machine has no resolver of ours) reaches the peer by it.
		if own := certauth.OwnName(env, mn); own != "" && agentapi.ValidHostname(own) == nil {
			names = append(names, own)
		}
		if len(names) > 0 {
			out = append(out, agentapi.HostEntry{Address: rec.Address, Names: names})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out
}

// guestNetwork is what the agent of a machine is told of the network. caps are the agent's capabilities: what it
// doesn't know is not sent (an old agent would ignore it, and the machine would look configured when it isn't).
func (m *mc) guestNetwork(spec api.MachineSpec, inst *iapi.InstanceFull, caps []string) (agentapi.NetworkConfig, error) {
	hostname := machine.GuestHostname(spec.Hostname, m.name)
	var nics []machine.NICPlan
	var err error
	switch spec.EffectiveIsolation() {
	case api.IsolationAlone:
	case api.IsolationPeers:
		var nic machine.NICPlan
		if nic, err = isolatedNICOf(m.inst, m.env, inst); err != nil {
			return agentapi.NetworkConfig{}, err
		}
		nics = []machine.NICPlan{nic}
	default:
		if nics, err = nicsOf(m.inst, spec); err != nil {
			return agentapi.NetworkConfig{}, err
		}
	}
	// Routed peers: the machine has no segment with its peers. Its address is a /32 and it reaches the peers' network through the host, which
	// routes between the machines (what makes the card's port isolated is the card's own setting). An agent that can't set it keeps the /24 (the
	// ordinary configuration), so that its network works, and the machine has no way to its peers until it is updated.
	var peerRoute *agentapi.PeerRoute
	if spec.EffectiveIsolation() == api.IsolationPeers && len(nics) == 1 && nics[0].PeerNetwork == api.PeerRouted {
		if agentapi.HasCapability(caps, agentapi.CapNetPeersRouted) {
			nics[0].Subnet = netip.PrefixFrom(nics[0].IP, 32)
			peerRoute = &agentapi.PeerRoute{Network: machine.IsolatedSubnet(m.env).String(), Via: machine.IsolatedGateway(m.env).String()}
		} else {
			m.step("The agent of this machine is too old to route to its peers through the host (routed peers); update it (`up` with the agent update on). Until then the machine can't reach its peers")
		}
	}
	cfg := agentNetwork(hostname, nics)
	if peerRoute != nil {
		for i := range cfg.Interfaces {
			pr := *peerRoute
			cfg.Interfaces[i].PeerRoute = &pr
		}
	}
	if m.traits(inst).OS == agentapi.OSWindows {
		var ports []machine.PortRecord
		machine.Decode(inst.Config, machine.KeyPorts, &ports)
		cfg.OpenPorts = openPorts(ports)
	}
	if spec.EffectiveIsolation() == api.IsolationPeers && spec.EffectiveVia() == api.EgressTransparent {
		// The way out is the host's address on the isolated network: the machine's default route and its resolver. An agent that
		// can't set them is not sent them (it would refuse the request, or look configured when it is not); the machine then has
		// no way out, which is isolated, never open, and the egress state says what to do.
		if agentapi.HasCapability(caps, agentapi.CapNetGateway) {
			gw := machine.IsolatedGateway(m.env).String()
			for i := range cfg.Interfaces {
				cfg.Interfaces[i].Gateway = gw
			}
			if !agentapi.HasCapability(caps, agentapi.CapResolver) {
				// An agent that has a resolver points the machine at it (the egress service pushes its configuration), and the host's DNS
				// on the gateway is not used; an older one is still given the gateway as its resolver.
				cfg.DNS = []string{gw}
			}
		} else {
			m.step("The agent of this machine is too old to set its route and resolver for the transparent way out; update it (`up` with the agent update on). Until then the machine has no way out")
		}
	}
	if spec.EffectiveIsolation() != api.IsolationNone {
		if agentapi.HasCapability(caps, agentapi.CapNetHosts) {
			cfg.Isolated = true
			if spec.EffectiveIsolation() == api.IsolationPeers && !servedByResolver(caps) {
				cfg.Hosts = m.e.peerHosts(m.env, m.inst)
			}
		} else {
			m.step("The agent of this machine is too old to write its peers' names and to keep the boot from waiting for a network; update it (`up` with the agent update on)")
		}
	}
	return cfg, nil
}

// servedByResolver says whether the machine's names come from its agent's resolver (the egress service pushes the records) and not from lines of
// the hosts file that the network configuration carries, nor from the host's DNS on the gateway: its agent has resolver/1 (.agents/docs/design/agent-resolver.md,
// phase 2: the transparent way out's machines too). The Windows agent has it too, for an isolated machine (phase 5a: it sets its interfaces' DNS to its own resolver); an agent without it keeps the hosts block and the gateway as its resolver.
func servedByResolver(caps []string) bool {
	return agentapi.HasCapability(caps, agentapi.CapResolver)
}

// agentCaps reads what the agent says it can do (none when it can't be asked).
func agentCaps(ctx context.Context, a incus.Agent) []string {
	info, err := a.Info(ctx)
	if err != nil || info == nil {
		return nil
	}
	return info.Capabilities
}

// syncPeers tells the other running `peers` machines of the environment about this one, so that they can reach it by name.
// It is a courtesy: a machine that can't be reached now is told at its next `up`.
func (e *Engine) syncPeers(ctx context.Context, env, self string) {
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		return
	}
	for _, ms := range stored.Spec.Machines {
		other := machine.InstanceName(env, string(ms.Name))
		if other == self {
			continue
		}
		inst := e.instanceFor(env, string(ms.Name))
		if inst == nil || inst.StatusCode != iapi.Running {
			continue
		}
		var rec machine.EgressRecord
		if !machine.Decode(inst.Config, machine.KeyEgress, &rec) || rec.Isolation != string(api.IsolationPeers) {
			continue
		}
		spec, _ := e.effectiveSpec(ms)
		mm := e.newMC(env, string(ms.Name), nil, false)
		a, _, err := e.o.Agents.Ensure(ctx, other)
		if err != nil {
			continue
		}
		caps := agentCaps(ctx, a)
		if !agentapi.HasCapability(caps, agentapi.CapNetHosts) || servedByResolver(caps) {
			continue // a machine with a resolver is told by the egress service
		}
		cfg, err := mm.guestNetwork(spec, inst, caps)
		if err != nil {
			continue
		}
		if _, err := a.SetNetwork(ctx, cfg); err != nil {
			e.log.Debug("couldn't tell a machine the names of its peers", "instance", other, "error", err)
		}
	}
}

// waitOnlineUnits are the services of the images that wait for a network to come up, and fail after two minutes.
var waitOnlineUnits = []string{"systemd-networkd-wait-online.service", "NetworkManager-wait-online.service"}

// recordedIsolation is the isolation an instance was made with, none when it has no record.
func recordedIsolation(inst *iapi.InstanceFull) api.Isolation {
	var rec machine.EgressRecord
	if inst == nil || !machine.Decode(inst.Config, machine.KeyEgress, &rec) {
		return api.IsolationNone
	}
	return api.Isolation(rec.Isolation)
}

// releaseBootWait lets the first boot of an isolated machine go on. The boot of an image waits for a network that never
// comes (systemd-networkd-wait-online, two minutes), and everything ordered after sysinit.target waits with it, the guest
// agent's start too, so the agent cannot be the one to end the wait the first time (it keeps the drop-in that ends it for the
// boots after). This asks Incus to run, in the machine, the stop of the waiting services, until the boot is over. It runs
// nothing else, uses nothing the guest says, and is the same for every machine.
func (m *mc) releaseBootWait(ctx context.Context) { m.e.releaseBootWait(ctx, m.inst) }

// releaseBootWait is that for the instance of the given name (the machines of the catalog's builds have no mc).
func (e *Engine) releaseBootWait(ctx context.Context, inst string) {
	deadline := time.Now().Add(3 * time.Minute)
	run := func(argv ...string) (string, int, error) {
		var out strings.Builder
		code, err := e.o.Incus.Exec(ctx, inst, incus.ExecSpec{Argv: argv}, incus.ExecIO{Stdout: &out})
		return strings.TrimSpace(out.String()), code, err
	}
	for time.Now().Before(deadline) {
		state, code, err := run("systemctl", "is-system-running")
		switch {
		case err == nil && code == 127:
			return // no systemctl here: not a systemd machine
		case err == nil && (state == "running" || state == "degraded" || state == "stopping"):
			return
		case err == nil && (state == "starting" || state == "initializing"): // initializing: basic.target is not reached yet, which the wait holds up
			for _, u := range waitOnlineUnits {
				_, _, _ = run("systemctl", "--no-block", "stop", u)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(e.o.PollInterval, 250*time.Millisecond)):
		}
	}
}

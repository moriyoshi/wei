package incusengine

import (
	"context"
	"net/netip"
	"sort"
	"strings"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// A VM's addresses come from Incus's instance state, which Incus fills only
// through its own incus-agent in the guest. That agent may be slow, missing or
// (on Windows, with the viosock fault) not answering at all; Incus then reports
// no network and the machine would show no address. The DHCP leases of the
// managed network the VM's card is on still hold what the guest was given, so
// they are the fallback. Leases are read only, once per network for each read,
// and the address is data to show: nothing is changed in Incus.

// addrSourceKey is where an instance, in the cache, carries the source of the
// addresses of its state. It lives in the in-memory ExpandedConfig only and is
// never written to Incus.
const addrSourceKey = "x-wei.address-source"

// addrSourceOf is the source recorded in a cached instance ("" when there is none).
func addrSourceOf(inst *iapi.InstanceFull) api.AddressSource {
	if inst == nil {
		return ""
	}
	return api.AddressSource(inst.ExpandedConfig[addrSourceKey])
}

func setAddrSource(inst *iapi.InstanceFull, s api.AddressSource) {
	if inst.ExpandedConfig == nil {
		inst.ExpandedConfig = map[string]string{}
	}
	inst.ExpandedConfig[addrSourceKey] = string(s)
}

// leaseCache holds the leases read in one refresh: one request for each network.
type leaseCache struct {
	e     *Engine
	byNet map[string][]iapi.NetworkLease
}

func (e *Engine) newLeaseCache() *leaseCache {
	return &leaseCache{e: e, byNet: map[string][]iapi.NetworkLease{}}
}

func (c *leaseCache) get(ctx context.Context, network string) []iapi.NetworkLease {
	if l, ok := c.byNet[network]; ok {
		return l
	}
	l, err := c.e.o.Incus.GetNetworkLeases(ctx, network)
	if err != nil {
		c.e.log.Debug("can't read the leases of a network", "network", network, "error", err)
		l = nil
	}
	c.byNet[network] = l
	return l
}

// fillAddresses completes the state of a running instance read from Incus: a
// Windows guest's from our own agent, and, for a VM that still has no address,
// from the DHCP leases of its networks. It records where the addresses came from.
func (e *Engine) fillAddresses(ctx context.Context, inst, prev *iapi.InstanceFull, lc *leaseCache) {
	if inst == nil || inst.StatusCode != iapi.Running || inst.Type != string(iapi.InstanceTypeVM) {
		return
	}
	hadState := inst.State != nil
	e.fillWindowsState(ctx, inst, prev)
	switch {
	case len(addrsOf(inst)) > 0:
		switch {
		case hadState:
			setAddrSource(inst, api.AddressSourceIncus)
		case prev != nil && inst.State == prev.State && addrSourceOf(prev) != "":
			setAddrSource(inst, addrSourceOf(prev))
		default:
			setAddrSource(inst, api.AddressSourceAgent)
		}
		return
	}
	if lc == nil {
		lc = e.newLeaseCache()
	}
	if e.fillFromLeases(ctx, inst, lc) {
		setAddrSource(inst, api.AddressSourceDHCPLease)
	}
}

func addrsOf(inst *iapi.InstanceFull) []string {
	return machine.Addresses(inst.State)
}

// fillFromLeases adds to the state the leases held, on the managed networks of
// the instance's cards, for the cards' own MAC addresses. It reports whether
// there was any.
func (e *Engine) fillFromLeases(ctx context.Context, inst *iapi.InstanceFull, lc *leaseCache) bool {
	devs := make([]string, 0, len(inst.ExpandedDevices))
	for n, d := range inst.ExpandedDevices {
		if d["type"] == "nic" && d["network"] != "" {
			devs = append(devs, n)
		}
	}
	sort.Strings(devs)
	nets := map[string]iapi.InstanceStateNetwork{}
	for _, dn := range devs {
		d := inst.ExpandedDevices[dn]
		mac := d["hwaddr"]
		if mac == "" {
			mac = inst.ExpandedConfig["volatile."+dn+".hwaddr"]
		}
		if mac == "" {
			continue
		}
		var v4, v6 []iapi.InstanceStateNetworkAddress
		for _, l := range lc.get(ctx, d["network"]) {
			if !strings.EqualFold(l.Hwaddr, mac) || (l.Type != "dynamic" && l.Type != "static") {
				continue
			}
			ip, err := netip.ParseAddr(l.Address)
			if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
				continue
			}
			a := iapi.InstanceStateNetworkAddress{Address: ip.String(), Scope: "global", Family: "inet"}
			if ip.Is6() {
				a.Family = "inet6"
				v6 = append(v6, a)
			} else {
				v4 = append(v4, a)
			}
		}
		if as := append(v4, v6...); len(as) > 0 {
			nets[dn] = iapi.InstanceStateNetwork{Type: "broadcast", Hwaddr: mac, State: "up", Addresses: as}
		}
	}
	if len(nets) == 0 {
		return false
	}
	st := iapi.InstanceState{Status: inst.Status, StatusCode: inst.StatusCode}
	if inst.State != nil {
		st = *inst.State
	}
	st.Network = nets
	inst.State = &st
	return true
}

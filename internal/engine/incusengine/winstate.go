package incusengine

import (
	"context"
	"net/netip"
	"strconv"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// A running Windows machine is read from Incus without its live state (see
// incus.WithoutGuestContact: asking for it makes Incus connect to the guest's
// own Incus agent, which does not survive that for long). What the engine takes
// from the state is the machine's addresses, and those come from our own guest
// agent here, which keeps one session to the guest and answers /v1/info over it.

// windowsStateTimeout bounds the question: a guest that doesn't answer must not
// hold up a read of Incus.
const windowsStateTimeout = 3 * time.Second

// fillWindowsState gives a running Windows instance, read without state, a
// state made of the interfaces its agent reports. prev is what the cache held,
// kept when the agent doesn't answer so that an address doesn't disappear for as
// long as a session is being made again.
func (e *Engine) fillWindowsState(ctx context.Context, inst, prev *iapi.InstanceFull) {
	if inst == nil || inst.State != nil || inst.StatusCode != iapi.Running ||
		agentapi.GuestOSOfConfig(inst.ExpandedConfig) != agentapi.OSWindows {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, windowsStateTimeout)
	defer cancel()
	info, err := e.o.Agents.Client(inst.Name).Info(sctx)
	if err != nil {
		if prev != nil && prev.StatusCode == iapi.Running && addrSourceOf(prev) != api.AddressSourceDHCPLease {
			inst.State = prev.State
		}
		return
	}
	inst.State = stateFromInterfaces(inst.Status, inst.StatusCode, info.Interfaces)
}

// stateFromInterfaces is the part of Incus's instance state that the engine
// reads (addresses, by interface and MAC), built from the agent's report.
func stateFromInterfaces(status string, code iapi.StatusCode, ifs []agentapi.Interface) *iapi.InstanceState {
	st := &iapi.InstanceState{Status: status, StatusCode: code, Network: map[string]iapi.InstanceStateNetwork{}}
	for _, ifc := range ifs {
		n := iapi.InstanceStateNetwork{Type: "broadcast", Hwaddr: ifc.MAC, State: "down", Mtu: ifc.MTU}
		if ifc.Up {
			n.State = "up"
		}
		if ifc.Loopback {
			n.Type = "loopback"
		}
		for _, c := range ifc.Addresses {
			p, err := netip.ParsePrefix(c)
			if err != nil {
				continue
			}
			a := iapi.InstanceStateNetworkAddress{Address: p.Addr().String(), Netmask: strconv.Itoa(p.Bits()), Scope: "global", Family: "inet"}
			if p.Addr().Is6() {
				a.Family = "inet6"
			}
			switch {
			case p.Addr().IsLoopback():
				a.Scope = "local"
			case p.Addr().IsLinkLocalUnicast():
				a.Scope = "link"
			}
			n.Addresses = append(n.Addresses, a)
		}
		st.Network[ifc.Name] = n
	}
	return st
}

package machine

import (
	"net/netip"
	"sort"

	"github.com/lxc/incus/v7/shared/api"

	provapi "github.com/moriyoshi/wei/api"
)

// StateOf maps an instance's Incus status to Vagrant's state names. Work in
// progress is reported as the operation, not as a state, so transitional
// statuses fold into the nearest settled one.
func StateOf(inst *api.Instance) provapi.MachineState {
	suspended := inst.Config[KeySuspend] == "true"
	switch inst.StatusCode {
	case api.Frozen, api.Freezing:
		return provapi.StateSaved
	case api.Error:
		return provapi.StateError
	case api.Stopped, api.Stopping, api.Aborting:
		if suspended {
			return provapi.StateSaved
		}
		return provapi.StatePoweroff
	default:
		return provapi.StateRunning
	}
}

// Addresses lists a running instance's global-scope addresses.
func Addresses(st *api.InstanceState) []string {
	if st == nil {
		return nil
	}
	var out []string
	for _, name := range sortedKeys(st.Network) {
		n := st.Network[name]
		if n.Type == "loopback" || name == "lo" {
			continue
		}
		for _, a := range n.Addresses {
			if a.Scope == "global" {
				out = append(out, a.Address)
			}
		}
	}
	return out
}

// PrimaryAddress picks the address the host reaches a VM on: the first
// global IPv4 address of an interface that isn't one of our private cards (the
// bridge for those has no route to NAT or the host's services).
func PrimaryAddress(st *api.InstanceState, privateMACs map[string]bool) (netip.Addr, bool) {
	if st == nil {
		return netip.Addr{}, false
	}
	for _, name := range sortedKeys(st.Network) {
		n := st.Network[name]
		if n.Type == "loopback" || name == "lo" || privateMACs[n.Hwaddr] {
			continue
		}
		for _, a := range n.Addresses {
			if a.Family != "inet" || a.Scope != "global" {
				continue
			}
			if ip, err := netip.ParseAddr(a.Address); err == nil {
				return ip, true
			}
		}
	}
	return netip.Addr{}, false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PrivateMACs returns the MAC addresses of an instance's private-network cards.
func PrivateMACs(dev map[string]map[string]string) map[string]bool {
	out := map[string]bool{}
	for name, d := range dev {
		if len(name) > len(DevNet) && name[:len(DevNet)] == DevNet && d["hwaddr"] != "" {
			out[d["hwaddr"]] = true
		}
	}
	return out
}

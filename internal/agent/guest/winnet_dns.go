package guest

import (
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The resolvers of a Windows machine on the transparent way out. They are kept per interface, so the agent sets them on the
// interface that has the gateway (or, when none has one, on each interface it gives a fixed address), with netsh.exe, and
// remembers what it set (netState.DNSSet): that is what it takes away again, by putting the interface back to what DHCP says,
// when the list is cleared. What it did not set it never touches. The resolvers of the machine's other interfaces are not
// changed: Windows asks all of them (a name goes to the interface of the best route first, which on an isolated machine is
// the only one). UNPROVEN: none of this has run on Windows.

// dnsSetter is what a system does with the resolvers of one interface.
type dnsSetter interface {
	// Set makes servers the resolvers of the interface, in that order, and nothing else.
	Set(iface string, servers []string) error
	// Reset gives the interface back to the resolvers its DHCP (or its router advertisements) say; had are the resolvers
	// the agent had set (they say which families to reset).
	Reset(iface string, had []string) error
}

// reconcileDNS sets the resolvers of the interface (found: it is there, name is its name) to want, or puts it back to DHCP
// when want is empty and the agent had set some. set is the record by MAC address. It returns whether it did something.
func reconcileDNS(d dnsSetter, mac, name string, found bool, want []string, set map[string][]string) (bool, error) {
	have, had := set[mac]
	if len(want) == 0 {
		if !had {
			return false, nil
		}
		if found {
			if err := d.Reset(name, have); err != nil {
				return false, fmt.Errorf("dns: put %s back to DHCP: %w", name, err)
			}
		}
		delete(set, mac)
		return true, nil
	}
	if !found || (had && slices.Equal(have, want)) {
		return false, nil
	}
	if err := d.Set(name, want); err != nil {
		return false, fmt.Errorf("dns: set the resolvers of %s: %w", name, err)
	}
	set[mac] = slices.Clone(want)
	return true, nil
}

// netshDNSArgs are the netsh commands (without the program) that make servers the resolvers of the interface: the first
// one of each family replaces what was there, the others are added behind it. The interface is given by its name; the
// addresses were checked (validateDNS) and are written in their canonical form.
func netshDNSArgs(iface string, servers []string) [][]string {
	var cmds [][]string
	var v4, v6 int
	for _, s := range servers {
		a, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		if a.Is4() {
			if v4 == 0 {
				cmds = append(cmds, []string{"interface", "ip", "set", "dns", "name=" + iface, "static", s, "primary", "validate=no"})
			} else {
				cmds = append(cmds, []string{"interface", "ip", "add", "dns", "name=" + iface, s, fmt.Sprintf("index=%d", v4+1), "validate=no"})
			}
			v4++
			continue
		}
		if v6 == 0 {
			cmds = append(cmds, []string{"interface", "ipv6", "set", "dnsservers", "name=" + iface, "source=static", "address=" + s, "validate=no"})
		} else {
			cmds = append(cmds, []string{"interface", "ipv6", "add", "dnsservers", "name=" + iface, "address=" + s, fmt.Sprintf("index=%d", v6+1), "validate=no"})
		}
		v6++
	}
	return cmds
}

// netshDNSResetArgs give the interface back to DHCP, in each family the agent had set resolvers in (had is the record).
func netshDNSResetArgs(iface string, had []string) [][]string {
	var v4, v6 bool
	for _, s := range had {
		if a, err := netip.ParseAddr(s); err == nil {
			v4, v6 = v4 || a.Is4(), v6 || !a.Is4()
		}
	}
	var cmds [][]string
	if v4 {
		cmds = append(cmds, []string{"interface", "ip", "set", "dns", "name=" + iface, "dhcp"})
	}
	if v6 {
		cmds = append(cmds, []string{"interface", "ipv6", "set", "dnsservers", "name=" + iface, "source=dhcp"})
	}
	return cmds
}

// winDNSTargets says on which interfaces the resolvers go: those that have a gateway, or else those with fixed addresses.
func winDNSTargets(ifs []string, gateways map[string]string) map[string]bool {
	out := map[string]bool{}
	for _, mac := range ifs {
		if gateways[mac] != "" {
			out[mac] = true
		}
	}
	if len(out) == 0 {
		for _, mac := range ifs {
			out[mac] = true
		}
	}
	return out
}

// reconcileWindowsDNS makes the interfaces' resolvers what dnsWanted says. It returns whether it changed anything, whether an interface that
// was to have them does not (or there is none to have them), and how many interfaces were to have them.
func (n *netManager) reconcileWindowsDNS(d dnsSetter, st *api.NetworkStatus, byMAC map[string]net.Interface) (changed, failed bool, nTargets int) {
	var static []string
	gateways := map[string]string{}
	for _, ic := range n.state.Interfaces {
		if mode(ic) == api.ModeStatic {
			static = append(static, ic.MAC)
			gateways[ic.MAC] = ic.Gateway
		}
	}
	targets := winDNSTargets(static, gateways)
	if n.state.DNSSet == nil {
		n.state.DNSSet = map[string][]string{}
	}
	want := n.state.dnsWanted()
	wanted := map[string][]string{}
	for mac := range targets {
		wanted[mac] = want
	}
	macs := map[string]bool{}
	for mac := range wanted {
		macs[mac] = true
	}
	for mac := range n.state.DNSSet {
		macs[mac] = true
	}
	failed = len(want) > 0 && len(targets) == 0
	order := make([]string, 0, len(macs))
	for mac := range macs {
		order = append(order, mac)
	}
	slices.Sort(order)
	for _, mac := range order {
		ifc, found := byMAC[mac]
		c, err := reconcileDNS(d, mac, ifc.Name, found, wanted[mac], n.state.DNSSet)
		changed = changed || c
		if err != nil {
			st.Warnings = append(st.Warnings, err.Error())
			failed = true
		} else if len(wanted[mac]) > 0 && !found {
			failed = true
		}
	}
	return changed, failed, len(targets)
}

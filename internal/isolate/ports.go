package isolate

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Filtered peers (.agents/docs/design/peers-isolation.md, option A). The machines of an isolated network share one Ethernet
// segment, and the table wei_isolate looks only at what reaches the host. What a machine sends to the others is switched by the bridge
// before any rule of the host's `inet` hooks sees it, so a machine could send frames with a peer's MAC or address, answer for the
// gateway, run a DHCP server or send router advertisements. This file is the table that stops it: one chain for each machine's port (the
// host's end of its card: the veth of a container, the tap of a virtual machine), at the ingress hook of that interface, so that it runs
// before the bridge learns anything, and drops what is not the machine's own.
//
// It is a table of its own, in the `netdev` family (measured: an ingress chain of the `inet` family filters a container's veth and never
// fires on a tap, while `netdev` does both; nft takes the `inet` rule on a tap without a word), apart from wei_isolate so that a port that
// has gone away, whose chain nft then refuses to make, cannot make the update of the main table fail.

// PortsTable is the name of the nftables table (family netdev) that holds the ports' chains.
const PortsTable = "wei_ports"

// The rate above which a port's broadcast and multicast frames are dropped (a storm), in packets a second, and the burst allowed before
// it. PROPOSED numbers: ARP for a /24 is 253 frames, and the chattiest guests (Windows) send a few a second.
const (
	BroadcastRate  = 1000
	BroadcastBurst = 2000
)

// MaxPorts is how many ports one bridge has.
const MaxPorts = MaxCards

var portName = regexp.MustCompile(`^wp[0-9a-f]{10}$`)

// ValidPort reports whether name is the name of the host's end of a machine's card, as machine.HostPort makes it: "wp" and ten hex
// digits. The program takes no other name for a port, whoever asks (it ends up in a rule).
func ValidPort(name string) bool { return portName.MatchString(name) }

// Port is a machine's card as the host sees it: the host's end of it, and what that end may send.
type Port struct {
	// Name is the host interface (the NIC's host_name).
	Name string `json:"name"`
	// MAC is the card's hardware address, in lower case with colons.
	MAC string `json:"mac"`
	// Address is the card's IPv4 address on the bridge's subnet.
	Address string `json:"address"`
}

// ValidatePorts checks what the daemon sent for one bridge: every value ends up in a rule.
func ValidatePorts(ports []Port) error {
	if len(ports) > MaxPorts {
		return fmt.Errorf("more than %d ports", MaxPorts)
	}
	var sub netip.Prefix
	seenName, seenMAC, seenIP := map[string]bool{}, map[string]bool{}, map[netip.Addr]bool{}
	for i, p := range ports {
		if !ValidPort(p.Name) {
			return fmt.Errorf("ports/%d/name: %q is not the name of the host's end of a machine's card (wp and ten hexadecimal digits)", i, p.Name)
		}
		if !macForm.MatchString(p.MAC) {
			return fmt.Errorf("ports/%d/mac: %q is not a MAC address in lower case with colons", i, p.MAC)
		}
		if hw, err := net.ParseMAC(p.MAC); err != nil || hw[0]&1 != 0 {
			return fmt.Errorf("ports/%d/mac: %q is a group address, not a card's (the bridge's static entry for it would be for every machine)", i, p.MAC)
		}
		a, err := netip.ParseAddr(p.Address)
		if err != nil || !a.Is4() || a.As4()[0] != 10 || a.As4()[1] != 99 || a.As4()[3] < 2 || a.As4()[3] > 254 {
			return fmt.Errorf("ports/%d/address: %q is not a machine address of a network of the form 10.99.N.0/24", i, p.Address)
		}
		if i == 0 {
			sub = netip.PrefixFrom(a, 24).Masked()
		} else if !sub.Contains(a) {
			return fmt.Errorf("ports/%d/address: %q is not in %s, the network of the first port (a bridge has one subnet)", i, p.Address, sub)
		}
		if seenName[p.Name] || seenMAC[p.MAC] || seenIP[a] {
			return fmt.Errorf("ports/%d: the name, the MAC or the address is listed twice", i)
		}
		seenName[p.Name], seenMAC[p.MAC], seenIP[a] = true, true, true
	}
	return nil
}

// portRules are the rules of a port's chain, in order. They are written once and read twice (Script, and the check of what is in the
// firewall), so that the two cannot differ.
//
// What each does, for a port whose card is (mac, a):
//  1. a source MAC other than the card's: port stealing, and the MAC half of every spoof;
//  2. every Ethernet type but ARP and IPv4 (IPv6 with its router advertisements and neighbour discovery, VLAN tags, STP and other LLC frames);
//  3. an ARP whose sender hardware address is not the card's;
//  4. an ARP whose sender address is not the card's (a probe's 0.0.0.0 is allowed): poisoning of a peer's table, the gateway included;
//  5. broadcast and multicast frames over the rate (a storm); before the rule that accepts what comes from 0.0.0.0, so that it cannot be
//     used to get round it;
//  6. a DHCP client's request from 0.0.0.0 is the one thing that may come from there (cloud images run a client on the card);
//  7. an IPv4 source other than the card's;
//  8. a DHCP server's source port, 67: a machine that offers leases (which, taken, would also give the default route).
type portRule struct {
	text    string   // the rule as the script says it
	tests   []string // what it tests, as the checks read it from nft's JSON ("<what> <op> <value>")
	action  string   // drop or accept
	limited bool     // has the rate limit
}

func portRules(p Port) []portRule {
	mac, ip := p.MAC, p.Address
	lim := fmt.Sprintf("limit over %d/second burst %d", BroadcastRate, BroadcastBurst)
	return []portRule{
		{"ether saddr != " + mac + " counter drop", []string{"ether saddr != " + mac}, "drop", false},
		{"ether type != { arp, ip } counter drop", []string{"ether type != {arp,ip}"}, "drop", false},
		{"arp saddr ether != " + mac + " counter drop", []string{"arp saddr ether != " + mac}, "drop", false},
		{"arp saddr ip != { 0.0.0.0, " + ip + " } counter drop", []string{"arp saddr ip != {0.0.0.0," + ip + "}"}, "drop", false},
		{fmt.Sprintf("ether daddr & 01:00:00:00:00:00 == 01:00:00:00:00:00 limit rate over %d/second burst %d packets counter drop", BroadcastRate, BroadcastBurst),
			[]string{"(ether daddr & 01:00:00:00:00:00) == 01:00:00:00:00:00", lim}, "drop", true},
		{"ip saddr 0.0.0.0 udp sport 68 udp dport 67 counter accept", []string{"ip saddr == 0.0.0.0", "udp sport == 68", "udp dport == 67"}, "accept", false},
		{"ip saddr != " + ip + " counter drop", []string{"ip saddr != " + ip}, "drop", false},
		{"udp sport 67 counter drop", []string{"udp sport == 67"}, "drop", false},
	}
}

// PortsScript renders the nft script that installs the table of ports, replacing the one that is there (one transaction: there is no moment
// without a port's chain). It takes the ports that exist now: nft refuses a chain at the ingress hook of an interface that is not there, so
// the caller leaves the others out, and makes the script again when they come.
func PortsScript(ports []Port) string {
	p := slices.Clone(ports)
	sort.Slice(p, func(i, j int) bool { return p[i].Name < p[j].Name })
	var s strings.Builder
	fmt.Fprintf(&s, "add table netdev %[1]s\ndelete table netdev %[1]s\ntable netdev %[1]s {\n", PortsTable)
	for _, port := range p {
		fmt.Fprintf(&s, "\tchain %[1]s {\n\t\ttype filter hook ingress device \"%[1]s\" priority -500; policy accept;\n", port.Name)
		for _, r := range portRules(port) {
			fmt.Fprintf(&s, "\t\t%s\n", r.text)
		}
		s.WriteString("\t}\n")
	}
	s.WriteString("}\n")
	return s.String()
}

// Feature probes of the ports' chains, checked like FeatureProbes. They use the loopback interface, which is always there.
const (
	FeatNetdevIngress = "nf_tables_netdev"
	FeatLimit         = "nft_limit"
)

// PortProbes are the parts of the kernel that filtered peers need, in the order they depend on each other.
var PortProbes = []struct {
	Name, Why, Script string
}{
	{FeatNetdevIngress, "the ingress hook of nftables' netdev family, on which each machine's port is held to its own MAC and address",
		"table netdev wei_isolate_probe {\n\tchain c {\n\t\ttype filter hook ingress device \"lo\" priority -500; policy accept;\n\t\tether saddr != 00:00:00:00:00:00 counter drop\n\t\tether type != { arp, ip } counter drop\n\t\tarp saddr ip != { 0.0.0.0, 10.99.0.2 } counter drop\n\t}\n}\n"},
	{FeatLimit, "rate limits, for broadcast and multicast storms",
		"table netdev wei_isolate_probe {\n\tchain c {\n\t\ttype filter hook ingress device \"lo\" priority -500; policy accept;\n\t\tether daddr & 01:00:00:00:00:00 == 01:00:00:00:00:00 limit rate over 1000/second burst 2000 packets counter drop\n\t}\n}\n"},
}

// EnforcedPorts reads the output of `nft -j list table netdev wei_ports` and says whether the table does what PortsScript makes it do for
// ports: one chain for each, nothing else, each at the ingress hook before the firewall's own, with its rules and no others. The ports
// are those whose interfaces exist now. It is a check of the table's shape; the end-to-end scenarios isolate_peers_hostile and
// isolate_peers_ports are the test of traffic.
func EnforcedPorts(listJSON []byte, ports []Port) error {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(listJSON, &doc); err != nil {
		return fmt.Errorf("the firewall's answer is not what was expected: %w", err)
	}
	var (
		hasTab bool
		chains = map[string]struct {
			Type, Hook, Dev string
			Prio            int
		}{}
		rules = map[string][]flat{}
	)
	for _, item := range doc.Nftables {
		for kind, raw := range item {
			switch kind {
			case "table":
				var t struct{ Family, Name string }
				if json.Unmarshal(raw, &t) == nil && t.Family == "netdev" && t.Name == PortsTable {
					hasTab = true
				}
			case "chain":
				var c struct {
					Name, Type, Hook, Dev string
					Prio                  int
				}
				if json.Unmarshal(raw, &c) == nil {
					chains[c.Name] = struct {
						Type, Hook, Dev string
						Prio            int
					}{c.Type, c.Hook, c.Dev, c.Prio}
				}
			case "rule":
				var r nftRule
				if json.Unmarshal(raw, &r) == nil {
					rules[r.Chain] = append(rules[r.Chain], r.flatten())
				}
			}
		}
	}
	if !hasTab {
		return errors.New("the table " + PortsTable + " is not in the firewall")
	}
	want := map[string]Port{}
	for _, p := range ports {
		want[p.Name] = p
	}
	for name := range chains {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("the table has a chain %s that is not a port of ours", name)
		}
	}
	for _, p := range ports {
		c, ok := chains[p.Name]
		switch {
		case !ok:
			return fmt.Errorf("the port %s has no chain", p.Name)
		case c.Type != "filter" || c.Hook != "ingress" || c.Prio >= 0 || (c.Dev != "" && c.Dev != p.Name):
			return fmt.Errorf("the chain of the port %s is not a filter at the ingress hook of %s before the firewall's own", p.Name, p.Name)
		}
		exp := portRules(p)
		got := rules[p.Name]
		if len(got) != len(exp) {
			return fmt.Errorf("the chain of the port %s has %d rules, not the %d that pin it", p.Name, len(got), len(exp))
		}
		for i, r := range exp {
			if !got[i].is(r.action, r.tests...) {
				return fmt.Errorf("rule %d of the chain of the port %s is not the pin %q", i+1, p.Name, r.text)
			}
		}
	}
	return nil
}

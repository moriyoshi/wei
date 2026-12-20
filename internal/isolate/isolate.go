// Package isolate is the host's side of isolated networks (.agents/docs/design/egress.md, "The network side").
//
// A bridge with no address on the host is still an interface of the host: a machine on it that sets a static neighbour for
// one of the host's addresses to the bridge's own MAC reaches the host's services (the host answers on any of its addresses,
// whatever interface the frame came in by), and where the host forwards packets it may be forwarded out. Incus's network
// ACLs close most of it and leave the ports of DNS and DHCP, and the cards' filters need a kernel with the bridge tables of
// nftables, which not every kernel has. What closes all of it is one small nftables table of ours (this package, run by the
// program wei-isolate in a unit of its own that has CAP_NET_ADMIN and nothing else, so that the daemon needs none) that drops
// every packet that comes in from, or goes out through, the bridges of isolated networks and is not one bridged between the
// machines of the same bridge (those are switched, or with br_netfilter pass the forward hook with the bridge as both ends).
//
// A bridge may also be given a transparent way out (Transparent): the host has one address on it, the gateway of the machines,
// and the same table sends their TCP and their DNS to two ports of the daemon on that address, lets nothing else reach the
// gateway, and only from the cards (MAC and address) that the daemon says belong to machines.
//
// The program touches nothing but its own table, and only for names of the shape machine.IsolatedBridgeName makes.
package isolate

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

// Table is the name of the nftables table (family inet) that is ours.
const Table = "wei_isolate"

// DefaultSocket is where the program listens.
const DefaultSocket = "/run/wei-isolate/isolate.sock"

var bridgeName = regexp.MustCompile(`^iso[0-9a-f]{8}$`)

// ValidBridge reports whether name is the name of an isolated network of ours: "iso" and eight hexadecimal digits
// (machine.IsolatedBridgeName). The program accepts no other name, whoever asks.
func ValidBridge(name string) bool { return bridgeName.MatchString(name) }

// Card is a machine's network card on an isolated bridge: what a packet to the gateway must carry as its sender.
type Card struct {
	// MAC is the card's hardware address, in lower case with colons.
	MAC string `json:"mac"`
	// Address is the card's IPv4 address on the bridge's subnet.
	Address string `json:"address"`
}

// Transparent is the transparent way out of the machines on a bridge: their default route and resolver are Gateway, which
// the daemon holds on the bridge (the bridge has no other address), and the table sends what they connect to to the daemon's
// two ports there.
type Transparent struct {
	// Gateway is the host's address on the bridge: 10.99.<h>.1.
	Gateway string `json:"gateway"`
	// Port is where the daemon listens for the TCP connections that the machines made to anything but the bridge's own
	// subnet; DNSPort is where it listens (UDP and TCP) for their DNS.
	Port    int `json:"port"`
	DNSPort int `json:"dns_port"`
	// Cards are the machines' cards that may send to the gateway; a packet from any other (MAC, address) pair is dropped.
	Cards []Card `json:"cards,omitempty"`
}

// MaxCards is how many cards one bridge has (the subnet's .2 to .254).
const MaxCards = 253

var macForm = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// Subnet is the bridge's subnet: the gateway's /24.
func (t Transparent) Subnet() netip.Prefix {
	g, err := netip.ParseAddr(t.Gateway)
	if err != nil {
		return netip.Prefix{}
	}
	return netip.PrefixFrom(g, 24).Masked()
}

// Validate checks what the daemon sent. The program takes nothing it has not checked: every value ends up in a firewall
// rule.
func (t Transparent) Validate() error {
	g, err := netip.ParseAddr(t.Gateway)
	if err != nil || !g.Is4() {
		return fmt.Errorf("the gateway %q is not an IPv4 address", t.Gateway)
	}
	if b := g.As4(); b[0] != 10 || b[1] != 99 || b[3] != 1 {
		return fmt.Errorf("the gateway %s is not of the form 10.99.N.1, the only addresses the program holds", t.Gateway)
	}
	for name, p := range map[string]int{"port": t.Port, "dns_port": t.DNSPort} {
		if p < 1024 || p > 65535 {
			return fmt.Errorf("%s %d is not between 1024 and 65535", name, p)
		}
	}
	if t.Port == t.DNSPort {
		return fmt.Errorf("port and dns_port are both %d", t.Port)
	}
	if len(t.Cards) > MaxCards {
		return fmt.Errorf("more than %d cards", MaxCards)
	}
	sub := t.Subnet()
	seenMAC, seenIP := map[string]bool{}, map[netip.Addr]bool{}
	for i, c := range t.Cards {
		if !macForm.MatchString(c.MAC) {
			return fmt.Errorf("cards/%d/mac: %q is not a MAC address in lower case with colons", i, c.MAC)
		}
		a, err := netip.ParseAddr(c.Address)
		if err != nil || !a.Is4() || !sub.Contains(a) || a == g || a.As4()[3] == 0 || a.As4()[3] == 255 {
			return fmt.Errorf("cards/%d/address: %q is not a machine address of %s", i, c.Address, sub)
		}
		if seenMAC[c.MAC] || seenIP[a] {
			return fmt.Errorf("cards/%d: the MAC or the address is listed twice", i)
		}
		seenMAC[c.MAC], seenIP[a] = true, true
	}
	return nil
}

// Features says what the kernel cannot do of what the transparent way out needs; Missing is empty when it can all.
type Features struct {
	// Missing names the parts that are not there, each as the kernel calls it (nf_conntrack, nft_nat, nft_redir,
	// nft_concat_sets), with what it is for.
	Missing []string `json:"missing,omitempty"`
	// PortsMissing names the parts that filtered peers need and the kernel lacks (nf_tables_netdev, nft_limit), each with what it is for.
	PortsMissing []string `json:"ports_missing,omitempty"`
	// RoutedMissing names the parts that routed peers need beyond filtered ones and the kernel or the program lacks (nft_set_ipv4_addr, the
	// forwarding switch), each with what it is for.
	RoutedMissing []string `json:"routed_missing,omitempty"`
	// RulesMissing names the parts that the rules between the machines of routed peers need beyond that and the kernel or the program lacks
	// (nft_peer_rules, nf_conntrack_netlink), each with what it is for.
	RulesMissing []string `json:"rules_missing,omitempty"`
}

// The names of the parts the transparent way out needs of the kernel.
const (
	FeatConntrack = "nf_conntrack"
	FeatNAT       = "nft_nat"
	FeatRedirect  = "nft_redir"
	FeatConcat    = "nft_concat_sets"
)

// Controller is what the daemon asks of the host's firewall.
type Controller interface {
	// Add makes the bridge one that nothing reaches the host or the host's routes through. It is idempotent, and it returns
	// once the rule is in force: it is called before the network is made.
	Add(ctx context.Context, bridge string) error
	// Remove takes a bridge out, after its network is gone. Idempotent.
	Remove(ctx context.Context, bridge string) error
	// Verify says whether the bridge is isolated now (nil), or why not, and for a bridge that has a transparent way out
	// whether that is in force too. It is called before a machine with a card on the bridge is started.
	Verify(ctx context.Context, bridge string) error
	// Transparent sets the transparent way out of an added bridge (replacing what it had), or takes it away with nil.
	Transparent(ctx context.Context, bridge string, t *Transparent) error
	// Features says whether the kernel can do the transparent way out and filtered peers, and what it lacks.
	Features(ctx context.Context) (Features, error)
	// Ports sets the cards of a bridge whose ports are held to their own MAC and address (filtered peers), replacing the list the bridge had;
	// none takes them away. The bridge must have been added. It returns once the chains of the ports whose interfaces exist are in force;
	// the others get theirs when the interface is made. Idempotent.
	Ports(ctx context.Context, bridge string, ports []Port) error
	// Routed makes the machines of a bridge reach each other through the host and not by the bridge (the bridge's forwarding switch on, the rules of
	// what may go between them in the table), replacing what it had; nil takes it away (the switch off again, no rule). The bridge must have been
	// added, and its interface must exist. It returns once it is in force. Idempotent.
	Routed(ctx context.Context, bridge string, r *Routed) error
	// Stats reads the counters of the rules of a routed bridge (one for each rule that has an id, and what was dropped at the end of them).
	Stats(ctx context.Context, bridge string) (*Stats, error)
	// Denied lists what a routed bridge denied lately: the tuples of sender, receiver, protocol and port that the end of its rules, or a deny rule, dropped
	// (at most what the lists keep, and no more often than their limit lists: the counters of Stats are the exact ones). A bridge that has nothing
	// to list says so with an empty answer.
	Denied(ctx context.Context, bridge string) (*Denied, error)
	// VerifyPort waits a little for the port (the host's end of a machine's card, which exists a few milliseconds after the machine starts)
	// and says whether its chain is in force (nil), or why not. It is called after a machine with a filtered card is started; a machine
	// for which it fails is stopped.
	VerifyPort(ctx context.Context, bridge, port string) error
}

// Script renders the nft script that installs the table for bridges, replacing the one that is there (in one transaction,
// so that there is no moment without it). An empty list is a table that drops nothing. tr gives the bridges that have a
// transparent way out; the nat chain and the set of cards exist only when there is one, so that a kernel without nat can
// still isolate.
func Script(bridges []string, tr map[string]Transparent) string {
	return ScriptRouted(bridges, tr, nil)
}

// ScriptRouted is Script for a table whose bridges may also have routed peers (routed.go): rt gives, for the bridges that have them, what the
// machines of the bridge may do to each other. Of those, the forward chain lets through what the plan says and drops the rest that goes from
// the bridge to itself; for the others it is as it was.
func ScriptRouted(bridges []string, tr map[string]Transparent, rt map[string]RoutedPlan) string {
	b := append([]string(nil), bridges...)
	sort.Strings(b)
	var tb []string // the bridges that have one, in order
	for _, n := range b {
		if _, ok := tr[n]; ok {
			tb = append(tb, n)
		}
	}
	var s strings.Builder
	fmt.Fprintf(&s, "add table inet %[1]s\ndelete table inet %[1]s\ntable inet %[1]s {\n\tset bridges {\n\t\ttype ifname\n", Table)
	if len(b) > 0 {
		quoted := make([]string, len(b))
		for i, n := range b {
			quoted[i] = `"` + n + `"`
		}
		fmt.Fprintf(&s, "\t\telements = { %s }\n", strings.Join(quoted, ", "))
	}
	s.WriteString("\t}\n")
	for _, n := range b {
		if p, ok := rt[n]; ok {
			s.WriteString(p.setLines(n))
			s.WriteString(p.deniedSets(n))
		}
	}
	if len(tb) > 0 {
		s.WriteString("\tset cards {\n\t\ttype ether_addr . ipv4_addr\n")
		var el []string
		for _, n := range tb {
			for _, c := range tr[n].Cards {
				el = append(el, c.MAC+" . "+c.Address)
			}
		}
		if len(el) > 0 {
			fmt.Fprintf(&s, "\t\telements = { %s }\n", strings.Join(el, ", "))
		}
		s.WriteString("\t}\n")
		// The machines' TCP goes to the daemon, and so does their DNS (any server they ask). What is for the bridge's own
		// subnet is left alone: with br_netfilter the frames between two machines pass this hook too, and a connection to a
		// peer must stay one. The one address of the subnet that is not a peer's is the gateway, and only its DNS is taken.
		s.WriteString("\tchain prerouting {\n\t\ttype nat hook prerouting priority -100; policy accept;\n")
		for _, n := range tb {
			t := tr[n]
			sub := t.Subnet()
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr %s udp dport 53 counter redirect to :%d\n", n, t.Gateway, t.DNSPort)
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr %s tcp dport 53 counter redirect to :%d\n", n, t.Gateway, t.DNSPort)
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr != %s udp dport 53 counter redirect to :%d\n", n, sub, t.DNSPort)
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr != %s tcp dport 53 counter redirect to :%d\n", n, sub, t.DNSPort)
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr != %s meta l4proto tcp counter redirect to :%d\n", n, sub, t.Port)
		}
		s.WriteString("\t}\n")
	}
	s.WriteString("\tchain input {\n\t\ttype filter hook input priority -100; policy accept;\n")
	for _, n := range tb {
		t := tr[n]
		// Only the two ports of the daemon at the gateway, and only from a card that is a machine's.
		for _, r := range []struct {
			proto string
			port  int
		}{{"tcp", t.Port}, {"tcp", t.DNSPort}, {"udp", t.DNSPort}} {
			fmt.Fprintf(&s, "\t\tiifname \"%s\" ip daddr %s ether saddr . ip saddr @cards %s dport %d counter accept\n", n, t.Gateway, r.proto, r.port)
		}
	}
	s.WriteString("\t\tiifname @bridges counter drop\n\t}\n")
	// With br_netfilter loaded (Docker and others load it, and the bridges of Incus are then filtered too) the frames
	// between two machines on one bridge pass the forward hook with the bridge as both the input and the output interface.
	// Those are not the host's business and stay. What leaves the bridge for another interface, or comes in from one, is
	// the host routing, and is dropped. One pair of rules per bridge, with the name written out.
	s.WriteString("\tchain forward {\n\t\ttype filter hook forward priority -100; policy accept;\n")
	for _, n := range b {
		fmt.Fprintf(&s, "\t\tiifname \"%[1]s\" oifname != \"%[1]s\" counter drop\n\t\toifname \"%[1]s\" iifname != \"%[1]s\" counter drop\n", n)
	}
	// A bridge with routed peers: the machines' packets to each other come in at the bridge and go out by it, once the host has routed them
	// (the ports are isolated, so no frame goes between them by the bridge). What the plan lets through is let through, the rest is dropped.
	for _, n := range b {
		if p, ok := rt[n]; ok {
			for _, r := range p.rules(n) {
				fmt.Fprintf(&s, "\t\t%s\n", r.text)
			}
		}
	}
	s.WriteString("\t}\n")
	for _, n := range b {
		if p, ok := rt[n]; ok {
			s.WriteString(p.denyChainText(n))
		}
	}
	// What the host sends out through a bridge is the answer to a machine that was let in (the daemon's accepted
	// connections, its DNS answers, an error for a refused one); nothing starts there.
	s.WriteString("\tchain output {\n\t\ttype filter hook output priority -100; policy accept;\n")
	for _, n := range tb {
		fmt.Fprintf(&s, "\t\toifname \"%s\" ct state established,related counter accept\n", n)
	}
	s.WriteString("\t\toifname @bridges counter drop\n\t}\n")
	s.WriteString("}\n")
	return s.String()
}

// FeatureProbes are scripts that nft checks against the kernel without applying (nft -c), one for each part the transparent way
// out needs, in the order they depend on each other. A kernel that refuses one lacks the part it is named for.
var FeatureProbes = []struct {
	Name, Why, Script string
}{
	{FeatConntrack, "connection tracking, to tell the answers the host sends from what it starts",
		"table inet wei_isolate_probe {\n\tchain c {\n\t\ttype filter hook output priority 0; policy accept;\n\t\tct state established,related accept\n\t}\n}\n"},
	{FeatNAT, "nat chains in the inet family (kernel 5.2 or later), for the redirect",
		"table inet wei_isolate_probe {\n\tchain n {\n\t\ttype nat hook prerouting priority -100; policy accept;\n\t}\n}\n"},
	{FeatRedirect, "the redirect to a local port",
		"table inet wei_isolate_probe {\n\tchain n {\n\t\ttype nat hook prerouting priority -100; policy accept;\n\t\tmeta l4proto tcp redirect to :3129\n\t}\n}\n"},
	{FeatConcat, "sets of pairs (MAC and address), for the source of a machine's packets",
		"table inet wei_isolate_probe {\n\tset s {\n\t\ttype ether_addr . ipv4_addr\n\t}\n\tchain c {\n\t\ttype filter hook input priority 0; policy accept;\n\t\tether saddr . ip saddr @s accept\n\t}\n}\n"},
}

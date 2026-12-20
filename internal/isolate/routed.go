package isolate

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Routed peers (.agents/docs/design/peers-isolation.md, option B; the rules between them: .agents/docs/design/peer-rules.md). The ports of the
// machines of a bridge are isolated from each other (the kernel's per-port `isolated` flag, which Incus sets for the card key
// security.port_isolation), so a frame from one machine is never delivered to another: not unicast, not broadcast, not unknown-unicast
// flooding. A machine reaches a peer through the host, which routes between them (the packet comes in at the bridge and goes out by it), and
// the host's firewall decides on each such packet: this file is that decision, in the `forward` chain of the table wei_isolate, and the one
// switch the host needs for it, the bridge's own forwarding.
//
// By default every machine reaches every port of every other machine (what a shared segment gave, so that nothing changes for the person).
// A bridge may also be restricted (Routed.Only: only what an allow rule says passes) and have rules: "this machine to that machine, this
// protocol and these ports", allow or deny, by the name of the machine's port (not by an address: the helper turns a name into the address
// of the port it holds in the same step in which it makes the table, so that a rule never follows an address to another machine).

// Feature probes of routed peers, checked like FeatureProbes (nft -c), and the ones that are not nft's.
const (
	FeatForwardSets = "nft_set_ipv4_addr"
	FeatPeerRules   = "nft_peer_rules"
	FeatSysctl      = "ipv4_forwarding_sysctl"
	FeatConntrackNL = "nf_conntrack_netlink"
)

// RoutedProbes are the parts of the nftables of the kernel that routed peers need, in the order they depend on each other. What routed peers
// need beyond them: what filtered peers need (PortProbes), the program's right to write the bridge's forwarding switch (Forwarding.Writable),
// and, of Incus, the API extension instance_nic_bridged_port_isolation (the daemon asks). The rules between peers need the last probe and a
// way to cut tracked connections (Conntrack.Available); they are asked for in RulesMissing.
var RoutedProbes = []struct {
	Name, Why, Script string
}{
	{FeatForwardSets, "sets of IPv4 addresses in the forward chain, for which machine may reach which",
		"table inet wei_isolate_probe {\n\tset s {\n\t\ttype ipv4_addr\n\t}\n\tchain c {\n\t\ttype filter hook forward priority 0; policy accept;\n\t\tiifname \"lo\" oifname \"lo\" ip saddr @s ip daddr @s counter accept\n\t\tiifname \"lo\" oifname \"lo\" ct state established,related counter accept\n\t\tiifname \"lo\" oifname \"lo\" ip saddr 10.99.0.2 ip daddr 10.99.0.3 tcp dport 80 counter accept\n\t}\n}\n"},
}

// RulesProbes are the parts of nftables that the rules between peers need beyond RoutedProbes: a list of ports with ranges, the echo request of
// ICMP and a comment on a rule (the counters of a rule are read back by the id in it), and what the list of what was denied is made of: sets that
// fill themselves (`update`, with a timeout, a size and a counter for each element, keyed by a concatenation), a rate limit, a chain that the
// rules jump to, and the reset of a TCP connection.
var RulesProbes = []struct {
	Name, Why, Script string
}{
	{FeatPeerRules, "rules with a list of ports, the echo request of ICMP and a comment, sets that fill themselves and the reset of a TCP connection, for the rules between machines",
		"table inet wei_isolate_probe {\n" + deniedSetLines("lo") +
			"\tchain d {\n" + denyChainLines("lo", "\t\t") + "\t}\n" +
			"\tchain c {\n\t\ttype filter hook forward priority 0; policy accept;\n\t\tiifname \"lo\" oifname \"lo\" ip saddr 10.99.0.2 ip daddr 10.99.0.3 tcp dport { 80, 6000-6010 } counter drop comment \"pr_00000000\"\n\t\tiifname \"lo\" oifname \"lo\" meta l4proto icmp icmp type echo-request counter accept comment \"pr_00000001\"\n\t\tiifname \"lo\" oifname \"lo\" counter jump d\n\t}\n}\n"},
}

// MaxPeerRules is how many rules one bridge's list holds (each is one rule of the firewall).
const MaxPeerRules = 1024

// MaxPortRanges is how many ports and ranges of ports one rule names.
const MaxPortRanges = 16

// The actions of a rule.
const (
	ActionAllow = "allow"
	ActionDeny  = "deny"
)

// AnyMachine is the name of "every machine of the bridge" in a rule.
const AnyMachine = "*"

var ruleID = regexp.MustCompile(`^pr_[0-9a-f]{8}$`)

// ValidRuleID reports whether id has the shape of the id of a rule ("pr_" and eight hexadecimal digits), which is also its comment in the firewall.
func ValidRuleID(id string) bool { return ruleID.MatchString(id) }

// PortRange is the ports From to To, both included; To 0 is the one port From.
type PortRange struct {
	From int `json:"from"`
	To   int `json:"to,omitempty"`
}

func (r PortRange) hi() int {
	if r.To == 0 {
		return r.From
	}
	return r.To
}

// PeerRule says that the machine of the port From may (allow) or may not (deny) open connections to the machine of the port To: any protocol and
// port, or one protocol, or some ports of tcp or udp. A connection is judged when it is made: what answers it is let through with it.
type PeerRule struct {
	// ID is "pr_" and eight hexadecimal digits. It is written as the comment of the rule in the firewall, so that the counters of the rule can
	// be read back by it.
	ID string `json:"id"`
	// Action is allow or deny.
	Action string `json:"action"`
	// From and To are the names of the ports of two machines of the bridge (ValidPort), or "*" for every machine. The helper turns a name into the
	// address of the port it holds; a name of a port it does not hold makes no rule.
	From string `json:"from"`
	To   string `json:"to"`
	// Proto is tcp, udp or icmp (the echo request: the answers and the errors of a connection pass with it); empty is any protocol.
	Proto string `json:"proto,omitempty"`
	// Ports are the ports of tcp or udp (at most MaxPortRanges); none is every port.
	Ports []PortRange `json:"ports,omitempty"`
}

// Routed is the routed peers of one bridge: the bridge's machines reach each other through the host, and the host's firewall lets through
// what this says.
type Routed struct {
	// Only, when set, lets through only what an allow rule says (and the answers to it); no rule is then nothing at all. When it is not, every
	// machine of the bridge reaches every other, every port, except what a deny rule says: the default, and what the segment did before.
	Only bool `json:"only,omitempty"`
	// Rules are the rules of the bridge. In the firewall the deny rules come first, then the allow rules, each group in the order sent.
	Rules []PeerRule `json:"rules,omitempty"`
}

var peerProtos = []string{"", "tcp", "udp", "icmp"}

// Validate checks what the daemon sent: every value ends up in a rule.
func (r Routed) Validate() error {
	if len(r.Rules) > MaxPeerRules {
		return fmt.Errorf("more than %d rules", MaxPeerRules)
	}
	seen := map[string]bool{}
	for i, p := range r.Rules {
		switch {
		case !ValidRuleID(p.ID):
			return fmt.Errorf("rules/%d/id: %q is not \"pr_\" and eight hexadecimal digits", i, p.ID)
		case seen[p.ID]:
			return fmt.Errorf("rules/%d/id: %s is the id of another rule", i, p.ID)
		case p.Action != ActionAllow && p.Action != ActionDeny:
			return fmt.Errorf("rules/%d/action: %q is not allow or deny", i, p.Action)
		case p.From != AnyMachine && !ValidPort(p.From):
			return fmt.Errorf("rules/%d/from: %q is not the name of a machine's port or *", i, p.From)
		case p.To != AnyMachine && !ValidPort(p.To):
			return fmt.Errorf("rules/%d/to: %q is not the name of a machine's port or *", i, p.To)
		case p.From == p.To && p.From != AnyMachine:
			return fmt.Errorf("rules/%d: from and to are the same machine", i)
		case !slices.Contains(peerProtos, p.Proto):
			return fmt.Errorf("rules/%d/proto: %q is not tcp, udp or icmp", i, p.Proto)
		case len(p.Ports) > 0 && p.Proto != "tcp" && p.Proto != "udp":
			return fmt.Errorf("rules/%d/ports: ports need proto tcp or udp", i)
		case len(p.Ports) > MaxPortRanges:
			return fmt.Errorf("rules/%d/ports: more than %d ports", i, MaxPortRanges)
		}
		seen[p.ID] = true
		for j, pr := range p.Ports {
			if pr.From < 1 || pr.From > 65535 || pr.To < 0 || pr.To > 65535 || (pr.To != 0 && pr.To < pr.From) {
				return fmt.Errorf("rules/%d/ports/%d: %d-%d is not a port or a range of ports (1 to 65535)", i, j, pr.From, pr.To)
			}
		}
	}
	return nil
}

// Closed says whether the bridge has something to fail closed to: a restricted bridge, or one with a deny rule. Its forwarding is turned off while its
// table is not what it should be, so that the host never routes between its machines with no rule in force; an open bridge with no deny rule
// has nothing to fail open to.
func (r Routed) Closed() bool {
	if r.Only {
		return true
	}
	for _, p := range r.Rules {
		if p.Action == ActionDeny {
			return true
		}
	}
	return false
}

// canonicalPorts turns a list of ports into the sorted, merged ranges that stand for it (80, 81 and 82-90 are 80-90, as nft lists them).
func canonicalPorts(ports []PortRange) [][2]int {
	rs := make([][2]int, 0, len(ports))
	for _, p := range ports {
		rs = append(rs, [2]int{p.From, p.hi()})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })
	var out [][2]int
	for _, r := range rs {
		if n := len(out); n > 0 && r[0] <= out[n-1][1]+1 {
			if r[1] > out[n-1][1] {
				out[n-1][1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// portsText is the canonical text of a list of ports ("80-90,5432"): what a rule compares by, whatever way nft lists it.
func portsText(rs [][2]int) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		if r[0] == r[1] {
			parts[i] = fmt.Sprint(r[0])
		} else {
			parts[i] = fmt.Sprintf("%d-%d", r[0], r[1])
		}
	}
	return strings.Join(parts, ",")
}

// portsScript is the ports as the script writes them: one port or one range as it is, several in braces.
func portsScript(rs [][2]int) string {
	if len(rs) == 1 {
		return portsText(rs)
	}
	return "{ " + strings.ReplaceAll(portsText(rs), ",", ", ") + " }"
}

// resolved is a rule whose names are turned into addresses of the ports the bridge holds: "" is any address (a "*"). A rule that names a port
// the bridge does not hold is not resolved, and makes no rule.
type resolved struct {
	rule         PeerRule
	saddr, daddr string
	ports        [][2]int
}

// RoutedPlan is what the table is made of for one routed bridge: the setting, the addresses of the machines that have a port on it, and the rules
// as they are turned into addresses of those ports.
type RoutedPlan struct {
	Routed
	// Addresses are the machines' addresses (the ports'), in order and once.
	Addresses []string
	// peer are the rules that make a rule of the firewall, in the order they are written: the deny rules, then (for a restricted bridge) the allow
	// rules. A rule that names a port the bridge does not hold, and an allow rule of a bridge that is not restricted, are not among them.
	peer []resolved
}

func (p RoutedPlan) set(bridge string) string { return "peers_" + bridge }

// routedRule is a rule of the forward chain for a routed bridge, written once and read twice (the script and the check), like portRule.
type routedRule struct {
	text   string
	tests  []string
	action string
	// id is the comment of the rule (empty for the rules that are not a person's).
	id string
}

// ruleOf is the rule of the firewall for a rule of the plan.
func (rr resolved) ruleOf(bridge string) routedRule {
	iif, oif := fmt.Sprintf("meta iifname == %s", bridge), fmt.Sprintf("meta oifname == %s", bridge)
	text, tests := fmt.Sprintf("iifname %q oifname %q", bridge, bridge), []string{iif, oif}
	if rr.saddr != "" {
		text += " ip saddr " + rr.saddr
		tests = append(tests, "ip saddr == "+rr.saddr)
	}
	if rr.daddr != "" {
		text += " ip daddr " + rr.daddr
		tests = append(tests, "ip daddr == "+rr.daddr)
	}
	switch p := rr.rule.Proto; {
	case p == "icmp":
		// nft lists this without the protocol (icmp type implies it).
		text += " meta l4proto icmp icmp type echo-request"
		tests = append(tests, "icmp type == echo-request")
	case p != "" && len(rr.ports) > 0:
		text += fmt.Sprintf(" %s dport %s", p, portsScript(rr.ports))
		tests = append(tests, fmt.Sprintf("%s dport == %s", p, portsText(rr.ports)))
	case p != "":
		text += " meta l4proto " + p
		tests = append(tests, "meta l4proto == "+p)
	}
	verb := "accept"
	if rr.rule.Action == ActionDeny {
		// A denied connection goes to the chain of the bridge that lists it, resets a TCP one and drops (denyChain): the rule's own counter counts it
		// first, so that what a rule denied is read back by its id.
		verb = "jump " + denyChain(bridge)
	}
	action := verb
	if strings.HasPrefix(verb, "jump ") {
		action = "jump:" + denyChain(bridge)
	}
	return routedRule{text: fmt.Sprintf("%s counter %s comment %q", text, verb, rr.rule.ID), tests: tests, action: action, id: rr.rule.ID}
}

// denyChain, deniedSet and deniedSetNP are the names of what a bridge that is restricted or has a deny rule has for what it denies: the chain that
// lists, resets and drops, and the two sets that it lists in (by the address, the protocol and the port; and for the protocols that have no port).
func denyChain(bridge string) string   { return "deny_" + bridge }
func deniedSet(bridge string) string   { return "denied_" + bridge }
func deniedSetNP(bridge string) string { return "denied_np_" + bridge }

// What the list of what was denied keeps and how fast it is filled: a tuple is listed for DeniedTimeout seconds after it was last seen, at most
// deniedSize of them (deniedSizeNP for the protocols without a port), and a scan fills it at the rate of a limit, not of its packets. A TCP connection
// that is denied is reset, at most rejectRate a second for the bridge: what is over the limit is dropped.
const (
	DeniedTimeout = 600
	deniedSize    = 1024
	deniedSizeNP  = 256
	listRate      = "200/second burst 400 packets"
	listRateNP    = "50/second burst 100 packets"
	rejectRate    = "20/second burst 40 packets"
)

// deniedSetLines are the two sets that list what a bridge denied.
func deniedSetLines(bridge string) string {
	return fmt.Sprintf("\tset %s {\n\t\ttype ipv4_addr . ipv4_addr . inet_proto . inet_service\n\t\tflags dynamic,timeout\n\t\tsize %d\n\t\ttimeout %dm\n\t\tcounter\n\t}\n", deniedSet(bridge), deniedSize, DeniedTimeout/60) +
		fmt.Sprintf("\tset %s {\n\t\ttype ipv4_addr . ipv4_addr . inet_proto\n\t\tflags dynamic,timeout\n\t\tsize %d\n\t\ttimeout %dm\n\t\tcounter\n\t}\n", deniedSetNP(bridge), deniedSizeNP, DeniedTimeout/60)
}

// denyRules are the rules of the chain that a denied packet goes to: it is listed (new connections only, and no faster than the limits, so that a scan
// costs a bounded amount: a limit that is over makes the rule not match, and the packet goes on to the next rule), a TCP connection is reset (the client
// is told at once, no faster than the limit; the reset of a packet that is forwarded does not pass the table's output chain, which would drop it) and
// every other packet is dropped. The drop is what makes a full list, a limit that is over and a protocol with no reset safe: nothing in this chain
// accepts, and nothing returns from it.
func denyRules(bridge string) []routedRule {
	tm := fmt.Sprintf("timeout %dm", DeniedTimeout/60)
	return []routedRule{
		{text: fmt.Sprintf("ct state new meta l4proto { tcp, udp } limit rate %s update @%s { ip saddr . ip daddr . meta l4proto . th dport %s }", listRate, deniedSet(bridge), tm),
			tests: []string{"ct state in new", "meta l4proto == {tcp,udp}", "limit 200/second burst 400", "update @" + deniedSet(bridge) + " concat(ip saddr,ip daddr,meta l4proto,th dport) timeout 600"}},
		{text: fmt.Sprintf("ct state new meta l4proto != { tcp, udp } limit rate %s update @%s { ip saddr . ip daddr . meta l4proto %s }", listRateNP, deniedSetNP(bridge), tm),
			tests: []string{"ct state in new", "meta l4proto != {tcp,udp}", "limit 50/second burst 100", "update @" + deniedSetNP(bridge) + " concat(ip saddr,ip daddr,meta l4proto) timeout 600"}},
		{text: fmt.Sprintf("meta l4proto tcp limit rate %s counter reject with tcp reset", rejectRate), tests: []string{"meta l4proto == tcp", "limit 20/second burst 40"}, action: "reject"},
		{text: "counter drop", action: "drop"},
	}
}

// denyChainLines is the chain of a bridge that denies, as the script writes it (every line starts with indent).
func denyChainLines(bridge, indent string) string {
	var s strings.Builder
	for _, r := range denyRules(bridge) {
		s.WriteString(indent + r.text + "\n")
	}
	return s.String()
}

// rules are the rules of the forward chain for the bridge, after the two that drop what the host routes in from or out to another interface:
// what is let through between the bridge's machines, and then the drop of everything else that goes from the bridge to itself, which is a
// machine reaching a peer through the host (with the ports isolated nothing else passes the host's forward hook with the bridge as both ends).
//
// A bridge with no restriction and no deny rule has the one rule of the default (every machine of the set to every machine of the set). With a
// restriction or a deny rule, the answers to what was let through go first (a rule judges a connection when it is made, not its packets), then
// what is not valid, then the deny rules, then the allow rules (a restricted bridge) or the default (an open one with a deny rule).
func (p RoutedPlan) rules(bridge string) []routedRule {
	iif, oif := fmt.Sprintf("meta iifname == %s", bridge), fmt.Sprintf("meta oifname == %s", bridge)
	head := fmt.Sprintf("iifname %q oifname %q ", bridge, bridge)
	var out []routedRule
	if p.Only || len(p.peer) > 0 {
		out = append(out, routedRule{text: head + "ct state established,related counter accept", tests: []string{iif, oif, "ct state in established,related"}, action: "accept"})
	}
	if p.Only {
		out = append(out, routedRule{text: head + "ct state invalid counter drop", tests: []string{iif, oif, "ct state in invalid"}, action: "drop"})
	}
	for _, rr := range p.peer {
		out = append(out, rr.ruleOf(bridge))
	}
	if !p.Only {
		set := p.set(bridge)
		out = append(out, routedRule{text: head + "ip saddr @" + set + " ip daddr @" + set + " counter accept",
			tests: []string{iif, oif, "ip saddr == @" + set, "ip daddr == @" + set}, action: "accept"})
	} else {
		// What no rule let through goes to the chain that lists it, resets a TCP connection and drops. The drop that follows is the one that was always
		// there: it holds if the chain were ever to return.
		out = append(out, routedRule{text: head + "counter jump " + denyChain(bridge), tests: []string{iif, oif}, action: "jump:" + denyChain(bridge)})
	}
	return append(out, routedRule{text: head + "counter drop", tests: []string{iif, oif}, action: "drop"})
}

// deniedSets are the sets of a closed bridge, as the script writes them in the table's body (the chain is written beside the others).
func (p RoutedPlan) deniedSets(bridge string) string {
	if !p.Closed() {
		return ""
	}
	return deniedSetLines(bridge)
}

func (p RoutedPlan) denyChainText(bridge string) string {
	if !p.Closed() {
		return ""
	}
	return "\tchain " + denyChain(bridge) + " {\n" + denyChainLines(bridge, "\t\t") + "\t}\n"
}

// setLines is the set of the machines' addresses that the rule of the default uses (nothing for a restricted bridge).
func (p RoutedPlan) setLines(bridge string) string {
	if p.Only {
		return ""
	}
	var s strings.Builder
	fmt.Fprintf(&s, "\tset %s {\n\t\ttype ipv4_addr\n", p.set(bridge))
	if len(p.Addresses) > 0 {
		fmt.Fprintf(&s, "\t\telements = { %s }\n", strings.Join(p.Addresses, ", "))
	}
	s.WriteString("\t}\n")
	return s.String()
}

// planOf makes the plan of a routed bridge from its setting and the ports the bridge holds: the names in the rules are turned into the addresses
// of those ports, here, in the one step that makes the table.
func planOf(r Routed, ports []Port) RoutedPlan {
	p := RoutedPlan{Routed: r}
	byName := map[string]string{}
	for _, port := range ports {
		p.Addresses = append(p.Addresses, port.Address)
		byName[port.Name] = port.Address
	}
	sort.Slice(p.Addresses, func(i, j int) bool { return addrLess(p.Addresses[i], p.Addresses[j]) })
	p.Addresses = slices.Compact(p.Addresses)
	p.Rules = slices.Clone(r.Rules)
	addr := func(name string) (string, bool) {
		if name == AnyMachine {
			return "", true
		}
		a, ok := byName[name]
		return a, ok
	}
	for _, action := range []string{ActionDeny, ActionAllow} {
		if action == ActionAllow && !r.Only {
			break // an allow rule of a bridge that is not restricted allows what is allowed: no rule
		}
		for _, rule := range r.Rules {
			if rule.Action != action {
				continue
			}
			s, ok1 := addr(rule.From)
			d, ok2 := addr(rule.To)
			if !ok1 || !ok2 {
				continue
			}
			p.peer = append(p.peer, resolved{rule: rule, saddr: s, daddr: d, ports: canonicalPorts(rule.Ports)})
		}
	}
	return p
}

func addrLess(a, b string) bool {
	x, _ := netip.ParseAddr(a)
	y, _ := netip.ParseAddr(b)
	return x.Less(y)
}

// equal says whether two plans make the same table: the same setting and addresses, and the same rules once turned into addresses.
func (p RoutedPlan) equal(q RoutedPlan) bool {
	if p.Only != q.Only || !slices.Equal(p.Addresses, q.Addresses) || len(p.peer) != len(q.peer) {
		return false
	}
	for i := range p.peer {
		if p.peer[i].ruleOf("x").text != q.peer[i].ruleOf("x").text {
			return false
		}
	}
	return true
}

// PlanOf makes the plan of a routed bridge from its setting and the ports the bridge holds (for tests and tools that write the script).
func PlanOf(r Routed, ports []Port) RoutedPlan { return planOf(r, ports) }

// Flow is a tracked connection as the rules judge it: the packet that made it, as it came from the machine that opened it.
type Flow struct {
	Src, Dst netip.Addr
	// Proto is the number of the protocol (6 tcp, 17 udp, 1 icmp).
	Proto uint8
	// DstPort is the destination port of a tcp or udp flow, ICMPType the type of an icmp one.
	DstPort  uint16
	ICMPType uint8
}

const (
	protoICMP   = 1
	protoTCP    = 6
	protoUDP    = 17
	icmpEchoReq = 8
)

// Allows says whether the plan would let a new connection like f through: the same decision as the forward chain's for the first packet of
// it (a deny rule that matches, then an allow rule that matches, then the default of the setting).
func (p RoutedPlan) Allows(f Flow) bool {
	for _, rr := range p.peer {
		if rr.matches(f) {
			return rr.rule.Action == ActionAllow
		}
	}
	if p.Only {
		return false
	}
	// The default is the set: both ends are machines that have a port.
	return slices.Contains(p.Addresses, f.Src.String()) && slices.Contains(p.Addresses, f.Dst.String())
}

func (rr resolved) matches(f Flow) bool {
	if rr.saddr != "" && rr.saddr != f.Src.String() || rr.daddr != "" && rr.daddr != f.Dst.String() {
		return false
	}
	switch rr.rule.Proto {
	case "":
		return true
	case "icmp":
		return f.Proto == protoICMP && f.ICMPType == icmpEchoReq
	case "tcp", "udp":
		if (rr.rule.Proto == "tcp") != (f.Proto == protoTCP) || f.Proto != protoTCP && f.Proto != protoUDP {
			return false
		}
		if len(rr.ports) == 0 {
			return true
		}
		for _, r := range rr.ports {
			if int(f.DstPort) >= r[0] && int(f.DstPort) <= r[1] {
				return true
			}
		}
	}
	return false
}

// RuleIDs lists the ids of the rules of the plan that make a rule of the firewall, in the order the firewall has them.
func (p RoutedPlan) RuleIDs() []string {
	var ids []string
	for _, rr := range p.peer {
		ids = append(ids, rr.rule.ID)
	}
	return ids
}

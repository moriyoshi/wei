package isolate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type nftChain struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Hook string `json:"hook"`
	Prio int    `json:"prio"`
}

type nftRule struct {
	Chain   string                       `json:"chain"`
	Comment string                       `json:"comment"`
	Expr    []map[string]json.RawMessage `json:"expr"`
}

// flat is a rule as the checks see it: what it tests, in order, each as "<what> <op> <value>", and what it does ("drop",
// "accept", "redirect:3129"). Counters are not part of it.
type flat struct {
	tests  []string
	action string
	// comment is the comment of the rule (the id of a peer rule), and packets and bytes its counter.
	comment        string
	packets, bytes uint64
}

// operand renders the left or the right side of a match in nft's JSON.
func operand(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			parts := make([]string, len(list))
			for i, e := range list {
				parts[i] = operand(e)
			}
			return strings.Join(parts, ",")
		}
		return "?"
	}
	if m, ok := obj["meta"]; ok {
		var k struct{ Key string }
		_ = json.Unmarshal(m, &k)
		return "meta " + k.Key
	}
	if p, ok := obj["payload"]; ok {
		var k struct{ Protocol, Field string }
		_ = json.Unmarshal(p, &k)
		return k.Protocol + " " + k.Field
	}
	if c, ok := obj["ct"]; ok {
		var k struct{ Key string }
		_ = json.Unmarshal(c, &k)
		return "ct " + k.Key
	}
	if c, ok := obj["concat"]; ok {
		var list []json.RawMessage
		_ = json.Unmarshal(c, &list)
		parts := make([]string, len(list))
		for i, e := range list {
			parts[i] = operand(e)
		}
		return "concat(" + strings.Join(parts, ",") + ")"
	}
	if set, ok := obj["set"]; ok {
		var list []json.RawMessage
		_ = json.Unmarshal(set, &list)
		parts := make([]string, len(list))
		for i, e := range list {
			parts[i] = operand(e)
		}
		sort.Strings(parts) // nft lists a set in its own order, not the script's
		return "{" + strings.Join(parts, ",") + "}"
	}
	if and, ok := obj["&"]; ok {
		var list []json.RawMessage
		_ = json.Unmarshal(and, &list)
		if len(list) == 2 {
			return "(" + operand(list[0]) + " & " + operand(list[1]) + ")"
		}
	}
	if rg, ok := obj["range"]; ok {
		var ends []int
		_ = json.Unmarshal(rg, &ends)
		if len(ends) == 2 {
			return fmt.Sprintf("%d-%d", ends[0], ends[1])
		}
	}
	if p, ok := obj["prefix"]; ok {
		var k struct {
			Addr string
			Len  int
		}
		_ = json.Unmarshal(p, &k)
		return k.Addr + "/" + strconv.Itoa(k.Len)
	}
	return "?"
}

func (r nftRule) flatten() flat {
	f := flat{comment: r.Comment}
	for _, e := range r.Expr {
		if raw, ok := e["counter"]; ok {
			var c struct{ Packets, Bytes uint64 }
			_ = json.Unmarshal(raw, &c)
			f.packets, f.bytes = c.Packets, c.Bytes
		}
		if raw, ok := e["match"]; ok {
			var m struct {
				Op          string          `json:"op"`
				Left, Right json.RawMessage `json:"-"`
			}
			var parts map[string]json.RawMessage
			if json.Unmarshal(raw, &parts) != nil {
				continue
			}
			_ = json.Unmarshal(parts["op"], &m.Op)
			left, right := operand(parts["left"]), operand(parts["right"])
			if strings.HasSuffix(left, " dport") {
				// nft joins and merges the ports of a list as it likes (80, 81 and 82-90 are listed as 80-90): compared as the ranges they are
				right = portsOperand(parts["right"])
			}
			f.tests = append(f.tests, left+" "+m.Op+" "+right)
		}
		if raw, ok := e["limit"]; ok {
			var l struct {
				Rate  json.Number `json:"rate"`
				Burst json.Number `json:"burst"`
				Per   string      `json:"per"`
				Inv   bool        `json:"inv"`
			}
			_ = json.Unmarshal(raw, &l)
			over := ""
			if l.Inv {
				over = "over "
			}
			f.tests = append(f.tests, fmt.Sprintf("limit %s%s/%s burst %s", over, l.Rate, l.Per, l.Burst))
		}
		if raw, ok := e["set"]; ok {
			// `update @set { key timeout t }`: the statement that lists a denied tuple in a set that fills itself
			var st struct {
				Op   string `json:"op"`
				Set  string `json:"set"`
				Elem struct {
					Elem struct {
						Val     json.RawMessage `json:"val"`
						Timeout json.Number     `json:"timeout"`
					} `json:"elem"`
				} `json:"elem"`
			}
			if json.Unmarshal(raw, &st) == nil {
				f.tests = append(f.tests, fmt.Sprintf("%s %s %s timeout %s", st.Op, st.Set, operand(st.Elem.Elem.Val), st.Elem.Elem.Timeout))
			}
		}
		if raw, ok := e["jump"]; ok {
			var j struct{ Target string }
			_ = json.Unmarshal(raw, &j)
			f.action = "jump:" + j.Target
		}
		if _, ok := e["reject"]; ok {
			f.action = "reject"
		}
		if _, ok := e["drop"]; ok {
			f.action = "drop"
		}
		if _, ok := e["accept"]; ok {
			f.action = "accept"
		}
		if raw, ok := e["redirect"]; ok {
			var rd struct {
				Port json.Number `json:"port"`
			}
			_ = json.Unmarshal(raw, &rd)
			f.action = "redirect:" + rd.Port.String()
		}
	}
	return f
}

func (f flat) is(action string, tests ...string) bool {
	return f.action == action && slices.Equal(f.tests, tests)
}

// Enforced reads the output of `nft -j list table inet wei_isolate` and says whether the table does what Script makes it do
// for bridge: the set holds the name, and the chains are where they must be (hooks input, forward and output, before the
// filter priority 0 of the firewall's own chains), with the drop rules for the bridge. For a bridge that has a transparent
// way out (tr is not nil) it also checks the redirects, the two ports that input accepts at the gateway, the cards, and the
// answers that output lets through. It is a check of the table's shape, not a test of traffic; the end-to-end scenarios
// isolate_hostile and egress_transparent_* are that.
func Enforced(listJSON []byte, bridge string, tr *Transparent) error {
	return EnforcedRouted(listJSON, bridge, tr, nil)
}

// EnforcedRouted is Enforced for a bridge that may have routed peers: for one that has (rp is not nil) it also checks that the set of the machines'
// addresses is what the plan says (when the plan uses one), and that the forward chain has the plan's rules, in order, ending in the drop of
// what goes from the bridge to itself and was not let through.
func EnforcedRouted(listJSON []byte, bridge string, tr *Transparent, rp *RoutedPlan) error {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(listJSON, &doc); err != nil {
		return fmt.Errorf("the firewall's answer is not what was expected: %w", err)
	}
	var (
		chains     []nftChain
		rules      []nftRule
		members    []string
		cards      []string
		hasSet     bool
		hasCard    bool
		hasTab     bool
		peerSet    = map[string][]string{}    // sets of IPv4 addresses, by name
		listSet    = map[string]listSetInfo{} // the sets that list what was denied, by name
		chainNames []string
	)
	for _, item := range doc.Nftables {
		for kind, raw := range item {
			switch kind {
			case "table":
				var t struct{ Family, Name string }
				if json.Unmarshal(raw, &t) == nil && t.Family == "inet" && t.Name == Table {
					hasTab = true
				}
			case "chain":
				var c nftChain
				if json.Unmarshal(raw, &c) == nil {
					chains = append(chains, c)
					chainNames = append(chainNames, c.Name)
				}
			case "set":
				var s struct {
					Name  string          `json:"name"`
					Type  json.RawMessage `json:"type"`
					Elem  []any           `json:"elem"`
					Size  int             `json:"size"`
					Flags []string        `json:"flags"`
				}
				if json.Unmarshal(raw, &s) != nil {
					continue
				}
				if strings.HasPrefix(s.Name, "denied_") {
					var ty []string
					_ = json.Unmarshal(s.Type, &ty)
					listSet[s.Name] = listSetInfo{typ: strings.Join(ty, " . "), size: s.Size, flags: slices.Sorted(slices.Values(s.Flags))}
					continue
				}
				if ty := ""; json.Unmarshal(s.Type, &ty) == nil && ty == "ipv4_addr" {
					peerSet[s.Name] = []string{}
					for _, e := range s.Elem {
						if str, ok := e.(string); ok {
							peerSet[s.Name] = append(peerSet[s.Name], str)
						}
					}
					continue
				}
				switch s.Name {
				case "bridges":
					var ty string
					if json.Unmarshal(s.Type, &ty) == nil && ty == "ifname" {
						hasSet = true
						for _, e := range s.Elem {
							if str, ok := e.(string); ok {
								members = append(members, str)
							}
						}
					}
				case "cards":
					var ty []string
					if json.Unmarshal(s.Type, &ty) == nil && slices.Equal(ty, []string{"ether_addr", "ipv4_addr"}) {
						hasCard = true
						for _, e := range s.Elem {
							if m, ok := e.(map[string]any); ok {
								if l, ok := m["concat"].([]any); ok && len(l) == 2 {
									cards = append(cards, fmt.Sprint(l[0])+" . "+fmt.Sprint(l[1]))
								}
							}
						}
					}
				}
			case "rule":
				var r nftRule
				if json.Unmarshal(raw, &r) == nil {
					rules = append(rules, r)
				}
			}
		}
	}
	switch {
	case !hasTab:
		return errors.New("the table " + Table + " is not in the firewall")
	case !hasSet:
		return errors.New("the table has no set of bridges")
	case !slices.Contains(members, bridge):
		return fmt.Errorf("%s is not in the set of isolated bridges", bridge)
	}
	// What each chain must do.
	chainOK := func(name, typ, hook string) bool {
		i := slices.IndexFunc(chains, func(c nftChain) bool { return c.Name == name })
		return i >= 0 && chains[i].Hook == hook && chains[i].Type == typ && chains[i].Prio < 0
	}
	for _, name := range []string{"input", "forward", "output"} {
		if !chainOK(name, "filter", name) {
			return fmt.Errorf("the chain %s is not a filter at the %s hook before the firewall's own", name, name)
		}
	}
	byChain := map[string][]flat{}
	for _, r := range rules {
		byChain[r.Chain] = append(byChain[r.Chain], r.flatten())
	}
	has := func(chain, action string, tests ...string) int {
		return slices.IndexFunc(byChain[chain], func(f flat) bool { return f.is(action, tests...) })
	}
	iif, oif := "meta iifname", "meta oifname"
	switch {
	case has("input", "drop", iif+" == @bridges") < 0:
		return errors.New("the chain input has no rule that drops by iifname of the set")
	case has("output", "drop", oif+" == @bridges") < 0:
		return errors.New("the chain output has no rule that drops by oifname of the set")
	case has("forward", "drop", iif+" == "+bridge, oif+" != "+bridge) < 0,
		has("forward", "drop", oif+" == "+bridge, iif+" != "+bridge) < 0:
		return fmt.Errorf("the chain forward does not drop what the host routes in from or out to %s", bridge)
	}
	if rp != nil {
		if err := enforcedRouted(bridge, *rp, peerSet, listSet, chainNames, byChain); err != nil {
			return err
		}
	}
	if tr == nil {
		return nil
	}
	return enforcedTransparent(bridge, *tr, chainOK("prerouting", "nat", "prerouting"), hasCard, cards, byChain)
}

func enforcedTransparent(bridge string, t Transparent, natChain, hasCard bool, cards []string, byChain map[string][]flat) error {
	if !natChain {
		return errors.New("the chain prerouting is not a nat chain at the prerouting hook before the firewall's own")
	}
	if !hasCard {
		return errors.New("the table has no set of cards")
	}
	for _, c := range t.Cards {
		if !slices.Contains(cards, c.MAC+" . "+c.Address) {
			return fmt.Errorf("the card %s (%s) is not in the set of cards", c.MAC, c.Address)
		}
	}
	idx := func(chain, action string, tests ...string) int {
		return slices.IndexFunc(byChain[chain], func(f flat) bool { return f.is(action, tests...) })
	}
	iif, oif := "meta iifname == "+bridge, "meta oifname == "+bridge
	sub := t.Subnet().String()
	redirect := fmt.Sprintf("redirect:%d", t.DNSPort)
	for _, want := range [][]string{
		{iif, "ip daddr == " + t.Gateway, "udp dport == 53"},
		{iif, "ip daddr == " + t.Gateway, "tcp dport == 53"},
		{iif, "ip daddr != " + sub, "udp dport == 53"},
		{iif, "ip daddr != " + sub, "tcp dport == 53"},
	} {
		if idx("prerouting", redirect, want...) < 0 {
			return fmt.Errorf("the chain prerouting does not send the DNS of %s (%s) to port %d", bridge, strings.Join(want[1:], ", "), t.DNSPort)
		}
	}
	if idx("prerouting", fmt.Sprintf("redirect:%d", t.Port), iif, "ip daddr != "+sub, "meta l4proto == tcp") < 0 {
		return fmt.Errorf("the chain prerouting does not send the TCP of %s to port %d", bridge, t.Port)
	}
	drop := idx("input", "drop", "meta iifname == @bridges")
	for _, r := range []struct {
		proto string
		port  int
	}{{"tcp", t.Port}, {"tcp", t.DNSPort}, {"udp", t.DNSPort}} {
		i := idx("input", "accept", iif, "ip daddr == "+t.Gateway, "concat(ether saddr,ip saddr) == @cards", fmt.Sprintf("%s dport == %d", r.proto, r.port))
		if i < 0 {
			return fmt.Errorf("the chain input does not accept %s port %d at %s from the cards", r.proto, r.port, t.Gateway)
		}
		if i > drop {
			return fmt.Errorf("the chain input accepts %s port %d after it has dropped everything", r.proto, r.port)
		}
	}
	if idx("output", "accept", oif, "ct state in established,related") < 0 {
		return fmt.Errorf("the chain output does not let the answers to %s through", bridge)
	}
	return nil
}

// portsOperand is the ports of the right side of a match of a destination port as canonical text ("80-90,5432"): a number, a range, or a list of both.
func portsOperand(raw json.RawMessage) string {
	var ranges [][2]int
	var add func(raw json.RawMessage)
	add = func(raw json.RawMessage) {
		var n int
		if json.Unmarshal(raw, &n) == nil {
			ranges = append(ranges, [2]int{n, n})
			return
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return
		}
		if rg, ok := obj["range"]; ok {
			var ends []int
			if json.Unmarshal(rg, &ends) == nil && len(ends) == 2 {
				ranges = append(ranges, [2]int{ends[0], ends[1]})
			}
		}
		if set, ok := obj["set"]; ok {
			var list []json.RawMessage
			_ = json.Unmarshal(set, &list)
			for _, e := range list {
				add(e)
			}
		}
	}
	add(raw)
	prs := make([]PortRange, len(ranges))
	for i, r := range ranges {
		prs[i] = PortRange{From: r[0], To: r[1]}
	}
	return portsText(canonicalPorts(prs))
}

// bridgeBlock is the rules of the forward chain that are about a bridge's machines reaching each other (the bridge is both the input and the output
// interface), in order.
func bridgeBlock(bridge string, forward []flat) []flat {
	iif, oif := "meta iifname == "+bridge, "meta oifname == "+bridge
	var out []flat
	for _, f := range forward {
		if len(f.tests) >= 2 && f.tests[0] == iif && f.tests[1] == oif {
			out = append(out, f)
		}
	}
	return out
}

// enforcedRouted checks the part of the table that is for routed peers: the set of the machines' addresses, and the rules of the forward chain:
// the bridge's own rules are exactly the plan's, in order, with the id of each as its comment, and end in the drop of what goes from the bridge
// to itself and was not let through. A rule that is not the plan's (another tool's accept put in front of them) is not enforced.
func enforcedRouted(bridge string, p RoutedPlan, sets map[string][]string, lists map[string]listSetInfo, chainNames []string, byChain map[string][]flat) error {
	forward := byChain["forward"]
	if !p.Only {
		have, ok := sets[p.set(bridge)]
		if !ok {
			return fmt.Errorf("the table has no set %s of the machines' addresses", p.set(bridge))
		}
		have = slices.Clone(have)
		sort.Slice(have, func(i, j int) bool { return addrLess(have[i], have[j]) })
		if !slices.Equal(have, p.Addresses) {
			return fmt.Errorf("the set %s holds %v, not the machines' addresses %v", p.set(bridge), have, p.Addresses)
		}
	}
	if err := enforcedDenial(bridge, p, lists, chainNames, byChain); err != nil {
		return err
	}
	at := -1
	for _, r := range p.rules(bridge) {
		i := slices.IndexFunc(forward, func(f flat) bool { return f.is(r.action, r.tests...) && f.comment == r.id })
		switch {
		case i < 0:
			return fmt.Errorf("the chain forward has no rule %q for the routed peers of %s", r.text, bridge)
		case i < at:
			return fmt.Errorf("the chain forward has the rule %q for the routed peers of %s out of its order", r.text, bridge)
		}
		at = i
	}
	if want, have := len(p.rules(bridge)), len(bridgeBlock(bridge, forward)); have != want {
		return fmt.Errorf("the chain forward has %d rules for the machines of %s reaching each other and %d are the plan's: another rule is in the way", have, bridge, want)
	}
	return nil
}

// listSetInfo is a set that lists what was denied, as the check sees it.
type listSetInfo struct {
	typ   string
	size  int
	flags []string
}

// enforcedDenial checks what a closed bridge denies with: the two sets that list (their type, size and that they fill themselves and forget), and
// the chain that the denied packets go to, which is exactly the rules of denyRules: a rule put into it that accepts would let through what the
// rules say no to, and a list that stopped filling would not tell what was denied.
func enforcedDenial(bridge string, p RoutedPlan, lists map[string]listSetInfo, chainNames []string, byChain map[string][]flat) error {
	if !p.Closed() {
		return nil
	}
	for _, w := range []struct {
		name, typ string
		size      int
	}{{deniedSet(bridge), "ipv4_addr . ipv4_addr . inet_proto . inet_service", deniedSize}, {deniedSetNP(bridge), "ipv4_addr . ipv4_addr . inet_proto", deniedSizeNP}} {
		have, ok := lists[w.name]
		switch {
		case !ok:
			return fmt.Errorf("the table has no set %s that lists what %s denied", w.name, bridge)
		case have.typ != w.typ || have.size != w.size || !slices.Equal(have.flags, []string{"dynamic", "timeout"}):
			return fmt.Errorf("the set %s is %q of size %d with flags %v, not what lists what %s denied", w.name, have.typ, have.size, have.flags, bridge)
		}
	}
	chain := denyChain(bridge)
	if !slices.Contains(chainNames, chain) {
		return fmt.Errorf("the table has no chain %s that resets and drops what %s denied", chain, bridge)
	}
	want, have := denyRules(bridge), byChain[chain]
	if len(want) != len(have) {
		return fmt.Errorf("the chain %s has %d rules and %d are the plan's: another rule is in the way", chain, len(have), len(want))
	}
	for i, r := range want {
		if !have[i].is(r.action, r.tests...) {
			return fmt.Errorf("the chain %s has not the rule %q at position %d", chain, r.text, i+1)
		}
	}
	return nil
}

// RuleStat is the counter of a rule of the firewall: how many packets (of connections it judged, and of the packets of those that were let through
// by it, which is only the first of each: the answers go through the rule for the established) and bytes.
type RuleStat struct {
	ID      string `json:"id"`
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

// Stats are the counters of a routed bridge's rules, read from the firewall: one for each rule that has an id, and the drop at the end of the
// bridge's rules (what no rule let through).
type Stats struct {
	Rules          []RuleStat `json:"rules,omitempty"`
	DroppedPackets uint64     `json:"dropped_packets"`
	DroppedBytes   uint64     `json:"dropped_bytes"`
	// CutPending says that the connections that the rules no longer let through were not all cut yet (the kernel refused; the program tries again).
	CutPending bool `json:"cut_pending,omitempty"`
}

// StatsOf reads the counters of the rules of a bridge out of the output of `nft -j list table inet wei_isolate`.
func StatsOf(listJSON []byte, bridge string) (Stats, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(listJSON, &doc); err != nil {
		return Stats{}, fmt.Errorf("the firewall's answer is not what was expected: %w", err)
	}
	var forward []flat
	for _, item := range doc.Nftables {
		if raw, ok := item["rule"]; ok {
			var r nftRule
			if json.Unmarshal(raw, &r) == nil && r.Chain == "forward" {
				forward = append(forward, r.flatten())
			}
		}
	}
	var st Stats
	block := bridgeBlock(bridge, forward)
	iif, oif := "meta iifname == "+bridge, "meta oifname == "+bridge
	for _, f := range block {
		switch {
		case f.comment != "":
			st.Rules = append(st.Rules, RuleStat{ID: f.comment, Packets: f.packets, Bytes: f.bytes})
		case slices.Equal(f.tests, []string{iif, oif}) && (f.action == "drop" || strings.HasPrefix(f.action, "jump:")):
			// what no rule let through: the jump to the chain that denies, and the drop behind it (which only counts if the chain ever returned)
			st.DroppedPackets += f.packets
			st.DroppedBytes += f.bytes
		}
	}
	return st, nil
}

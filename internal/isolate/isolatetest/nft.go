package isolatetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/isolate"
)

// NFT is the firewall program nft as the server uses it (isolate.NFT), kept in memory: it takes the scripts that
// isolate.Script makes and lists the table in the shape of `nft -j list table inet wei_isolate`, as nft 1.1.3 prints it
// (internal/isolate/testdata holds the real output of the same scripts, and a test makes this one print the same).
//
// It reads only the grammar the script is written in, and refuses anything else with nft's own kind of error, so that a
// change to the script that this does not know is a failing test, not a table that looks fine.
type NFT struct {
	mu      sync.Mutex
	table   *table
	ports   *table // the table of the ports (netdev wei_ports)
	scripts []string
	// FailNext makes the next Apply fail with this error (as with no permission).
	FailNext error
	// Lacking names the feature probes (isolate.FeatConntrack and the others) that the kernel refuses to check.
	Lacking map[string]bool
}

var _ isolate.NFT = (*NFT)(nil)

type table struct {
	family, name string
	chains       []chainDef
	sets         []setDef
	rules        []ruleDef
}

type chainDef struct {
	name, typ, hook, policy string
	prio                    int
	device                  string // at an ingress hook: the interface it is on
	regular                 bool   // a chain that is not at a hook (the rules jump to it): it has no type, hook or policy
}

type setDef struct {
	name string
	typ  any
	elem []any
	// a set that fills itself (flags dynamic,timeout): its size, the timeout of its elements in seconds, and that it counts the packets of each
	size    int
	timeout int
	flags   []string
	counter bool
}

type ruleDef struct {
	chain   string
	comment string
	expr    []map[string]any
}

// Apply implements isolate.NFT.
func (f *NFT) Apply(ctx context.Context, script string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailNext != nil {
		err := f.FailNext
		f.FailNext = nil
		return err
	}
	t, err := parse(script)
	if err != nil {
		return fmt.Errorf("nft: Error: %v", err)
	}
	f.scripts = append(f.scripts, script)
	if t.family == "netdev" {
		// nft refuses a chain at the ingress hook of an interface that does not exist; the fake does not know the system's interfaces
		// (the server's Links does), so what it refuses is a device that is not named in the script's own rule of the chain.
		f.ports = t
		return nil
	}
	f.table = t
	return nil
}

// Check implements isolate.NFT.
func (f *NFT) Check(ctx context.Context, script string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	probes := append(append([]struct{ Name, Why, Script string }(nil), isolate.FeatureProbes...), isolate.PortProbes...)
	probes = append(probes, isolate.RoutedProbes...)
	probes = append(probes, isolate.RulesProbes...)
	for _, p := range probes {
		if p.Script == script {
			// A probe is its own small table, which this does not model: the kernel takes it or lacks the part.
			if f.Lacking[p.Name] {
				return errors.New("nft: Error: Could not process rule: Operation not supported")
			}
			return nil
		}
	}
	_, err := parse(script)
	if err != nil {
		return fmt.Errorf("nft: Error: %v", err)
	}
	return nil
}

// ListPorts implements isolate.NFT.
func (f *NFT) ListPorts(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ports == nil {
		return nil, isolate.ErrNoTable
	}
	return f.ports.json()
}

// HasPorts says whether the table of ports is in the firewall.
func (f *NFT) HasPorts() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.ports != nil }

// RemovePorts deletes the table of ports, as another firewall tool that loads its own rule set would, or as the kernel does when the last
// of its devices is deleted (the table is left behind with no chain: DeletePort).
func (f *NFT) RemovePorts() { f.mu.Lock(); f.ports = nil; f.mu.Unlock() }

// DeletePort takes the chain of a port out of the table, as the kernel does when the interface is deleted (the table stays).
func (f *NFT) DeletePort(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ports == nil {
		return
	}
	var keep []chainDef
	for _, c := range f.ports.chains {
		if c.name != name {
			keep = append(keep, c)
		}
	}
	f.ports.chains = keep
	var rules []ruleDef
	for _, r := range f.ports.rules {
		if r.chain != name {
			rules = append(rules, r)
		}
	}
	f.ports.rules = rules
}

// Scripts lists what Apply took, in order.
func (f *NFT) Scripts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.scripts...)
}

// Remove deletes the table, as another firewall tool that loads its own rule set would.
func (f *NFT) Remove() { f.mu.Lock(); f.table = nil; f.mu.Unlock() }

// Has says whether the table is in the firewall.
func (f *NFT) Has() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.table != nil }

// List implements isolate.NFT.
func (f *NFT) List(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.table == nil {
		return nil, isolate.ErrNoTable
	}
	return f.table.json()
}

func (t *table) json() ([]byte, error) {
	items := []map[string]any{
		{"metainfo": map[string]any{"version": "1.1.3", "release_name": "Commodore Bullmoose #4", "json_schema_version": 1}},
		{"table": map[string]any{"family": t.family, "name": t.name, "handle": 1}},
	}
	h := 1
	next := func() int { h++; return h }
	for _, c := range t.chains {
		ch := map[string]any{"family": t.family, "table": t.name, "name": c.name, "handle": next()}
		if !c.regular {
			ch["type"], ch["hook"], ch["prio"], ch["policy"] = c.typ, c.hook, c.prio, c.policy
		}
		if c.device != "" {
			// nft 1.1 says the device of an ingress chain; 1.0 does not (the golden file is from 1.1.3, on the podman target's image).
			ch["dev"] = c.device
		}
		items = append(items, map[string]any{"chain": ch})
	}
	for _, s := range t.sets {
		m := map[string]any{"family": t.family, "name": s.name, "table": t.name, "type": s.typ, "handle": next()}
		if len(s.elem) > 0 {
			m["elem"] = s.elem
		}
		if s.size > 0 {
			m["size"] = s.size
		}
		if len(s.flags) > 0 {
			m["flags"] = s.flags
		}
		if s.timeout > 0 {
			m["timeout"] = s.timeout
		}
		if s.counter {
			m["stmt"] = []any{map[string]any{"counter": nil}}
		}
		items = append(items, map[string]any{"set": m})
	}
	for _, r := range t.rules {
		rule := map[string]any{"family": t.family, "table": t.name, "chain": r.chain, "handle": next(), "expr": r.expr}
		if r.comment != "" {
			rule["comment"] = r.comment
		}
		items = append(items, map[string]any{"rule": rule})
	}
	return json.Marshal(map[string]any{"nftables": items})
}

// ---- the script's grammar ----

func parse(script string) (*table, error) {
	t := &table{family: "inet", name: isolate.Table}
	if strings.HasPrefix(script, "add table netdev "+isolate.PortsTable+"\n") {
		t = &table{family: "netdev", name: isolate.PortsTable}
	}
	var (
		inTable         bool
		curSet          *setDef
		curChain        string
		closedTable     bool
		sawAddAndDelete int
	)
	for _, raw := range strings.Split(script, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case line == "add table "+t.family+" "+t.name, line == "delete table "+t.family+" "+t.name:
			sawAddAndDelete++
		case line == "table "+t.family+" "+t.name+" {":
			inTable = true
		case !inTable:
			return nil, fmt.Errorf("the script says %q outside the table", line)
		case line == "}" && curSet != nil:
			t.sets = append(t.sets, *curSet)
			curSet = nil
		case line == "}" && curChain != "":
			curChain = ""
		case line == "}":
			closedTable = true
			inTable = false
		case strings.HasPrefix(line, "set ") && strings.HasSuffix(line, " {"):
			curSet = &setDef{name: strings.TrimSuffix(strings.TrimPrefix(line, "set "), " {")}
		case strings.HasPrefix(line, "chain ") && strings.HasSuffix(line, " {"):
			curChain = strings.TrimSuffix(strings.TrimPrefix(line, "chain "), " {")
			t.chains = append(t.chains, chainDef{name: curChain, regular: true})
		case curSet != nil && strings.HasPrefix(line, "type "):
			ty := strings.TrimPrefix(line, "type ")
			switch ty {
			case "ifname":
				curSet.typ = "ifname"
			case "ipv4_addr":
				curSet.typ = "ipv4_addr"
			case "ether_addr . ipv4_addr":
				curSet.typ = []string{"ether_addr", "ipv4_addr"}
			case "ipv4_addr . ipv4_addr . inet_proto . inet_service":
				curSet.typ = []string{"ipv4_addr", "ipv4_addr", "inet_proto", "inet_service"}
			case "ipv4_addr . ipv4_addr . inet_proto":
				curSet.typ = []string{"ipv4_addr", "ipv4_addr", "inet_proto"}
			default:
				return nil, fmt.Errorf("the set type %q is not one this knows", ty)
			}
		case curSet != nil && line == "flags dynamic,timeout":
			curSet.flags = []string{"timeout", "dynamic"} // nft 1.0 lists them so; the check sorts
		case curSet != nil && strings.HasPrefix(line, "size "):
			n, err := strconv.Atoi(strings.TrimPrefix(line, "size "))
			if err != nil {
				return nil, fmt.Errorf("the size %q", line)
			}
			curSet.size = n
		case curSet != nil && strings.HasPrefix(line, "timeout ") && strings.HasSuffix(line, "m"):
			n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(line, "timeout "), "m"))
			if err != nil {
				return nil, fmt.Errorf("the timeout %q", line)
			}
			curSet.timeout = n * 60
		case curSet != nil && line == "counter":
			curSet.counter = true
		case curSet != nil && strings.HasPrefix(line, "elements = { ") && strings.HasSuffix(line, " }"):
			for _, e := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "elements = { "), " }"), ", ") {
				if curSet.name == "cards" {
					mac, ip, ok := strings.Cut(e, " . ")
					if !ok {
						return nil, fmt.Errorf("the element %q is not a pair", e)
					}
					curSet.elem = append(curSet.elem, map[string]any{"concat": []any{mac, ip}})
				} else {
					curSet.elem = append(curSet.elem, strings.Trim(e, `"`))
				}
			}
		case curChain != "" && strings.HasPrefix(line, "type "):
			c := chainDef{name: curChain}
			t.chains = t.chains[:len(t.chains)-1] // the entry of the chain line, which has now a type
			var prio string
			if t.family == "netdev" {
				// type filter hook ingress device "wp0123456789" priority -500; policy accept;
				var dev string
				if _, err := fmt.Sscanf(line, "type %s hook %s device %s priority %s", &c.typ, &c.hook, &dev, &prio); err != nil {
					return nil, fmt.Errorf("the chain line %q: %v", line, err)
				}
				if c.hook != "ingress" || !strings.HasPrefix(dev, `"`) || !strings.HasSuffix(dev, `"`) || strings.Trim(dev, `"`) != curChain {
					return nil, fmt.Errorf("the chain line %q: a netdev chain here is at the ingress hook of the device it is named for", line)
				}
				c.device = strings.Trim(dev, `"`)
			} else if _, err := fmt.Sscanf(line, "type %s hook %s priority %s", &c.typ, &c.hook, &prio); err != nil {
				return nil, fmt.Errorf("the chain line %q: %v", line, err)
			}
			prio = strings.TrimSuffix(prio, ";")
			p, err := strconv.Atoi(prio)
			if err != nil {
				return nil, fmt.Errorf("the priority %q", prio)
			}
			c.prio = p
			c.policy = "accept"
			if !strings.HasSuffix(line, "policy accept;") {
				return nil, fmt.Errorf("the chain line %q has no policy accept", line)
			}
			t.chains = append(t.chains, c)
		case curChain != "":
			expr, comment, err := parseRule(line)
			if err != nil {
				return nil, fmt.Errorf("the rule %q: %v", line, err)
			}
			t.rules = append(t.rules, ruleDef{chain: curChain, expr: expr, comment: comment})
		default:
			return nil, fmt.Errorf("the script says %q", line)
		}
	}
	if !closedTable || sawAddAndDelete != 2 {
		return nil, errors.New("the script is not one transaction that replaces the table")
	}
	return t, nil
}

func parseRule(line string) ([]map[string]any, string, error) {
	var expr []map[string]any
	var comment string
	tok := strings.Fields(line)
	meta := func(key string) map[string]any { return map[string]any{"meta": map[string]any{"key": key}} }
	payload := func(proto, field string) map[string]any {
		return map[string]any{"payload": map[string]any{"protocol": proto, "field": field}}
	}
	match := func(op string, left, right any) {
		expr = append(expr, map[string]any{"match": map[string]any{"op": op, "left": left, "right": right}})
	}
	op := func(i *int) string {
		if *i < len(tok) && tok[*i] == "!=" {
			*i++
			return "!="
		}
		return "=="
	}
	for i := 0; i < len(tok); {
		switch tok[i] {
		case "iifname", "oifname":
			key := tok[i]
			i++
			o := op(&i)
			if i >= len(tok) {
				return nil, "", errors.New("nothing after " + key)
			}
			match(o, meta(key), strings.Trim(tok[i], `"`))
			i++
		case "ip":
			if i+2 >= len(tok) || (tok[i+1] != "daddr" && tok[i+1] != "saddr") {
				return nil, "", errors.New("ip what")
			}
			field := tok[i+1]
			i += 2
			o := op(&i)
			var right any = tok[i]
			if addr, l, ok := strings.Cut(tok[i], "/"); ok {
				n, err := strconv.Atoi(l)
				if err != nil {
					return nil, "", err
				}
				right = map[string]any{"prefix": map[string]any{"addr": addr, "len": n}}
			}
			match(o, payload("ip", field), right)
			i++
		case "ether":
			switch {
			case i+5 < len(tok) && tok[i+1] == "saddr" && tok[i+2] == "." && tok[i+3] == "ip" && tok[i+4] == "saddr":
				// ether saddr . ip saddr @cards
				match("==", map[string]any{"concat": []any{payload("ether", "saddr"), payload("ip", "saddr")}}, tok[i+5])
				i += 6
			case i+3 < len(tok) && tok[i+1] == "saddr":
				// ether saddr != 00:16:3e:aa:bb:cc
				i += 2
				o := op(&i)
				match(o, payload("ether", "saddr"), tok[i])
				i++
			case i+2 < len(tok) && tok[i+1] == "type":
				// ether type != { arp, ip }: nft lists the set in the order of the protocol numbers
				i += 2
				o := op(&i)
				set, err := parseSet(tok, &i)
				if err != nil {
					return nil, "", err
				}
				rank := map[string]int{"ip": 0x800, "arp": 0x806}
				for _, e := range set {
					if _, ok := rank[e.(string)]; !ok {
						return nil, "", fmt.Errorf("ether type %q is not one this knows", e)
					}
				}
				sort.Slice(set, func(a, b int) bool { return rank[set[a].(string)] < rank[set[b].(string)] })
				match(o, payload("ether", "type"), map[string]any{"set": set})
			case i+6 < len(tok) && tok[i+1] == "daddr" && tok[i+2] == "&" && tok[i+4] == "==":
				// ether daddr & 01:00:00:00:00:00 == 01:00:00:00:00:00
				match("==", map[string]any{"&": []any{payload("ether", "daddr"), tok[i+3]}}, tok[i+5])
				i += 6
			default:
				return nil, "", errors.New("ether what")
			}
		case "arp":
			// arp saddr ether != mac; arp saddr ip != { 0.0.0.0, a }
			if i+3 >= len(tok) || tok[i+1] != "saddr" || (tok[i+2] != "ether" && tok[i+2] != "ip") {
				return nil, "", errors.New("arp what")
			}
			field := "saddr " + tok[i+2]
			i += 3
			o := op(&i)
			if tok[i] == "{" {
				set, err := parseSet(tok, &i)
				if err != nil {
					return nil, "", err
				}
				match(o, payload("arp", field), map[string]any{"set": set})
			} else {
				match(o, payload("arp", field), tok[i])
				i++
			}
		case "limit":
			// limit rate over 1000/second burst 2000 packets, or without the over: a limit that is over makes the rule not match
			over := i+2 < len(tok) && tok[i+2] == "over"
			j := i + 2
			if over {
				j++
			}
			if j+3 >= len(tok) || tok[i+1] != "rate" || tok[j+1] != "burst" || tok[j+3] != "packets" {
				return nil, "", errors.New("limit what")
			}
			n, per, ok := strings.Cut(tok[j], "/")
			rate, err1 := strconv.Atoi(n)
			burst, err2 := strconv.Atoi(tok[j+2])
			if !ok || per != "second" || err1 != nil || err2 != nil {
				return nil, "", errors.New("limit rate")
			}
			l := map[string]any{"rate": rate, "burst": burst, "per": "second"}
			if over {
				l["inv"] = true
			}
			expr = append(expr, map[string]any{"limit": l})
			i = j + 4
		case "update":
			// update @denied_x { ip saddr . ip daddr . meta l4proto [. th dport] timeout 10m }
			if i+2 >= len(tok) || !strings.HasPrefix(tok[i+1], "@") || tok[i+2] != "{" {
				return nil, "", errors.New("update what")
			}
			set := tok[i+1]
			i += 3
			var key []any
			for i < len(tok) && tok[i] != "timeout" {
				switch {
				case tok[i] == "." || tok[i] == "":
					i++
				case (tok[i] == "ip") && i+1 < len(tok) && (tok[i+1] == "saddr" || tok[i+1] == "daddr"):
					key = append(key, payload("ip", tok[i+1]))
					i += 2
				case tok[i] == "meta" && i+1 < len(tok) && tok[i+1] == "l4proto":
					key = append(key, meta("l4proto"))
					i += 2
				case tok[i] == "th" && i+1 < len(tok) && tok[i+1] == "dport":
					key = append(key, payload("th", "dport"))
					i += 2
				default:
					return nil, "", fmt.Errorf("%q is not in the key of an update", tok[i])
				}
			}
			if i+2 >= len(tok) || tok[i] != "timeout" || tok[i+2] != "}" || !strings.HasSuffix(tok[i+1], "m") {
				return nil, "", errors.New("update has no timeout")
			}
			mins, err := strconv.Atoi(strings.TrimSuffix(tok[i+1], "m"))
			if err != nil {
				return nil, "", err
			}
			i += 3
			expr = append(expr, map[string]any{"set": map[string]any{"op": "update", "set": set,
				"elem": map[string]any{"elem": map[string]any{"val": map[string]any{"concat": key}, "timeout": mins * 60}}}})
		case "jump":
			if i+1 >= len(tok) {
				return nil, "", errors.New("jump where")
			}
			expr = append(expr, map[string]any{"jump": map[string]any{"target": tok[i+1]}})
			i += 2
		case "reject":
			if i+3 >= len(tok) || tok[i+1] != "with" || tok[i+2] != "tcp" || tok[i+3] != "reset" {
				return nil, "", errors.New("reject what")
			}
			expr = append(expr, map[string]any{"reject": map[string]any{"type": "tcp reset"}})
			i += 4
		case "tcp", "udp":
			if i+2 >= len(tok) || (tok[i+1] != "dport" && tok[i+1] != "sport") {
				return nil, "", errors.New(tok[i] + " what")
			}
			// a port, a range of ports, or a list of them in braces (nft lists a single port as a number, a range as a range and a list as a set)
			proto, field := tok[i], tok[i+1]
			i += 2
			var right any
			if tok[i] == "{" {
				set, err := parseSet(tok, &i)
				if err != nil {
					return nil, "", err
				}
				var elems []any
				for _, e := range set {
					v, err := portValue(e.(string))
					if err != nil {
						return nil, "", err
					}
					elems = append(elems, v)
				}
				right = map[string]any{"set": elems}
			} else {
				v, err := portValue(tok[i])
				if err != nil {
					return nil, "", err
				}
				right = v
				i++
			}
			match("==", payload(proto, field), right)
		case "meta":
			if i+2 >= len(tok) || tok[i+1] != "l4proto" {
				return nil, "", errors.New("meta what")
			}
			if tok[i+2] == "icmp" && i+5 < len(tok) && tok[i+3] == "icmp" && tok[i+4] == "type" {
				// nft lists `meta l4proto icmp icmp type echo-request` without the protocol: the type implies it
				i += 3
				continue
			}
			i += 2
			o := op(&i)
			if tok[i] == "{" {
				set, err := parseSet(tok, &i)
				if err != nil {
					return nil, "", err
				}
				match(o, meta("l4proto"), map[string]any{"set": set})
				continue
			}
			match(o, meta("l4proto"), tok[i])
			i++
		case "icmp":
			if i+2 >= len(tok) || tok[i+1] != "type" || tok[i+2] != "echo-request" {
				return nil, "", errors.New("icmp what")
			}
			match("==", payload("icmp", "type"), tok[i+2])
			i += 3
		case "comment":
			if i+1 >= len(tok) || !strings.HasPrefix(tok[i+1], `"`) || !strings.HasSuffix(tok[i+1], `"`) {
				return nil, "", errors.New("comment what")
			}
			comment = strings.Trim(tok[i+1], `"`)
			i += 2
		case "ct":
			if i+2 >= len(tok) || tok[i+1] != "state" {
				return nil, "", errors.New("ct what")
			}
			var states []any
			for _, s := range strings.Split(tok[i+2], ",") {
				states = append(states, s)
			}
			if len(states) == 1 {
				// nft lists one state as the name and several as a list
				match("in", map[string]any{"ct": map[string]any{"key": "state"}}, states[0])
			} else {
				match("in", map[string]any{"ct": map[string]any{"key": "state"}}, states)
			}
			i += 3
		case "counter":
			expr = append(expr, map[string]any{"counter": map[string]any{"packets": 0, "bytes": 0}})
			i++
		case "accept", "drop":
			expr = append(expr, map[string]any{tok[i]: nil})
			i++
		case "redirect":
			if i+2 >= len(tok) || tok[i+1] != "to" || !strings.HasPrefix(tok[i+2], ":") {
				return nil, "", errors.New("redirect to what")
			}
			n, err := strconv.Atoi(tok[i+2][1:])
			if err != nil {
				return nil, "", err
			}
			expr = append(expr, map[string]any{"redirect": map[string]any{"port": n}})
			i += 3
		default:
			return nil, "", fmt.Errorf("%q is not in the grammar", tok[i])
		}
	}
	return expr, comment, nil
}

// parseSet reads `{ a, b }` from the tokens, from the "{" at *i to the "}" , and moves *i past it.
func parseSet(tok []string, i *int) ([]any, error) {
	if *i >= len(tok) || tok[*i] != "{" {
		return nil, errors.New("a set is expected")
	}
	var set []any
	for *i++; *i < len(tok) && tok[*i] != "}"; *i++ {
		set = append(set, strings.TrimSuffix(tok[*i], ","))
	}
	if *i >= len(tok) {
		return nil, errors.New("a set that is not closed")
	}
	*i++
	return set, nil
}

// portValue reads a port or a range of ports as nft lists it: a number, or {"range": [from, to]}.
func portValue(s string) (any, error) {
	if lo, hi, ok := strings.Cut(s, "-"); ok {
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("%q is not a range of ports", s)
		}
		return map[string]any{"range": []any{a, b}}, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, ","))
	if err != nil {
		return nil, err
	}
	return n, nil
}

// AddPackets adds to the counter of the rule that has this comment (the id of a peer rule), as traffic through it would.
func (f *NFT) AddPackets(comment string, packets, bytes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.table == nil {
		return
	}
	for _, r := range f.table.rules {
		if r.comment != comment {
			continue
		}
		for _, e := range r.expr {
			if c, ok := e["counter"].(map[string]any); ok {
				c["packets"] = c["packets"].(int) + packets
				c["bytes"] = c["bytes"].(int) + bytes
			}
		}
	}
}

// AddDropped adds to the counter of the rule of the chain forward that ends the bridge's rules and has no comment: the jump to the chain that
// denies (a restricted bridge), or else the drop at the end of them.
func (f *NFT) AddDropped(bridge string, packets, bytes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.table == nil {
		return
	}
	var last, jump *ruleDef
	for i, r := range f.table.rules {
		if r.chain != "forward" || r.comment != "" || len(r.expr) < 3 {
			continue
		}
		m1, ok1 := r.expr[0]["match"].(map[string]any)
		m2, ok2 := r.expr[1]["match"].(map[string]any)
		if ok1 && ok2 && m1["right"] == bridge && m2["right"] == bridge && m1["op"] == "==" && m2["op"] == "==" {
			if len(r.expr) == 4 && r.expr[3]["jump"] != nil {
				jump = &f.table.rules[i]
			}
			last = &f.table.rules[i]
		}
	}
	if jump != nil {
		last = jump
	}
	if last == nil {
		return
	}
	for _, e := range last.expr {
		if c, ok := e["counter"].(map[string]any); ok {
			c["packets"] = c["packets"].(int) + packets
			c["bytes"] = c["bytes"].(int) + bytes
		}
	}
}

// AddDenied lists a denied tuple in the set of the bridge that the protocol goes to, as the kernel does when the chain of a bridge that denies sees a
// new connection: with the packets it counted and the seconds that are left of its timeout. Another packets for the same tuple adds to it.
func (f *NFT) AddDenied(bridge, src, dst, proto string, port, packets, expires int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.table == nil {
		return
	}
	name := "denied_np_" + bridge
	key := []any{src, dst, proto}
	if proto == "tcp" || proto == "udp" {
		name = "denied_" + bridge
		key = append(key, port)
	}
	for i := range f.table.sets {
		st := &f.table.sets[i]
		if st.name != name {
			continue
		}
		for _, e := range st.elem {
			m := e.(map[string]any)["elem"].(map[string]any)
			if fmt.Sprint(m["val"].(map[string]any)["concat"]) == fmt.Sprint(key) {
				c := m["counter"].(map[string]any)
				c["packets"] = c["packets"].(int) + packets
				m["expires"] = expires
				return
			}
		}
		st.elem = append(st.elem, map[string]any{"elem": map[string]any{"val": map[string]any{"concat": key}, "timeout": st.timeout, "expires": expires,
			"counter": map[string]any{"packets": packets, "bytes": packets * 60}}})
	}
}

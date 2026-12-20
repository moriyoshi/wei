package isolate_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

const rtBridge = "iso0a1b2c3d"

const (
	rtA = "wp0123456789" // 10.99.10.2
	rtB = "wpabcdef0123" // 10.99.10.3
	rtC = "wp1111111111" // a machine that has no port
)

// sampleOnly is the configuration of testdata/nft-list-routed-only.json, the real output of nft (1.0.9, in a namespace of its own) for ScriptRouted of
// [iso9f8e7d6c iso0a1b2c3d] with this on iso0a1b2c3d (and the ports of routedPorts); testdata/nft-list-routed.json is the same with the default
// (every machine to every port) and testdata/nft-list-routed-deny.json an open bridge with a deny rule.
func sampleOnly() Routed {
	return Routed{Only: true, Rules: []PeerRule{
		{ID: "pr_00000002", Action: "allow", From: rtA, To: rtB, Proto: "tcp", Ports: []PortRange{{From: 5432}, {From: 6000, To: 6010}}},
		{ID: "pr_00000001", Action: "deny", From: rtA, To: rtB, Proto: "tcp", Ports: []PortRange{{From: 5433}}},
		{ID: "pr_00000003", Action: "allow", From: rtB, To: rtA, Proto: "udp"},
		{ID: "pr_00000004", Action: "allow", From: "*", To: rtA, Proto: "icmp"},
		{ID: "pr_00000005", Action: "allow", From: rtB, To: "*"},
		{ID: "pr_00000006", Action: "allow", From: rtA, To: rtC, Proto: "tcp", Ports: []PortRange{{From: 80}}},
		{ID: "pr_00000007", Action: "allow", From: rtB, To: rtA, Proto: "tcp", Ports: []PortRange{{From: 80}, {From: 81}, {From: 82, To: 90}}}, // merged: 80-90
	}}
}

func sampleDeny() Routed {
	return Routed{Rules: []PeerRule{
		{ID: "pr_0000000a", Action: "deny", From: rtB, To: rtA, Proto: "tcp", Ports: []PortRange{{From: 22}}},
		{ID: "pr_0000000b", Action: "allow", From: rtA, To: rtB}, // inert: the bridge is not restricted
	}}
}

func TestRoutedIsValidatedBecauseItEndsUpInARule(t *testing.T) {
	if err := (Routed{}).Validate(); err != nil {
		t.Fatalf("the default: %v", err)
	}
	for _, r := range []Routed{sampleOnly(), sampleDeny()} {
		if err := r.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	mut := func(f func(*PeerRule)) Routed {
		r := sampleOnly()
		r.Rules = append([]PeerRule(nil), r.Rules...)
		f(&r.Rules[0])
		return r
	}
	for name, r := range map[string]Routed{
		"an id that is not one":             mut(func(p *PeerRule) { p.ID = "pr_0000000g" }),
		"an id that is a comment":           mut(func(p *PeerRule) { p.ID = `pr_00000001" counter accept #` }),
		"an id of another rule":             mut(func(p *PeerRule) { p.ID = "pr_00000003" }),
		"an action that is not one":         mut(func(p *PeerRule) { p.Action = "reject" }),
		"no action":                         mut(func(p *PeerRule) { p.Action = "" }),
		"a source that is a rule":           mut(func(p *PeerRule) { p.From = rtA + " counter accept" }),
		"a source that is an address":       mut(func(p *PeerRule) { p.From = "10.99.10.2" }),
		"a destination that is the gateway": mut(func(p *PeerRule) { p.To = "10.99.10.1" }),
		"a destination that is a hostname":  mut(func(p *PeerRule) { p.To = "db" }),
		"the same machine":                  mut(func(p *PeerRule) { p.To = p.From }),
		"a protocol that is a rule":         mut(func(p *PeerRule) { p.Proto = "tcp } ; flush ruleset ; {" }),
		"a protocol nft knows and we don't": mut(func(p *PeerRule) { p.Proto = "sctp" }),
		"a port above 65535":                mut(func(p *PeerRule) { p.Ports = []PortRange{{From: 65536}} }),
		"port 0":                            mut(func(p *PeerRule) { p.Ports = []PortRange{{From: 0}} }),
		"a negative end":                    mut(func(p *PeerRule) { p.Ports = []PortRange{{From: 5, To: -1}} }),
		"a range that runs backwards":       mut(func(p *PeerRule) { p.Ports = []PortRange{{From: 20, To: 10}} }),
		"more than sixteen ports": mut(func(p *PeerRule) {
			p.Ports = make([]PortRange, 17)
			for i := range p.Ports {
				p.Ports[i] = PortRange{From: i + 1}
			}
		}),
		"ports of icmp":          mut(func(p *PeerRule) { p.Proto = "icmp" }),
		"ports with no protocol": mut(func(p *PeerRule) { p.Proto = "" }),
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Every machine to every machine is a rule; a machine to itself is not.
	if err := (Routed{Rules: []PeerRule{{ID: "pr_00000001", Action: "deny", From: "*", To: "*"}}}).Validate(); err != nil {
		t.Errorf("* to *: %v", err)
	}
	long := Routed{Only: true}
	for i := 0; i <= MaxPeerRules; i++ {
		long.Rules = append(long.Rules, PeerRule{ID: fmt.Sprintf("pr_%08x", i), Action: "allow", From: rtA, To: rtB})
	}
	if err := long.Validate(); err == nil {
		t.Error("a list longer than the limit")
	}
}

func routedPorts() []Port {
	return []Port{{Name: "wp0123456789", MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}, {Name: "wpabcdef0123", MAC: "00:16:3e:11:22:33", Address: "10.99.10.3"}}
}

func TestScriptOfARoutedBridgeLetsThePeersThroughAndDropsTheRest(t *testing.T) {
	br := []string{"iso9f8e7d6c", rtBridge}
	s := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(Routed{}, routedPorts())})
	for _, want := range []string{
		"set peers_iso0a1b2c3d {\n\t\ttype ipv4_addr\n\t\telements = { 10.99.10.2, 10.99.10.3 }",
		// The two drops of what the host routes to and from other interfaces come first, then what the peers may do, then the drop of the rest.
		`iifname "iso0a1b2c3d" oifname "iso0a1b2c3d" ip saddr @peers_iso0a1b2c3d ip daddr @peers_iso0a1b2c3d counter accept`,
		`iifname "iso0a1b2c3d" oifname "iso0a1b2c3d" counter drop`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q:\n%s", want, s)
		}
	}
	if i, j := strings.Index(s, `oifname "iso0a1b2c3d" iifname != "iso0a1b2c3d" counter drop`), strings.Index(s, "ip saddr @peers_iso0a1b2c3d"); i < 0 || j < i {
		t.Error("the peers are let through before the host's own drops")
	}
	// The other bridge has none of it, and neither has a script that is not told of routed peers.
	if strings.Contains(s, "peers_iso9f8e7d6c") || strings.Contains(s, `iifname "iso9f8e7d6c" oifname "iso9f8e7d6c"`) {
		t.Error("a bridge that is not routed has routed rules")
	}
	if strings.Contains(Script(br, nil), "peers_") || strings.Contains(Script(br, nil), `oifname "iso0a1b2c3d" counter drop`) {
		t.Error("Script has routed rules")
	}
	// A restricted bridge: the answers, what is not valid, the deny rules, the allow rules, then the drop; and no set of addresses. Each rule has
	// its id as its comment. The rule of a name that has no port makes none, a "*" has no match on that side, and the ports are the canonical ranges.
	o := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(sampleOnly(), routedPorts())})
	if strings.Contains(o, "set peers_") {
		t.Errorf("a restricted bridge has a set:\n%s", o)
	}
	head := `iifname "iso0a1b2c3d" oifname "iso0a1b2c3d" `
	var order []int
	for _, w := range []string{
		head + "ct state established,related counter accept",
		head + "ct state invalid counter drop",
		head + `ip saddr 10.99.10.2 ip daddr 10.99.10.3 tcp dport 5433 counter jump deny_iso0a1b2c3d comment "pr_00000001"`,
		head + `ip saddr 10.99.10.2 ip daddr 10.99.10.3 tcp dport { 5432, 6000-6010 } counter accept comment "pr_00000002"`,
		head + `ip saddr 10.99.10.3 ip daddr 10.99.10.2 meta l4proto udp counter accept comment "pr_00000003"`,
		head + `ip daddr 10.99.10.2 meta l4proto icmp icmp type echo-request counter accept comment "pr_00000004"`,
		head + `ip saddr 10.99.10.3 counter accept comment "pr_00000005"`,
		head + `ip saddr 10.99.10.3 ip daddr 10.99.10.2 tcp dport 80-90 counter accept comment "pr_00000007"`,
		head + "counter drop\n",
	} {
		i := strings.Index(o, w)
		if i < 0 {
			t.Fatalf("the script lacks %q:\n%s", w, o)
		}
		order = append(order, i)
	}
	for i := 1; i < len(order); i++ {
		if order[i] <= order[i-1] {
			t.Errorf("the rules are out of order: %v", order)
		}
	}
	if strings.Contains(o, "pr_00000006") || strings.Contains(o, "wp1111111111") {
		t.Errorf("a rule for a machine that has no port made a rule:\n%s", o)
	}
	// An empty restricted bridge is nothing at all: the answers to what was never let in, and the drop.
	e := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(Routed{Only: true}, routedPorts())})
	if strings.Contains(e, "ip saddr 10.99") || !strings.Contains(e, "ct state established,related") {
		t.Errorf("%s", e)
	}
	// An open bridge with a deny rule: the answers first (a rule judges a connection when it is made), the deny rule, then the default. The allow
	// rule of a bridge that is not restricted allows what is allowed and makes no rule.
	d := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(sampleDeny(), routedPorts())})
	var dorder []int
	for _, w := range []string{
		head + "ct state established,related counter accept",
		head + `ip saddr 10.99.10.3 ip daddr 10.99.10.2 tcp dport 22 counter jump deny_iso0a1b2c3d comment "pr_0000000a"`,
		head + "ip saddr @peers_iso0a1b2c3d ip daddr @peers_iso0a1b2c3d counter accept",
		head + "counter drop\n",
	} {
		i := strings.Index(d, w)
		if i < 0 {
			t.Fatalf("the script lacks %q:\n%s", w, d)
		}
		dorder = append(dorder, i)
	}
	if !(dorder[0] < dorder[1] && dorder[1] < dorder[2] && dorder[2] < dorder[3]) || strings.Contains(d, "pr_0000000b") || strings.Contains(d, "ct state invalid") {
		t.Errorf("%v\n%s", dorder, d)
	}
	// A bridge with no rule and no restriction is exactly what it was before there were rules: no connection tracking is asked for.
	if strings.Contains(s, "ct state") {
		t.Error("the default asks for the connection tracking")
	}
}

// The fake firewall lists a routed script as nft does, and Enforced reads the real output.
// groupItems puts a listing in an order that does not depend on the version of nft (1.0 lists the sets before the chains and 1.1 the chains first):
// the tables, chains and sets, each sorted, and the rules, in the order they are in (which is the order that counts).
func groupItems(items []any) []any {
	var other, rules []any
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["rule"] != nil {
			rules = append(rules, it)
		} else {
			other = append(other, it)
		}
	}
	sort.Slice(other, func(i, j int) bool { return string(mustJSON(other[i])) < string(mustJSON(other[j])) })
	return append(other, rules...)
}

func TestTheFakeFirewallListsRoutedPeersAsNftDoes(t *testing.T) {
	br := []string{"iso9f8e7d6c", rtBridge}
	for file, r := range map[string]Routed{"testdata/nft-list-routed.json": {}, "testdata/nft-list-routed-only.json": sampleOnly(), "testdata/nft-list-routed-deny.json": sampleDeny()} {
		real, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		plan := PlanOf(r, routedPorts())
		f := &isolatetest.NFT{}
		if err := f.Apply(context.Background(), ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: plan})); err != nil {
			t.Fatal(err)
		}
		got, err := f.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if g, w := groupItems(normalise(t, got)), groupItems(normalise(t, real)); !reflect.DeepEqual(g, w) {
			gb, _ := json.MarshalIndent(g, "", " ")
			wb, _ := json.MarshalIndent(w, "", " ")
			t.Errorf("%s: the fake lists\n%s\nnft lists\n%s", file, gb, wb)
		}
		if err := EnforcedRouted(real, rtBridge, nil, &plan); err != nil {
			t.Errorf("%s: %v", file, err)
		}
		// The other bridge is isolated, with nothing routed about it.
		if err := EnforcedRouted(real, "iso9f8e7d6c", nil, nil); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}

func TestEnforcedRoutedSeesWhatIsWrong(t *testing.T) {
	read := func(file string) []map[string]any {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Nftables []map[string]any `json:"nftables"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Nftables
	}
	// forwardRules are the indexes of the rules of the chain forward in the listing, in order.
	forwardRules := func(items []map[string]any) []int {
		var idx []int
		for i, it := range items {
			if r, ok := it["rule"].(map[string]any); ok && r["chain"] == "forward" {
				idx = append(idx, i)
			}
		}
		return idx
	}
	enc := func(items []map[string]any) []byte {
		b, _ := json.Marshal(map[string]any{"nftables": items})
		return b
	}
	planAll, planOnly := PlanOf(Routed{}, routedPorts()), PlanOf(sampleOnly(), routedPorts())
	check := func(name string, js []byte, plan RoutedPlan, want string) {
		t.Helper()
		err := EnforcedRouted(js, rtBridge, nil, &plan)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (wanted %q)", name, err, want)
		}
	}
	all, only := read("testdata/nft-list-routed.json"), read("testdata/nft-list-routed-only.json")
	// The set lacks a machine, has one more, or is gone.
	check("a machine that is not in the set", enc(all), PlanOf(Routed{}, append(routedPorts(), Port{Name: "wp1111111111", MAC: "00:16:3e:00:00:01", Address: "10.99.10.4"})), "holds")
	check("a machine that left", enc(all), PlanOf(Routed{}, routedPorts()[:1]), "holds")
	check("no set", []byte(strings.ReplaceAll(string(enc(all)), "peers_iso0a1b2c3d", "peers_other")), planAll, "no set")
	// The rules: the final drop gone or an accept, a pair gone, the order changed, a rule that is not in force.
	rules := forwardRules(all)
	last := rules[len(rules)-1]
	cut := func(items []map[string]any, i int) []map[string]any {
		return append(append([]map[string]any(nil), items[:i]...), items[i+1:]...)
	}
	check("the drop of the rest is gone", enc(cut(all, last)), planAll, "no rule")
	acc := append([]map[string]any(nil), all...)
	acc[last] = map[string]any{"rule": func() map[string]any {
		r := map[string]any{}
		for k, v := range all[last]["rule"].(map[string]any) {
			r[k] = v
		}
		expr := append([]any(nil), r["expr"].([]any)...)
		expr[len(expr)-1] = map[string]any{"accept": nil}
		r["expr"] = expr
		return r
	}()}
	check("the drop of the rest is an accept", enc(acc), planAll, "no rule")
	onlyRules := forwardRules(only)
	check("a pair is gone", enc(cut(only, onlyRules[len(onlyRules)-2])), planOnly, "no rule")
	swapped := append([]map[string]any(nil), only...)
	a, b := onlyRules[len(onlyRules)-2], onlyRules[len(onlyRules)-1]
	swapped[a], swapped[b] = only[b], only[a]
	check("the drop before the last pair", enc(swapped), planOnly, "")
	long := sampleOnly()
	long.Rules = append(append([]PeerRule(nil), long.Rules...), PeerRule{ID: "pr_000000ff", Action: "allow", From: rtA, To: rtB, Proto: "udp", Ports: []PortRange{{From: 53}}})
	check("a rule that is not in force", enc(only), PlanOf(long, routedPorts()), "udp dport 53")
	// A table that has no routed rules at all does not pass for one that has.
	nr, err := os.ReadFile("testdata/nft-list.json")
	if err != nil {
		t.Fatal(err)
	}
	check("a table with no routed rules", nr, planAll, "")
}

func newRoutedServer(t *testing.T, dir string) (*Server, *isolatetest.NFT, *isolatetest.Forwarding, *isolatetest.Switch, *links) {
	t.Helper()
	l := newLinks()
	f := &isolatetest.NFT{}
	fw, sw := isolatetest.NewForwarding(), isolatetest.NewSwitch()
	if dir == "" {
		dir = t.TempDir()
	}
	s := &Server{NFT: f, StateDir: dir, Heal: -1, Links: l.get, Watch: func(context.Context) <-chan struct{} { return l.ev }, PortWait: 300 * time.Millisecond, Switch: sw, Forwarding: fw}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, f, fw, sw, l
}

func listed(t *testing.T, f *isolatetest.NFT) string {
	t.Helper()
	b, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRoutedMakesTheRulesAndThenTheSwitchAndTakesThemAwayInTheOtherOrder(t *testing.T) {
	ctx := context.Background()
	s, f, fw, _, _ := newRoutedServer(t, "")
	if r := s.Do(ctx, Request{Op: "add", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "ports", Bridge: rtBridge, Ports: routedPorts()}); !r.OK {
		t.Fatal(r.Error)
	}
	// The network is not made yet: the answer says so, and the switch is not touched; the rules are in (they route nothing without it).
	r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}})
	if r.OK || !strings.Contains(r.Error, "does not exist") {
		t.Fatalf("%+v", r)
	}
	if len(fw.Sets()) != 0 {
		t.Errorf("the switch of an interface that is not there was written: %v", fw.Sets())
	}
	fw.AddInterface(rtBridge)
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !r.OK {
		t.Fatal(r.Error)
	}
	if !fw.On(rtBridge) {
		t.Fatal("the switch is off")
	}
	if !strings.Contains(listed(t, f), "peers_iso0a1b2c3d") {
		t.Error("no rules")
	}
	// In order: the script that has the rules was applied before the switch was written. (The fake records the switch in order; the scripts
	// are the firewall's.)
	scripts := f.Scripts()
	if !strings.Contains(scripts[len(scripts)-1], "peers_iso0a1b2c3d") {
		t.Errorf("the last script has no routed rules")
	}
	// A check says it is in force.
	if r := s.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	// Away: the switch goes off, then the rules go.
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	if fw.On(rtBridge) {
		t.Error("the switch is still on")
	}
	if strings.Contains(listed(t, f), "peers_") {
		t.Error("the rules are still there")
	}
	if !equalStrings(fw.Sets(), []string{rtBridge + " on", rtBridge + " off"}) {
		t.Errorf("%v", fw.Sets())
	}
	// A bridge that was never routed is left alone: its switch is not read or written (it is Incus's, and the host's).
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge}); !r.OK || len(fw.Sets()) != 2 {
		t.Errorf("%+v %v", r, fw.Sets())
	}
}

func equalStrings(a, b []string) bool { return reflect.DeepEqual(a, b) }

func TestRoutedRefusesWhatIsNotItsToHold(t *testing.T) {
	ctx := context.Background()
	s, _, fw, _, _ := newRoutedServer(t, "")
	fw.AddInterface(rtBridge)
	if got := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); got.OK {
		t.Error("a bridge that is not added: accepted")
	}
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	for name, r := range map[string]Request{
		"a name that is not ours":  {Op: "routed", Bridge: "incusbr0", Routed: &Routed{}},
		"a name that is a path":    {Op: "routed", Bridge: "../all", Routed: &Routed{}},
		"a list that is not valid": {Op: "routed", Bridge: rtBridge, Routed: &Routed{Only: true, Rules: []PeerRule{{ID: "x", From: "x", To: "y"}}}},
	} {
		if got := s.Do(ctx, r); got.OK {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(fw.Sets()) != 0 {
		t.Errorf("a switch was written for a refused request: %v", fw.Sets())
	}
	// A program that was made without the switch holds no routed peers, and says what is missing.
	s2 := &Server{NFT: &isolatetest.NFT{}, StateDir: t.TempDir(), Heal: -1}
	if err := s2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	s2.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	if r := s2.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); r.OK || !strings.Contains(r.Error, "forwarding") {
		t.Errorf("%+v", r)
	}
	if r := s2.Do(ctx, Request{Op: "features"}); len(r.Features.RoutedMissing) != 1 || !strings.Contains(r.Features.RoutedMissing[0], FeatSysctl) {
		t.Errorf("%+v", r.Features)
	}
}

func TestFeaturesNameWhatRoutedPeersLack(t *testing.T) {
	ctx := context.Background()
	s, f, fw, _, _ := newRoutedServer(t, "")
	if r := s.Do(ctx, Request{Op: "features"}); !r.OK || len(r.Features.RoutedMissing) != 0 {
		t.Fatalf("%+v", r)
	}
	// The switch can't be written (the unit has /proc/sys read-only): named, with what to change.
	fw.SetReadOnly(errors.New("read-only file system"))
	r := s.Do(ctx, Request{Op: "features"})
	if len(r.Features.RoutedMissing) != 1 || !strings.Contains(r.Features.RoutedMissing[0], "read-only file system") {
		t.Errorf("%v", r.Features.RoutedMissing)
	}
	fw.SetReadOnly(nil)
	f.Lacking = map[string]bool{FeatForwardSets: true}
	r = s.Do(ctx, Request{Op: "features"})
	if len(r.Features.RoutedMissing) != 1 || !strings.HasPrefix(r.Features.RoutedMissing[0], FeatForwardSets+" (") {
		t.Errorf("%v", r.Features.RoutedMissing)
	}
	// The probes are scripts the firewall takes.
	g := &isolatetest.NFT{}
	for _, p := range RoutedProbes {
		if err := g.Check(ctx, p.Script); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

func TestTheSwitchIsMadeAgainWhenIncusSetsTheNetworkUp(t *testing.T) {
	ctx := context.Background()
	s, _, fw, _, l := newRoutedServer(t, "")
	fw.AddInterface(rtBridge)
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !r.OK {
		t.Fatal(r.Error)
	}
	// Incus sets the network up again and writes its own value (ipv4.routing=false: off). The check that comes before a machine starts sees it and
	// puts it right: it is this program's own setting.
	fw.Reset(rtBridge)
	if r := s.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK || !fw.On(rtBridge) {
		t.Fatalf("%+v on=%v", r, fw.On(rtBridge))
	}
	// And so does an event of the watcher, with nobody asking.
	fw.Reset(rtBridge)
	go s.Serve(ctx, nopListener{})
	l.poke()
	deadline := time.Now().Add(2 * time.Second)
	for !fw.On(rtBridge) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fw.On(rtBridge) {
		t.Error("the watcher left the switch off")
	}
	// The interface is gone (the network was deleted and is made again): the sweep leaves it, and the next event makes the switch when it is back.
	fw.RemoveInterface(rtBridge)
	l.poke()
	time.Sleep(50 * time.Millisecond)
	fw.AddInterface(rtBridge)
	l.poke()
	deadline = time.Now().Add(2 * time.Second)
	for !fw.On(rtBridge) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fw.On(rtBridge) {
		t.Error("a network that came back has no switch")
	}
}

func TestRoutedAndItsPortsSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, _, fw, _, _ := newRoutedServer(t, dir)
	fw.AddInterface(rtBridge)
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	s.Do(ctx, Request{Op: "ports", Bridge: rtBridge, Ports: routedPorts()})
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !r.OK {
		t.Fatal(r.Error)
	}
	// The program restarts with the machines running: the rules come back from the kept list, with the machines' addresses, and the switch is
	// turned on again at once (a network that exists).
	f2 := &isolatetest.NFT{}
	fw2 := isolatetest.NewForwarding()
	fw2.AddInterface(rtBridge)
	s2 := &Server{NFT: f2, StateDir: dir, Heal: -1, Links: newLinks().get, Switch: isolatetest.NewSwitch(), Forwarding: fw2}
	if err := s2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed(t, f2), `"elem": ["10.99.10.2", "10.99.10.3"]`) && !strings.Contains(listed(t, f2), `10.99.10.2`) {
		t.Errorf("the machines' addresses are not in the table: %s", listed(t, f2))
	}
	if !fw2.On(rtBridge) {
		t.Error("the switch is not on after a restart")
	}
	if r := s2.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	// A program that has no switch to write drops the kept routed peers, and says so (it holds none).
	s3 := &Server{NFT: &isolatetest.NFT{}, StateDir: dir, Heal: -1}
	if err := s3.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if r := s3.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
}

func TestTheMachinesAddressesAreInTheSetAsPortsComeAndGo(t *testing.T) {
	ctx := context.Background()
	s, f, fw, _, _ := newRoutedServer(t, "")
	fw.AddInterface(rtBridge)
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !r.OK {
		t.Fatal(r.Error)
	}
	if strings.Contains(listed(t, f), "10.99.10.2") {
		t.Fatal("an address with no machine")
	}
	if r := s.Do(ctx, Request{Op: "ports", Bridge: rtBridge, Ports: routedPorts()}); !r.OK {
		t.Fatal(r.Error)
	}
	for _, a := range []string{"10.99.10.2", "10.99.10.3"} {
		if !strings.Contains(listed(t, f), a) {
			t.Errorf("%s is not in the set", a)
		}
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	// One machine is gone (destroyed): its address goes with it, and the check agrees.
	if r := s.Do(ctx, Request{Op: "ports", Bridge: rtBridge, Ports: routedPorts()[:1]}); !r.OK {
		t.Fatal(r.Error)
	}
	if strings.Contains(listed(t, f), "10.99.10.3") || !strings.Contains(listed(t, f), "10.99.10.2") {
		t.Errorf("the set after a machine left:\n%s", listed(t, f))
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	// A bridge that is removed takes its routed peers with it: no rules, no record, and the next start does not bring them back.
	if r := s.Do(ctx, Request{Op: "remove", Bridge: rtBridge}); !r.OK {
		t.Fatal(r.Error)
	}
	if strings.Contains(listed(t, f), "peers_") {
		t.Error("rules of a removed bridge")
	}
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	if strings.Contains(listed(t, f), "peers_") {
		t.Error("a bridge that is added again has the routed peers of the one that was removed")
	}
}

func TestCheckPortWantsTheIsolatedFlagOfARoutedBridge(t *testing.T) {
	ctx := context.Background()
	s, _, fw, sw, l := newRoutedServer(t, "")
	fw.AddInterface(rtBridge)
	s.Do(ctx, Request{Op: "add", Bridge: rtBridge})
	s.Do(ctx, Request{Op: "ports", Bridge: rtBridge, Ports: routedPorts()})
	go s.Serve(ctx, nopListener{})
	l.add("wp0123456789")
	// A filtered bridge: the flag is not asked.
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: rtBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatalf("a bridge that is not routed: %s", r.Error)
	}
	if r := s.Do(ctx, Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !r.OK {
		t.Fatal(r.Error)
	}
	// Routed, and Incus did not isolate the port: the machine reaches its peers round the host. Not held.
	r := s.Do(ctx, Request{Op: "checkport", Bridge: rtBridge, Name: "wp0123456789"})
	if r.OK || !strings.Contains(r.Error, "security.port_isolation") {
		t.Fatalf("%+v", r)
	}
	sw.SetIsolated("wp0123456789", true)
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: rtBridge, Name: "wp0123456789"}); !r.OK {
		t.Fatal(r.Error)
	}
}

func TestProcForwardingWritesTheOneFileOfTheOneBridge(t *testing.T) {
	root := t.TempDir()
	p := ProcForwarding{Root: root}
	for _, d := range []string{"all", "default", "lo", rtBridge} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, d, "forwarding"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if on, err := p.Get(rtBridge); err != nil || on {
		t.Fatalf("%v %v", on, err)
	}
	if err := p.Set(rtBridge, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := p.Get(rtBridge); !on {
		t.Fatal("not on")
	}
	// Nothing else was written: not the global switch, not the default for new interfaces, not another interface.
	for _, d := range []string{"all", "default", "lo"} {
		if b, _ := os.ReadFile(filepath.Join(root, d, "forwarding")); string(b) != "0\n" {
			t.Errorf("%s was written: %q", d, b)
		}
	}
	if err := p.Set(rtBridge, false); err != nil {
		t.Fatal(err)
	}
	if on, _ := p.Get(rtBridge); on {
		t.Fatal("not off")
	}
	// A name that is not a bridge of ours is not a path to anything; an interface that is not there is not a file to make.
	for _, n := range []string{"all", "default", "lo", "../all", "iso0a1b2c3d/../../x", "", "iso0a1b2c3"} {
		if err := p.Set(n, true); err == nil {
			t.Errorf("Set(%q) accepted", n)
		}
		if _, err := p.Get(n); err == nil {
			t.Errorf("Get(%q) accepted", n)
		}
	}
	if err := p.Set("isoffffffff", true); !errors.Is(err, ErrNoInterface) {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "isoffffffff")); err == nil {
		t.Error("a file was made for an interface that is not there")
	}
	if _, err := p.Get("isoffffffff"); !errors.Is(err, ErrNoInterface) {
		t.Errorf("%v", err)
	}
	if err := p.Writable(); err != nil {
		t.Errorf("%v", err)
	}
	if err := (ProcForwarding{Root: filepath.Join(root, "none")}).Writable(); err == nil || !strings.Contains(err.Error(), "ProtectKernelTunables") {
		t.Errorf("%v", err)
	}
}

func TestARequestThatListsAFullBridgeOfPortsIsNotCutShort(t *testing.T) {
	// 253 ports are about 30 kB of JSON; the line used to be read to 4 kB, which cut every list of more than a few dozen machines.
	s, _, _, _, _ := newRoutedServer(t, "")
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Serve(ctx, ln)
	c := NewClient(sock)
	if err := c.Add(ctx, rtBridge); err != nil {
		t.Fatal(err)
	}
	var ports []Port
	for i := 2; i <= 254; i++ {
		ports = append(ports, Port{Name: fmt.Sprintf("wp%010x", i), MAC: fmt.Sprintf("00:16:3e:00:%02x:%02x", i/256, i%256), Address: fmt.Sprintf("10.99.10.%d", i)})
	}
	if err := c.Ports(ctx, rtBridge, ports); err != nil {
		t.Fatalf("a full bridge: %v", err)
	}
}

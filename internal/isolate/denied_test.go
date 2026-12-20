package isolate_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	. "github.com/moriyoshi/wei/internal/isolate"
)

// testdata/nft-list-denied.json is the real output of nft 1.0.9 (`nft -j list table`) of a bridge `br0` of two isolated machines in a namespace of its own, with the chain that
// denies (the same rules as denyRules, the bridge's name br0), after machine 10.99.0.2 tried TCP ports 8080 and 5432 (twice) of 10.99.0.3, sent it a UDP datagram to 9001
// and two pings, and 10.99.0.3 one ping to it. Nothing in this file was made by hand.
func TestDeniedIsReadFromTheListsOfTheTable(t *testing.T) {
	real, err := os.ReadFile("testdata/nft-list-denied.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := DeniedOf(real, "br0")
	if err != nil {
		t.Fatal(err)
	}
	type k struct {
		src, dst, proto string
		port            int
	}
	got := map[k]uint64{}
	for _, e := range d.Entries {
		got[k{e.Src, e.Dst, e.Proto, e.Port}] = e.Packets
		if e.Expires <= 0 || e.Expires > DeniedTimeout {
			t.Errorf("%+v: the time left is not within the timeout", e)
		}
	}
	want := map[k]uint64{
		{"10.99.0.2", "10.99.0.3", "tcp", 8080}: 1, {"10.99.0.2", "10.99.0.3", "tcp", 5432}: 2, {"10.99.0.2", "10.99.0.3", "udp", 9001}: 1,
		{"10.99.0.2", "10.99.0.3", "icmp", 0}: 2, {"10.99.0.3", "10.99.0.2", "icmp", 0}: 1,
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", d)
	}
	for key, n := range want {
		if got[key] != n {
			t.Errorf("%+v: %d, wanted %d", key, got[key], n)
		}
	}
	if d.Full {
		t.Error("a list that has five of a thousand is not full")
	}
	// the order is the machines', not the table's: sender, receiver, protocol, port
	if d.Entries[0].Proto != "icmp" || d.Entries[len(d.Entries)-1].Src != "10.99.0.3" {
		t.Errorf("%+v", d.Entries)
	}
	// another bridge has nothing, and a table that is not a firewall's answer is an error
	if o, err := DeniedOf(real, "iso0a1b2c3d"); err != nil || len(o.Entries) != 0 {
		t.Errorf("%+v %v", o, err)
	}
	if _, err := DeniedOf([]byte("{"), "br0"); err == nil {
		t.Error("garbage was read")
	}
	// What is in a list is only what the kernel read in the headers: an element whose address is not IPv4, or that has no protocol, is not an entry.
	bad := strings.NewReplacer(`"10.99.0.3", "tcp", 8080`, `"::1", "tcp", 8080`, `"10.99.0.3", "udp", 9001`, `"10.99.0.3", {"x": 1}, 9001`).Replace(string(real))
	o, err := DeniedOf([]byte(bad), "br0")
	if err != nil || len(o.Entries) != len(want)-2 {
		t.Errorf("%d entries, wanted %d: %+v %v", len(o.Entries), len(want)-2, o.Entries, err)
	}
}

func TestAListThatIsFullSaysSo(t *testing.T) {
	var doc map[string]any
	real, _ := os.ReadFile("testdata/nft-list-denied.json")
	if err := json.Unmarshal(real, &doc); err != nil {
		t.Fatal(err)
	}
	for _, it := range doc["nftables"].([]any) {
		if s, ok := it.(map[string]any)["set"].(map[string]any); ok && s["name"] == "denied_np_br0" {
			s["size"] = 2 // the two elements of the list fill it
		}
	}
	b, _ := json.Marshal(doc)
	d, err := DeniedOf(b, "br0")
	if err != nil || !d.Full {
		t.Errorf("%+v %v", d, err)
	}
}

func TestTheServerAnswersWhatWasDeniedAndTheFakeListsItAsNftDoes(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatal(got.Error)
	}
	if got := r.do(Request{Op: "denied", Bridge: rtBridge}); !got.OK || got.Denied == nil || len(got.Denied.Entries) != 0 {
		t.Fatalf("%+v", got)
	}
	r.nft.AddDenied(rtBridge, "10.99.10.3", "10.99.10.2", "tcp", 5432, 3, 590)
	r.nft.AddDenied(rtBridge, "10.99.10.3", "10.99.10.2", "tcp", 5432, 2, 599) // the same tuple again: it adds up, and its time starts again
	r.nft.AddDenied(rtBridge, "10.99.10.2", "10.99.10.3", "icmp", 0, 1, 580)
	got := r.do(Request{Op: "denied", Bridge: rtBridge})
	if !got.OK || len(got.Denied.Entries) != 2 {
		t.Fatalf("%+v", got)
	}
	if e := got.Denied.Entries[0]; e.Src != "10.99.10.2" || e.Proto != "icmp" || e.Port != 0 || e.Packets != 1 || e.Expires != 580 {
		t.Errorf("%+v", e)
	}
	if e := got.Denied.Entries[1]; e.Src != "10.99.10.3" || e.Dst != "10.99.10.2" || e.Proto != "tcp" || e.Port != 5432 || e.Packets != 5 || e.Expires != 599 {
		t.Errorf("%+v", e)
	}
	// the check sees a list that is not the plan's, and a chain that has been changed to let something through
	if got := r.do(Request{Op: "check", Bridge: rtBridge}); !got.OK {
		t.Fatal(got.Error)
	}
	if got := r.do(Request{Op: "denied", Bridge: "incusbr0"}); got.OK {
		t.Error("the lists of a bridge that is not ours")
	}
	// the jump to the chain that denies counts what no rule let through: it is the bridge's dropped packets
	r.nft.AddDropped(rtBridge, 9, 540)
	if st := r.do(Request{Op: "stats", Bridge: rtBridge}); st.Stats.DroppedPackets != 9 || st.Stats.DroppedBytes != 540 {
		t.Errorf("%+v", st.Stats)
	}
}

func TestEnforcedSeesTheChainThatDeniesChanged(t *testing.T) {
	real, err := os.ReadFile("testdata/nft-list-routed-only.json")
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanOf(sampleOnly(), routedPorts())
	if err := EnforcedRouted(real, rtBridge, nil, &plan); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Nftables []map[string]any `json:"nftables"`
	}
	if err := json.Unmarshal(real, &doc); err != nil {
		t.Fatal(err)
	}
	enc := func(items []map[string]any) []byte {
		b, _ := json.Marshal(map[string]any{"nftables": items})
		return b
	}
	chainRules := func() (idx []int) {
		for i, it := range doc.Nftables {
			if r, ok := it["rule"].(map[string]any); ok && r["chain"] == "deny_"+rtBridge {
				idx = append(idx, i)
			}
		}
		return idx
	}
	if len(chainRules()) != 4 {
		t.Fatalf("the chain that denies has %d rules", len(chainRules()))
	}
	check := func(name string, items []map[string]any, want string) {
		t.Helper()
		if err := EnforcedRouted(enc(items), rtBridge, nil, &plan); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (wanted %q)", name, err, want)
		}
	}
	without := func(i int) []map[string]any {
		return append(append([]map[string]any(nil), doc.Nftables[:i]...), doc.Nftables[i+1:]...)
	}
	rules := chainRules()
	check("the reset is gone", without(rules[2]), "has 3 rules")
	check("the drop that ends the chain is gone", without(rules[3]), "has 3 rules")
	acc := append([]map[string]any(nil), doc.Nftables...)
	acc[rules[3]] = map[string]any{"rule": func() map[string]any {
		r := map[string]any{}
		for k, v := range doc.Nftables[rules[3]]["rule"].(map[string]any) {
			r[k] = v
		}
		r["expr"] = []any{map[string]any{"accept": nil}}
		return r
	}()}
	check("the chain accepts what it should drop", acc, "has not the rule")
	// the list that does not fill itself, or is not there, or the chain that is not
	for _, c := range []struct{ name, from, to, want string }{
		{"a list that is smaller", `"size":1024`, `"size":8`, "of size 8"},
		{"a list with no timeout", `"flags":["timeout","dynamic"]`, `"flags":["timeout"]`, "flags"},
		{"no list", `"name":"denied_np_` + rtBridge + `"`, `"name":"other_np"`, "no set denied_np_"},
		{"no chain", `"name":"deny_` + rtBridge + `","table"`, `"name":"other","table"`, "no chain"},
	} {
		js := strings.Replace(string(enc(doc.Nftables)), c.from, c.to, 1)
		if js == string(enc(doc.Nftables)) {
			t.Fatalf("%s: %q is not in the listing", c.name, c.from)
		}
		if err := EnforcedRouted([]byte(js), rtBridge, nil, &plan); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (wanted %q)", c.name, err, c.want)
		}
	}
}

func TestThePlanDeniesWithAChainThatResetsTCPAndListsTheRest(t *testing.T) {
	br := []string{rtBridge}
	s := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(Routed{Only: true}, routedPorts())})
	for _, want := range []string{
		"chain deny_iso0a1b2c3d {",
		"ct state new meta l4proto { tcp, udp } limit rate 200/second burst 400 packets update @denied_iso0a1b2c3d { ip saddr . ip daddr . meta l4proto . th dport timeout 10m }",
		"meta l4proto tcp limit rate 20/second burst 40 packets counter reject with tcp reset",
		`iifname "iso0a1b2c3d" oifname "iso0a1b2c3d" counter jump deny_iso0a1b2c3d`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q:\n%s", want, s)
		}
	}
	// The chain ends in a drop, and nothing in it accepts: a full list, a limit that is over and a protocol with no reset are all dropped.
	i := strings.Index(s, "chain deny_iso0a1b2c3d {")
	chain := s[i : i+strings.Index(s[i:], "\t}\n")]
	if strings.Contains(chain, "accept") || !strings.HasSuffix(strings.TrimSpace(chain), "counter drop") {
		t.Errorf("the chain that denies:\n%s", chain)
	}
	// An open bridge with no deny rule is what it was: no list, no chain.
	if o := ScriptRouted(br, nil, map[string]RoutedPlan{rtBridge: PlanOf(Routed{}, routedPorts())}); strings.Contains(o, "denied_") || strings.Contains(o, "deny_") || strings.Contains(o, "reject") {
		t.Errorf("the default has a list:\n%s", o)
	}
	// What the host sends to a bridge is not changed by it: the reset of a forwarded packet does not pass the output chain (measured), so nothing there lets an answer through.
	if strings.Contains(s[strings.Index(s, "chain output"):], "established") {
		t.Errorf("the output chain of a bridge with no transparent way out lets answers through:\n%s", s)
	}
}

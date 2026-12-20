package isolate_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

// sampleTransparent is the configuration of testdata/nft-list-transparent.json, which is the real output of nft 1.1.3 for
// Script of [iso9f8e7d6c iso0a1b2c3d] with this on iso0a1b2c3d.
func sampleTransparent() map[string]Transparent {
	return map[string]Transparent{"iso0a1b2c3d": {Gateway: "10.99.10.1", Port: 3129, DNSPort: 5300,
		Cards: []Card{{MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}, {MAC: "00:16:3e:11:22:33", Address: "10.99.10.3"}}}}
}

func TestValidBridgeIsExactlyWhatTheDaemonNames(t *testing.T) {
	for n, want := range map[string]bool{"iso0a1b2c3d": true, "isoffffffff": true, "iso0A1B2C3D": false, "iso0a1b2c3": false, "iso0a1b2c3de": false, "prv0a1b2c3d": false,
		"": false, "iso0a1b2c3d\n": false, "incusbr0": false, "iso0a1b2c3d; flush ruleset": false, `iso0a1b2c3d" }`: false} {
		if got := ValidBridge(n); got != want {
			t.Errorf("ValidBridge(%q) = %v", n, got)
		}
	}
}

func TestScriptHasTheThreeChainsAndTheSet(t *testing.T) {
	s := Script([]string{"iso9f8e7d6c", "iso0a1b2c3d"}, nil)
	for _, want := range []string{
		"add table inet wei_isolate\ndelete table inet wei_isolate\n", // one transaction that replaces the table whether or not it was there
		`elements = { "iso0a1b2c3d", "iso9f8e7d6c" }`,
		"hook input priority -100", "hook forward priority -100", "hook output priority -100",
		"iifname @bridges counter drop", "oifname @bridges counter drop",
		// Frames between machines of one bridge pass the forward hook when br_netfilter is loaded; they must not be dropped.
		`iifname "iso0a1b2c3d" oifname != "iso0a1b2c3d" counter drop`, `oifname "iso9f8e7d6c" iifname != "iso9f8e7d6c" counter drop`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "iifname @bridges counter drop\n\t\toifname @bridges") {
		t.Error("the forward chain drops by the set: that drops the frames between peers when br_netfilter is loaded")
	}
	if strings.Contains(Script(nil, nil), "elements") {
		t.Error("an empty set has no elements line")
	}
	// A kernel without nat can isolate: nothing of the transparent way out is in a script that has none.
	for _, bad := range []string{"nat", "redirect", "cards", "ct state"} {
		if strings.Contains(s, bad) {
			t.Errorf("a script with no transparent way out says %q", bad)
		}
	}
	// Nothing of it touches any other table or the whole rule set.
	for _, bad := range []string{"flush", "ruleset", "table ip ", "table inet incus"} {
		if strings.Contains(s, bad) {
			t.Errorf("the script says %q", bad)
		}
	}
}

// The redirect and the rules around it, written out: what is sent to the daemon, what is left alone (the bridge's own subnet,
// which carries the peers' traffic when br_netfilter is loaded), and who may send to the gateway.
func TestScriptOfATransparentBridge(t *testing.T) {
	s := Script([]string{"iso9f8e7d6c", "iso0a1b2c3d"}, sampleTransparent())
	for _, want := range []string{
		"type nat hook prerouting priority -100",
		`iifname "iso0a1b2c3d" ip daddr 10.99.10.1 udp dport 53 counter redirect to :5300`,
		`iifname "iso0a1b2c3d" ip daddr 10.99.10.1 tcp dport 53 counter redirect to :5300`,
		`iifname "iso0a1b2c3d" ip daddr != 10.99.10.0/24 udp dport 53 counter redirect to :5300`,
		`iifname "iso0a1b2c3d" ip daddr != 10.99.10.0/24 tcp dport 53 counter redirect to :5300`,
		`iifname "iso0a1b2c3d" ip daddr != 10.99.10.0/24 meta l4proto tcp counter redirect to :3129`,
		`iifname "iso0a1b2c3d" ip daddr 10.99.10.1 ether saddr . ip saddr @cards tcp dport 3129 counter accept`,
		`iifname "iso0a1b2c3d" ip daddr 10.99.10.1 ether saddr . ip saddr @cards tcp dport 5300 counter accept`,
		`iifname "iso0a1b2c3d" ip daddr 10.99.10.1 ether saddr . ip saddr @cards udp dport 5300 counter accept`,
		`elements = { 00:16:3e:aa:bb:cc . 10.99.10.2, 00:16:3e:11:22:33 . 10.99.10.3 }`,
		`oifname "iso0a1b2c3d" ct state established,related counter accept`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q:\n%s", want, s)
		}
	}
	// The other bridge has none of it, and everything that is not accepted at the gateway is dropped after the accepts.
	if strings.Contains(s, `iifname "iso9f8e7d6c" ip daddr`) {
		t.Error("a bridge with no transparent way out has rules for one")
	}
	if i, j := strings.LastIndex(s, "tcp dport 5300 counter accept"), strings.Index(s, "iifname @bridges counter drop"); i > j {
		t.Error("the drop of everything else comes before an accept")
	}
	// Forward still drops what the host would route out: the redirected traffic is local, so nothing is forwarded.
	if !strings.Contains(s, `iifname "iso0a1b2c3d" oifname != "iso0a1b2c3d" counter drop`) {
		t.Error("forward does not drop the routed traffic of a transparent bridge")
	}
}

func TestTransparentIsValidatedBecauseItEndsUpInARule(t *testing.T) {
	good := sampleTransparent()["iso0a1b2c3d"]
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	mut := func(f func(*Transparent)) Transparent {
		c := good
		c.Cards = append([]Card(nil), good.Cards...)
		f(&c)
		return c
	}
	for name, tr := range map[string]Transparent{
		"a gateway that is not 10.99.N.1": mut(func(c *Transparent) { c.Gateway = "10.99.10.2" }),
		"a gateway of another network":    mut(func(c *Transparent) { c.Gateway = "192.168.1.1" }),
		"a gateway that is a rule":        mut(func(c *Transparent) { c.Gateway = "10.99.10.1 counter accept" }),
		"a low port":                      mut(func(c *Transparent) { c.Port = 80 }),
		"the same port twice":             mut(func(c *Transparent) { c.DNSPort = c.Port }),
		"a MAC in capitals":               mut(func(c *Transparent) { c.Cards[0].MAC = "00:16:3E:AA:BB:CC" }),
		"a MAC that is a rule":            mut(func(c *Transparent) { c.Cards[0].MAC = "00:16:3e:aa:bb:cc } ; flush ruleset ; {" }),
		"the gateway as a card":           mut(func(c *Transparent) { c.Cards[0].Address = "10.99.10.1" }),
		"an address of another subnet":    mut(func(c *Transparent) { c.Cards[0].Address = "10.99.11.2" }),
		"the broadcast address":           mut(func(c *Transparent) { c.Cards[0].Address = "10.99.10.255" }),
		"an address twice":                mut(func(c *Transparent) { c.Cards[1].Address = c.Cards[0].Address }),
		"a MAC twice":                     mut(func(c *Transparent) { c.Cards[1].MAC = c.Cards[0].MAC }),
	} {
		if err := tr.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func normalise(t *testing.T, b []byte) []any {
	t.Helper()
	var doc struct {
		Nftables []any `json:"nftables"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	// The version of the program that listed it is not what the table is (the files are from the nft of the podman image, 1.1.3, and of the
	// computer the routed ones were made on, 1.0.9).
	doc.Nftables = slices.DeleteFunc(doc.Nftables, func(e any) bool { m, ok := e.(map[string]any); return ok && m["metainfo"] != nil })
	var strip func(v any) any
	strip = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			delete(x, "handle")
			for k, e := range x {
				x[k] = strip(e)
			}
			// nft lists the elements of a set in the order of its hash table, which is not the order of the script.
			if el, ok := x["elem"].([]any); ok {
				sort.Slice(el, func(i, j int) bool { return string(mustJSON(el[i])) < string(mustJSON(el[j])) })
			}
		case []any:
			for i, e := range x {
				x[i] = strip(e)
			}
		}
		return v
	}
	return strip(doc.Nftables).([]any)
}

// The fake firewall lists a script in the shape nft does: this holds it to the real output, so that the tests that use the
// fake mean something about the real program.
func TestTheFakeFirewallListsAsNftDoes(t *testing.T) {
	for _, c := range []struct {
		file    string
		bridges []string
		tr      map[string]Transparent
	}{
		{"testdata/nft-list.json", []string{"iso9f8e7d6c", "iso0a1b2c3d"}, nil},
		{"testdata/nft-list-transparent.json", []string{"iso9f8e7d6c", "iso0a1b2c3d"}, sampleTransparent()},
	} {
		real, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		f := &isolatetest.NFT{}
		if err := f.Apply(context.Background(), Script(c.bridges, c.tr)); err != nil {
			t.Fatal(err)
		}
		got, err := f.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if g, w := normalise(t, got), normalise(t, real); !reflect.DeepEqual(g, w) {
			gb, _ := json.MarshalIndent(g, "", " ")
			wb, _ := json.MarshalIndent(w, "", " ")
			t.Errorf("%s: the fake lists\n%s\nnft lists\n%s", c.file, gb, wb)
		}
	}
}

func TestEnforcedReadsTheRealOutput(t *testing.T) {
	b, err := os.ReadFile("testdata/nft-list.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, br := range []string{"iso0a1b2c3d", "iso9f8e7d6c"} {
		if err := Enforced(b, br, nil); err != nil {
			t.Errorf("%s: %v", br, err)
		}
	}
	if err := Enforced(b, "isoaaaaaaaa", nil); err == nil || !strings.Contains(err.Error(), "not in the set") {
		t.Errorf("a bridge that is not in the set: %v", err)
	}
	if err := Enforced([]byte("nonsense"), "iso0a1b2c3d", nil); err == nil {
		t.Error("nonsense")
	}
	if err := Enforced([]byte(`{"nftables":[]}`), "iso0a1b2c3d", nil); err == nil || !strings.Contains(err.Error(), "not in the firewall") {
		t.Errorf("no table: %v", err)
	}
	// A table of the same name that does not do the job: a chain that accepts, or sits after the firewall's own, or lacks a rule.
	mutate := func(b []byte, f func(items []map[string]any)) []byte {
		var doc struct {
			Nftables []map[string]any `json:"nftables"`
		}
		_ = json.Unmarshal(b, &doc)
		f(doc.Nftables)
		out, _ := json.Marshal(doc)
		return out
	}
	chainOf := func(name string, f func(c map[string]any)) func([]map[string]any) {
		return func(items []map[string]any) {
			for _, it := range items {
				if c, ok := it["chain"].(map[string]any); ok && c["name"] == name {
					f(c)
				}
			}
		}
	}
	ruleOf := func(chain string, f func(items []map[string]any, i int)) func([]map[string]any) {
		return func(items []map[string]any) {
			for i, it := range items {
				if r, ok := it["rule"].(map[string]any); ok && r["chain"] == chain {
					f(items, i)
				}
			}
		}
	}
	for desc, js := range map[string][]byte{
		"a chain at the filter priority": mutate(b, chainOf("input", func(c map[string]any) { c["prio"] = 0 })),
		"a chain with another hook":      mutate(b, chainOf("forward", func(c map[string]any) { c["hook"] = "prerouting" })),
		"a rule that accepts": mutate(b, ruleOf("output", func(items []map[string]any, i int) {
			items[i]["rule"].(map[string]any)["expr"] = []any{map[string]any{"accept": nil}}
		})),
		"the output rule missing": mutate(b, ruleOf("output", func(items []map[string]any, i int) { items[i] = map[string]any{} })),
	} {
		if err := Enforced(js, "iso0a1b2c3d", nil); err == nil {
			t.Errorf("%s: accepted", desc)
		}
	}

	// The transparent way out, against the real output.
	tb, err := os.ReadFile("testdata/nft-list-transparent.json")
	if err != nil {
		t.Fatal(err)
	}
	tr := sampleTransparent()["iso0a1b2c3d"]
	if err := Enforced(tb, "iso0a1b2c3d", &tr); err != nil {
		t.Fatalf("the real table of a transparent bridge: %v", err)
	}
	if err := Enforced(tb, "iso9f8e7d6c", nil); err != nil {
		t.Errorf("the plain bridge in the same table: %v", err)
	}
	// What is wrong with it, one thing at a time. Each is a machine that would escape, or be cut off.
	other := tr
	other.Port = 3130
	other.Cards = append(append([]Card(nil), tr.Cards...), Card{MAC: "00:16:3e:44:55:66", Address: "10.99.10.4"})
	for desc, c := range map[string]struct {
		js  []byte
		tr  Transparent
		hit string
	}{
		"a port that is not the one asked": {tb, func() Transparent { o := tr; o.Port = 3130; return o }(), "port 3130"},
		"a card that is not in the set":    {tb, func() Transparent { o := tr; o.Cards = other.Cards; return o }(), "not in the set of cards"},
		"no nat chain":                     {mutate(tb, chainOf("prerouting", func(c map[string]any) { c["type"] = "filter" })), tr, "nat chain"},
		"the redirect of TCP missing": {mutate(tb, ruleOf("prerouting", func(items []map[string]any, i int) {
			if strings.Contains(string(mustJSON(items[i])), `"l4proto"`) {
				items[i] = map[string]any{}
			}
		})), tr, "TCP"},
		"the DNS redirect missing": {mutate(tb, ruleOf("prerouting", func(items []map[string]any, i int) {
			if strings.Contains(string(mustJSON(items[i])), `"udp"`) {
				items[i] = map[string]any{}
			}
		})), tr, "DNS"},
		"an accept at the gateway missing": {mutate(tb, ruleOf("input", func(items []map[string]any, i int) {
			if strings.Contains(string(mustJSON(items[i])), `"accept"`) && strings.Contains(string(mustJSON(items[i])), `"udp"`) {
				items[i] = map[string]any{}
			}
		})), tr, "udp port 5300"},
		"an accept that does not look at the card": {mutate(tb, ruleOf("input", func(items []map[string]any, i int) {
			if strings.Contains(string(mustJSON(items[i])), `"accept"`) {
				items[i]["rule"].(map[string]any)["expr"] = []any{
					map[string]any{"match": map[string]any{"op": "==", "left": map[string]any{"meta": map[string]any{"key": "iifname"}}, "right": "iso0a1b2c3d"}},
					map[string]any{"accept": nil}}
			}
		})), tr, "does not accept"},
		"the answers not let through": {mutate(tb, ruleOf("output", func(items []map[string]any, i int) {
			if strings.Contains(string(mustJSON(items[i])), `"accept"`) {
				items[i] = map[string]any{}
			}
		})), tr, "answers"},
	} {
		err := Enforced(c.js, "iso0a1b2c3d", &c.tr)
		if err == nil || !strings.Contains(err.Error(), c.hit) {
			t.Errorf("%s: %v (want it to say %q)", desc, err, c.hit)
		}
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func newServer(t *testing.T) (*Server, *isolatetest.NFT) {
	f := &isolatetest.NFT{}
	s := &Server{NFT: f, StateDir: t.TempDir(), Heal: -1}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func bridgesOf(t *testing.T, f *isolatetest.NFT) []string {
	t.Helper()
	b, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Nftables []struct {
			Set *struct {
				Name string   `json:"name"`
				Elem []string `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	_ = json.Unmarshal(b, &doc)
	for _, i := range doc.Nftables {
		if i.Set != nil && i.Set.Name == "bridges" {
			return i.Set.Elem
		}
	}
	return nil
}

func TestServerAddRemoveCheck(t *testing.T) {
	ctx := context.Background()
	s, f := newServer(t)
	if !f.Has() || len(bridgesOf(t, f)) != 0 {
		t.Fatal("the table is there from the start, empty")
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); r.OK {
		t.Error("a bridge that was never added is enforced")
	}
	if r := s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Fatal(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"}); !r.OK || len(f.Scripts()) != 2 {
		t.Errorf("a second add is no change: %v, %d scripts", r, len(f.Scripts()))
	}
	s.Do(ctx, Request{Op: "add", Bridge: "iso9f8e7d6c"})
	if got := strings.Join(bridgesOf(t, f), ","); got != "iso0a1b2c3d,iso9f8e7d6c" {
		t.Errorf("%v", got)
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso9f8e7d6c"}); !r.OK {
		t.Error(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "remove", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Fatal(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); r.OK {
		t.Error("a removed bridge is enforced")
	}
	if r := s.Do(ctx, Request{Op: "remove", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Error("removing twice is no error")
	}
	if r := s.Do(ctx, Request{Op: "list"}); !r.OK || len(r.Bridges) != 1 || r.Bridges[0] != "iso9f8e7d6c" {
		t.Errorf("%v", r)
	}
}

func TestServerRefusesWhatIsNotOurs(t *testing.T) {
	s, f := newServer(t)
	n := len(f.Scripts())
	tr := sampleTransparent()["iso0a1b2c3d"]
	for _, br := range []string{"incusbr0", "prv0a1b2c3d", "", "iso0a1b2c3d\nflush ruleset", `x" } ; flush ruleset ; #`} {
		for _, op := range []string{"add", "remove", "check", "transparent"} {
			if r := s.Do(context.Background(), Request{Op: op, Bridge: br, Transparent: &tr}); r.OK {
				t.Errorf("%s %q accepted", op, br)
			}
		}
	}
	if r := s.Do(context.Background(), Request{Op: "flush"}); r.OK {
		t.Error("an operation that does not exist")
	}
	if len(f.Scripts()) != n {
		t.Error("the firewall was touched")
	}
}

func TestServerTransparent(t *testing.T) {
	ctx := context.Background()
	s, f := newServer(t)
	tr := sampleTransparent()["iso0a1b2c3d"]
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr}); r.OK {
		t.Fatal("a way out for a bridge that was not added")
	}
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	s.Do(ctx, Request{Op: "add", Bridge: "iso9f8e7d6c"})
	bad := tr
	bad.Gateway = "10.99.10.1; flush ruleset"
	n := len(f.Scripts())
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &bad}); r.OK || len(f.Scripts()) != n {
		t.Fatalf("an invalid way out reached the firewall: %v", r)
	}
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr}); !r.OK {
		t.Fatal(r.Error)
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Fatalf("the transparent bridge is not enforced: %s", r.Error)
	}
	// The same again is no change to the firewall; a card more is.
	n = len(f.Scripts())
	s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr})
	if len(f.Scripts()) != n {
		t.Error("the same way out was applied again")
	}
	more := tr
	more.Cards = append(append([]Card(nil), tr.Cards...), Card{MAC: "00:16:3e:44:55:66", Address: "10.99.10.4"})
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &more}); !r.OK || len(f.Scripts()) != n+1 {
		t.Errorf("a card more: %v", r)
	}
	if script := f.Scripts()[len(f.Scripts())-1]; !strings.Contains(script, "00:16:3e:44:55:66 . 10.99.10.4") {
		t.Error("the new card is not in the table")
	}
	// A bridge that has none is not asked to have one; removing the bridge takes its way out with it.
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso9f8e7d6c"}); !r.OK {
		t.Error(r.Error)
	}
	s.Do(ctx, Request{Op: "remove", Bridge: "iso0a1b2c3d"})
	if strings.Contains(f.Scripts()[len(f.Scripts())-1], "redirect") {
		t.Error("the way out of a removed bridge is still in the table")
	}
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Error(r.Error)
	}
	if strings.Contains(f.Scripts()[len(f.Scripts())-1], "redirect") {
		t.Error("a bridge added again has the way out it had before")
	}
	// Taking it away with nil.
	s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr})
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Fatal(r.Error)
	}
	if strings.Contains(f.Scripts()[len(f.Scripts())-1], "redirect") {
		t.Error("the way out is still there after it was taken away")
	}
}

func TestServerCheckSeesATransparentBridgeThatLostItsRules(t *testing.T) {
	ctx := context.Background()
	s, f := newServer(t)
	tr := sampleTransparent()["iso0a1b2c3d"]
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr})
	// Another tool put a table of that name that only isolates, as an old wei-isolate would: the way out is not in force.
	if err := f.Apply(ctx, Script([]string{"iso0a1b2c3d"}, nil)); err != nil {
		t.Fatal(err)
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); r.OK || !strings.Contains(r.Error, "prerouting") {
		t.Errorf("a table that has lost the redirect is enforced: %+v", r)
	}
}

func TestServerKeepsItsBridgesAcrossARestartAndSetsAsideAWreck(t *testing.T) {
	ctx := context.Background()
	s, _ := newServer(t)
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	tr := sampleTransparent()["iso0a1b2c3d"]
	s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr})
	f2 := &isolatetest.NFT{}
	s2 := &Server{NFT: f2, StateDir: s.StateDir, Heal: -1}
	if err := s2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := bridgesOf(t, f2); len(got) != 1 || got[0] != "iso0a1b2c3d" {
		t.Errorf("the table of a restarted program: %v", got)
	}
	if r := s2.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Errorf("the transparent way out was not kept: %s", r.Error)
	}
	os.WriteFile(filepath.Join(s.StateDir, "bridges.json"), []byte(`{"bridges":["iso0a1b2c3d","evil; flush ruleset","iso0a1b2c3d"],"transparent":{"iso0a1b2c3d":{"gateway":"1.2.3.4","port":3129,"dns_port":5300},"isoffffffff":{"gateway":"10.99.1.1","port":3129,"dns_port":5300}}}`), 0o600)
	f3 := &isolatetest.NFT{}
	s3 := &Server{NFT: f3, StateDir: s.StateDir, Heal: -1}
	if err := s3.Start(ctx); err != nil || len(bridgesOf(t, f3)) != 1 {
		t.Errorf("a name that is not ours in the file, and a repeated one: %v %v", err, bridgesOf(t, f3))
	}
	if strings.Contains(f3.Scripts()[0], "redirect") {
		t.Error("a way out that does not validate, or is for a bridge that is not kept, was installed")
	}
	os.WriteFile(filepath.Join(s.StateDir, "bridges.json"), []byte(`not json`), 0o600)
	f4 := &isolatetest.NFT{}
	if err := (&Server{NFT: f4, StateDir: s.StateDir, Heal: -1}).Start(ctx); err != nil || len(bridgesOf(t, f4)) != 0 {
		t.Errorf("a damaged file: %v %v", err, bridgesOf(t, f4))
	}
	if _, err := os.Stat(filepath.Join(s.StateDir, "bridges.json.damaged")); err != nil {
		t.Error("the damaged file was not kept")
	}
}

func TestServerFailedApplyChangesNothing(t *testing.T) {
	ctx := context.Background()
	s, f := newServer(t)
	f.FailNext = errors.New("nft: Operation not permitted")
	if r := s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"}); r.OK || !strings.Contains(r.Error, "not permitted") {
		t.Errorf("%v", r)
	}
	if r := s.Do(ctx, Request{Op: "list"}); len(r.Bridges) != 0 {
		t.Errorf("a bridge is kept that is not in force: %v", r.Bridges)
	}
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	tr := sampleTransparent()["iso0a1b2c3d"]
	f.FailNext = errors.New("nft: Operation not supported")
	if r := s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr}); r.OK {
		t.Fatal("a way out that the kernel refused was taken")
	}
	if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); !r.OK {
		t.Errorf("the bridge lost its isolation to a refused way out: %s", r.Error)
	}
}

func TestServerHealsATableThatWasRemoved(t *testing.T) {
	ctx := context.Background()
	f := &isolatetest.NFT{}
	s := &Server{NFT: f, StateDir: t.TempDir(), Heal: 20 * time.Millisecond}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	tr := sampleTransparent()["iso0a1b2c3d"]
	s.Do(ctx, Request{Op: "transparent", Bridge: "iso0a1b2c3d", Transparent: &tr})
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = s.Serve(cctx, ln); close(done) }()
	defer func() { cancel(); <-done }()
	f.Remove()
	// The program looks at its table every so often and makes it again, with the way out.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r := s.Do(ctx, Request{Op: "check", Bridge: "iso0a1b2c3d"}); r.OK {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the table was not made again, with the transparent way out")
}

func TestFeatures(t *testing.T) {
	ctx := context.Background()
	s, f := newServer(t)
	r := s.Do(ctx, Request{Op: "features"})
	if !r.OK || r.Features == nil || len(r.Features.Missing) != 0 {
		t.Fatalf("a kernel that has it all: %+v", r)
	}
	// Each part is asked on its own, by name, and the answer names the part and what it is for.
	f.Lacking = map[string]bool{FeatRedirect: true, FeatConcat: true}
	r = s.Do(ctx, Request{Op: "features"})
	got := strings.Join(r.Features.Missing, "|")
	if !strings.Contains(got, "nft_redir (") || !strings.Contains(got, "nft_concat_sets (") || strings.Contains(got, "nf_conntrack") || strings.Contains(got, "nft_nat") {
		t.Errorf("%s", got)
	}
	// Without nat there is no redirect to speak of: one name, the one that is the cause.
	f.Lacking = map[string]bool{FeatNAT: true, FeatRedirect: true}
	r = s.Do(ctx, Request{Op: "features"})
	if len(r.Features.Missing) != 1 || !strings.HasPrefix(r.Features.Missing[0], "nft_nat (") {
		t.Errorf("%v", r.Features.Missing)
	}
	// Probes check and apply nothing.
	if len(f.Scripts()) != 1 {
		t.Errorf("a probe was applied: %d scripts", len(f.Scripts()))
	}
	// The probes are scripts the firewall program takes (so a typo in one would not read as a missing kernel part).
	g := &isolatetest.NFT{}
	for _, p := range FeatureProbes {
		if err := g.Check(ctx, p.Script); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

func TestClientAndServerOverASocket(t *testing.T) {
	s, _ := newServer(t)
	dir, err := os.MkdirTemp("", "iso")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, ln); close(done) }()
	defer func() { cancel(); <-done }()
	c := NewClient(sock)
	if err := c.Verify(ctx, "iso0a1b2c3d"); err == nil {
		t.Error("verified before add")
	}
	if err := c.Add(ctx, "iso0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	if err := c.Verify(ctx, "iso0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	tr := sampleTransparent()["iso0a1b2c3d"]
	if err := c.Transparent(ctx, "iso0a1b2c3d", &tr); err != nil {
		t.Fatal(err)
	}
	if err := c.Verify(ctx, "iso0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	if f, err := c.Features(ctx); err != nil || len(f.Missing) != 0 {
		t.Errorf("%v %v", f, err)
	}
	if err := c.Transparent(ctx, "iso0a1b2c3d", nil); err != nil {
		t.Fatal(err)
	}
	if l, err := c.List(ctx); err != nil || len(l) != 1 {
		t.Errorf("%v %v", l, err)
	}
	if err := c.Add(ctx, "incusbr0"); err == nil || !strings.Contains(err.Error(), "not the name of an isolated network") {
		t.Errorf("%v", err)
	}
	if err := c.Remove(ctx, "iso0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	// A client that sends rubbish gets an error line, and the server goes on.
	conn, _ := net.Dial("unix", sock)
	conn.Write([]byte("{{{\n"))
	buf := make([]byte, 200)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := conn.Read(buf)
	conn.Close()
	if !strings.Contains(string(buf[:n]), `"ok":false`) {
		t.Errorf("%q", buf[:n])
	}
	if err := c.Add(ctx, "iso0a1b2c3d"); err != nil {
		t.Errorf("the server stopped: %v", err)
	}
	// Nothing listening: the error says what to start.
	if err := NewClient(filepath.Join(dir, "none")).Add(ctx, "iso0a1b2c3d"); err == nil || !strings.Contains(err.Error(), "wei-isolate") {
		t.Errorf("%v", err)
	}
}

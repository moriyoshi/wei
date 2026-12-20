package isolate_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

// samplePorts is the configuration of testdata/nft-list-ports.json, which is the real output of nft for PortsScript of these.
func samplePorts() []Port {
	return []Port{{Name: "wp0123456789", MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}, {Name: "wpabcdef0123", MAC: "00:16:3e:11:22:33", Address: "10.99.10.3"}}
}

func TestPortNamesAreExactlyWhatTheDaemonMakes(t *testing.T) {
	for n, want := range map[string]bool{"wp0123456789": true, "wpffffffffff": true, "wp0123456789a": false, "wp012345678": false, "wpABCDEF0123": false, "wp0123456789\n": false,
		"": false, "eth0": false, "lo": false, `wp0123456789" }`: false, "wp0123456789; flush ruleset": false} {
		if got := ValidPort(n); got != want {
			t.Errorf("ValidPort(%q) = %v", n, got)
		}
	}
}

func TestThePortsScriptPinsEachPortAtTheIngressHookOfItsOwnDevice(t *testing.T) {
	s := PortsScript(samplePorts())
	for _, want := range []string{
		"add table netdev wei_ports\ndelete table netdev wei_ports\ntable netdev wei_ports {\n",
		"chain wp0123456789 {\n\t\ttype filter hook ingress device \"wp0123456789\" priority -500; policy accept;",
		"chain wpabcdef0123 {\n\t\ttype filter hook ingress device \"wpabcdef0123\" priority -500; policy accept;",
		"ether saddr != 00:16:3e:aa:bb:cc counter drop",
		"ether type != { arp, ip } counter drop",
		"arp saddr ether != 00:16:3e:aa:bb:cc counter drop",
		"arp saddr ip != { 0.0.0.0, 10.99.10.2 } counter drop",
		"ip saddr != 10.99.10.3 counter drop",
		"udp sport 67 counter drop",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q:\n%s", want, s)
		}
	}
	// The family is netdev, for every port: an `inet` ingress chain filters a veth and never a tap (measured), and nft takes it without a word.
	if strings.Contains(s, "inet") || strings.Contains(s, "bridge") {
		t.Errorf("only the netdev family, never inet or bridge:\n%s", s)
	}
	// The rate limit comes before the rule that lets a DHCP client's request through from 0.0.0.0, or that request would get round it.
	if strings.Index(s, "limit rate over") > strings.Index(s, "ip saddr 0.0.0.0 udp sport 68") {
		t.Error("the rate limit must be before the accept of a DHCP request")
	}
	// Nothing in it accepts a frame before the pins have looked at it, except that one request.
	for _, line := range strings.Split(s, "\n") {
		if strings.HasSuffix(line, "accept") && !strings.Contains(line, "ip saddr 0.0.0.0 udp sport 68 udp dport 67") {
			t.Errorf("an accept that is not the DHCP request: %q", line)
		}
	}
	if PortsScript(nil) != "add table netdev wei_ports\ndelete table netdev wei_ports\ntable netdev wei_ports {\n}\n" {
		t.Errorf("an empty table:\n%s", PortsScript(nil))
	}
	// Sorted by name, so that the same ports are the same script.
	r := samplePorts()
	r[0], r[1] = r[1], r[0]
	if PortsScript(r) != s {
		t.Error("the order of the ports changes the script")
	}
}

func TestPortsAreValidatedBecauseTheyEndUpInARule(t *testing.T) {
	good := samplePorts()
	if err := ValidatePorts(good); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePorts(nil); err != nil {
		t.Error("no ports is a valid list")
	}
	mut := func(f func(p []Port)) []Port {
		p := append([]Port(nil), good...)
		f(p)
		return p
	}
	for name, ports := range map[string][]Port{
		"a name that is a rule":          mut(func(p []Port) { p[0].Name = `wp0123456789" counter accept; chain x {` }),
		"the name of another interface":  mut(func(p []Port) { p[0].Name = "eth0" }),
		"a name in capitals":             mut(func(p []Port) { p[0].Name = "wpABCDEF0123" }),
		"a MAC in capitals":              mut(func(p []Port) { p[0].MAC = "00:16:3E:AA:BB:CC" }),
		"a MAC that is a rule":           mut(func(p []Port) { p[0].MAC = "00:16:3e:aa:bb:cc counter accept" }),
		"an address that is a rule":      mut(func(p []Port) { p[0].Address = "10.99.10.2 counter accept" }),
		"an address of another network":  mut(func(p []Port) { p[0].Address = "192.168.1.2" }),
		"the gateway":                    mut(func(p []Port) { p[0].Address = "10.99.10.1" }),
		"the broadcast address":          mut(func(p []Port) { p[0].Address = "10.99.10.255" }),
		"a second subnet on one bridge":  mut(func(p []Port) { p[1].Address = "10.99.11.3" }),
		"IPv6":                           mut(func(p []Port) { p[0].Address = "fe80::1" }),
		"an address twice":               mut(func(p []Port) { p[1].Address = p[0].Address }),
		"a MAC that is a group address":  mut(func(p []Port) { p[0].MAC = "01:00:5e:00:00:01" }),
		"a MAC twice":                    mut(func(p []Port) { p[1].MAC = p[0].MAC }),
		"a name twice":                   mut(func(p []Port) { p[1].Name = p[0].Name }),
		"an empty port":                  {{}},
		"more ports than a subnet holds": make([]Port, MaxPorts+1),
	} {
		if err := ValidatePorts(ports); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The fake firewall lists the ports' table in the shape nft does.
func TestTheFakeFirewallListsThePortsAsNftDoes(t *testing.T) {
	real, err := os.ReadFile("testdata/nft-list-ports.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &isolatetest.NFT{}
	if err := f.Apply(context.Background(), PortsScript(samplePorts())); err != nil {
		t.Fatal(err)
	}
	got, err := f.ListPorts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if g, w := normalise(t, got), normalise(t, real); !reflect.DeepEqual(g, w) {
		gb, _ := json.MarshalIndent(g, "", " ")
		wb, _ := json.MarshalIndent(w, "", " ")
		t.Errorf("the fake lists\n%s\nnft lists\n%s", gb, wb)
	}
}

func TestEnforcedPortsReadsTheRealOutput(t *testing.T) {
	b, err := os.ReadFile("testdata/nft-list-ports.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := EnforcedPorts(b, samplePorts()); err != nil {
		t.Fatal(err)
	}
	if err := EnforcedPorts(b, samplePorts()[:1]); err == nil || !strings.Contains(err.Error(), "not a port of ours") {
		t.Errorf("a chain that nobody asked for: %v", err)
	}
	if err := EnforcedPorts(b, append(samplePorts(), Port{Name: "wp1111111111", MAC: "00:16:3e:00:00:01", Address: "10.99.10.4"})); err == nil || !strings.Contains(err.Error(), "has no chain") {
		t.Errorf("a port without a chain: %v", err)
	}
	if err := EnforcedPorts([]byte("nonsense"), nil); err == nil {
		t.Error("nonsense")
	}
	if err := EnforcedPorts([]byte(`{"nftables":[]}`), nil); err == nil || !strings.Contains(err.Error(), "not in the firewall") {
		t.Errorf("no table: %v", err)
	}
	// A table that is there and does not do the job.
	mutate := func(f func(items []map[string]any)) []byte {
		var doc struct {
			Nftables []map[string]any `json:"nftables"`
		}
		_ = json.Unmarshal(b, &doc)
		f(doc.Nftables)
		out, _ := json.Marshal(doc)
		return out
	}
	rules := func(chain string, f func(r map[string]any)) func([]map[string]any) {
		return func(items []map[string]any) {
			for _, it := range items {
				if r, ok := it["rule"].(map[string]any); ok && r["chain"] == chain {
					f(r)
				}
			}
		}
	}
	nth := func(chain string, n int, f func(items []map[string]any, i int)) func([]map[string]any) {
		return func(items []map[string]any) {
			k := 0
			for i, it := range items {
				if r, ok := it["rule"].(map[string]any); ok && r["chain"] == chain {
					if k == n {
						f(items, i)
					}
					k++
				}
			}
		}
	}
	for desc, js := range map[string][]byte{
		"a chain at the filter priority": mutate(func(items []map[string]any) {
			for _, it := range items {
				if c, ok := it["chain"].(map[string]any); ok {
					c["prio"] = 0
				}
			}
		}),
		"a chain at another hook": mutate(func(items []map[string]any) {
			for _, it := range items {
				if c, ok := it["chain"].(map[string]any); ok {
					c["hook"] = "egress"
				}
			}
		}),
		"a chain on another device": mutate(func(items []map[string]any) {
			for _, it := range items {
				if c, ok := it["chain"].(map[string]any); ok {
					c["dev"] = "eth0"
				}
			}
		}),
		"the MAC pin of another MAC": mutate(nth("wp0123456789", 0, func(items []map[string]any, i int) {
			items[i]["rule"].(map[string]any)["expr"].([]any)[0].(map[string]any)["match"].(map[string]any)["right"] = "00:16:3e:aa:bb:cd"
		})),
		"the address pin missing": mutate(nth("wp0123456789", 6, func(items []map[string]any, i int) { items[i] = map[string]any{} })),
		"a rule that accepts everything": mutate(rules("wpabcdef0123", func(r map[string]any) {
			r["expr"] = []any{map[string]any{"accept": nil}}
		})),
		"the DHCP server rule missing": mutate(nth("wpabcdef0123", 7, func(items []map[string]any, i int) { items[i] = map[string]any{} })),
		"the rate limit with another rate": mutate(nth("wp0123456789", 4, func(items []map[string]any, i int) {
			for _, e := range items[i]["rule"].(map[string]any)["expr"].([]any) {
				if l, ok := e.(map[string]any)["limit"].(map[string]any); ok {
					l["rate"] = 100000
				}
			}
		})),
	} {
		if err := EnforcedPorts(js, samplePorts()); err == nil {
			t.Errorf("%s: accepted", desc)
		}
	}
}

// links is the interfaces of a test: the server asks it, and a test makes interfaces come and go.
type links struct {
	mu   sync.Mutex
	m    map[string]int
	next int
	ev   chan struct{}
}

func newLinks() *links { return &links{m: map[string]int{}, next: 10, ev: make(chan struct{}, 8)} }

func (l *links) get() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for k, v := range l.m {
		out[k] = v
	}
	return out
}

// add makes an interface (a device of the same name made again has another index).
func (l *links) add(name string) {
	l.mu.Lock()
	l.next++
	l.m[name] = l.next
	l.mu.Unlock()
	l.poke()
}

func (l *links) del(name string) { l.mu.Lock(); delete(l.m, name); l.mu.Unlock(); l.poke() }

func (l *links) poke() {
	select {
	case l.ev <- struct{}{}:
	default:
	}
}

func newPortServer(t *testing.T, l *links) (*Server, *isolatetest.NFT) {
	t.Helper()
	f := &isolatetest.NFT{}
	s := &Server{NFT: f, StateDir: t.TempDir(), Heal: -1, Links: l.get, Watch: func(context.Context) <-chan struct{} { return l.ev }, PortWait: 300 * time.Millisecond}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func chainsOf(t *testing.T, f *isolatetest.NFT) []string {
	t.Helper()
	b, err := f.ListPorts(context.Background())
	if err != nil {
		return nil
	}
	var doc struct {
		Nftables []struct {
			Chain *struct {
				Name string `json:"name"`
			} `json:"chain"`
		} `json:"nftables"`
	}
	_ = json.Unmarshal(b, &doc)
	var out []string
	for _, i := range doc.Nftables {
		if i.Chain != nil {
			out = append(out, i.Chain.Name)
		}
	}
	return out
}

func TestServerPortsAreAddedForTheInterfacesThatExist(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, f := newPortServer(t, l)
	if f.HasPorts() {
		t.Error("the table of ports exists before there is a port: a kernel that lacks the netdev family must still isolate")
	}
	const br = "iso0a1b2c3d"
	if r := s.Do(ctx, Request{Op: "ports", Bridge: br, Ports: samplePorts()}); r.OK || !strings.Contains(r.Error, "add it first") {
		t.Errorf("ports for a bridge that was never added: %+v", r)
	}
	if r := s.Do(ctx, Request{Op: "add", Bridge: br}); !r.OK {
		t.Fatal(r.Error)
	}
	// Neither interface exists: nothing to put a chain on (nft refuses a chain at the hook of a device that is not there).
	if r := s.Do(ctx, Request{Op: "ports", Bridge: br, Ports: samplePorts()}); !r.OK {
		t.Fatal(r.Error)
	}
	if got := chainsOf(t, f); len(got) != 0 {
		t.Errorf("chains for interfaces that do not exist: %v", got)
	}
	// One of them appears (the machine started): the event makes its chain, and the check of it says so.
	l.add("wp0123456789")
	go s.Serve(ctx, nopListener{})
	defer func() {}()
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: br, Name: "wp0123456789"}); !r.OK {
		t.Fatalf("a port whose interface is there: %s", r.Error)
	}
	if got := chainsOf(t, f); !reflect.DeepEqual(got, []string{"wp0123456789"}) {
		t.Errorf("chains %v", got)
	}
	// The other one is not there: its check waits, then says it is not.
	start := time.Now()
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: br, Name: "wpabcdef0123"}); r.OK || !strings.Contains(r.Error, "does not exist") || time.Since(start) < 250*time.Millisecond {
		t.Errorf("a port with no interface: %+v after %v", r, time.Since(start))
	}
	// A check of a port that the daemon never sent is an error at once.
	start = time.Now()
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: br, Name: "wp1111111111"}); r.OK || !strings.Contains(r.Error, "not one of") || time.Since(start) > 200*time.Millisecond {
		t.Errorf("an unknown port: %+v after %v", r, time.Since(start))
	}
	// It appears while the check waits (the port exists a few milliseconds after the start returns).
	go func() { time.Sleep(60 * time.Millisecond); l.add("wpabcdef0123") }()
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: br, Name: "wpabcdef0123"}); !r.OK {
		t.Errorf("a port that comes while the check waits: %s", r.Error)
	}
	if got := chainsOf(t, f); !reflect.DeepEqual(got, []string{"wp0123456789", "wpabcdef0123"}) {
		t.Errorf("chains %v", got)
	}
}

func TestAPortThatIsDeletedAndMadeAgainGetsItsChainBack(t *testing.T) {
	// Measured on the podman target (R12): the chain survives a device going down and up, but not its deletion, and a new device of the
	// same name does not pick the old chain up: the program has to notice.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := newLinks()
	s, f := newPortServer(t, l)
	const br = "iso0a1b2c3d"
	s.Do(ctx, Request{Op: "add", Bridge: br})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: br, Ports: samplePorts()[:1]})
	go s.Serve(ctx, nopListener{})
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: br, Name: "wp0123456789"}); !r.OK {
		t.Fatal(r.Error)
	}
	// The machine stops: the interface goes, and the kernel takes the chain with it.
	f.DeletePort("wp0123456789")
	l.del("wp0123456789")
	eventually(t, func() bool { return len(chainsOf(t, f)) == 0 }, "the table keeps a chain of a device that is gone")
	// It starts again: a new device of the same name, another index.
	l.add("wp0123456789")
	eventually(t, func() bool { return len(chainsOf(t, f)) == 1 }, "the new device did not get its chain")
	// Even when the program saw no event for the deletion (the device was made again between two looks), the index says it is a new one.
	f.DeletePort("wp0123456789")
	l.mu.Lock()
	l.next++
	l.m["wp0123456789"] = l.next
	l.mu.Unlock()
	l.poke()
	eventually(t, func() bool { return len(chainsOf(t, f)) == 1 }, "a device made again between two looks did not get its chain")
}

func eventually(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error(msg)
}

func TestServerPortsSurviveARestartAndGoWithTheirBridge(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	dir := t.TempDir()
	f := &isolatetest.NFT{}
	mk := func() *Server {
		s := &Server{NFT: f, StateDir: dir, Heal: -1, Links: l.get}
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := mk()
	const br = "iso0a1b2c3d"
	s.Do(ctx, Request{Op: "add", Bridge: br})
	l.add("wp0123456789")
	if r := s.Do(ctx, Request{Op: "ports", Bridge: br, Ports: samplePorts()}); !r.OK {
		t.Fatal(r.Error)
	}
	if got := chainsOf(t, f); len(got) != 1 {
		t.Fatalf("chains %v", got)
	}
	// The program restarts (the machines do not): the ports are made again from the kept list, for the interfaces that are there.
	f.RemovePorts()
	s = mk()
	if got := chainsOf(t, f); !reflect.DeepEqual(got, []string{"wp0123456789"}) {
		t.Errorf("after a restart: chains %v", got)
	}
	// Removing the bridge takes its ports out, and what is kept.
	if r := s.Do(ctx, Request{Op: "remove", Bridge: br}); !r.OK {
		t.Fatal(r.Error)
	}
	if got := chainsOf(t, f); len(got) != 0 {
		t.Errorf("a removed bridge keeps chains: %v", got)
	}
	_ = mk() // the program starts again from what it kept
	if got := chainsOf(t, f); len(got) != 0 {
		t.Errorf("a removed bridge's ports came back: %v", got)
	}
}

func TestServerRefusesPortsThatAreNotOurs(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, f := newPortServer(t, l)
	s.Do(ctx, Request{Op: "add", Bridge: "iso0a1b2c3d"})
	s.Do(ctx, Request{Op: "add", Bridge: "iso9f8e7d6c"})
	before := len(f.Scripts())
	for name, r := range map[string]Request{
		"a bridge that is not an isolated network": {Op: "ports", Bridge: "incusbr0", Ports: samplePorts()},
		"a port named like another interface":      {Op: "ports", Bridge: "iso0a1b2c3d", Ports: []Port{{Name: "eth0", MAC: "00:16:3e:aa:bb:cc", Address: "10.99.10.2"}}},
		"a rule for a MAC":                         {Op: "ports", Bridge: "iso0a1b2c3d", Ports: []Port{{Name: "wp0123456789", MAC: "00:16:3e:aa:bb:cc counter accept", Address: "10.99.10.2"}}},
		"a check of a bridge that is not ours":     {Op: "checkport", Bridge: "incusbr0", Name: "wp0123456789"},
		"a check of a name that is not a port":     {Op: "checkport", Bridge: "iso0a1b2c3d", Name: "eth0"},
	} {
		if resp := s.Do(ctx, r); resp.OK {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(f.Scripts()) != before {
		t.Error("something that was refused reached the firewall")
	}
	// A port is on one bridge.
	if r := s.Do(ctx, Request{Op: "ports", Bridge: "iso0a1b2c3d", Ports: samplePorts()[:1]}); !r.OK {
		t.Fatal(r.Error)
	}
	other := []Port{{Name: "wp0123456789", MAC: "00:16:3e:99:99:99", Address: "10.99.20.2"}}
	if r := s.Do(ctx, Request{Op: "ports", Bridge: "iso9f8e7d6c", Ports: other}); r.OK || !strings.Contains(r.Error, "already a port of") {
		t.Errorf("a port of two bridges: %+v", r)
	}
	// A failed apply changes nothing: the list the server holds is the one that is in force.
	f.FailNext = os.ErrPermission
	l.add("wp0123456789")
	two := samplePorts()
	if r := s.Do(ctx, Request{Op: "ports", Bridge: "iso0a1b2c3d", Ports: two}); r.OK {
		t.Error("a failed apply was taken for success")
	}
	if r := s.Do(ctx, Request{Op: "checkport", Bridge: "iso0a1b2c3d", Name: "wpabcdef0123"}); r.OK {
		t.Error("the port of a failed request is in the list")
	}
}

func TestServerHealsTheTableOfPortsThatAnotherToolRemoved(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, f := newPortServer(t, l)
	s.Heal = 20 * time.Millisecond
	const br = "iso0a1b2c3d"
	s.Do(ctx, Request{Op: "add", Bridge: br})
	l.add("wp0123456789")
	s.Do(ctx, Request{Op: "ports", Bridge: br, Ports: samplePorts()[:1]})
	f.RemovePorts() // a firewall tool that loaded its own rule set
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.Serve(cctx, nopListener{})
	eventually(t, func() bool { return len(chainsOf(t, f)) == 1 }, "the table of ports was not made again")
}

func TestFeaturesNameWhatFilteredPeersNeed(t *testing.T) {
	ctx := context.Background()
	l := newLinks()
	s, f := newPortServer(t, l)
	if r := s.Do(ctx, Request{Op: "features"}); !r.OK || len(r.Features.PortsMissing) != 0 {
		t.Fatalf("a kernel that has it: %+v", r)
	}
	f.Lacking = map[string]bool{FeatNetdevIngress: true, FeatLimit: true}
	r := s.Do(ctx, Request{Op: "features"})
	if len(r.Features.PortsMissing) != 1 || !strings.HasPrefix(r.Features.PortsMissing[0], "nf_tables_netdev (the ingress hook") || len(r.Features.Missing) != 0 {
		t.Errorf("a kernel with no netdev hook says one thing, and not about the transparent way out: %+v", r.Features)
	}
	f.Lacking = map[string]bool{FeatLimit: true}
	r = s.Do(ctx, Request{Op: "features"})
	if len(r.Features.PortsMissing) != 1 || !strings.HasPrefix(r.Features.PortsMissing[0], "nft_limit (") {
		t.Errorf("%+v", r.Features)
	}
	// The probes are scripts the firewall takes, so a typo would not read as a missing part.
	g := &isolatetest.NFT{}
	for _, p := range PortProbes {
		if err := g.Check(ctx, p.Script); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

func TestClientPortsOverASocket(t *testing.T) {
	l := newLinks()
	s, _ := newPortServer(t, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, stop := serveOnSocket(t, ctx, s)
	defer stop()
	if err := c.Add(ctx, "iso0a1b2c3d"); err != nil {
		t.Fatal(err)
	}
	l.add("wp0123456789")
	if err := c.Ports(ctx, "iso0a1b2c3d", samplePorts()[:1]); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyPort(ctx, "iso0a1b2c3d", "wp0123456789"); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyPort(ctx, "iso0a1b2c3d", "wpabcdef0123"); err == nil {
		t.Error("a port that was not sent was verified")
	}
	if err := c.Ports(ctx, "iso0a1b2c3d", nil); err != nil {
		t.Fatal(err)
	}
}

// nopListener is a listener that never gets a connection: the test only wants the server's goroutines (the watcher and the healer).
type nopListener struct{}

func (nopListener) Accept() (net.Conn, error) { select {} }
func (nopListener) Close() error              { return nil }
func (nopListener) Addr() net.Addr            { return &net.UnixAddr{Name: "x", Net: "unix"} }

func serveOnSocket(t *testing.T, ctx context.Context, s *Server) (*Client, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "iso")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = s.Serve(cctx, ln); close(done) }()
	return NewClient(sock), func() { cancel(); <-done; os.RemoveAll(dir) }
}

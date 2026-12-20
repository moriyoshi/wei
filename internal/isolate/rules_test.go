package isolate_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/isolate"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
)

type rulesRig struct {
	s      *Server
	nft    *isolatetest.NFT
	fw     *isolatetest.Forwarding
	ct     *isolatetest.Conntrack
	tables chan struct{}
	dir    string
}

// newRulesRig is a server that can hold restricted routed peers: a bridge that is made, with the two machines of routedPorts, and the fake of the
// kernel's connection tracking. heal is how often the table is looked at (negative: never).
func newRulesRig(t *testing.T, dir string, heal time.Duration) *rulesRig {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	r := &rulesRig{nft: &isolatetest.NFT{}, fw: isolatetest.NewForwarding(), ct: &isolatetest.Conntrack{}, tables: make(chan struct{}, 8), dir: dir}
	r.fw.AddInterface(rtBridge)
	l := newLinks()
	r.s = &Server{NFT: r.nft, StateDir: dir, Heal: heal, Links: l.get, Watch: func(context.Context) <-chan struct{} { return l.ev }, PortWait: 300 * time.Millisecond,
		Switch: isolatetest.NewSwitch(), Forwarding: r.fw, Conntrack: r.ct, Tables: func(context.Context) <-chan struct{} { return r.tables }}
	if err := r.s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rulesRig) do(req Request) Response { return r.s.Do(context.Background(), req) }

func (r *rulesRig) routed(t *testing.T, rt Routed) Response {
	t.Helper()
	return r.do(Request{Op: "routed", Bridge: rtBridge, Routed: &rt})
}

func (r *rulesRig) setUp(t *testing.T) {
	t.Helper()
	for _, q := range []Request{{Op: "add", Bridge: rtBridge}, {Op: "ports", Bridge: rtBridge, Ports: routedPorts()}} {
		if got := r.do(q); !got.OK {
			t.Fatal(got.Error)
		}
	}
}

var (
	addrA, addrB, gwAddr = netip.MustParseAddr("10.99.10.2"), netip.MustParseAddr("10.99.10.3"), netip.MustParseAddr("10.99.10.1")
	allowAtoB5432        = PeerRule{ID: "pr_00000001", Action: "allow", From: rtA, To: rtB, Proto: "tcp", Ports: []PortRange{{From: 5432}}}
)

func tcpFlow(src, dst netip.Addr, port uint16) Flow {
	return Flow{Src: src, Dst: dst, Proto: 6, DstPort: port}
}

func TestARestrictedBridgeIsCutToWhatItAllowsAndOnlyWhenTheRulesChange(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	r.ct.Track(tcpFlow(addrA, addrB, 5432), tcpFlow(addrA, addrB, 5433), tcpFlow(addrB, addrA, 22), tcpFlow(addrA, gwAddr, 3129), tcpFlow(addrA, netip.MustParseAddr("8.8.8.8"), 443),
		Flow{Src: addrB, Dst: addrA, Proto: 17, DstPort: 53}, Flow{Src: addrA, Dst: addrB, Proto: 1, ICMPType: 8})
	// Open (the default): nothing is asked of the kernel's table.
	if got := r.routed(t, Routed{}); !got.OK {
		t.Fatal(got.Error)
	}
	if len(r.ct.Cuts()) != 0 || len(r.ct.Flows()) != 7 {
		t.Fatalf("an open bridge was cut: %d cuts, %d flows", len(r.ct.Cuts()), len(r.ct.Flows()))
	}
	// Restricted with one rule: what it does not let through is cut. The allowed connection, the host's and another network's are left.
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatal(got.Error)
	}
	left := r.ct.Flows()
	want := []Flow{tcpFlow(addrA, addrB, 5432), tcpFlow(addrA, gwAddr, 3129), tcpFlow(addrA, netip.MustParseAddr("8.8.8.8"), 443)}
	if len(left) != len(want) {
		t.Fatalf("left %+v", left)
	}
	for i := range want {
		if left[i] != want[i] {
			t.Errorf("left %+v, wanted %+v", left[i], want[i])
		}
	}
	if c := r.ct.Cuts(); len(c) != 1 || c[0] != netip.MustParsePrefix("10.99.10.0/24") {
		t.Errorf("cuts: %v", c)
	}
	// The same rules again: nothing is changed, nothing is cut.
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK || len(r.ct.Cuts()) != 1 {
		t.Errorf("%+v, %d cuts", got, len(r.ct.Cuts()))
	}
	// A rule that lets more through changes the table and cuts nothing that was in force; one that lets less cuts the connection.
	more := PeerRule{ID: "pr_00000002", Action: "allow", From: rtA, To: rtB, Proto: "tcp", Ports: []PortRange{{From: 6000}}}
	r.ct.Track(tcpFlow(addrA, addrB, 6000))
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432, more}}); !got.OK {
		t.Fatal(got.Error)
	}
	if len(r.ct.Flows()) != 4 {
		t.Errorf("connections that are allowed were cut: %+v", r.ct.Flows())
	}
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{more}}); !got.OK {
		t.Fatal(got.Error)
	}
	for _, f := range r.ct.Flows() {
		if f == tcpFlow(addrA, addrB, 5432) {
			t.Errorf("the connection that the rules no longer allow is still tracked")
		}
	}
	// Back to open: nothing to cut (the rules let everything through).
	n := len(r.ct.Cuts())
	if got := r.routed(t, Routed{}); !got.OK || len(r.ct.Cuts()) != n {
		t.Errorf("%+v, %d cuts (wanted %d)", got, len(r.ct.Cuts()), n)
	}
}

func TestADenyRuleCutsTheConnectionsItStopsEvenOnAnOpenBridge(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	r.ct.Track(tcpFlow(addrB, addrA, 22), tcpFlow(addrB, addrA, 80))
	deny := PeerRule{ID: "pr_0000000a", Action: "deny", From: rtB, To: rtA, Proto: "tcp", Ports: []PortRange{{From: 22}}}
	if got := r.routed(t, Routed{Rules: []PeerRule{deny}}); !got.OK {
		t.Fatal(got.Error)
	}
	if f := r.ct.Flows(); len(f) != 1 || f[0].DstPort != 80 {
		t.Errorf("left %+v", f)
	}
	// A rule for a machine that is not on the bridge (yet) makes no rule: nothing is cut for it.
	n := len(r.ct.Cuts())
	if got := r.routed(t, Routed{Rules: []PeerRule{deny, {ID: "pr_0000000b", Action: "deny", From: rtC, To: rtA}}}); !got.OK || len(r.ct.Cuts()) != n {
		t.Errorf("%+v, %d cuts (wanted %d)", got, len(r.ct.Cuts()), n)
	}
}

func TestACutThatFailsIsTriedAgainAndIsNotAFailureOfTheRequest(t *testing.T) {
	r := newRulesRig(t, "", 20*time.Millisecond)
	r.setUp(t)
	r.ct.Track(tcpFlow(addrA, addrB, 5433))
	r.ct.Err = errors.New("netlink: no buffer space available")
	go r.s.Serve(context.Background(), nopListener{})
	// The rules are in force (they hold for new connections); the request is answered with success, and the stats say what is owed.
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatalf("a cut that failed failed the request: %s", got.Error)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(r.ct.Flows()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(r.ct.Flows()) != 0 {
		t.Fatal("the heal did not try the cut again")
	}
	if st := r.do(Request{Op: "stats", Bridge: rtBridge}); !st.OK || st.Stats.CutPending {
		t.Errorf("%+v", st)
	}
}

func TestRestrictedPeersAreRefusedWhereTheKernelsTableCannotBeCut(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	r.ct.Unavailable = errors.New("operation not permitted")
	f := r.do(Request{Op: "features"})
	if len(f.Features.RulesMissing) != 1 || !strings.Contains(f.Features.RulesMissing[0], FeatConntrackNL) || !strings.Contains(f.Features.RulesMissing[0], "operation not permitted") {
		t.Errorf("%+v", f.Features)
	}
	if len(f.Features.RoutedMissing) != 0 {
		t.Errorf("the open default is missing something: %v", f.Features.RoutedMissing)
	}
	// A program that was made without it holds the open default and refuses the rest, naming what it lacks.
	s2 := &Server{NFT: &isolatetest.NFT{}, StateDir: t.TempDir(), Heal: -1, Forwarding: r.fw}
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	s2.Do(context.Background(), Request{Op: "add", Bridge: rtBridge})
	if got := s2.Do(context.Background(), Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{Only: true}}); got.OK || !strings.Contains(got.Error, "restricted") {
		t.Errorf("%+v", got)
	}
	if got := s2.Do(context.Background(), Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{Rules: []PeerRule{{ID: "pr_00000001", Action: "deny", From: "*", To: "*"}}}}); got.OK {
		t.Errorf("a deny rule with no way to cut: %+v", got)
	}
	if got := s2.Do(context.Background(), Request{Op: "routed", Bridge: rtBridge, Routed: &Routed{}}); !got.OK {
		t.Errorf("the open default: %+v", got)
	}
	// The probes of the rules are scripts the firewall takes, and a firewall that lacks one is named.
	g := &isolatetest.NFT{}
	for _, p := range RulesProbes {
		if err := g.Check(context.Background(), p.Script); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
	r.ct.Unavailable = nil
	h := &isolatetest.NFT{Lacking: map[string]bool{FeatPeerRules: true}}
	s3 := &Server{NFT: h, StateDir: t.TempDir(), Heal: -1, Forwarding: r.fw, Conntrack: r.ct}
	if err := s3.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f := s3.Do(context.Background(), Request{Op: "features"}); len(f.Features.RulesMissing) != 1 || !strings.HasPrefix(f.Features.RulesMissing[0], FeatPeerRules+" (") {
		t.Errorf("%+v", f.Features)
	}
}

func TestStatsAreTheCountersOfTheRulesAndOfTheDropAtTheEnd(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432, {ID: "pr_00000002", Action: "deny", From: rtB, To: rtA}}}); !got.OK {
		t.Fatal(got.Error)
	}
	st := r.do(Request{Op: "stats", Bridge: rtBridge})
	if !st.OK || len(st.Stats.Rules) != 2 || st.Stats.DroppedPackets != 0 {
		t.Fatalf("%+v", st)
	}
	r.nft.AddPackets("pr_00000001", 7, 700)
	r.nft.AddPackets("pr_00000002", 2, 120)
	r.nft.AddDropped(rtBridge, 5, 300)
	st = r.do(Request{Op: "stats", Bridge: rtBridge})
	got := map[string]RuleStat{}
	for _, x := range st.Stats.Rules {
		got[x.ID] = x
	}
	if got["pr_00000001"].Packets != 7 || got["pr_00000001"].Bytes != 700 || got["pr_00000002"].Packets != 2 || st.Stats.DroppedPackets != 5 || st.Stats.DroppedBytes != 300 {
		t.Errorf("%+v", st.Stats)
	}
	// The ask of a name that is not ours is refused, as every op is.
	if got := r.do(Request{Op: "stats", Bridge: "incusbr0"}); got.OK {
		t.Error("the stats of a bridge that is not ours")
	}
	// The counters are the daemon's to ask for through a Client too (the field is in the answer as JSON).
	if b := mustJSON(st); !strings.Contains(string(b), `"dropped_packets":5`) {
		t.Errorf("%s", b)
	}
}

func TestATableThatIsDeletedClosesTheForwardingFirstAndIsMadeAgain(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatal(got.Error)
	}
	go r.s.Serve(context.Background(), nopListener{})
	if !r.fw.On(rtBridge) {
		t.Fatal("not on")
	}
	// Another tool deletes the table: a bridge with no table routes everything, so the switch goes off before the table is made again.
	r.nft.Remove()
	r.tables <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	for (!r.nft.Has() || !r.fw.On(rtBridge)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !r.nft.Has() || !r.fw.On(rtBridge) {
		t.Fatalf("table %v, switch %v", r.nft.Has(), r.fw.On(rtBridge))
	}
	sets := r.fw.Sets()
	if len(sets) < 3 || sets[len(sets)-2] != rtBridge+" off" || sets[len(sets)-1] != rtBridge+" on" {
		t.Errorf("the switch: %v", sets)
	}
	if got := r.do(Request{Op: "check", Bridge: rtBridge}); !got.OK {
		t.Error(got.Error)
	}
	// A table of other rules (the allow rule gone) is not what was asked: the same.
	r.nft.Remove()
	if err := r.nft.Apply(context.Background(), Script([]string{rtBridge}, nil)); err != nil {
		t.Fatal(err)
	}
	r.tables <- struct{}{}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.do(Request{Op: "check", Bridge: rtBridge}); got.OK {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.do(Request{Op: "check", Bridge: rtBridge}); !got.OK {
		t.Errorf("the table was not made again: %s", got.Error)
	}
}

func TestAPortThatChangesItsAddressIsCutAndTheRulesFollowTheName(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatal(got.Error)
	}
	r.ct.Track(tcpFlow(addrA, addrB, 5432))
	// The machine b is destroyed and another has its name (the address is another): the rule is for the name, so the connection of the old one
	// to the old address (which is not b's any more) is not allowed by it.
	ports := routedPorts()
	ports[1].Address = "10.99.10.9"
	if got := r.do(Request{Op: "ports", Bridge: rtBridge, Ports: ports}); !got.OK {
		t.Fatal(got.Error)
	}
	if f := r.ct.Flows(); len(f) != 0 {
		t.Errorf("a connection to an address that is not b's is still tracked: %+v", f)
	}
	if !strings.Contains(listed(t, r.nft), `"right":"10.99.10.9"`) {
		t.Errorf("the rule did not follow the name:\n%s", listed(t, r.nft))
	}
	// The machine is gone altogether: no rule for it, and nothing lets anything through to it.
	if got := r.do(Request{Op: "ports", Bridge: rtBridge, Ports: ports[:1]}); !got.OK {
		t.Fatal(got.Error)
	}
	if strings.Contains(listed(t, r.nft), `"op":"==","right":"10.99.10.`) {
		t.Errorf("a rule for a machine that is gone:\n%s", listed(t, r.nft))
	}
	if got := r.do(Request{Op: "check", Bridge: rtBridge}); !got.OK {
		t.Error(got.Error)
	}
}

func TestRestrictedPeersComeBackAfterARestartAndAreCutAgain(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{Only: true, Rules: []PeerRule{allowAtoB5432}}); !got.OK {
		t.Fatal(got.Error)
	}
	// The program was stopped for a while; a connection began that the rules do not allow (the table was in force, but something may have been
	// in the table of the kernel from before it): on its start, every bridge that is closed is cut once.
	r2 := &rulesRig{nft: &isolatetest.NFT{}, fw: isolatetest.NewForwarding(), ct: &isolatetest.Conntrack{}, tables: make(chan struct{}, 1)}
	r2.fw.AddInterface(rtBridge)
	r2.ct.Track(tcpFlow(addrA, addrB, 5432), tcpFlow(addrA, addrB, 25))
	r2.s = &Server{NFT: r2.nft, StateDir: r.dir, Heal: -1, Links: newLinks().get, Switch: isolatetest.NewSwitch(), Forwarding: r2.fw, Conntrack: r2.ct}
	if err := r2.s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed(t, r2.nft), `"comment":"pr_00000001"`) || !r2.fw.On(rtBridge) {
		t.Errorf("the rules did not come back:\n%s", listed(t, r2.nft))
	}
	if f := r2.ct.Flows(); len(f) != 1 || f[0].DstPort != 5432 {
		t.Errorf("after the start: %+v", f)
	}
	if got := r2.s.Do(context.Background(), Request{Op: "check", Bridge: rtBridge}); !got.OK {
		t.Error(got.Error)
	}
	// The program that has no way to cut no longer holds them: the switch of such a bridge is not turned on (fail closed).
	r3 := &rulesRig{nft: &isolatetest.NFT{}, fw: isolatetest.NewForwarding()}
	r3.fw.AddInterface(rtBridge)
	s3 := &Server{NFT: r3.nft, StateDir: r.dir, Heal: -1, Links: newLinks().get, Switch: isolatetest.NewSwitch(), Forwarding: r3.fw}
	if err := s3.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r3.fw.On(rtBridge) {
		t.Error("a restricted bridge was opened by a program that can't hold it")
	}
}

func TestEveryRoutedBridgeIsClosedWhileItsTableIsNotInForce(t *testing.T) {
	r := newRulesRig(t, "", -1)
	r.setUp(t)
	if got := r.routed(t, Routed{}); !got.OK {
		t.Fatal(got.Error)
	}
	// The open default too: with no table a bridge routes everything between its machines and to the rest of the network.
	go r.s.Serve(context.Background(), nopListener{})
	r.nft.Remove()
	r.tables <- struct{}{}
	deadline := time.Now().Add(3 * time.Second)
	// The table is made before the switch is turned on again: wait for both.
	for (!r.nft.Has() || len(r.fw.Sets()) < 3) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	sets := r.fw.Sets()
	if !r.nft.Has() || len(sets) < 3 || sets[len(sets)-2] != rtBridge+" off" {
		t.Errorf("%v (table %v)", sets, r.nft.Has())
	}
}

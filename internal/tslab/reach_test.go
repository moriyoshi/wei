package tslab

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/tsnet"

	"github.com/moriyoshi/wei/internal/netframe"
	"github.com/moriyoshi/wei/internal/netframe/netframetest"
	"github.com/moriyoshi/wei/internal/vtun"
)

// peerBytes is what the member's WireGuard has sent to the peer so far.
func peerTx(t testing.TB, m *member, peerIP netip.Addr) int64 {
	lc, _ := m.srv.LocalClient()
	st, err := lc.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range st.Peer {
		for _, ip := range p.TailscaleIPs {
			if ip == peerIP {
				return p.TxBytes
			}
		}
	}
	t.Fatalf("peer %s not in status", peerIP)
	return 0
}

// A node that another node of the tailnet offers as a subnet router or exit
// node must not become a way out for a machine. Two layers hold: the member
// does not use routes of other nodes (RouteAll off), and the device only lets
// tailnet addresses through. This shows each layer alone.
func TestSubnetRoutesAndExitNodesAreNotUsed(t *testing.T) {
	ctl, c := startControl(t)
	peer := startPeer(t, ctl, "router")
	pv4, _ := peer.TailscaleIPs()
	plc, _ := peer.LocalClient()
	if _, err := plc.EditPrefs(context.Background(), &ipn.MaskedPrefs{
		Prefs:              ipn.Prefs{AdvertiseRoutes: []netip.Prefix{netip.MustParsePrefix("192.168.50.0/24"), netip.MustParsePrefix("0.0.0.0/0")}},
		AdvertiseRoutesSet: true}); err != nil {
		t.Fatal(err)
	}
	st, _ := plc.Status(context.Background())
	c.SetSubnetRoutes(st.Self.PublicKey, []netip.Prefix{netip.MustParsePrefix("192.168.50.0/24"), netip.MustParsePrefix("0.0.0.0/0")})
	time.Sleep(1 * time.Second)

	for _, tc := range []struct {
		name     string
		routeAll bool
		wantTx   bool
	}{{"RouteAll off (what the program sets)", false, false}, {"RouteAll on (the control: routes would be used)", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			m := startMember(t, ctl, "web-"+map[bool]string{false: "off", true: "on"}[tc.routeAll], vtun.Config{NoDestinationCheck: true})
			lc, _ := m.srv.LocalClient()
			if _, err := lc.EditPrefs(context.Background(), &ipn.MaskedPrefs{Prefs: ipn.Prefs{RouteAll: tc.routeAll}, RouteAllSet: true}); err != nil {
				t.Fatal(err)
			}
			g := m.attachGuest()
			time.Sleep(1500 * time.Millisecond)
			// A packet to the tailnet's own router first, to open the path, then count.
			g.SendRaw(netframetest.UDP(m.v4, pv4, 5000, 7000, []byte("warm")))
			time.Sleep(1 * time.Second)
			before := peerTx(t, m, pv4)
			for i := 0; i < 50; i++ {
				g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("192.168.50.5"), 5000, 80, []byte("to the lan behind the router")))
				g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("8.8.8.8"), 5000, 53, []byte("to the internet")))
			}
			time.Sleep(1 * time.Second)
			after := peerTx(t, m, pv4)
			t.Logf("bytes sent to the router node: before %d, after %d", before, after)
			if tc.wantTx != (after > before) {
				t.Fatalf("with routeAll=%v the router got traffic: %v", tc.routeAll, after > before)
			}
		})
	}
	t.Run("with our destination check on, nothing reaches the engine at all", func(t *testing.T) {
		m := startMember(t, ctl, "web-checked", vtun.Config{})
		lc, _ := m.srv.LocalClient()
		lc.EditPrefs(context.Background(), &ipn.MaskedPrefs{Prefs: ipn.Prefs{RouteAll: true}, RouteAllSet: true}) // even then
		g := m.attachGuest()
		time.Sleep(1 * time.Second)
		g.SendRaw(netframetest.UDP(m.v4, pv4, 5000, 7000, []byte("warm")))
		time.Sleep(1 * time.Second)
		before := peerTx(t, m, pv4)
		for i := 0; i < 50; i++ {
			g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("192.168.50.5"), 5000, 80, []byte("x")))
			g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("8.8.8.8"), 5000, 53, []byte("x")))
		}
		time.Sleep(1 * time.Second)
		if after := peerTx(t, m, pv4); after > before {
			t.Fatalf("bytes went to the router: %d", after-before)
		}
		waitDrop(t, m, vtun.DropDestination, 100)
	})
	_ = tsnet.Server{}
}

// Two machines of one program: each is a node of its own, packets between them
// take the tailnet's path, and the source is the machine's own address, which
// the other can't forge.
func TestTwoMembersInOneProcess(t *testing.T) {
	ctl, _ := startControl(t)
	a := startMember(t, ctl, "web-a", vtun.Config{})
	b := startMember(t, ctl, "web-b", vtun.Config{})
	ga, gb := a.attachGuest(), b.attachGuest()
	pc, err := gb.ListenUDP(7000, false)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan netip.AddrPort, 8)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			ap, _ := netip.ParseAddrPort(from.String())
			if string(buf[:n]) == "hello" {
				got <- ap
			}
		}
	}()
	// A forges B's source address toward B itself and toward the tailnet: dropped.
	ga.SendRaw(netframetest.UDP(b.v4, b.v4, 5000, 7000, []byte("forged")))
	ga.SendRaw(netframetest.UDP(a.v4, b.v4, 5000, 7000, []byte("hello")))
	select {
	case from := <-got:
		if from.Addr() != a.v4 {
			t.Fatalf("B saw the source %s, want A's %s", from.Addr(), a.v4)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("A's datagram did not reach B")
	}
	waitDrop(t, a, vtun.DropSpoofed, 1)
	_ = netframe.MTU
}

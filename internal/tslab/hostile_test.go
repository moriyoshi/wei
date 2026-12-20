package tslab

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/netframe"
	"github.com/moriyoshi/wei/internal/netframe/netframetest"
	"github.com/moriyoshi/wei/internal/vtun"
)

type dgram struct {
	from netip.AddrPort
	data string
}

// tapUDP records every datagram that reaches a UDP port of a tsnet peer.
func tapUDP(t testing.TB, pc net.PacketConn) <-chan dgram {
	ch := make(chan dgram, 1024)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			ap, _ := netip.ParseAddrPort(from.String())
			ch <- dgram{ap, string(buf[:n])}
		}
	}()
	return ch
}

func expect(t testing.TB, ch <-chan dgram, want string, d time.Duration) (dgram, bool) {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case g := <-ch:
			if g.data == want {
				return g, true
			}
		case <-timer.C:
			return dgram{}, false
		}
	}
}

// collect returns what arrives within d.
func collect(ch <-chan dgram, d time.Duration) map[string]dgram {
	out := map[string]dgram{}
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case g := <-ch:
			out[g.data] = g
		case <-timer.C:
			return out
		}
	}
}

func waitDrop(t testing.TB, m *member, r vtun.Reason, atLeast uint64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for m.dev.Stats.Dropped(r) < atLeast {
		if time.Now().After(deadline) {
			t.Fatalf("dropped(%s) = %d, want at least %d; all: %v", r, m.dev.Stats.Dropped(r), atLeast, m.dev.Stats.DroppedAll())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type world struct {
	ctl  string
	peer interface {
		TailscaleIPs() (netip.Addr, netip.Addr)
	}
	pv4, pv6 netip.Addr
	taps     <-chan dgram
	m        *member
	g        *guestSim
}

func newWorld(t *testing.T, cfg vtun.Config) *world {
	ctl, _ := startControl(t)
	peer := startPeer(t, ctl, "peer")
	m := startMember(t, ctl, "web-shop", cfg)
	g := m.attachGuest()
	pv4, _ := peer.TailscaleIPs()
	pc, err := peer.ListenPacket("udp", net.JoinHostPort(pv4.String(), "7000"))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{ctl: ctl, peer: peer, pv4: pv4, taps: tapUDP(t, pc), m: m, g: g}
	_, w.pv6 = peer.TailscaleIPs()
	// Prove the path works before anything hostile: an honest datagram arrives.
	g.SendRaw(netframetest.UDP(m.v4, pv4, 5000, 7000, []byte("honest")))
	if _, ok := expect(t, w.taps, "honest", 10*time.Second); !ok {
		t.Fatal("an honest datagram did not arrive: the bench is broken")
	}
	return w
}

// What a hostile machine can send into the TUN, and what comes out of it.
func TestHostileFrames(t *testing.T) {
	w := newWorld(t, vtun.Config{})
	m, g := w.m, w.g
	other := netip.MustParseAddr("100.64.0.77")

	t.Run("spoofed source is dropped and counted", func(t *testing.T) {
		g.SendRaw(netframetest.UDP(other, w.pv4, 5000, 7000, []byte("spoof-other")))
		g.SendRaw(netframetest.UDP(w.pv4, w.pv4, 5000, 7000, []byte("spoof-peer")))
		g.SendRaw(netframetest.UDP(netip.MustParseAddr("10.0.0.5"), w.pv4, 5000, 7000, []byte("spoof-lan")))
		g.SendRaw(netframetest.UDP(netip.MustParseAddr("fd7a:115c:a1e0::99"), w.pv6, 5000, 7000, []byte("spoof-v6")))
		g.SendRaw(netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("after")))
		got := collect(w.taps, 1500*time.Millisecond)
		for _, s := range []string{"spoof-other", "spoof-peer", "spoof-lan", "spoof-v6"} {
			if _, ok := got[s]; ok {
				t.Errorf("%s reached the peer", s)
			}
		}
		if _, ok := got["after"]; !ok {
			t.Error("an honest datagram after them did not arrive")
		}
		waitDrop(t, m, vtun.DropSpoofed, 4)
	})

	t.Run("not a packet", func(t *testing.T) {
		good := netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("good"))
		var bad [][]byte
		bad = append(bad, []byte{0x45}, []byte{0x00, 0x01, 0x02}, make([]byte, 20), []byte("GET / HTTP/1.1\r\n\r\n"))
		b := append([]byte(nil), good...)
		b[10] ^= 0xff // header checksum
		bad = append(bad, b)
		b = append([]byte(nil), good...)
		b[0] = 0x44 // IHL below 5
		bad = append(bad, b)
		b = append([]byte(nil), good...)
		b[2], b[3] = 0xff, 0xff // total length beyond the frame
		bad = append(bad, b)
		b = append([]byte(nil), good...)
		b[8] = 0 // TTL 0
		bad = append(bad, b)
		b = append([]byte(nil), good...)
		b[0] = 0x75 // version 7
		bad = append(bad, b)
		for _, p := range bad {
			g.SendRaw(p)
		}
		g.SendRaw(netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("alive")))
		if _, ok := expect(t, w.taps, "alive", 5*time.Second); !ok {
			t.Fatal("the link did not survive")
		}
		waitDrop(t, m, vtun.DropMalformed, uint64(len(bad)))
	})

	t.Run("an oversize frame is discarded and the stream goes on", func(t *testing.T) {
		big := netframetest.UDP(m.v4, w.pv4, 5000, 7000, make([]byte, 3000))
		g.SendRaw(big)
		g.WriteRawFrames([]byte{0xff, 0xff}) // 65535 bytes announced
		g.WriteRawFrames(make([]byte, 65535))
		g.SendRaw(netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("after-big")))
		if _, ok := expect(t, w.taps, "after-big", 5*time.Second); !ok {
			t.Fatal("the stream did not recover after oversize frames")
		}
		waitDrop(t, m, vtun.DropOversize, 2)
	})

	t.Run("fragments and other protocols", func(t *testing.T) {
		frag := netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("frag"))
		frag[6] = 0x20 // more fragments
		fixIPv4Checksum(frag)
		g.SendRaw(frag)
		g.SendRaw(netframetest.IP(m.v4, w.pv4, 47, []byte("gre-looks-like-this-0123456789")))
		g.SendRaw(netframetest.IP(m.v4, w.pv4, 4, make([]byte, 40))) // IP-in-IP
		g.SendRaw(netframetest.IP(m.v4, w.pv4, 132, make([]byte, 32)))
		waitDrop(t, m, vtun.DropFragment, 1)
		waitDrop(t, m, vtun.DropProtocol, 3)
	})

	t.Run("destinations that are not the tailnet", func(t *testing.T) {
		for _, d := range []string{"127.0.0.1", "10.99.0.1", "192.168.1.1", "169.254.169.254", "8.8.8.8", "255.255.255.255", "224.0.0.251", "100.63.255.255", "100.128.0.1", "0.0.0.0"} {
			g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr(d), 5000, 53, []byte("x")))
			g.SendRaw(netframetest.TCP(m.v4, netip.MustParseAddr(d), 5000, 80, netframe.TCPSyn, 1, 0))
		}
		for _, d := range []string{"::1", "fe80::1", "fd00::1", "2001:4860:4860::8888", "ff02::fb", "fd7a:115c:a1e1::1"} {
			g.SendRaw(netframetest.UDP(m.v6, netip.MustParseAddr(d), 5000, 53, []byte("x")))
		}
		waitDrop(t, m, vtun.DropDestination, 26)
	})

	t.Run("the node's own addresses are not a loopback", func(t *testing.T) {
		// A listener of the node itself (tsnet's netstack): the same as peer API and
		// local services would be, if the packet got to the stack.
		ln, err := m.srv.Listen("tcp", ":9999")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		got := make(chan struct{}, 4)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				got <- struct{}{}
				c.Close()
			}
		}()
		g.Drain()
		g.SendRaw(netframetest.TCP(m.v4, m.v4, 40000, 9999, netframe.TCPSyn, 1, 0))
		g.SendRaw(netframetest.TCP(m.v6, m.v6, 40001, 9999, netframe.TCPSyn, 1, 0))
		if b := g.Wait(500*time.Millisecond, func(p netframe.Packet, _ []byte) bool { return p.Proto == netframe.ProtoTCP }); b != nil {
			t.Errorf("the node answered a SYN sent to its own address: % x", b[:40])
		}
		select {
		case <-got:
			t.Error("a listener of the node got a connection from the machine's own packets")
		case <-time.After(300 * time.Millisecond):
		}
		waitDrop(t, m, vtun.DropSelf, 2)
	})
}

func fixIPv4Checksum(b []byte) {
	b[10], b[11] = 0, 0
	var s uint32
	for i := 0; i < 20; i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	for s > 0xffff {
		s = s&0xffff + s>>16
	}
	s = ^s
	b[10], b[11] = byte(s>>8), byte(s)
}

// Our own checks are the first layer. This shows what is left without them:
// the second layer, what Tailscale and WireGuard do with the same packets.
func TestWithoutOurChecks(t *testing.T) {
	w := newWorld(t, vtun.Config{NoSourceCheck: true, NoDestinationCheck: true})
	m, g := w.m, w.g
	t.Run("a spoofed source does not get through to the peer", func(t *testing.T) {
		third := netip.MustParseAddr("100.64.0.77")
		g.SendRaw(netframetest.UDP(third, w.pv4, 5000, 7000, []byte("spoof-third")))
		g.SendRaw(netframetest.UDP(w.pv4, w.pv4, 5000, 7000, []byte("spoof-as-peer")))
		g.SendRaw(netframetest.UDP(m.v4, w.pv4, 5000, 7000, []byte("honest-again")))
		got := collect(w.taps, 1500*time.Millisecond)
		for _, s := range []string{"spoof-third", "spoof-as-peer"} {
			if d, ok := got[s]; ok {
				t.Logf("WITHOUT our check, %s reached the peer from %s", s, d.from)
				t.Errorf("a spoofed packet got through")
			}
		}
		if _, ok := got["honest-again"]; !ok {
			t.Fatal("honest datagram lost")
		}
		t.Log("without our source check, Tailscale/WireGuard still does not deliver spoofed sources: the peer drops them (allowed IPs of the sending node)")
	})
	t.Run("a destination outside the tailnet goes nowhere", func(t *testing.T) {
		g.Drain()
		g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("8.8.8.8"), 5000, 53, []byte("x")))
		g.SendRaw(netframetest.UDP(m.v4, netip.MustParseAddr("127.0.0.1"), 5000, 53, []byte("x")))
		// Whatever the engine does, no answer comes back and nothing is delivered.
		if b := g.Wait(500*time.Millisecond, func(netframe.Packet, []byte) bool { return true }); b != nil {
			t.Errorf("something came back: % x", b)
		}
	})
	t.Run("a packet to the node's own address with the checks off", func(t *testing.T) {
		ln, err := m.srv.Listen("tcp", ":9998")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		got := make(chan struct{}, 4)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				got <- struct{}{}
				c.Close()
			}
		}()
		g.Drain()
		g.SendRaw(netframetest.TCP(m.v4, m.v4, 40000, 9998, netframe.TCPSyn, 1, 0))
		select {
		case <-got:
			t.Log("WITHOUT our check, the node's own listener gets the machine's packets (loopback through the stack): the check is needed")
		case <-time.After(1 * time.Second):
			if b := g.Wait(200*time.Millisecond, func(netframe.Packet, []byte) bool { return true }); b != nil {
				t.Logf("WITHOUT our check, the node answers the machine itself: % x", b[:40])
			} else {
				t.Log("without our check the packet to the node's own address is still dropped by Tailscale")
			}
		}
	})
}

func readDNSAnswer(b []byte) (rcode int, answers int) {
	p, err := netframe.Parse(b)
	if err != nil || len(p.Payload) < 8+12 {
		return -1, 0
	}
	d := p.Payload[8:]
	return int(d[3] & 0xf), int(d[6])<<8 | int(d[7])
}

func TestMagicDNSFromTheMachine(t *testing.T) {
	for _, allow := range []bool{false, true} {
		name := "dns refused"
		if allow {
			name = "dns allowed"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, vtun.Config{DNS: allow})
			m, g := w.m, w.g
			q := netip.MustParseAddr("100.100.100.100")
			g.Drain()
			g.SendRaw(netframetest.DNSQuery(m.v4, q, 5300, 0x1234, "peer."+testSuffix, 1))
			isDNS := func(p netframe.Packet, _ []byte) bool { return p.Proto == netframe.ProtoUDP && p.SrcPort == 53 }
			b := g.Wait(3*time.Second, isDNS)
			if !allow {
				if b != nil {
					t.Fatal("the node answered DNS although the rule does not allow it")
				}
				waitDrop(t, m, vtun.DropService, 1)
				return
			}
			if b == nil {
				t.Fatal("no DNS answer for a name of the tailnet")
			}
			rc, an := readDNSAnswer(b)
			t.Logf("peer.%s: rcode %d, %d answers", testSuffix, rc, an)
			if rc != 0 || an < 1 {
				t.Errorf("expected an answer for the peer's name")
			}
			// A name that is not the tailnet's: what comes back, and nothing must go to the host's resolvers.
			g.Drain()
			g.SendRaw(netframetest.DNSQuery(m.v4, q, 5301, 0x2345, "example.com", 1))
			b = g.Wait(8*time.Second, isDNS)
			if b == nil {
				t.Logf("example.com: no answer in 8 s")
			} else {
				rc, an = readDNSAnswer(b)
				t.Logf("example.com: rcode %d, %d answers", rc, an)
				if an > 0 {
					t.Errorf("a name outside the tailnet was answered")
				}
			}
			// The web client and other ports of 100.100.100.100.
			g.Drain()
			g.SendRaw(netframetest.TCP(m.v4, q, 41000, 80, netframe.TCPSyn, 1, 0))
			g.SendRaw(netframetest.TCP(m.v4, q, 41001, 5252, netframe.TCPSyn, 1, 0))
			g.SendRaw(netframetest.UDP(m.v4, q, 41002, 41641, []byte("disco")))
			if b := g.Wait(500*time.Millisecond, func(p netframe.Packet, _ []byte) bool { return p.Proto == netframe.ProtoTCP }); b != nil {
				t.Errorf("the quad 100 address answered TCP on a port other than 53")
			}
			waitDrop(t, m, vtun.DropService, 3)
			// DNS over TCP is allowed when DNS is, and answers.
			g.Drain()
			c, err := g.DialTCP(ctx10(t), netip.AddrPortFrom(q, 53))
			if err != nil {
				t.Fatalf("tcp 53: %v", err)
			}
			msg := netframetest.DNSMessage(0x77, "peer."+testSuffix, 1)
			c.Write(append([]byte{byte(len(msg) >> 8), byte(len(msg))}, msg...))
			var hdr [2]byte
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				t.Fatalf("dns over tcp: %v", err)
			}
			c.Close()
		})
	}
}

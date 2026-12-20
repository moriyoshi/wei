package tslab

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/netframe"
	"github.com/moriyoshi/wei/internal/netframe/netframetest"
	"github.com/moriyoshi/wei/internal/tsprobe"
	"github.com/moriyoshi/wei/internal/vtun"
)

func ctx10(t testing.TB) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

// The machine behind a member reaches the tailnet and is reached from it, as
// a node of its own: TCP, UDP and ping, IPv4 and IPv6, and a service in the
// machine sees the visitor's own tailnet address.
func TestMemberIsAFullNode(t *testing.T) {
	ctl, _ := startControl(t)
	peer := startPeer(t, ctl, "peer")
	m := startMember(t, ctl, "web-shop", vtun.Config{})
	g := m.attachGuest()
	pv4, pv6 := peer.TailscaleIPs()

	// A service on the peer, TCP and UDP.
	ln, err := peer.Listen("tcp", ":7000")
	if err != nil {
		t.Fatal(err)
	}
	go tsprobe.ServeTCP(ln)
	pc, err := peer.ListenPacket("udp", net.JoinHostPort(pv4.String(), "7000"))
	if err != nil {
		t.Fatal(err)
	}
	go tsprobe.ServeUDP(pc)

	for _, ip := range []netip.Addr{pv4, pv6} {
		// The machine connects out.
		c, err := g.DialTCP(ctx10(t), netip.AddrPortFrom(ip, 7000))
		if err != nil {
			t.Fatalf("tcp to %s: %v", ip, err)
		}
		c.Write(append([]byte{'E'}, make([]byte, 8)...))
		c.Write([]byte("hello"))
		buf := make([]byte, 5)
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
			t.Fatalf("echo over %s: %q %v", ip, buf, err)
		}
		c.Close()
	}
	// UDP from the machine (IPv4).
	u, err := g.DialUDP(m.v4, netip.AddrPortFrom(pv4, 7000))
	if err != nil {
		t.Fatal(err)
	}
	u.Write([]byte("Pping"))
	u.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 16)
	if n, err := u.Read(buf); err != nil || string(buf[:n]) != "Pping" {
		t.Fatalf("udp echo: %q %v", buf[:n], err)
	}
	// Ping, both families.
	for i, pair := range [][2]netip.Addr{{m.v4, pv4}, {m.v6, pv6}} {
		g.Drain()
		g.SendRaw(netframetest.Echo(pair[0], pair[1], 77, uint16(i), false))
		if g.Wait(5*time.Second, isEchoReply) == nil {
			t.Fatalf("no echo reply from %s", pair[1])
		}
	}

	// The tailnet connects in: the service in the machine sees the peer's own address.
	gl, err := g.ListenTCP(8080, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 1)
	go func() {
		c, err := gl.Accept()
		if err != nil {
			return
		}
		seen <- c.RemoteAddr().String()
		io.Copy(c, c)
		c.Close()
	}()
	c, err := peer.Dial(ctx10(t), "tcp", net.JoinHostPort(m.v4.String(), "8080"))
	if err != nil {
		t.Fatalf("peer to machine: %v", err)
	}
	c.Write([]byte("back"))
	buf = make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "back" {
		t.Fatalf("%q %v", buf, err)
	}
	c.Close()
	select {
	case ra := <-seen:
		if ap, _ := netip.ParseAddrPort(ra); ap.Addr() != pv4 {
			t.Fatalf("the service saw %s, want %s", ra, pv4)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no connection seen")
	}
	// The peer pings the machine (the kernel of the machine answers).
	g.Drain()
	lc, _ := peer.LocalClient()
	pr, err := lc.Ping(ctx10(t), m.v4, "ICMP")
	if err != nil || pr.Err != "" {
		t.Fatalf("ping from the peer: %v %+v", err, pr)
	}
	t.Logf("member stats: from guest %d, to guest %d, dropped %v", m.dev.Stats.FromGuestPackets.Load(), m.dev.Stats.ToGuestPackets.Load(), m.dev.Stats.DroppedAll())
	_ = netframe.MTU
}

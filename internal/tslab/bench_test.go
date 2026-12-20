package tslab

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"tailscale.com/ipn"
	"tailscale.com/logtail"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"

	"github.com/moriyoshi/wei/internal/netframe"
	"github.com/moriyoshi/wei/internal/vtun"
)

func init() {
	logtail.Disable() // nothing leaves this computer
	netns.SetEnabled(false)
}

var testSuffix = "tail-scale.ts.net"

// startControl runs Tailscale's test control server with its DERP and STUN
// servers on 127.0.0.1.
func startControl(t testing.TB) (string, *testcontrol.Server) {
	t.Helper()
	logf := logger.Discard
	if os.Getenv("TSLAB_VERBOSE") != "" {
		logf = t.Logf
	}
	derpMap := integration.RunDERPAndSTUN(t, logf, "127.0.0.1")
	c := &testcontrol.Server{
		DERPMap:        derpMap,
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: testSuffix,
		Logf:           logf,
	}
	c.HTTPTestServer = httptest.NewUnstartedServer(http.HandlerFunc(c.ServeHTTP))
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	return c.HTTPTestServer.URL, c
}

// startPeer is a plain tsnet node, as another computer of the user's.
func startPeer(t testing.TB, ctl, name string) *tsnet.Server {
	t.Helper()
	s := &tsnet.Server{Dir: t.TempDir(), Hostname: name, ControlURL: ctl, UserLogf: func(string, ...any) {}}
	t.Cleanup(func() { s.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := s.Up(ctx); err != nil {
		t.Fatalf("peer %s: %v", name, err)
	}
	return s
}

// member is a node whose TUN is a vtun.Device, and the machine behind it.
type member struct {
	t      testing.TB
	srv    *tsnet.Server
	dev    *vtun.Device
	guest  *guestSim
	v4, v6 netip.Addr
}

func startMember(t testing.TB, ctl, name string, cfg vtun.Config) *member {
	t.Helper()
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	dev := vtun.New(cfg)
	srv := &tsnet.Server{Dir: t.TempDir(), Hostname: name, ControlURL: ctl, Tun: dev, UserLogf: func(string, ...any) {}}
	t.Cleanup(func() { srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := srv.Up(ctx); err != nil {
		t.Fatalf("member %s: %v", name, err)
	}
	lc, err := srv.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	// As the program does: routes of other nodes (subnets, exit nodes) are not used.
	if _, err := lc.EditPrefs(ctx, &ipn.MaskedPrefs{Prefs: ipn.Prefs{RouteAll: false}, RouteAllSet: true}); err != nil {
		t.Fatal(err)
	}
	v4, v6 := srv.TailscaleIPs()
	dev.SetAddrs(v4, v6)
	return &member{t: t, srv: srv, dev: dev, v4: v4, v6: v6}
}

// attachGuest connects a machine's network stack to the member.
func (m *member) attachGuest() *guestSim {
	a, b := tcpPair(m.t)
	m.dev.Attach(a)
	g := newGuest(m.t, b, m.v4, m.v6)
	m.guest = g
	return g
}

// tcpPair is a connected pair of sockets, so that the link has the buffering of a real one.
func tcpPair(t testing.TB) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); ch <- c }()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b := <-ch
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

// guestSim is a machine's network stack (gVisor) behind a stream of frames,
// with a tap on what comes to it and a way to send raw packets, which is what a
// hostile machine can do.
type guestSim struct {
	t    testing.TB
	st   *stack.Stack
	ep   *channel.Endpoint
	conn net.Conn
	wmu  sync.Mutex
	rx   chan []byte // every packet that came from the host, copied
	done chan struct{}
}

func newGuest(t testing.TB, conn net.Conn, addrs ...netip.Addr) *guestSim {
	t.Helper()
	st := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4, icmp.NewProtocol6},
	})
	ep := channel.New(512, uint32(netframe.MTU), "")
	if e := st.CreateNIC(1, ep); e != nil {
		t.Fatal(e)
	}
	for _, a := range addrs {
		proto := ipv4.ProtocolNumber
		if a.Is6() {
			proto = ipv6.ProtocolNumber
		}
		pa := tcpip.ProtocolAddress{Protocol: proto, AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(a.AsSlice()), PrefixLen: a.BitLen()}}
		if e := st.AddProtocolAddress(1, pa, stack.AddressProperties{}); e != nil {
			t.Fatal(e)
		}
	}
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}, {Destination: header.IPv6EmptySubnet, NIC: 1}})
	g := &guestSim{t: t, st: st, ep: ep, conn: conn, rx: make(chan []byte, 4096), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); close(g.done); conn.Close(); st.Close() })
	go func() { // out of the stack, to the host
		for {
			pkt := ep.ReadContext(ctx)
			if pkt == nil {
				return
			}
			v := pkt.ToView()
			b := append([]byte(nil), v.AsSlice()...)
			v.Release()
			pkt.DecRef()
			g.SendRaw(b)
		}
	}()
	go func() { // from the host, into the stack
		fr := netframe.NewReader(conn)
		buf := make([]byte, netframe.MaxFrame)
		for {
			n, err := fr.Next(buf)
			if err != nil {
				if err == netframe.ErrTooLong {
					continue
				}
				return
			}
			b := append([]byte(nil), buf[:n]...)
			select {
			case g.rx <- b:
			default:
			}
			proto := ipv4.ProtocolNumber
			if b[0]>>4 == 6 {
				proto = ipv6.ProtocolNumber
			}
			pb := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(b)})
			ep.InjectInbound(proto, pb)
			pb.DecRef()
		}
	}()
	return g
}

// SendRaw writes a packet to the host as it is.
func (g *guestSim) SendRaw(pkt []byte) {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	_, _ = g.conn.Write(netframe.AppendFrame(nil, pkt))
}

// WriteRawFrames writes bytes to the stream as they are (for a broken frame).
func (g *guestSim) WriteRawFrames(b []byte) {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	_, _ = g.conn.Write(b)
}

// Wait returns the first packet from the host that match accepts, or nil.
func (g *guestSim) Wait(d time.Duration, match func(netframe.Packet, []byte) bool) []byte {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case b := <-g.rx:
			if p, err := netframe.Parse(b); err == nil && match(p, b) {
				return b
			}
		case <-timer.C:
			return nil
		}
	}
}

// Drain forgets what came so far.
func (g *guestSim) Drain() {
	for {
		select {
		case <-g.rx:
		default:
			return
		}
	}
}

func fullAddr(a netip.AddrPort) tcpip.FullAddress {
	return tcpip.FullAddress{Addr: tcpip.AddrFromSlice(a.Addr().AsSlice()), Port: a.Port()}
}

func protoOf(a netip.Addr) tcpip.NetworkProtocolNumber {
	if a.Is6() {
		return ipv6.ProtocolNumber
	}
	return ipv4.ProtocolNumber
}

// DialTCP connects from the machine.
func (g *guestSim) DialTCP(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
	return gonet.DialContextTCP(ctx, g.st, fullAddr(to), protoOf(to.Addr()))
}

// ListenTCP serves in the machine.
func (g *guestSim) ListenTCP(port uint16, v6 bool) (net.Listener, error) {
	p := ipv4.ProtocolNumber
	if v6 {
		p = ipv6.ProtocolNumber
	}
	return gonet.ListenTCP(g.st, tcpip.FullAddress{Port: port}, p)
}

// ListenUDP serves datagrams in the machine.
func (g *guestSim) ListenUDP(port uint16, v6 bool) (net.PacketConn, error) {
	p := ipv4.ProtocolNumber
	if v6 {
		p = ipv6.ProtocolNumber
	}
	return gonet.DialUDP(g.st, &tcpip.FullAddress{Port: port}, nil, p)
}

// DialUDP opens a socket in the machine to a remote address.
func (g *guestSim) DialUDP(from netip.Addr, to netip.AddrPort) (net.Conn, error) {
	l := tcpip.FullAddress{Addr: tcpip.AddrFromSlice(from.AsSlice())}
	r := fullAddr(to)
	return gonet.DialUDP(g.st, &l, &r, protoOf(to.Addr()))
}

func isEchoReply(p netframe.Packet, _ []byte) bool {
	return p.Proto == netframe.ProtoICMP && p.ICMPType == 0 || p.Proto == netframe.ProtoICMPv6 && p.ICMPType == 129
}

var _ = io.EOF

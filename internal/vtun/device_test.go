package vtun

import (
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/wireguard-go/tun"

	"github.com/moriyoshi/wei/internal/netframe"
	"github.com/moriyoshi/wei/internal/netframe/netframetest"
)

var (
	me4   = netip.MustParseAddr("100.64.0.2")
	me6   = netip.MustParseAddr("fd7a:115c:a1e0::2")
	peer4 = netip.MustParseAddr("100.64.0.1")
	peer6 = netip.MustParseAddr("fd7a:115c:a1e0::1")
)

// rig is a Device with a guest on the other end of a pipe-like connection.
type rig struct {
	t     *testing.T
	d     *Device
	guest net.Conn
	rd    *netframe.Reader
	now   time.Time
	mu    sync.Mutex
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	r := &rig{t: t, now: time.Unix(1_700_000_000, 0)}
	cfg.Now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	r.d = New(cfg)
	r.d.SetAddrs(me4, me6)
	a, b := net.Pipe()
	r.guest = b
	r.rd = netframe.NewReader(b)
	r.d.Attach(a)
	t.Cleanup(func() { r.d.Close(); b.Close() })
	return r
}

func (r *rig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

// send writes a packet from the guest.
func (r *rig) send(p []byte) {
	r.t.Helper()
	r.guest.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := r.guest.Write(netframe.AppendFrame(nil, p)); err != nil {
		r.t.Fatal(err)
	}
}

// engine returns the next packet the engine would read, or nil after d.
func (r *rig) engine(d time.Duration) []byte {
	type res struct {
		b []byte
	}
	ch := make(chan res, 1)
	go func() {
		slab := make([]byte, 2048)
		pk := make([]tun.ReadPacket, 1)
		n, err := r.d.Read(slab, pk)
		if err != nil || n == 0 {
			ch <- res{nil}
			return
		}
		ch <- res{append([]byte(nil), slab[pk[0].Offset:pk[0].Offset+pk[0].Size]...)}
	}()
	select {
	case x := <-ch:
		return x.b
	case <-time.After(d):
		// The reader goroutine is still waiting; a later send would be taken by it. Feed it nothing and let Close end it.
		r.t.Cleanup(func() {})
		return nil
	}
}

// engineNone says that nothing reaches the engine within d: it uses a packet
// that must arrive afterwards as the marker.
func (r *rig) expectOnly(want ...string) {
	r.t.Helper()
	if r.d.policy.Load().direction == IncomingOnly {
		// The marker is the answer to a flow of the tailnet, or it would be refused too.
		r.toGuest(netframetest.UDP(peer4, me4, 1111, 9999, nil))
		r.fromHost(time.Second)
	}
	r.send(netframetest.UDP(me4, peer4, 9999, 1111, []byte("marker")))
	var got []string
	for {
		b := r.engine(2 * time.Second)
		if b == nil {
			r.t.Fatalf("no marker; got %v", got)
		}
		p, _ := netframe.Parse(b)
		if p.DstPort == 1111 {
			break
		}
		got = append(got, string(p.Payload[8:]))
	}
	if len(got) != len(want) {
		r.t.Fatalf("the engine got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			r.t.Fatalf("the engine got %v, want %v", got, want)
		}
	}
}

// toGuest hands the device a packet from the tailnet, as the engine does.
func (r *rig) toGuest(p []byte) {
	r.t.Helper()
	buf := make([]byte, 16+len(p))
	copy(buf[16:], p)
	if n, err := r.d.Write([][]byte{buf}, 16); err != nil || n != 1 {
		r.t.Fatal(n, err)
	}
}

// fromHost returns the next packet the guest receives, or nil after d.
func (r *rig) fromHost(d time.Duration) []byte {
	r.guest.SetReadDeadline(time.Now().Add(d))
	buf := make([]byte, netframe.MaxFrame)
	n, err := r.rd.Next(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

func TestChecks(t *testing.T) {
	r := newRig(t, Config{})
	good := func(s string) []byte { return netframetest.UDP(me4, peer4, 1000, 2000, []byte(s)) }
	r.send(good("one"))
	r.send(netframetest.UDP(peer4, peer4, 1000, 2000, []byte("spoofed")))
	r.send(netframetest.UDP(me4, netip.MustParseAddr("192.168.1.1"), 1000, 2000, []byte("lan")))
	r.send(netframetest.UDP(me4, me4, 1000, 2000, []byte("self")))
	r.send(netframetest.UDP(me6, me6, 1000, 2000, []byte("self6")))
	r.send(netframetest.UDP(me6, peer6, 1000, 2000, []byte("six")))
	r.send(netframetest.IP(me4, peer4, 47, make([]byte, 30)))
	r.send([]byte{1, 2, 3})
	r.expectOnly("one", "six")
	for reason, want := range map[Reason]uint64{DropSpoofed: 1, DropDestination: 1, DropSelf: 2, DropProtocol: 1, DropMalformed: 1} {
		if got := r.d.Stats.Dropped(reason); got != want {
			t.Errorf("dropped(%s) = %d, want %d", reason, got, want)
		}
	}
}

func TestQuad100OnlyDNS(t *testing.T) {
	q := netframe.MagicDNSv4
	for _, dns := range []bool{false, true} {
		r := newRig(t, Config{DNS: dns})
		r.send(netframetest.UDP(me4, q, 1000, 53, []byte("dns")))
		r.send(netframetest.TCP(me4, q, 1000, 80, netframe.TCPSyn, 1, 0))
		r.send(netframetest.UDP(me4, q, 1000, 41641, []byte("other")))
		r.send(netframetest.UDP(me6, netframe.MagicDNSv6, 1000, 53, []byte("dns6")))
		if dns {
			r.expectOnly("dns", "dns6")
		} else {
			r.expectOnly()
		}
	}
}

func TestToGuestOnlyOwnAddresses(t *testing.T) {
	r := newRig(t, Config{})
	r.toGuest(netframetest.UDP(peer4, netip.MustParseAddr("100.64.0.99"), 1, 2, []byte("not for us")))
	r.toGuest(netframetest.UDP(peer4, me4, 1, 2, []byte("for us")))
	r.toGuest(netframetest.UDP(peer6, me6, 1, 2, []byte("for us6")))
	r.toGuest([]byte{0x45, 0, 0})
	b := r.fromHost(time.Second)
	p, err := netframe.Parse(b)
	if err != nil || string(p.Payload[8:]) != "for us" {
		t.Fatalf("got %v %v", p, err)
	}
	b = r.fromHost(time.Second)
	if p, err = netframe.Parse(b); err != nil || string(p.Payload[8:]) != "for us6" {
		t.Fatalf("got %v %v", p, err)
	}
	if r.fromHost(200*time.Millisecond) != nil {
		t.Fatal("more than expected")
	}
	if g := r.d.Stats.Dropped(DropToGuest); g != 1 {
		t.Errorf("to-guest drops %d", g)
	}
}

func TestIncomingOnly(t *testing.T) {
	r := newRig(t, Config{Direction: IncomingOnly})
	// The guest starts a connection: refused, and told so.
	r.send(netframetest.TCP(me4, peer4, 40000, 22, netframe.TCPSyn, 1, 0))
	b := r.fromHost(time.Second)
	p, err := netframe.Parse(b)
	if err != nil || p.Proto != netframe.ProtoICMP || p.ICMPType != 3 || p.ICMPCode != 13 {
		t.Fatalf("expected ICMP administratively prohibited, got %+v %v", p, err)
	}
	r.send(netframetest.UDP(me4, peer4, 40000, 53, []byte("udp-out")))
	r.send(netframetest.Echo(me4, peer4, 7, 1, false))
	r.send(netframetest.Echo(me6, peer6, 7, 1, false))
	r.expectOnly()

	// The tailnet connects in: the guest's answers go out, only for that flow.
	r.toGuest(netframetest.TCP(peer4, me4, 5555, 8080, netframe.TCPSyn, 100, 0))
	if r.fromHost(time.Second) == nil {
		t.Fatal("the SYN did not reach the guest")
	}
	r.send(netframetest.TCP(me4, peer4, 8080, 5555, netframe.TCPSyn|netframe.TCPAck, 200, 101))
	r.send(netframetest.TCP(me4, peer4, 8080, 5556, netframe.TCPSyn|netframe.TCPAck, 200, 101)) // another port: not a reply
	r.send(netframetest.TCP(me4, peer4, 40001, 5555, netframe.TCPSyn, 1, 0))                    // new connection to the same remote port
	r.send(netframetest.TCP(me4, peer4, 8080, 5555, netframe.TCPAck, 201, 101))
	got := 0
	for i := 0; i < 2; i++ {
		b := r.engine(2 * time.Second)
		if b == nil {
			t.Fatal("a reply did not get out")
		}
		got++
	}
	r.expectOnly()

	// UDP and ping: replies only.
	r.toGuest(netframetest.UDP(peer4, me4, 6000, 7000, []byte("q")))
	r.fromHost(time.Second)
	r.send(netframetest.UDP(me4, peer4, 7000, 6000, []byte("answer")))
	r.send(netframetest.UDP(me4, peer4, 7000, 6001, []byte("not-an-answer")))
	r.toGuest(netframetest.Echo(peer4, me4, 42, 1, false))
	r.fromHost(time.Second)
	r.send(netframetest.Echo(me4, peer4, 42, 1, true))
	r.send(netframetest.Echo(me4, peer4, 43, 1, true))
	r.expectOnly("answer", "tsmember")

	// The flow ends when it has been idle for too long.
	r.advance(3 * time.Minute)
	r.send(netframetest.UDP(me4, peer4, 7000, 6000, []byte("late")))
	r.expectOnly()
	r.send(netframetest.TCP(me4, peer4, 8080, 5555, netframe.TCPAck, 201, 101)) // TCP is kept for an hour
	if b := r.engine(2 * time.Second); b == nil {
		t.Fatal("a TCP flow idle for 3 minutes was forgotten")
	}
	r.advance(2 * time.Hour)
	r.send(netframetest.TCP(me4, peer4, 8080, 5555, netframe.TCPAck, 201, 101))
	r.expectOnly()
}

func TestIncomingOnlyDoesNotLetTheGuestMakeEntries(t *testing.T) {
	r := newRig(t, Config{Direction: IncomingOnly})
	for i := 0; i < 20000; i++ {
		r.send(netframetest.UDP(me4, peer4, uint16(1000+i%50000), 7000, []byte("x")))
		if i%200 == 0 {
			r.fromHost(10 * time.Millisecond) // the refusals
		}
	}
	if n := r.d.ct.size(); n != 0 {
		t.Fatalf("the guest made %d entries", n)
	}
	// The table is bounded when the tailnet makes entries.
	for i := 0; i < 20000; i++ {
		r.d.ct.noteInbound(mustParse(t, netframetest.UDP(peer4, me4, uint16(i), 80, nil)))
	}
	if n := r.d.ct.size(); n > 8192 {
		t.Fatalf("table has %d entries", n)
	}
}

func mustParse(t *testing.T, b []byte) netframe.Packet {
	p, err := netframe.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A guest that does not read must not stop the engine, and the queues must not grow.
func TestStalledGuestDoesNotBlockTheEngine(t *testing.T) {
	d := New(Config{})
	d.SetAddrs(me4, me6)
	a, b := net.Pipe() // nobody reads b
	defer b.Close()
	d.Attach(a)
	defer d.Close()
	p := netframetest.UDP(peer4, me4, 1, 2, make([]byte, 1000))
	buf := make([]byte, 16+len(p))
	copy(buf[16:], p)
	start := time.Now()
	for i := 0; i < 100000; i++ {
		d.Write([][]byte{buf}, 16)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("100000 writes took %v", el)
	}
	if len(d.toGuest) > cap(d.toGuest) {
		t.Fatal("queue grew")
	}
	if d.Stats.Dropped(DropQueueFull) < 99000 {
		t.Fatalf("expected drops, got %d", d.Stats.Dropped(DropQueueFull))
	}
}

// A guest that floods must be held by backpressure: the queue stays at its bound.
func TestFloodFromGuestIsBounded(t *testing.T) {
	d := New(Config{})
	d.SetAddrs(me4, me6)
	a, b := net.Pipe()
	d.Attach(a)
	defer d.Close()
	defer b.Close()
	p := netframe.AppendFrame(nil, netframetest.UDP(me4, peer4, 1, 2, make([]byte, 1000)))
	done := make(chan int)
	go func() {
		n := 0
		b.SetWriteDeadline(time.Now().Add(1 * time.Second))
		for {
			if _, err := b.Write(p); err != nil {
				done <- n
				return
			}
			n++
		}
	}()
	n := <-done
	// Nobody reads from the engine's side: the guest could write the queue (256) plus what the loops hold, then blocks.
	if n > 256+8 {
		t.Fatalf("the guest wrote %d packets before it was held; the bound is 256", n)
	}
	if n < 256 {
		t.Fatalf("only %d packets", n)
	}
	// Reading resumes the flow.
	slab := make([]byte, 2048)
	pk := make([]tun.ReadPacket, 1)
	if c, err := d.Read(slab, pk); err != nil || c != 1 {
		t.Fatal(c, err)
	}
}

func TestNotReadyAnswersUnreachable(t *testing.T) {
	d := New(Config{})
	a, b := net.Pipe()
	d.Attach(a)
	defer d.Close()
	defer b.Close()
	b.Write(netframe.AppendFrame(nil, netframetest.UDP(me4, peer4, 1, 2, []byte("x"))))
	b.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, netframe.MaxFrame)
	n, err := netframe.NewReader(b).Next(buf)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := netframe.Parse(buf[:n])
	if p.Proto != netframe.ProtoICMP || p.ICMPType != 3 {
		t.Fatalf("not an ICMP unreachable: %+v", p)
	}
}

func TestAttachReplacesAndDetachCloses(t *testing.T) {
	d := New(Config{})
	d.SetAddrs(me4, me6)
	a1, b1 := net.Pipe()
	done1 := d.Attach(a1)
	a2, b2 := net.Pipe()
	d.Attach(a2)
	select {
	case <-done1:
	case <-time.After(time.Second):
		t.Fatal("the first attachment did not end")
	}
	if _, err := b1.Read(make([]byte, 1)); err != io.EOF && err == nil {
		t.Fatal("the old connection was not closed")
	}
	if !d.Attached() {
		t.Fatal("not attached")
	}
	d.Detach()
	if _, err := b2.Read(make([]byte, 1)); err == nil {
		t.Fatal("not closed")
	}
	d.Close()
	if _, err := d.Read(make([]byte, 2048), make([]tun.ReadPacket, 1)); err == nil {
		t.Fatal("read after close")
	}
}

// Both loops end a connection, and they may do it at once: the read loop on
// the stream's error, the write loop on Close. Ending it twice must not close
// its channel twice (a panic that took the host program down).
func TestAConnectionEndedByBothLoopsAtOnce(t *testing.T) {
	for i := 0; i < 300; i++ {
		d := New(Config{})
		d.SetAddrs(me4, me6)
		a, b := net.Pipe()
		done := d.Attach(a)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; b.Close() }()
		go func() { defer wg.Done(); <-start; d.Close() }()
		close(start)
		wg.Wait()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("the connection did not end")
		}
	}
}

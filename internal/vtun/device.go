// Package vtun is the host program's end of a machine's network link: a
// tun.Device (the kind Tailscale's tsnet takes in its field Tun) whose packets
// are not a kernel interface's but the frames of a stream that comes from a
// guest agent, through the daemon.
//
// Everything that arrives from the guest is untrusted. The Device checks each
// packet before the node's engine sees it (see Check), drops what is not
// allowed and counts it by reason, and keeps both queues bounded: a queue that
// is full drops, as a link does, and never blocks the engine, which serves all
// the node's peers, nor anything else in the process.
package vtun

import (
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/wireguard-go/tun"

	"github.com/moriyoshi/wei/internal/netframe"
)

// Direction says which connections the guest may start.
type Direction int

const (
	// Both: the guest connects out, and the tailnet connects in.
	Both Direction = iota
	// IncomingOnly: only the tailnet starts connections; the guest's packets
	// that answer them are let out, and nothing else.
	IncomingOnly
)

// Config is how a Device behaves.
type Config struct {
	// MTU of the link (default netframe.MTU).
	MTU int
	// ToEngine and ToGuest bound the queues, in packets (default 256 and 256).
	ToEngine, ToGuest int
	// Direction: see Direction.
	Direction Direction
	// DNS lets the guest ask the node's MagicDNS (UDP and TCP port 53 of the
	// quad 100 address). Without it, packets to that address are dropped.
	DNS bool
	// CheckDestination turns the tailnet-ranges rule and the rule against the
	// node's own address on (default true; tests turn it off to show what the
	// engine does without it).
	NoDestinationCheck bool
	NoSourceCheck      bool
	Log                *slog.Logger
	Now                func() time.Time
}

func (c *Config) defaults() {
	if c.MTU <= 0 {
		c.MTU = netframe.MTU
	}
	if c.ToEngine <= 0 {
		c.ToEngine = 256
	}
	if c.ToGuest <= 0 {
		c.ToGuest = 256
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
}

// Device implements tun.Device.
type Device struct {
	cfg   Config
	log   *slog.Logger
	Stats Stats

	toEngine chan []byte // checked packets from the guest
	toGuest  chan []byte // packets for the guest
	events   chan tun.Event
	closed   chan struct{}
	closeMu  sync.Once

	mu    sync.Mutex
	addrs [2]netip.Addr // the node's own IPv4 and IPv6 address (zero until known)
	conn  *attached     // the guest's side, nil when nobody is connected
	gen   uint64

	ct   *conntrack
	pool sync.Pool

	policy atomic.Pointer[policy]

	lastLog atomic.Int64 // unix nano of the last drop that was logged

	unreachMu    sync.Mutex
	unreachStart time.Time
	unreachN     int
}

// policy is the part of the configuration that can change while the device runs.
type policy struct {
	direction Direction
	dns       bool
}

// SetPolicy changes which connections the guest may start and whether it may
// ask for names. It takes effect for the next packet.
func (d *Device) SetPolicy(dir Direction, dns bool) {
	d.policy.Store(&policy{direction: dir, dns: dns})
}

// attached is one connection to the guest's side.
type attached struct {
	rw   io.ReadWriteCloser
	done chan struct{}
	// ended closes done once: the read and the write loop both end a
	// connection, and may do so at the same moment.
	ended sync.Once
}

// New returns a Device. It carries nothing until Attach connects a guest's
// side, and drops what comes until SetAddrs says what the node's addresses are.
func New(cfg Config) *Device {
	cfg.defaults()
	d := &Device{
		cfg:      cfg,
		log:      cfg.Log,
		toEngine: make(chan []byte, cfg.ToEngine),
		toGuest:  make(chan []byte, cfg.ToGuest),
		events:   make(chan tun.Event, 1),
		closed:   make(chan struct{}),
		ct:       newConntrack(),
	}
	if cfg.Now != nil {
		d.ct.now = cfg.Now
	}
	d.pool.New = func() any { b := make([]byte, netframe.MaxFrame); return &b }
	d.policy.Store(&policy{direction: cfg.Direction, dns: cfg.DNS})
	d.events <- tun.EventUp
	return d
}

// SetAddrs tells the Device the node's own addresses (either may be invalid).
func (d *Device) SetAddrs(v4, v6 netip.Addr) {
	d.mu.Lock()
	d.addrs = [2]netip.Addr{v4.Unmap(), v6}
	d.mu.Unlock()
}

// Addrs returns the node's addresses as set.
func (d *Device) Addrs() (v4, v6 netip.Addr) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.addrs[0], d.addrs[1]
}

func (d *Device) isOwn(a netip.Addr) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return a.IsValid() && (a == d.addrs[0] || a == d.addrs[1])
}

func (d *Device) ready() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.addrs[0].IsValid() || d.addrs[1].IsValid()
}

// Attach connects the guest's side: packets read from rw go to the engine,
// and packets for the guest are written to it. A connection that was attached
// before is closed. The returned channel is closed when this one has ended
// (by Detach, by a newer Attach, by Close or by an error on rw).
func (d *Device) Attach(rw io.ReadWriteCloser) <-chan struct{} {
	a := &attached{rw: rw, done: make(chan struct{})}
	d.mu.Lock()
	old := d.conn
	d.conn = a
	d.gen++
	d.mu.Unlock()
	d.Stats.Attaches.Add(1)
	if old != nil {
		old.rw.Close()
	}
	select {
	case <-d.closed:
		rw.Close()
		a.ended.Do(func() { close(a.done) })
		return a.done
	default:
	}
	go d.readLoop(a)
	go d.writeLoop(a)
	return a.done
}

// Detach closes the guest's side, if there is one.
func (d *Device) Detach() {
	d.mu.Lock()
	a := d.conn
	d.conn = nil
	d.mu.Unlock()
	if a != nil {
		a.rw.Close()
	}
}

// Attached says whether a guest's side is connected.
func (d *Device) Attached() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn != nil
}

func (d *Device) end(a *attached) {
	a.rw.Close()
	d.mu.Lock()
	if d.conn == a {
		d.conn = nil
	}
	d.mu.Unlock()
	a.ended.Do(func() { close(a.done) })
}

func (d *Device) drop(r Reason, detail string, args ...any) {
	d.Stats.dropped[r].Add(1)
	// One line a second at most, so that a hostile guest can't fill the log.
	now := time.Now().UnixNano()
	last := d.lastLog.Load()
	if now-last > int64(time.Second) && d.lastLog.CompareAndSwap(last, now) {
		d.log.Debug("packet dropped", append([]any{"reason", r.String(), "detail", detail}, args...)...)
	}
}

// readLoop reads the guest's frames, checks them and queues them for the
// engine. A frame that fails a check is dropped and counted; nothing a guest
// sends ends the connection except the end of the stream itself.
func (d *Device) readLoop(a *attached) {
	defer d.end(a)
	fr := netframe.NewReader(a.rw)
	buf := make([]byte, netframe.MaxFrame)
	for {
		n, err := fr.Next(buf)
		if errors.Is(err, netframe.ErrTooLong) {
			d.drop(DropOversize, "frame")
			continue
		}
		if err != nil {
			return
		}
		d.Stats.FromGuestPackets.Add(1)
		d.Stats.FromGuestBytes.Add(uint64(n))
		if !d.checkFromGuest(a, buf[:n]) {
			continue
		}
		b := d.pool.Get().(*[]byte)
		pkt := (*b)[:n]
		copy(pkt, buf[:n])
		// A full queue to the engine blocks this reader, not the engine: the
		// guest's writes to the stream then wait for credit, its TUN queue fills and
		// the guest's own kernel drops, as a full link does. Nothing else waits
		// for this loop.
		select {
		case d.toEngine <- pkt:
		case <-d.closed:
			return
		case <-a.done:
			return
		}
	}
}

// checkFromGuest runs the checks on a packet from the guest. It sends an ICMP
// unreachable answer where that is the right reaction (the node is not ready).
func (d *Device) checkFromGuest(a *attached, pkt []byte) bool {
	p, err := netframe.Parse(pkt)
	if err != nil {
		d.drop(DropMalformed, err.Error())
		return false
	}
	if !d.ready() {
		d.drop(DropNotReady, "")
		d.unreachable(pkt, netframe.NoRoute)
		return false
	}
	if !d.cfg.NoSourceCheck && !d.isOwn(p.Src) {
		d.drop(DropSpoofed, "source", "src", p.Src.String())
		return false
	}
	if p.Fragment {
		d.drop(DropFragment, "")
		return false
	}
	switch p.Proto {
	case netframe.ProtoTCP, netframe.ProtoUDP, netframe.ProtoICMP, netframe.ProtoICMPv6:
	default:
		d.drop(DropProtocol, "", "proto", p.Proto)
		return false
	}
	if !d.cfg.NoDestinationCheck {
		if !netframe.InTailnet(p.Dst) {
			d.drop(DropDestination, "destination", "dst", p.Dst.String())
			return false
		}
		if d.isOwn(p.Dst) {
			d.drop(DropSelf, "destination is this node", "dst", p.Dst.String())
			return false
		}
	}
	pol := d.policy.Load()
	quad := p.Dst == netframe.MagicDNSv4 || p.Dst == netframe.MagicDNSv6
	if quad {
		// The node's own service: its DNS, and the answer to a ping, nothing else.
		isDNS := pol.dns && p.DstPort == 53 && (p.Proto == netframe.ProtoUDP || p.Proto == netframe.ProtoTCP)
		isPing := p.Proto == netframe.ProtoICMP && p.ICMPType == 8 || p.Proto == netframe.ProtoICMPv6 && p.ICMPType == 128
		if !isDNS && !(isPing && pol.dns) {
			d.drop(DropService, "not DNS", "proto", p.Proto, "port", p.DstPort)
			return false
		}
		return true
	}
	if pol.direction == IncomingOnly && !d.ct.allowOutbound(p) {
		d.drop(DropDirection, "new connection from the guest")
		d.unreachable(pkt, netframe.Prohibited)
		return false
	}
	return true
}

// unreachable tells the guest that a packet went nowhere, as a router would
// (at most 100 a second): the sender's connect fails at once.
func (d *Device) unreachable(pkt []byte, why netframe.Why) {
	if !d.allowUnreach() {
		return
	}
	if r := netframe.Unreachable(pkt, why); r != nil {
		if d.queueToGuest(r) {
			d.Stats.Unreachable.Add(1)
		}
	}
}

func (d *Device) allowUnreach() bool {
	d.unreachMu.Lock()
	defer d.unreachMu.Unlock()
	now := time.Now()
	if now.Sub(d.unreachStart) > time.Second {
		d.unreachStart, d.unreachN = now, 0
	}
	d.unreachN++
	return d.unreachN <= 100
}

func (d *Device) queueToGuest(pkt []byte) bool {
	select {
	case d.toGuest <- pkt:
		return true
	default:
		d.drop(DropQueueFull, "to guest")
		return false
	}
}

// writeLoop writes the packets for the guest to the stream, as many as are
// waiting in one write.
func (d *Device) writeLoop(a *attached) {
	defer d.end(a)
	out := make([]byte, 0, 32<<10)
	for {
		var pkt []byte
		select {
		case pkt = <-d.toGuest:
		case <-a.done:
			return
		case <-d.closed:
			return
		}
		out = netframe.AppendFrame(out[:0], pkt)
	more:
		for len(out) < 24<<10 {
			select {
			case pkt = <-d.toGuest:
				out = netframe.AppendFrame(out, pkt)
			default:
				break more
			}
		}
		// A stalled guest holds this write; the engine does not wait for it
		// (Write drops when the queue is full).
		if _, err := a.rw.Write(out); err != nil {
			return
		}
	}
}

// ---- tun.Device ----

// File returns nil: there is no file descriptor.
func (d *Device) File() *os.File { return nil }

// Read returns the next checked packet from the guest. It blocks until there
// is one or the Device is closed.
func (d *Device) Read(slab []byte, packets []tun.ReadPacket) (int, error) {
	select {
	case pkt := <-d.toEngine:
		n := copy(slab[tun.ReadPacketSpacing:len(slab)-tun.ReadPacketSpacing], pkt)
		b := pkt[:cap(pkt)]
		d.pool.Put(&b)
		packets[0] = tun.ReadPacket{Offset: tun.ReadPacketSpacing, Size: n}
		return 1, nil
	case <-d.closed:
		return 0, os.ErrClosed
	}
}

// Write queues packets from the tailnet for the guest. It never blocks: when
// the queue is full, or nobody is connected, the packet is dropped.
func (d *Device) Write(bufs [][]byte, offset int) (int, error) {
	select {
	case <-d.closed:
		return 0, os.ErrClosed
	default:
	}
	for _, b := range bufs {
		if len(b) <= offset {
			continue
		}
		pkt := b[offset:]
		p, err := netframe.Parse(pkt)
		if err != nil || len(pkt) > netframe.MaxFrame {
			d.drop(DropMalformed, "to guest")
			continue
		}
		if !d.isOwn(p.Dst) {
			d.drop(DropToGuest, "not for this node", "dst", p.Dst.String())
			continue
		}
		if !d.Attached() {
			d.drop(DropNoGuest, "")
			continue
		}
		if d.policy.Load().direction == IncomingOnly {
			d.ct.noteInbound(p)
		}
		cp := make([]byte, len(pkt))
		copy(cp, pkt)
		if d.queueToGuest(cp) {
			d.Stats.ToGuestPackets.Add(1)
			d.Stats.ToGuestBytes.Add(uint64(len(pkt)))
		}
	}
	return len(bufs), nil
}

// MTU is the link's.
func (d *Device) MTU() (int, error) { return d.cfg.MTU, nil }

// Name is a fixed name; there is no interface.
func (d *Device) Name() (string, error) { return "wei", nil }

// Events carries the device's up event.
func (d *Device) Events() <-chan tun.Event { return d.events }

// BatchSize is 1.
func (d *Device) BatchSize() int { return 1 }

// Close ends the device: reads and writes fail and the guest's side is closed.
func (d *Device) Close() error {
	d.closeMu.Do(func() {
		close(d.closed)
		close(d.events)
		d.Detach()
	})
	return nil
}

var _ tun.Device = (*Device)(nil)

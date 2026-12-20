package vtun

import (
	"net/netip"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/netframe"
)

// flowKey names a flow from the guest's side: its own address and port, and
// the other end's.
type flowKey struct {
	proto  uint8
	guest  netip.Addr
	remote netip.Addr
	gport  uint16 // for ICMP echo: the identifier
	rport  uint16
}

// conntrack remembers the flows that the tailnet started, so that a node that
// takes incoming connections only can still let the replies of the guest out.
// Only packets from the tailnet make entries: a guest can't create one.
type conntrack struct {
	mu      sync.Mutex
	flows   map[flowKey]time.Time // last seen
	max     int
	idleTCP time.Duration
	idleUDP time.Duration
	now     func() time.Time
}

func newConntrack() *conntrack {
	return &conntrack{flows: map[flowKey]time.Time{}, max: 8192, idleTCP: time.Hour, idleUDP: 2 * time.Minute, now: time.Now}
}

func (c *conntrack) idle(proto uint8) time.Duration {
	if proto == netframe.ProtoTCP {
		return c.idleTCP
	}
	return c.idleUDP
}

func echoID(p netframe.Packet) uint16 {
	if len(p.Payload) >= 6 {
		return uint16(p.Payload[4])<<8 | uint16(p.Payload[5])
	}
	return 0
}

// key returns the flow a packet belongs to, seen from the guest, and whether
// the packet is one that can start a flow (as opposed to a reply).
func keyOf(p netframe.Packet, fromGuest bool) (k flowKey, ok bool) {
	switch p.Proto {
	case netframe.ProtoTCP, netframe.ProtoUDP:
		k = flowKey{proto: p.Proto, guest: p.Src, remote: p.Dst, gport: p.SrcPort, rport: p.DstPort}
		if !fromGuest {
			k = flowKey{proto: p.Proto, guest: p.Dst, remote: p.Src, gport: p.DstPort, rport: p.SrcPort}
		}
		return k, true
	case netframe.ProtoICMP, netframe.ProtoICMPv6:
		echoReq, echoRep := uint8(8), uint8(0)
		if p.Proto == netframe.ProtoICMPv6 {
			echoReq, echoRep = 128, 129
		}
		id := echoID(p)
		switch {
		case !fromGuest && p.ICMPType == echoReq:
			return flowKey{proto: p.Proto, guest: p.Dst, remote: p.Src, gport: id}, true
		case fromGuest && p.ICMPType == echoRep:
			return flowKey{proto: p.Proto, guest: p.Src, remote: p.Dst, gport: id}, true
		}
	}
	return flowKey{}, false
}

// noteInbound records a packet that the tailnet sent to the guest.
func (c *conntrack) noteInbound(p netframe.Packet) {
	k, ok := keyOf(p, false)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, have := c.flows[k]; !have && len(c.flows) >= c.max {
		c.sweepLocked(now)
		if len(c.flows) >= c.max {
			return // full: the replies of this flow will be refused
		}
	}
	c.flows[k] = now
}

// allowOutbound says whether a packet from the guest answers a flow that the
// tailnet started.
func (c *conntrack) allowOutbound(p netframe.Packet) bool {
	var k flowKey
	switch p.Proto {
	case netframe.ProtoTCP, netframe.ProtoUDP:
		k, _ = keyOf(p, true)
	case netframe.ProtoICMP, netframe.ProtoICMPv6:
		if p.ICMPType == 3 && p.Proto == netframe.ProtoICMP || p.Proto == netframe.ProtoICMPv6 && p.ICMPType >= 1 && p.ICMPType <= 4 {
			// An ICMP error about a packet that came in: it quotes it.
			return c.allowQuoted(p)
		}
		var ok bool
		if k, ok = keyOf(p, true); !ok {
			return false
		}
	default:
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.flows[k]
	now := c.now()
	if !ok || now.Sub(t) > c.idle(k.proto) {
		delete(c.flows, k)
		return false
	}
	c.flows[k] = now
	return true
}

// allowQuoted lets an ICMP error out if the packet it quotes is part of a flow
// that came in.
func (c *conntrack) allowQuoted(p netframe.Packet) bool {
	if len(p.Payload) < 8+20 {
		return false
	}
	inner, err := netframe.ParseQuoted(p.Payload[8:])
	if err != nil {
		return false
	}
	k, ok := keyOf(inner, false) // the quoted packet was one that came in
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t, have := c.flows[k]
	return have && c.now().Sub(t) <= c.idle(k.proto)
}

func (c *conntrack) sweepLocked(now time.Time) {
	for k, t := range c.flows {
		if now.Sub(t) > c.idle(k.proto) {
			delete(c.flows, k)
		}
	}
}

func (c *conntrack) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.flows)
}

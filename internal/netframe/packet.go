package netframe

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

// Protocol numbers that are named here.
const (
	ProtoICMP   = 1
	ProtoTCP    = 6
	ProtoUDP    = 17
	ProtoICMPv6 = 58
)

// Packet is what the checks learn of a packet. Ports are 0 for a protocol
// that has none, and for a fragment that doesn't start the datagram.
type Packet struct {
	Version  int
	Src, Dst netip.Addr
	Proto    uint8
	SrcPort  uint16
	DstPort  uint16
	// Len is the length of the packet as the IP header states it; a frame may
	// carry more bytes than that, and the rest is not part of the packet.
	Len int
	// Fragment is set for a fragment of a datagram (IPv4 offset or MF; the
	// IPv6 fragment header).
	Fragment bool
	// TTL is the time to live or the hop limit.
	TTL uint8
	// ICMPType and ICMPCode are those of an ICMP packet.
	ICMPType, ICMPCode uint8
	// TCPFlags is the flags byte of a TCP segment.
	TCPFlags uint8
	// Payload is the IP payload (after the IP header and its extension headers).
	Payload []byte
}

// TCP flags.
const (
	TCPFin = 0x01
	TCPSyn = 0x02
	TCPRst = 0x04
	TCPAck = 0x10
)

// The reasons a packet is refused. They are counters' names too.
var (
	ErrShort       = errors.New("too short")
	ErrVersion     = errors.New("not IPv4 or IPv6")
	ErrHeader      = errors.New("bad IP header")
	ErrLength      = errors.New("length does not match the packet")
	ErrChecksum    = errors.New("bad IPv4 header checksum")
	ErrTTL         = errors.New("no time left to live")
	ErrExtensions  = errors.New("too many IPv6 extension headers")
	ErrSourceAddr  = errors.New("not an address of this node")
	ErrDestination = errors.New("destination is not a tailnet address")
)

// Parse checks that pkt is a well-formed IPv4 or IPv6 packet and returns what
// it says. It reads nothing past len(pkt) and never panics, whatever the bytes.
func Parse(pkt []byte) (Packet, error) {
	if len(pkt) < 1 {
		return Packet{}, ErrShort
	}
	switch pkt[0] >> 4 {
	case 4:
		return parse4(pkt)
	case 6:
		return parse6(pkt)
	}
	return Packet{}, ErrVersion
}

func parse4(b []byte) (Packet, error) {
	if len(b) < 20 {
		return Packet{}, ErrShort
	}
	ihl := int(b[0]&0x0f) * 4
	if ihl < 20 || ihl > len(b) {
		return Packet{}, ErrHeader
	}
	total := int(binary.BigEndian.Uint16(b[2:]))
	if total < ihl || total > len(b) {
		return Packet{}, ErrLength
	}
	if checksum(b[:ihl]) != 0 {
		return Packet{}, ErrChecksum
	}
	p := Packet{Version: 4, Proto: b[9], TTL: b[8], Len: total}
	if p.TTL == 0 {
		return Packet{}, ErrTTL
	}
	p.Src = netip.AddrFrom4([4]byte(b[12:16]))
	p.Dst = netip.AddrFrom4([4]byte(b[16:20]))
	fo := binary.BigEndian.Uint16(b[6:])
	p.Fragment = fo&0x3fff != 0 // MF or an offset
	p.Payload = b[ihl:total]
	if fo&0x1fff == 0 { // the first (or only) fragment has the transport header
		transport(&p)
	}
	return p, nil
}

func parse6(b []byte) (Packet, error) {
	if len(b) < 40 {
		return Packet{}, ErrShort
	}
	plen := int(binary.BigEndian.Uint16(b[4:]))
	if 40+plen > len(b) {
		return Packet{}, ErrLength
	}
	p := Packet{Version: 6, TTL: b[7], Len: 40 + plen}
	if p.TTL == 0 {
		return Packet{}, ErrTTL
	}
	p.Src = netip.AddrFrom16([16]byte(b[8:24]))
	p.Dst = netip.AddrFrom16([16]byte(b[24:40]))
	next := b[6]
	rest := b[40 : 40+plen]
	first := true
	// Walk the extension headers, at most 8 of them.
	for i := 0; ; i++ {
		switch next {
		case 0, 43, 60: // hop-by-hop, routing, destination options: 8*(len+1) bytes
			if i >= 8 {
				return Packet{}, ErrExtensions
			}
			if len(rest) < 8 {
				return Packet{}, ErrShort
			}
			l := (int(rest[1]) + 1) * 8
			if l > len(rest) {
				return Packet{}, ErrShort
			}
			next, rest = rest[0], rest[l:]
			continue
		case 44: // fragment
			if i >= 8 {
				return Packet{}, ErrExtensions
			}
			if len(rest) < 8 {
				return Packet{}, ErrShort
			}
			if binary.BigEndian.Uint16(rest[2:])&0xfff9 != 0 { // offset or M
				p.Fragment = true
				first = binary.BigEndian.Uint16(rest[2:])&0xfff8 == 0
			}
			next, rest = rest[0], rest[8:]
			continue
		}
		break
	}
	p.Proto = next
	p.Payload = rest
	if first {
		transport(&p)
	}
	return p, nil
}

// transport fills in the ports and the ICMP type, where the payload has them.
func transport(p *Packet) {
	pl := p.Payload
	switch p.Proto {
	case ProtoTCP:
		if len(pl) >= 20 {
			p.SrcPort = binary.BigEndian.Uint16(pl[0:])
			p.DstPort = binary.BigEndian.Uint16(pl[2:])
			p.TCPFlags = pl[13]
		}
	case ProtoUDP:
		if len(pl) >= 8 {
			p.SrcPort = binary.BigEndian.Uint16(pl[0:])
			p.DstPort = binary.BigEndian.Uint16(pl[2:])
		}
	case ProtoICMP, ProtoICMPv6:
		if len(pl) >= 4 {
			p.ICMPType, p.ICMPCode = pl[0], pl[1]
		}
	}
}

// checksum is the Internet checksum of b: 0 for a header whose checksum is right.
func checksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s > 0xffff {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

// ParseQuoted reads the packet that an ICMP error quotes: the IP header and
// the first bytes of the datagram, so its lengths and checksum are not those
// of a whole packet and are not checked.
func ParseQuoted(b []byte) (Packet, error) {
	if len(b) < 1 {
		return Packet{}, ErrShort
	}
	var p Packet
	switch b[0] >> 4 {
	case 4:
		if len(b) < 20 {
			return Packet{}, ErrShort
		}
		ihl := int(b[0]&0x0f) * 4
		if ihl < 20 || ihl > len(b) {
			return Packet{}, ErrHeader
		}
		p = Packet{Version: 4, Proto: b[9], TTL: b[8], Len: len(b), Payload: b[ihl:]}
		p.Src = netip.AddrFrom4([4]byte(b[12:16]))
		p.Dst = netip.AddrFrom4([4]byte(b[16:20]))
	case 6:
		if len(b) < 40 {
			return Packet{}, ErrShort
		}
		p = Packet{Version: 6, Proto: b[6], TTL: b[7], Len: len(b), Payload: b[40:]}
		p.Src = netip.AddrFrom16([16]byte(b[8:24]))
		p.Dst = netip.AddrFrom16([16]byte(b[24:40]))
	default:
		return Packet{}, ErrVersion
	}
	transportQuoted(&p)
	return p, nil
}

// transportQuoted is transport for a quote, whose TCP header may be cut short
// after the ports.
func transportQuoted(p *Packet) {
	pl := p.Payload
	switch p.Proto {
	case ProtoTCP, ProtoUDP:
		if len(pl) >= 4 {
			p.SrcPort = binary.BigEndian.Uint16(pl[0:])
			p.DstPort = binary.BigEndian.Uint16(pl[2:])
		}
	case ProtoICMP, ProtoICMPv6:
		if len(pl) >= 4 {
			p.ICMPType, p.ICMPCode = pl[0], pl[1]
		}
	}
}

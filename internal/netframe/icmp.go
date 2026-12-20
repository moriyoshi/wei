package netframe

import (
	"encoding/binary"
)

// Why says what an ICMP "unreachable" answer tells the sender.
type Why int

const (
	// NoRoute: nothing is there (the other side is away). ICMPv4 host
	// unreachable, ICMPv6 no route.
	NoRoute Why = iota
	// Prohibited: a rule refuses it. ICMPv4 "communication administratively
	// prohibited", ICMPv6 the same.
	Prohibited
)

// Unreachable answers a packet that can't be delivered, as a router would. The
// sender's connect() then fails at once with "No route to host" instead of
// waiting for its own timeout. It returns nil for a packet that must not be
// answered (an ICMP error itself, a multicast or unspecified source, anything
// that does not parse). The answer comes from the address next to the
// packet's destination, so that it is not taken for a reply from the
// destination itself.
func Unreachable(pkt []byte, why Why) []byte {
	p, err := Parse(pkt)
	if err != nil {
		return nil
	}
	from := p.Dst.Next()
	if !from.IsValid() || from.Is4() != p.Dst.Is4() || from == p.Src {
		// (An answer that seems to come from the sender's own address is a
		// martian to its kernel, which drops it: the sender's address is
		// often the one next to its peer's.)
		from = p.Dst.Prev()
	}
	code4, code6 := byte(1), byte(0)
	if why == Prohibited {
		code4, code6 = 13, 1
	}
	if p.Src.IsUnspecified() || p.Src.IsMulticast() || p.Src.IsLoopback() || p.Dst.IsMulticast() {
		return nil
	}
	if p.Version == 4 {
		if p.Proto == ProtoICMP && p.ICMPType != 8 && p.ICMPType != 0 { // errors are not answered
			return nil
		}
		quote := pkt[:min(p.Len, 28+ihlExtra(pkt))]
		body := make([]byte, 8+len(quote))
		body[0], body[1] = 3, code4
		copy(body[8:], quote)
		binary.BigEndian.PutUint16(body[2:], checksum(body))
		out := make([]byte, 20+len(body))
		out[0] = 0x45
		binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
		out[8], out[9] = 64, ProtoICMP
		f, d := from.As4(), p.Src.As4()
		copy(out[12:], f[:])
		copy(out[16:], d[:])
		binary.BigEndian.PutUint16(out[10:], checksum(out[:20]))
		copy(out[20:], body)
		return out
	}
	if p.Proto == ProtoICMPv6 && p.ICMPType < 128 { // errors are not answered
		return nil
	}
	quote := pkt[:min(p.Len, 1232-8)]
	body := make([]byte, 8+len(quote))
	body[0], body[1] = 1, code6
	copy(body[8:], quote)
	out := make([]byte, 40+len(body))
	out[0] = 0x60
	binary.BigEndian.PutUint16(out[4:], uint16(len(body)))
	out[6], out[7] = ProtoICMPv6, 64
	f, d := from.As16(), p.Src.As16()
	copy(out[8:], f[:])
	copy(out[24:], d[:])
	copy(out[40:], body)
	// The ICMPv6 checksum covers a pseudo header.
	ps := make([]byte, 0, 40+len(body))
	ps = append(ps, f[:]...)
	ps = append(ps, d[:]...)
	ps = binary.BigEndian.AppendUint32(ps, uint32(len(body)))
	ps = append(ps, 0, 0, 0, ProtoICMPv6)
	ps = append(ps, body...)
	binary.BigEndian.PutUint16(out[42:], checksum(ps))
	return out
}

// ihlExtra is how many bytes the IPv4 header has beyond 20.
func ihlExtra(pkt []byte) int { return int(pkt[0]&0x0f)*4 - 20 }

// Package netframetest builds packets for tests: valid ones, with their
// checksums, and ones with a defect chosen on purpose.
package netframetest

import (
	"encoding/binary"
	"net/netip"

	"github.com/moriyoshi/wei/internal/netframe"
)

func sum(b []byte, init uint32) uint32 {
	s := init
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	return s
}

func fold(s uint32) uint16 {
	for s > 0xffff {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

func pseudo(src, dst netip.Addr, proto byte, n int) uint32 {
	var s uint32
	if src.Is4() {
		a, b := src.As4(), dst.As4()
		s = sum(a[:], 0)
		s = sum(b[:], s)
		return s + uint32(proto) + uint32(n)
	}
	a, b := src.As16(), dst.As16()
	s = sum(a[:], 0)
	s = sum(b[:], s)
	return s + uint32(proto) + uint32(n)
}

// IP wraps a transport payload (already with its checksum) in an IPv4 or IPv6 header.
func IP(src, dst netip.Addr, proto byte, payload []byte) []byte {
	if src.Is4() {
		b := make([]byte, 20+len(payload))
		b[0] = 0x45
		binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
		b[8], b[9] = 64, proto
		s, d := src.As4(), dst.As4()
		copy(b[12:], s[:])
		copy(b[16:], d[:])
		binary.BigEndian.PutUint16(b[10:], fold(sum(b[:20], 0)))
		copy(b[20:], payload)
		return b
	}
	b := make([]byte, 40+len(payload))
	b[0] = 0x60
	binary.BigEndian.PutUint16(b[4:], uint16(len(payload)))
	b[6], b[7] = proto, 64
	s, d := src.As16(), dst.As16()
	copy(b[8:], s[:])
	copy(b[24:], d[:])
	copy(b[40:], payload)
	return b
}

// UDP is a datagram.
func UDP(src, dst netip.Addr, sport, dport uint16, data []byte) []byte {
	u := make([]byte, 8+len(data))
	binary.BigEndian.PutUint16(u[0:], sport)
	binary.BigEndian.PutUint16(u[2:], dport)
	binary.BigEndian.PutUint16(u[4:], uint16(len(u)))
	copy(u[8:], data)
	c := fold(sum(u, pseudo(src, dst, netframe.ProtoUDP, len(u))))
	if c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(u[6:], c)
	return IP(src, dst, netframe.ProtoUDP, u)
}

// TCP is a segment with the flags and no data.
func TCP(src, dst netip.Addr, sport, dport uint16, flags byte, seq, ack uint32) []byte {
	t := make([]byte, 20)
	binary.BigEndian.PutUint16(t[0:], sport)
	binary.BigEndian.PutUint16(t[2:], dport)
	binary.BigEndian.PutUint32(t[4:], seq)
	binary.BigEndian.PutUint32(t[8:], ack)
	t[12] = 5 << 4
	t[13] = flags
	binary.BigEndian.PutUint16(t[14:], 65535)
	binary.BigEndian.PutUint16(t[16:], fold(sum(t, pseudo(src, dst, netframe.ProtoTCP, len(t)))))
	return IP(src, dst, netframe.ProtoTCP, t)
}

// Echo is an ICMP echo request (type 8, or 128 for IPv6).
func Echo(src, dst netip.Addr, id, seq uint16, reply bool) []byte {
	m := make([]byte, 8+8)
	if src.Is4() {
		if reply {
			m[0] = 0
		} else {
			m[0] = 8
		}
	} else {
		m[0] = 128
		if reply {
			m[0] = 129
		}
	}
	binary.BigEndian.PutUint16(m[4:], id)
	binary.BigEndian.PutUint16(m[6:], seq)
	copy(m[8:], "tsmember")
	if src.Is4() {
		binary.BigEndian.PutUint16(m[2:], fold(sum(m, 0)))
		return IP(src, dst, netframe.ProtoICMP, m)
	}
	binary.BigEndian.PutUint16(m[2:], fold(sum(m, pseudo(src, dst, netframe.ProtoICMPv6, len(m)))))
	return IP(src, dst, netframe.ProtoICMPv6, m)
}

// DNSQuery is a UDP datagram that asks for the A record of name.
func DNSQuery(src, dst netip.Addr, sport uint16, id uint16, name string, qtype uint16) []byte {
	return UDP(src, dst, sport, 53, DNSMessage(id, name, qtype))
}

// DNSMessage is the query itself.
func DNSMessage(id uint16, name string, qtype uint16) []byte {
	m := []byte{byte(id >> 8), byte(id), 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range splitName(name) {
		m = append(m, byte(len(l)))
		m = append(m, l...)
	}
	m = append(m, 0, byte(qtype>>8), byte(qtype), 0, 1)
	return m
}

func splitName(n string) []string {
	var out []string
	cur := ""
	for _, r := range n {
		if r == '.' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

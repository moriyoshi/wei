package netframe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand"
	"net/netip"
	"testing"
)

func ip4(src, dst string, proto byte, payload []byte) []byte {
	b := make([]byte, 20+len(payload))
	b[0] = 0x45
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
	b[8], b[9] = 64, proto
	s, d := netip.MustParseAddr(src).As4(), netip.MustParseAddr(dst).As4()
	copy(b[12:], s[:])
	copy(b[16:], d[:])
	binary.BigEndian.PutUint16(b[10:], checksum(b[:20]))
	copy(b[20:], payload)
	return b
}

func ip6(src, dst string, proto byte, payload []byte) []byte {
	b := make([]byte, 40+len(payload))
	b[0] = 0x60
	binary.BigEndian.PutUint16(b[4:], uint16(len(payload)))
	b[6], b[7] = proto, 64
	s, d := netip.MustParseAddr(src).As16(), netip.MustParseAddr(dst).As16()
	copy(b[8:], s[:])
	copy(b[24:], d[:])
	copy(b[40:], payload)
	return b
}

func udp(sp, dp uint16, data string) []byte {
	b := make([]byte, 8+len(data))
	binary.BigEndian.PutUint16(b[0:], sp)
	binary.BigEndian.PutUint16(b[2:], dp)
	binary.BigEndian.PutUint16(b[4:], uint16(len(b)))
	copy(b[8:], data)
	return b
}

func TestFramesRoundTripAndStayInStep(t *testing.T) {
	var buf bytes.Buffer
	p1 := ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1, 2, "hello"))
	long := make([]byte, MaxFrame+1)
	var stream []byte
	stream = AppendFrame(stream, p1)
	stream = AppendFrame(stream, nil) // keep-alive
	stream = AppendFrame(stream, long)
	stream = AppendFrame(stream, p1)
	buf.Write(stream)
	r := NewReader(&buf)
	b := make([]byte, MaxFrame)
	n, err := r.Next(b)
	if err != nil || !bytes.Equal(b[:n], p1) {
		t.Fatalf("first: %v", err)
	}
	if _, err := r.Next(b); !errors.Is(err, ErrTooLong) {
		t.Fatalf("long frame: %v", err)
	}
	n, err = r.Next(b)
	if err != nil || !bytes.Equal(b[:n], p1) {
		t.Fatalf("after the long frame: %v", err)
	}
	if _, err := r.Next(b); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

func TestTruncatedFrameIsAnError(t *testing.T) {
	r := NewReader(bytes.NewReader([]byte{0, 10, 1, 2, 3}))
	if _, err := r.Next(make([]byte, MaxFrame)); err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v", err)
	}
}

func TestParse(t *testing.T) {
	p, err := Parse(ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1111, 53, "x")))
	if err != nil || p.Version != 4 || p.SrcPort != 1111 || p.DstPort != 53 || p.Src != netip.MustParseAddr("100.64.0.1") || p.Fragment {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = Parse(ip6("fd7a:115c:a1e0::1", "fd7a:115c:a1e0::2", ProtoUDP, udp(5, 6, "")))
	if err != nil || p.Version != 6 || p.DstPort != 6 {
		t.Fatalf("%+v %v", p, err)
	}
	bad := ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1, 2, "x"))
	bad[10] ^= 0xff
	if _, err := Parse(bad); !errors.Is(err, ErrChecksum) {
		t.Fatalf("checksum: %v", err)
	}
	short := ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1, 2, "x"))
	if _, err := Parse(short[:25]); !errors.Is(err, ErrLength) {
		t.Fatalf("truncated: %v", err)
	}
	if _, err := Parse([]byte{0x30, 0, 0, 0}); !errors.Is(err, ErrVersion) {
		t.Fatalf("version: %v", err)
	}
	ttl := ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1, 2, "x"))
	ttl[8] = 0
	binary.BigEndian.PutUint16(ttl[10:], 0)
	binary.BigEndian.PutUint16(ttl[10:], checksum(ttl[:20]))
	if _, err := Parse(ttl); !errors.Is(err, ErrTTL) {
		t.Fatalf("ttl: %v", err)
	}
}

func TestParseIPv6ExtensionHeaders(t *testing.T) {
	// hop-by-hop (8 bytes) then UDP
	pl := append([]byte{ProtoUDP, 0, 1, 4, 0, 0, 0, 0}, udp(7, 8, "z")...)
	b := ip6("fd7a:115c:a1e0::1", "fd7a:115c:a1e0::2", 0, pl)
	p, err := Parse(b)
	if err != nil || p.Proto != ProtoUDP || p.DstPort != 8 {
		t.Fatalf("%+v %v", p, err)
	}
	// a chain of 9 headers is refused
	chain := []byte{}
	for i := 0; i < 9; i++ {
		chain = append(chain, 0, 0, 1, 4, 0, 0, 0, 0)
	}
	chain = append(chain, udp(1, 2, "")...)
	if _, err := Parse(ip6("fd7a:115c:a1e0::1", "fd7a:115c:a1e0::2", 0, chain)); !errors.Is(err, ErrExtensions) {
		t.Fatalf("chain: %v", err)
	}
}

// Whatever bytes arrive, Parse neither panics nor reads outside the packet.
func TestParseNeverPanics(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 200000; i++ {
		b := make([]byte, rng.Intn(120))
		rng.Read(b)
		if len(b) > 0 && i%2 == 0 {
			b[0] = b[0]&0x0f | 0x40
			if len(b) > 3 && i%4 == 0 {
				binary.BigEndian.PutUint16(b[2:], uint16(len(b)))
			}
		}
		if len(b) > 0 && i%2 == 1 {
			b[0] = b[0]&0x0f | 0x60
		}
		_, _ = Parse(b)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(ip4("100.64.0.1", "100.64.0.2", ProtoUDP, udp(1, 2, "x")))
	f.Add(ip6("fd7a:115c:a1e0::1", "fd7a:115c:a1e0::2", ProtoTCP, make([]byte, 20)))
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := Parse(b); err == nil && len(p.Payload) > len(b) {
			t.Fatal("payload longer than packet")
		}
	})
}

func TestUnreachable(t *testing.T) {
	syn := make([]byte, 20)
	binary.BigEndian.PutUint16(syn[0:], 4000)
	binary.BigEndian.PutUint16(syn[2:], 80)
	syn[12], syn[13] = 5<<4, TCPSyn
	req := ip4("100.64.0.1", "100.64.0.9", ProtoTCP, syn)
	rep := Unreachable(req, NoRoute)
	p, err := Parse(rep)
	if err != nil || p.Proto != ProtoICMP || p.ICMPType != 3 || p.Dst != netip.MustParseAddr("100.64.0.1") {
		t.Fatalf("%+v %v", p, err)
	}
	// The answer never seems to come from the sender's own address (its kernel would drop it as a martian):
	// here the destination's next address is the sender's.
	next := ip4("100.64.0.2", "100.64.0.1", ProtoTCP, syn)
	if p, err := Parse(Unreachable(next, Prohibited)); err != nil || p.Src == netip.MustParseAddr("100.64.0.2") {
		t.Fatalf("the answer came from the sender's address: %+v %v", p, err)
	}
	next6 := ip6("fd7a:115c:a1e0::2", "fd7a:115c:a1e0::1", ProtoTCP, syn)
	if p, err := Parse(Unreachable(next6, Prohibited)); err != nil || p.Src == netip.MustParseAddr("fd7a:115c:a1e0::2") {
		t.Fatalf("the answer came from the sender's address (IPv6): %+v %v", p, err)
	}
	// An ICMP error is never answered, nor a packet from nowhere.
	if Unreachable(rep, NoRoute) != nil {
		t.Fatal("answered an ICMP error")
	}
	if Unreachable(ip4("0.0.0.0", "100.64.0.9", ProtoUDP, udp(1, 2, "")), NoRoute) != nil {
		t.Fatal("answered the unspecified address")
	}
	v6 := ip6("fd7a:115c:a1e0::1", "fd7a:115c:a1e0::9", ProtoTCP, syn)
	rep6 := Unreachable(v6, Prohibited)
	p, err = Parse(rep6)
	if err != nil || p.Proto != ProtoICMPv6 || p.ICMPType != 1 {
		t.Fatalf("%+v %v", p, err)
	}
}

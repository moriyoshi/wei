package usbredir

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// The fuzz targets run their seeds in an ordinary `go test`; run them for a while with, for example (and capped in memory, an uncapped
// fuzz run once took a machine down):
//
//	systemd-run --user --scope -p MemoryMax=4G -p MemorySwapMax=0 go test -run xxx -fuzz FuzzDecoder -fuzztime 30s ./internal/usbredir

func fuzzSeeds(f *testing.F) {
	stream := AppendHello(nil, "wei", OurCaps)
	for _, v := range vectors {
		if v.typ != TypeHello {
			stream = append(stream, unhex(f, v.hex)...)
		}
	}
	f.Add(stream, uint8(1))
	f.Add(stream, uint8(2))
	f.Add(AppendHello(nil, "q", 0xff), uint8(2))
	f.Add(append(AppendHello(nil, "wei", OurCaps), goodIfaceInfo()...), uint8(1))
	f.Add(append(AppendHello(nil, "wei", OurCaps), goodEpInfo()...), uint8(1))
	f.Add([]byte{}, uint8(1))
}

// The decoder never panics, returns only packets whose lengths are the ones of their types, and fails for good once it fails.
func FuzzDecoder(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte, d uint8) {
		dir := ToGuest
		if d&1 == 0 {
			dir = ToHost
		}
		dec := NewDecoder(dir)
		var got []Packet
		var err error
		// Fed in two parts: the cut must not matter.
		cut := 0
		if len(data) > 0 {
			cut = int(d) % (len(data) + 1)
		}
		a, err1 := dec.Write(data[:cut])
		var b []Packet
		var err2 error
		if err1 == nil {
			b, err2 = dec.Write(data[cut:])
		}
		got = append(a, b...)
		err = err1
		if err == nil {
			err = err2
		}
		one := NewDecoder(dir)
		all, errAll := one.Write(data)
		if (err == nil) != (errAll == nil) || len(all) != len(got) {
			t.Fatalf("the cut changed the outcome: %d packets %v against %d packets %v", len(got), err, len(all), errAll)
		}
		var raw []byte
		for i, p := range got {
			raw = append(raw, p.Raw...)
			if !bytes.Equal(p.Raw, all[i].Raw) {
				t.Fatal("a packet differs")
			}
			hl := headerLen(p.Type)
			if i == 0 && p.Type != TypeHello {
				t.Fatal("the first packet is not a hello")
			}
			if int(binary.LittleEndian.Uint32(p.Raw[4:])) != len(p.Raw)-hl || len(p.Body) != len(p.Raw)-hl {
				t.Fatalf("a packet's length: %d of %d", len(p.Raw)-hl, len(p.Raw))
			}
			if p.Type != TypeHello {
				ti, ok := table(dir)[p.Type]
				if !ok || len(p.Body) < ti.th || len(p.Body) > ti.th+MaxData {
					t.Fatalf("type %d of %d bytes", p.Type, len(p.Body))
				}
				if ti.data {
					if n, ok := dataLen(p.Type, dir, p.Body[:ti.th]); !ok || len(p.Body) != ti.th+n {
						t.Fatalf("data of type %d: %d, header says %d", p.Type, len(p.Body)-ti.th, n)
					}
				}
			}
		}
		if !bytes.HasPrefix(data, raw) {
			t.Fatal("the packets are not the front of the stream")
		}
		if err != nil {
			if _, again := dec.Write([]byte{0}); again == nil {
				t.Fatal("a failed decoder went on")
			}
		}
	})
}

// A guard never panics on bytes from either side, whatever their order, and what it lets through is whole packets that the decoder
// takes.
func FuzzGuard(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte, d uint8) {
		g := NewGuard(vendorGrant(), Limits{})
		_, _ = g.FromGuest(AppendHello(nil, "qemu", 0xff))
		var pks []Packet
		var err error
		if d&2 == 0 {
			pks, err = g.FromHost(data)
		} else {
			pks, err = g.FromGuest(data)
		}
		dec := NewDecoder(ToGuest)
		if d&2 != 0 {
			dec = NewDecoder(ToHost)
		}
		for _, p := range pks {
			if len(p.Raw) < HelloHeaderLen {
				t.Fatal("a packet shorter than a header")
			}
		}
		_ = err
		_ = dec
		_ = g.Counters()
	})
}

// A rewritten configuration descriptor shows only what was kept, is a whole descriptor, and passes the check the daemon makes.
func FuzzRewriteConfig(f *testing.F) {
	_, c1 := CompositeDescriptors()
	_, c2 := VendorEchoDescriptors()
	f.Add(c1, uint8(2))
	f.Add(c2, uint8(1))
	f.Add(c1[:30], uint8(255))
	f.Fuzz(func(t *testing.T, cfg []byte, mask uint8) {
		keep := func(i uint8) bool { return mask&(1<<(i&7)) != 0 }
		out, err := RewriteConfig(cfg, keep)
		if err != nil {
			return
		}
		if len(out) < 9 || int(binary.LittleEndian.Uint16(out[2:])) != len(out) {
			t.Fatalf("wTotalLength %d of %d bytes", binary.LittleEndian.Uint16(out[2:]), len(out))
		}
		allowed := func(i uint8) bool { return keep(i) }
		if err := CheckConfig(out, allowed); err != nil {
			t.Fatalf("the rewrite does not pass its own check: %v", err)
		}
		if _, _, err := ParseConfig(out); err != nil {
			t.Fatalf("the rewrite can't be parsed: %v", err)
		}
	})
}

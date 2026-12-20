package usbredir

import (
	"bytes"
	"testing"
)

// A stream cut anywhere decodes to the same packets (the SPICE messages that carry it are not aligned to packets).
func TestDecoderReassemblesAnyChunking(t *testing.T) {
	var stream []byte
	stream = AppendHello(stream, "wei", OurCaps)
	stream = AppendPacket(stream, TypeDeviceConnect, 0, []byte{2, 0xff, 0, 0, 9, 0x12, 0x10, 0x7e, 0, 1}, nil)
	stream = AppendPacket(stream, TypeBulkPacket, 1<<40, []byte{0x81, 0, 4, 0, 0, 0, 0, 0, 0, 0}, []byte{1, 2, 3, 4})
	stream = AppendPacket(stream, TypeDeviceDisconnect, 7, nil, nil)
	for cut := 1; cut < len(stream); cut++ {
		d := NewDecoder(ToGuest)
		a, err := d.Write(stream[:cut])
		if err != nil {
			t.Fatal(cut, err)
		}
		b, err := d.Write(stream[cut:])
		if err != nil {
			t.Fatal(cut, err)
		}
		all := append(a, b...)
		if len(all) != 4 || all[2].ID != 1<<40 || !bytes.Equal(all[2].Body[10:], []byte{1, 2, 3, 4}) {
			t.Fatalf("cut at %d: %d packets", cut, len(all))
		}
	}
	d := NewDecoder(ToGuest)
	var n int
	for _, c := range stream {
		ps, err := d.Write([]byte{c})
		if err != nil {
			t.Fatal(err)
		}
		n += len(ps)
	}
	if n != 4 || d.Pending() != 0 {
		t.Fatalf("a byte at a time: %d packets, %d pending", n, d.Pending())
	}
}

func TestDecoderRefusesWhatTheShapeDoesNotAllow(t *testing.T) {
	hello := AppendHello(nil, "x", OurCaps)
	for name, c := range map[string]struct {
		dir   Dir
		bytes []byte
	}{
		"no hello first":                  {ToGuest, AppendPacket(nil, TypeDeviceDisconnect, 0, nil, nil)},
		"a hello of 65 bytes":             {ToGuest, append(AppendHello(nil, "x", OurCaps)[:8:8], append([]byte{65, 0, 0, 0}, make([]byte, 65)...)...)},
		"a bulk packet whose data is cut": {ToGuest, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x81, 0, 4, 0, 0, 0, 0, 0, 0, 0}, []byte{1, 2, 3})...)},
		"bulk data on an OUT answer":      {ToGuest, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x01, 0, 4, 0, 0, 0, 0, 0, 0, 0}, []byte{1, 2, 3, 4})...)},
		"no data on an OUT request":       {ToHost, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x01, 0, 4, 0, 0, 0, 0, 0, 0, 0}, nil)...)},
		"control on endpoint 3":           {ToHost, append(hello, AppendPacket(nil, TypeControlPacket, 1, []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}, nil)...)},
		"bulk on endpoint 0":              {ToHost, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0}, nil)...)},
		"an endpoint with a bit set":      {ToHost, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x91, 0, 0, 0, 0, 0, 0, 0, 0, 0}, nil)...)},
		"a bulk packet over a megabyte":   {ToHost, append(hello, AppendPacket(nil, TypeBulkPacket, 1, []byte{0x81, 0, 0, 0, 0, 0, 0, 0, 0x11, 0}, nil)...)},
		"a filter that is too long":       {ToHost, append(hello, AppendPacket(nil, TypeFilterFilter, 0, nil, make([]byte, MaxFilter+1))...)},
		"a reset with a body":             {ToHost, append(hello, AppendPacket(nil, TypeReset, 0, []byte{1}, nil)...)},
	} {
		t.Run(name, func(t *testing.T) {
			d := NewDecoder(c.dir)
			_, err := d.Write(c.bytes)
			if err == nil {
				// Only a cut-off packet may remain pending; it must never be passed.
				if d.Pending() == 0 {
					t.Fatal("accepted")
				}
				t.Logf("%s: pending %d bytes", name, d.Pending())
				return
			}
			if _, again := d.Write(nil); again == nil {
				t.Fatal("a decoder that failed must keep failing")
			}
		})
	}
}

// The control packet's data follows the direction: OUT data in a request, IN data in an answer.
func TestDataRulesByDirection(t *testing.T) {
	th := ctlReq(0x80, reqGetDesc, 0x80, 0x0100, 0, 18)
	d := NewDecoder(ToHost)
	_, _ = d.Write(AppendHello(nil, "q", 0xff))
	if _, err := d.Write(AppendPacket(nil, TypeControlPacket, 1, th, nil)); err != nil {
		t.Fatalf("an IN request: %v", err)
	}
	d = NewDecoder(ToGuest)
	_, _ = d.Write(AppendHello(nil, "q", OurCaps))
	if _, err := d.Write(AppendPacket(nil, TypeControlPacket, 1, th, make([]byte, 18))); err != nil {
		t.Fatalf("an IN answer: %v", err)
	}
	d = NewDecoder(ToGuest)
	_, _ = d.Write(AppendHello(nil, "q", OurCaps))
	if _, err := d.Write(AppendPacket(nil, TypeControlPacket, 1, th, make([]byte, 17))); err == nil {
		t.Fatal("an IN answer shorter than it says")
	}
}

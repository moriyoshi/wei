package screensession

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

func TestTypeTextSendsTheKeysOfTheViewersOwnChannel(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, _, _ := open(t, m, "")
	if err := s.TypeText("a", 0); err != ErrNoViewer {
		t.Fatalf("no keyboard connected: %v", err)
	}
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelInputs))
	<-c.out
	c.send(t, make([]byte, spice.TicketBytes))
	<-c.out
	if err := s.TypeText("Ab2.", 0); err != nil {
		t.Fatal(err)
	}
	// 4 characters, a shift pair around the capital: 10 events of 4 bytes behind a 6-byte header.
	var got []byte
	for len(got) < 10*10 {
		got = append(got, <-c.out...)
	}
	var codes []uint32
	typs := []uint16{}
	for b := got; len(b) >= 10; b = b[10:] {
		typs = append(typs, binary.LittleEndian.Uint16(b))
		codes = append(codes, binary.LittleEndian.Uint32(b[6:]))
	}
	sc := func(k string) uint32 { v, _ := spice.Scancode(k); return uint32(v) }
	want := []uint32{sc("ShiftLeft"), sc("KeyA"), sc("KeyA") | 0x80, sc("ShiftLeft") | 0x80, sc("KeyB"), sc("KeyB") | 0x80, sc("Digit2"), sc("Digit2") | 0x80, sc("Period"), sc("Period") | 0x80}
	if len(codes) != len(want) {
		t.Fatalf("%d events, want %d", len(codes), len(want))
	}
	for i := range want {
		if codes[i] != want[i] {
			t.Fatalf("event %d is %#x, want %#x", i, codes[i], want[i])
		}
	}
	for i, ty := range typs {
		down := want[i]&0x80 == 0
		if down && ty != spice.MsgcInputsKeyDown || !down && ty != spice.MsgcInputsKeyUp {
			t.Fatalf("event %d has type %d", i, ty)
		}
	}
	// A character that is typed differently on other layouts is refused before any key goes.
	if err := s.TypeText("a-", 0); err == nil {
		t.Fatal("a character of a layout-dependent key was typed")
	}
	// Typing is no use of the keyboard by the person.
	s.end("")
	c.waitClosed(t)
	wait()
	if err := s.TypeText("a", time.Millisecond); err != ErrNoViewer {
		t.Fatalf("after the channel ended: %v", err)
	}
}

func TestKeysForCoversTheWholePasswordSet(t *testing.T) {
	for _, c := range "ABCDEFGHJKLMNPQRSTUVWXabcdefghijkmnpqrstuvwx23456789." {
		if _, _, ok := KeysFor(c); !ok {
			t.Fatalf("%q has no key", c)
		}
	}
	for _, c := range "yzYZ-_,/ " {
		if _, _, ok := KeysFor(c); ok && (c == 'y' || c == 'z' || c == 'Y' || c == 'Z') {
			t.Fatalf("%q depends on the layout", c)
		}
	}
}

func TestTheHeaderOfTheInputsChannelIsTheServersChoice(t *testing.T) {
	for _, withMini := range []bool{true, false} {
		var caps []uint32
		if withMini {
			caps = spice.CapWords(spice.CommonCapMiniHeader, spice.CommonCapProtocolAuthSelection)
		}
		reply := spice.LinkReply{CommonCaps: caps, PubKey: make([]byte, spice.PubKeyBytes)}.Encode()
		j := &injector{sn: &inputSniffer{mini: true, skip: spice.TicketBytes}, mini: true, clientMini: true, clientAuth: true}
		j.learn(reply[:20]) // in pieces
		j.learn(reply[20:])
		j.mu.Lock()
		j.apply()
		j.mu.Unlock()
		if j.mini != withMini || j.sn.mini != withMini {
			t.Fatalf("server offers mini=%v: injector has %v", withMini, j.mini)
		}
		if j.sn.skip != spice.TicketBytes+4 && withMini {
			t.Fatalf("the auth selection is not skipped: %d", j.sn.skip)
		}
	}
}

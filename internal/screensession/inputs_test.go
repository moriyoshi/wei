package screensession

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func mini(typ uint16, body int) []byte {
	b := binary.LittleEndian.AppendUint16(nil, typ)
	b = binary.LittleEndian.AppendUint32(b, uint32(body))
	return append(b, make([]byte, body)...)
}

func full(typ uint16, body int) []byte {
	b := binary.LittleEndian.AppendUint64(nil, 7)
	b = binary.LittleEndian.AppendUint16(b, typ)
	b = binary.LittleEndian.AppendUint32(b, uint32(body))
	b = binary.LittleEndian.AppendUint32(b, 0)
	return append(b, make([]byte, body)...)
}

func sniffer(miniHeader bool) *inputSniffer {
	caps := spice.LinkMess{}
	if miniHeader {
		caps.CommonCaps = spice.CapWords(spice.CommonCapMiniHeader)
	}
	return newInputSniffer(caps)
}

// What a viewer sends by itself is not a person.
func TestAcksPongsAndModifiersAreNotAPerson(t *testing.T) {
	for _, miniHeader := range []bool{true, false} {
		mk := full
		if miniHeader {
			mk = mini
		}
		s := sniffer(miniHeader)
		if s.feed(make([]byte, spice.TicketBytes)) {
			t.Fatal("the ticket is not a person")
		}
		for _, m := range [][]byte{
			mk(spice.MsgcAckSync, 4), mk(spice.MsgcAck, 4), mk(spice.MsgcPong, 12), mk(spice.MsgcInputsKeyModifiers, 4),
		} {
			if s.feed(m) {
				t.Errorf("mini=%v: type %d counted as a person", miniHeader, binary.LittleEndian.Uint16(m))
			}
		}
		for _, typ := range []uint16{spice.MsgcInputsKeyDown, spice.MsgcInputsKeyUp, spice.MsgcInputsMouseMotion, spice.MsgcInputsMousePosition, spice.MsgcInputsMousePress, spice.MsgcInputsMouseRelease} {
			if !s.feed(mk(typ, 6)) {
				t.Errorf("mini=%v: type %d did not count as a person", miniHeader, typ)
			}
		}
	}
}

// The framing survives any cut of the stream, and a body that looks like a
// key event is a body.
func TestTheSnifferFollowsMessagesAcrossCuts(t *testing.T) {
	var stream []byte
	stream = append(stream, make([]byte, spice.TicketBytes)...)
	stream = append(stream, mini(spice.MsgcPong, 12)...)
	// An ack whose body holds bytes that read as a key-down header.
	ack := mini(spice.MsgcAck, 6)
	binary.LittleEndian.PutUint16(ack[6:], spice.MsgcInputsKeyDown)
	stream = append(stream, ack...)
	stream = append(stream, mini(spice.MsgcAck, 4)...)
	before := len(stream)
	stream = append(stream, mini(spice.MsgcInputsKeyDown, 4)...)
	for cut := 1; cut <= 7; cut++ {
		s := sniffer(true)
		var found []int
		for i := 0; i < len(stream); i += cut {
			if s.feed(stream[i:min(i+cut, len(stream))]) {
				found = append(found, i)
			}
		}
		if len(found) != 1 || found[0] < before-cut || found[0] >= len(stream) {
			t.Errorf("cut %d: events seen in the pieces starting at %v; the key is after byte %d", cut, found, before)
		}
	}
}

// Framing that makes no sense turns into "a person", for the short window,
// rather than into silence.
func TestAStreamThatCannotBeFollowedCountsAsInput(t *testing.T) {
	s := sniffer(true)
	s.feed(make([]byte, spice.TicketBytes))
	junk := mini(spice.MsgcAck, 0)
	binary.LittleEndian.PutUint32(junk[2:], spice.MaxMessageSize+1)
	if !s.feed(junk) || !s.feed([]byte{1}) {
		t.Error("an impossible message size is not noticed")
	}
}

func TestRecentInputCountsOnlyAPersonsEventsInTheWindow(t *testing.T) {
	goroutines(t)
	now := time.Unix(1_700_000_000, 0)
	o := fast()
	o.Now = func() time.Time { return now }
	m := New(o)
	s, _, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelInputs))
	<-c.out
	c.send(t, make([]byte, spice.TicketBytes))
	// Opening and connecting count as a person being there (see the next test);
	// what follows is a viewer that has been idle for longer than the window.
	now = now.Add(61 * time.Second)
	c.send(t, mini(spice.MsgcPong, 12))
	c.send(t, mini(spice.MsgcAck, 4))
	// Echoed back by the fake screen: what arrived has been through the pump.
	<-c.out
	<-c.out
	<-c.out
	if m.RecentInput("env", "vm", api.ScreenConsole, time.Minute) {
		t.Fatal("acks and pongs alone are an idle viewer")
	}
	c.send(t, mini(spice.MsgcInputsKeyDown, 4))
	<-c.out
	if !m.RecentInput("env", "vm", api.ScreenConsole, time.Minute) {
		t.Fatal("a key was pressed")
	}
	if m.RecentInput("env", "other", api.ScreenConsole, time.Minute) || m.RecentInput("env", "vm", api.ScreenDesktop, time.Minute) {
		t.Error("another machine or kind counts")
	}
	now = now.Add(61 * time.Second)
	if m.RecentInput("env", "vm", api.ScreenConsole, time.Minute) {
		t.Error("a minute later it still counts")
	}
	s.end("")
	c.waitClosed(t)
	wait()
}

// A person who has just opened a screen, taken it over from an AI client or
// reloaded the page has not typed yet; the daemon must not hand the screen to
// a client in that minute.
func TestOpeningAndReconnectingCountAsAPersonBeingThere(t *testing.T) {
	goroutines(t)
	now := time.Unix(1_700_000_000, 0)
	o := fast()
	o.Now = func() time.Time { return now }
	m := New(o)
	recent := func() bool { return m.RecentInput("env", "vm", api.ScreenConsole, time.Minute) }

	s, _, _ := open(t, m, "")
	if !recent() {
		t.Fatal("a session that was just opened is a person at the screen")
	}
	now = now.Add(61 * time.Second)
	if recent() {
		t.Fatal("a minute after it was opened, with nothing since, it does not count")
	}
	// The page connects a channel, as it does on a reload.
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelInputs))
	<-c.out
	if !recent() {
		t.Fatal("a channel that was connected is a person at the screen")
	}
	now = now.Add(61 * time.Second)
	if recent() {
		t.Error("a minute after the connection, with nothing since, it does not count")
	}
	s.end("")
	c.waitClosed(t)
	wait()
}

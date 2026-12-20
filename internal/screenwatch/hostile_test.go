package screenwatch

import (
	"context"
	"encoding/binary"
	"io"
	"maps"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// rawChannels remembers the connection of each channel a viewer opened, so
// that a test can write bytes that no well-behaved viewer would.
type rawChannels struct {
	mu sync.Mutex
	by map[uint8]net.Conn
}

func (r *rawChannels) write(typ uint8, msgType uint16, body []byte) {
	r.mu.Lock()
	c := r.by[typ]
	r.mu.Unlock()
	if c == nil {
		return
	}
	hdr := make([]byte, 6)
	binary.LittleEndian.PutUint16(hdr, msgType)
	binary.LittleEndian.PutUint32(hdr[2:], uint32(len(body)))
	c.Write(append(hdr, body...))
}

// A viewer that does everything a viewer can do, and some things it can't,
// on a watch: nothing reaches the machine.
func TestHostileViewerReachesNothing(t *testing.T) {
	g := newSpyGuest(320, 200)
	ai := connectAI(t, g, Options{Kind: api.ScreenDesktop})
	w, err := ai.hub.NewWatch()
	if err != nil {
		t.Fatal(err)
	}
	raw := &rawChannels{by: map[uint8]net.Conn{}}
	hv := viewWatch(t, w, func(o *client.Options) {
		inner := o.Dial
		o.Dial = func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			c, err := inner(ctx, typ, id)
			if err == nil {
				raw.mu.Lock()
				raw.by[typ] = c.(net.Conn)
				raw.mu.Unlock()
			}
			return c, err
		}
	})
	waitFor(t, 5*time.Second, "the picture", func() bool { return pixel(hv.Client, 100, 50) == uint32(0x40<<16|50<<8|100) })
	waitFor(t, 5*time.Second, "the viewer's inputs", hv.InputReady)
	time.Sleep(300 * time.Millisecond) // whatever the links themselves cause
	before := g.inputs()

	// What a real viewer can do.
	hv.Key("KeyA", true)
	hv.Key("KeyA", false)
	hv.Key("ControlLeft", true)
	hv.CtrlAltDel()
	hv.MouseAbs(10, 10)
	hv.MouseRel(5, 5)
	hv.MouseButton(spice.ButtonLeft, true)
	hv.MouseButton(spice.ButtonRight, false)
	hv.Wheel(3)
	hv.RequestMouseMode(spice.MouseModeClient)
	hv.Resize(800, 600)
	hv.SetClipboard(true)
	hv.ClipboardSend("evil clipboard")
	hv.TextPreedit(0, 0, "x")
	hv.TextCommit("typed into the guest?")
	hv.ReleaseAll()

	// What no viewer would send: every kind of message with a plausible body,
	// then framing that is wrong.
	for _, typ := range []uint16{spice.MsgcInputsKeyDown, spice.MsgcInputsKeyUp, spice.MsgcInputsKeyModifiers,
		spice.MsgcInputsMouseMotion, spice.MsgcInputsMousePosition, spice.MsgcInputsMousePress, spice.MsgcInputsMouseRelease} {
		raw.write(spice.ChannelInputs, typ, make([]byte, 32))
	}
	for _, typ := range []uint16{spice.MsgcMainAgentStart, spice.MsgcMainAgentData, spice.MsgcMainAgentToken, spice.MsgcMainMouseModeRequest} {
		raw.write(spice.ChannelMain, typ, make([]byte, 64))
	}
	// An agent message in the shape the guest's server understands: monitors config asking for a resize.
	agent := make([]byte, 0, 64)
	agent = binary.LittleEndian.AppendUint32(agent, 1) // protocol
	agent = binary.LittleEndian.AppendUint32(agent, spice.AgentMsgMonitorsConfig)
	agent = binary.LittleEndian.AppendUint64(agent, 0)
	agent = binary.LittleEndian.AppendUint32(agent, 28)
	agent = append(agent, make([]byte, 28)...)
	raw.write(spice.ChannelMain, spice.MsgcMainAgentData, agent)
	time.Sleep(500 * time.Millisecond)

	after := g.inputs()
	if !maps.Equal(before, after) {
		t.Fatalf("something reached the machine:\nbefore %v\nafter  %v", before, after)
	}
	if n := ai.PressedKeys(); n != 0 {
		t.Fatalf("the client's viewer holds %d keys", n)
	}
	// A watcher has no clipboard: what it offers is not taken, and what is on
	// the machine's clipboard is not asked for on its behalf.
	for _, call := range []string{"ClipboardOffer", "ClipboardRelease", "ClipboardGet"} {
		if n := g.count(call); n != 0 {
			t.Fatalf("a watcher's clipboard reached the machine: %s %d times", call, n)
		}
	}
	if w, h := ai.Size(); w != 320 || h != 200 {
		t.Fatalf("the machine's screen is %dx%d", w, h)
	}
	if w, h := hv.Size(); w != 320 || h != 200 {
		t.Fatalf("the watcher's screen changed to %dx%d", w, h)
	}
	// And the watch still works for what it is for.
	g.draw(rect(0, 0, 30, 30), 0x00102030)
	waitFor(t, 5*time.Second, "a change after all that", func() bool { return pixel(hv.Client, 5, 5) == 0x102030 })

	// The AI's own use is unaffected: its own input still works.
	if err := ai.Key("KeyB", true); err != nil {
		t.Fatal(err)
	}
	ai.Key("KeyB", false)
	waitFor(t, 5*time.Second, "the client's own key", func() bool { return g.count("Key") >= 2 })
}

// A viewer that sends framing that is wrong ends its own connection and
// nothing else.
func TestMalformedBytesEndOnlyThatViewer(t *testing.T) {
	g := newSpyGuest(64, 64)
	ai := connectAI(t, g, Options{})
	good := connectWatcher(t, ai.hub)
	w, _ := ai.hub.NewWatch()
	raw := &rawChannels{by: map[uint8]net.Conn{}}
	bad := viewWatch(t, w, func(o *client.Options) {
		inner := o.Dial
		o.Dial = func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			c, err := inner(ctx, typ, id)
			if err == nil {
				raw.mu.Lock()
				raw.by[typ] = c.(net.Conn)
				raw.mu.Unlock()
			}
			return c, err
		}
	})
	waitFor(t, 5*time.Second, "pictures", func() bool { return pixel(bad.Client, 10, 10) != 0 && pixel(good.Client, 10, 10) != 0 })
	raw.mu.Lock()
	c := raw.by[spice.ChannelInputs]
	raw.mu.Unlock()
	hdr := make([]byte, 6)
	binary.LittleEndian.PutUint16(hdr, spice.MsgcInputsKeyDown)
	binary.LittleEndian.PutUint32(hdr[2:], 0xfffffff0)
	c.Write(hdr)
	g.draw(rect(0, 0, 8, 8), 0x00112233)
	waitFor(t, 5*time.Second, "the other watcher to go on", func() bool { return pixel(good.Client, 2, 2) == 0x112233 })
	if g.count("Key") != 0 {
		t.Fatal("a key reached the machine")
	}
}

// The server's own read-only mode, with a source that does count: the same
// hostile viewer reaches the source on an ordinary server, and does not on a
// read-only one. (A watch is built on the second, and its source does nothing
// anyway: two walls.)
func TestReadOnlyServerNeverCallsItsSource(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		g := newSpyGuest(160, 120)
		g.srv = newServer(g, readOnly)
		ai := connectAI(t, g, Options{})
		waitFor(t, 5*time.Second, "inputs", ai.InputReady)
		time.Sleep(200 * time.Millisecond)
		before := g.inputs()
		ai.Key("KeyA", true)
		ai.Key("KeyA", false)
		ai.MouseAbs(10, 10)
		ai.MouseButton(spice.ButtonLeft, true)
		ai.MouseButton(spice.ButtonLeft, false)
		ai.Resize(640, 480)
		ai.TextCommit("x")
		time.Sleep(400 * time.Millisecond)
		after := g.inputs()
		reached := !maps.Equal(before, after)
		if reached == readOnly {
			t.Fatalf("readOnly=%v: reached=%v\nbefore %v\nafter  %v", readOnly, reached, before, after)
		}
	}
}

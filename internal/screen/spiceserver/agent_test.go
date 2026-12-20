package spiceserver_test

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

func clipCaps() []int {
	return []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapClipboard, spice.AgentCapClipboardByDemand}
}

// agentClient connects a probe that has started its agent and has seen the
// guest's capability announcement, so that the guest has seen ours.
func agentClient(t *testing.T, c *probe.Client, caps []int) *probe.Client {
	t.Helper()
	c.AgentCaps = caps
	c.AgentIn = make(chan probe.AgentMsg, 256)
	c.Notices = make(chan string, 8)
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	c.StartAgent()
	m := nextAgent(t, c, spice.AgentMsgAnnounceCapabilities)
	_, gcaps, err := spice.DecodeAgentCaps(m.Data)
	if err != nil || !spice.HasCap(gcaps, spice.AgentCapClipboard) || !spice.HasCap(gcaps, spice.AgentCapTextInput) {
		t.Fatalf("guest caps %x %v", gcaps, err)
	}
	// the guest has handled our capabilities once it answers a later message
	c.Resize(800, 600)
	nextAgent(t, c, spice.AgentMsgReply)
	return c
}

func nextAgent(t *testing.T, c *probe.Client, typ uint32) probe.AgentMsg {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-c.AgentIn:
			if m.Type == typ {
				return m
			}
		case <-deadline:
			t.Fatalf("no agent message of type %#x", typ)
		}
	}
}

func noAgent(t *testing.T, c *probe.Client, typ uint32, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case m := <-c.AgentIn:
			if m.Type == typ {
				t.Fatalf("unexpected agent message %#x: %q", typ, m.Data)
			}
		case <-deadline:
			return
		}
	}
}

func u32(v ...uint32) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return b
}

func TestClipboardOffUnlessAnnounced(t *testing.T) {
	comp, _, dial, stop := start(t)
	defer stop()
	// the viewer did not announce the clipboard: its grab is not believed
	c := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply})
	c.SendAgent(spice.AgentMsgClipboardGrab, u32(spice.ClipboardUTF8Text))
	time.Sleep(200 * time.Millisecond)
	if _, err := comp.ClipboardGet(false); err == nil {
		t.Fatal("the guest clipboard follows a viewer that did not announce it")
	}
	// ... and the guest does not tell it about its own clipboard either
	comp.ClipboardSet("secret from the guest") // stands in for a program copying
	noAgent(t, c, spice.AgentMsgClipboardGrab, 200*time.Millisecond)
	c.SendAgent(spice.AgentMsgClipboardRequest, u32(spice.ClipboardUTF8Text))
	noAgent(t, c, spice.AgentMsgClipboard, 300*time.Millisecond)
}

func TestClipboardFromViewerToGuestOnDemand(t *testing.T) {
	comp, _, dial, stop := start(t)
	defer stop()
	c := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	text := "こんにちは " + strings.Repeat("あ", 20000) // several chunks of agent data
	answered := make(chan struct{}, 8)
	go func() {
		for m := range c.AgentIn {
			if m.Type == spice.AgentMsgClipboardRequest {
				c.SendAgent(spice.AgentMsgClipboard, append(u32(spice.ClipboardUTF8Text), text...))
				answered <- struct{}{}
			}
		}
	}()
	c.SendAgent(spice.AgentMsgClipboardGrab, u32(spice.ClipboardUTF8Text))
	time.Sleep(200 * time.Millisecond)
	// a grab alone moves no text: it is read when a program pastes
	select {
	case <-answered:
		t.Fatal("the viewer's clipboard was requested before anything pasted")
	default:
	}
	got, err := comp.ClipboardGet(false)
	if err != nil || got != text {
		t.Fatalf("%v, %d bytes instead of %d", err, len(got), len(text))
	}
	// the viewer drops its clipboard: nothing to paste any more
	c.SendAgent(spice.AgentMsgClipboardRelease, nil)
	time.Sleep(200 * time.Millisecond)
	if _, err := comp.ClipboardGet(false); err == nil {
		t.Fatal("pasting after the viewer released its clipboard")
	}
}

func TestClipboardLimits(t *testing.T) {
	comp, _, dial, stop := start(t)
	defer stop()
	c := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	var reply []byte
	go func() {
		for m := range c.AgentIn {
			if m.Type == spice.AgentMsgClipboardRequest {
				c.SendAgent(spice.AgentMsgClipboard, append(u32(spice.ClipboardUTF8Text), reply...))
			}
		}
	}()
	c.SendAgent(spice.AgentMsgClipboardGrab, u32(spice.ClipboardUTF8Text))
	time.Sleep(100 * time.Millisecond)
	// the largest text passes (agent messages are 1 MiB plus a few bytes)
	reply = bytes.Repeat([]byte("a"), spice.MaxClipboardText)
	if got, err := comp.ClipboardGet(false); err != nil || len(got) != spice.MaxClipboardText {
		t.Fatalf("1 MiB: %v, %d bytes", err, len(got))
	}
	// one byte more is refused, text that is not UTF-8 is refused
	reply = bytes.Repeat([]byte("a"), spice.MaxClipboardText+1)
	if got, err := comp.ClipboardGet(false); err == nil && got != "" {
		t.Fatalf("an oversized clipboard was passed on: %d bytes", len(got))
	}
	reply = []byte("ok \xff\xfe broken")
	if got, err := comp.ClipboardGet(false); err == nil && got != "" {
		t.Fatalf("text that is not UTF-8 was passed on: %q", got)
	}
	// a viewer that sends a type we do not take is told nothing and nothing breaks
	c.SendAgent(spice.AgentMsgClipboardGrab, u32(2)) // an image
	time.Sleep(100 * time.Millisecond)
	if _, err := comp.ClipboardGet(false); err == nil {
		t.Fatal("a grab of images offered text")
	}
	select {
	case e := <-c.Errs:
		t.Fatalf("session error: %v", e)
	default:
	}
}

func TestClipboardFromGuestToViewer(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	c := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	// a program takes the clipboard: the viewer is told, it does not get the text yet
	srv.TestGuestClipboardEvent(compositor.ClipboardEvent{HasText: true})
	g := nextAgent(t, c, spice.AgentMsgClipboardGrab)
	if len(g.Data) != 4 || binary.LittleEndian.Uint32(g.Data) != spice.ClipboardUTF8Text {
		t.Fatalf("grab %x", g.Data)
	}
	noAgent(t, c, spice.AgentMsgClipboard, 100*time.Millisecond)
	// the viewer asks and gets the text, in chunks
	text := "guest clipboard 日本語 " + strings.Repeat("x", 100000)
	comp.ClipboardSet(text)
	c.SendAgent(spice.AgentMsgClipboardRequest, u32(spice.ClipboardUTF8Text))
	m := nextAgent(t, c, spice.AgentMsgClipboard)
	if len(m.Data) < 4 || binary.LittleEndian.Uint32(m.Data) != spice.ClipboardUTF8Text || string(m.Data[4:]) != text {
		t.Fatalf("clipboard message of %d bytes", len(m.Data))
	}
	// an owner that went away: release
	srv.TestGuestClipboardEvent(compositor.ClipboardEvent{HasText: false})
	nextAgent(t, c, spice.AgentMsgClipboardRelease)
}

func TestTextInputNeedsBothSides(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	_ = comp
	// without the capability: the guest sends no cursor rectangle, input is ignored, the session lives
	c := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply})
	srv.TestCursorRect(compositor.TextInputState{Enabled: true, X: 10, Y: 20, W: 3, H: 16})
	noAgent(t, c, spice.AgentMsgTextCursorRect, 200*time.Millisecond)
	c.SendAgent(spice.AgentMsgTextCommit, []byte("日本語"))
	time.Sleep(100 * time.Millisecond)
	select {
	case e := <-c.Errs:
		t.Fatalf("session error: %v", e)
	default:
	}
	c.Close()

	// with it: the rectangle arrives on every change, the same state is not repeated
	d := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput})
	srv.TestCursorRect(compositor.TextInputState{Enabled: true, X: 10, Y: -20, W: 3, H: 16})
	m := nextAgent(t, d, spice.AgentMsgTextCursorRect)
	if len(m.Data) != 20 {
		t.Fatalf("%d bytes", len(m.Data))
	}
	v := make([]int32, 5)
	for i := range v {
		v[i] = int32(binary.LittleEndian.Uint32(m.Data[4*i:]))
	}
	if v[0] != 1 || v[1] != 10 || v[2] != -20 || v[3] != 3 || v[4] != 16 {
		t.Fatalf("%v", v)
	}
	srv.TestCursorRect(compositor.TextInputState{Enabled: true, X: 10, Y: -20, W: 3, H: 16})
	noAgent(t, d, spice.AgentMsgTextCursorRect, 150*time.Millisecond)
	srv.TestCursorRect(compositor.TextInputState{})
	m = nextAgent(t, d, spice.AgentMsgTextCursorRect)
	if binary.LittleEndian.Uint32(m.Data) != 0 {
		t.Fatalf("not disabled: %x", m.Data)
	}
	// valid input is taken; invalid input ends the session
	d.SendAgent(spice.AgentMsgTextPreedit, append(u32(0, 9), "にほん"...))
	d.SendAgent(spice.AgentMsgTextCommit, []byte("日本語"))
	time.Sleep(100 * time.Millisecond)
	select {
	case e := <-d.Errs:
		t.Fatalf("session error: %v", e)
	default:
	}
}

func TestTextInputRefusesBadMessages(t *testing.T) {
	bad := map[string][2]any{
		"preedit too long":    {spice.AgentMsgTextPreedit, append(u32(0, 0), bytes.Repeat([]byte("a"), spice.MaxTextInput+1)...)},
		"commit too long":     {spice.AgentMsgTextCommit, bytes.Repeat([]byte("a"), spice.MaxTextInput+1)},
		"commit not UTF-8":    {spice.AgentMsgTextCommit, []byte{0xff, 0xfe}},
		"commit with NUL":     {spice.AgentMsgTextCommit, []byte("a\x00b")},
		"commit with escape":  {spice.AgentMsgTextCommit, []byte("a\x1bb")},
		"preedit short":       {spice.AgentMsgTextPreedit, []byte{1, 2, 3}},
		"preedit cursor past": {spice.AgentMsgTextPreedit, append(u32(0, 50), "abc"...)},
		"preedit reversed":    {spice.AgentMsgTextPreedit, append(u32(2, 1), "abc"...)},
		"preedit below -1":    {spice.AgentMsgTextPreedit, append(u32(0xfffffffe, 1), "abc"...)},
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			_, _, dial, stop := start(t)
			defer stop()
			c := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput})
			c.SendAgent(b[0].(uint32), b[1].([]byte))
			select {
			case <-c.Errs:
			case <-time.After(3 * time.Second):
				t.Fatal("the session lives on after a bad message")
			}
		})
	}
	// hidden preedit cursor (-1, -1) and an empty preedit (clear) are fine
	_, _, dial, stop := start(t)
	defer stop()
	c := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput})
	c.SendAgent(spice.AgentMsgTextPreedit, append(u32(0xffffffff, 0xffffffff), "にほん"...))
	c.SendAgent(spice.AgentMsgTextPreedit, u32(0xffffffff, 0xffffffff))
	c.SendAgent(spice.AgentMsgTextCommit, nil)
	time.Sleep(200 * time.Millisecond)
	select {
	case e := <-c.Errs:
		t.Fatalf("%v", e)
	default:
	}
}

func TestSecondViewerTakesOver(t *testing.T) {
	_, srv, dial, stop := start(t)
	defer stop()
	first := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	waitFor(t, "first frame", func() bool { return first.DrawCopy.Load() > 0 })
	if srv.Viewers() != 1 {
		t.Fatalf("%d viewers", srv.Viewers())
	}
	second := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	waitFor(t, "second viewer's frame", func() bool { return second.DrawCopy.Load() > 0 })
	// the first is told why and is gone
	select {
	case n := <-first.Notices:
		if !strings.Contains(n, "took over") {
			t.Errorf("notice %q", n)
		}
	case <-time.After(3 * time.Second):
		t.Error("the first viewer was not told that it was replaced")
	}
	select {
	case <-first.Errs:
	case <-time.After(3 * time.Second):
		t.Fatal("the first viewer is still connected")
	}
	waitFor(t, "one viewer left", func() bool { return srv.Viewers() == 1 })
	// the second one is fully alive: input, resize, clipboard events
	second.Resize(1024, 768)
	waitFor(t, "resize", func() bool { w, h := second.Size(); return w == 1024 && h == 768 })
	srv.TestGuestClipboardEvent(compositor.ClipboardEvent{HasText: true})
	nextAgent(t, second, spice.AgentMsgClipboardGrab)
	// a third viewer after the second
	third := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	waitFor(t, "third viewer's frame", func() bool { return third.DrawCopy.Load() > 0 })
	waitFor(t, "one viewer left again", func() bool { return srv.Viewers() == 1 })
}

func TestClipboardOfAReplacedViewerGoesAway(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	first := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	first.SendAgent(spice.AgentMsgClipboardGrab, u32(spice.ClipboardUTF8Text))
	time.Sleep(100 * time.Millisecond)
	second := agentClient(t, &probe.Client{Dial: dial}, clipCaps())
	waitFor(t, "first viewer gone", func() bool { return srv.Viewers() == 1 })
	time.Sleep(100 * time.Millisecond)
	if _, err := comp.ClipboardGet(false); err == nil {
		t.Fatal("a program can paste from a viewer that is gone")
	}
	// but the second viewer's own clipboard works and was not taken away by the first one's end
	go func() {
		for m := range second.AgentIn {
			if m.Type == spice.AgentMsgClipboardRequest {
				second.SendAgent(spice.AgentMsgClipboard, append(u32(spice.ClipboardUTF8Text), "from the second"...))
			}
		}
	}()
	second.SendAgent(spice.AgentMsgClipboardGrab, u32(spice.ClipboardUTF8Text))
	time.Sleep(100 * time.Millisecond)
	if got, err := comp.ClipboardGet(false); err != nil || got != "from the second" {
		t.Fatalf("%q %v", got, err)
	}
}

// The display channel pings after every 256 KiB and waits for the answers
// when more than 2 MiB are unanswered: a viewer that answers the acks but not
// the pings cannot make the server queue without bound.
func TestByteFlowControl(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	good := &probe.Client{Dial: dial, PreferRaw: true}
	if err := good.Connect(); err != nil {
		t.Fatal(err)
	}
	defer good.Close()
	for i := 0; i < 40; i++ {
		comp.Refresh()
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(t, "pings answered", func() bool { return good.Pings.Load() > 5 })
	// whatever changes on the screen, it is sent as images and never as video streams
	if n := good.Streams.Load(); n != 0 || good.DrawCopy.Load() == 0 {
		t.Fatalf("%d stream messages, %d draws", n, good.DrawCopy.Load())
	}
	_ = srv
}

func TestFlowStopsWithoutPongs(t *testing.T) {
	comp, srv, dial, stop := start(t)
	defer stop()
	deaf := &probe.Client{Dial: dial, PreferRaw: true, NoPong: true}
	if err := deaf.Connect(); err != nil {
		t.Fatal(err)
	}
	defer deaf.Close()
	for i := 0; i < 200; i++ {
		comp.Refresh()
		time.Sleep(3 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	got := deaf.BytesIn.Load()
	// 2 MiB of unanswered bytes plus one frame in flight and the pings themselves
	if limit := int64(2<<20 + 3*800*600*4); got > limit {
		t.Fatalf("%d bytes went to a viewer that never answers pings (limit %d)", got, limit)
	}
	_ = srv
}

var _ = spiceserver.Options{}

// The compositor reports every move of a text field; the viewer must end up
// with the last one even if the reports are many and quick (found with Qt:
// the rectangle of the combo box stayed after the line edit got the focus).
func TestCursorRectsArriveInOrder(t *testing.T) {
	_, srv, dial, stop := start(t)
	defer stop()
	c := agentClient(t, &probe.Client{Dial: dial}, []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput})
	const n = 500
	for i := 1; i <= n; i++ {
		srv.TestTextInputChanged(compositor.TextInputState{Enabled: true, X: i, Y: 7, W: 1, H: 16})
	}
	last := int32(0)
	deadline := time.After(5 * time.Second)
	for last != n {
		select {
		case m := <-c.AgentIn:
			if m.Type == spice.AgentMsgTextCursorRect {
				x := int32(binary.LittleEndian.Uint32(m.Data[4:]))
				if x < last {
					t.Fatalf("rectangle %d arrived after %d", x, last)
				}
				last = x
			}
		case <-deadline:
			t.Fatalf("the last rectangle never arrived; the newest seen is %d", last)
		}
	}
}

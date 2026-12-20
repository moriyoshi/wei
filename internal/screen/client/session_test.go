package client_test

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// rig is a scripted server behind a real WebSocket, and a client connected to it.
type rig struct {
	t   *testing.T
	srv *scriptspice.Server
	ts  *httptest.Server
	cl  *client.Client
	url string

	mu     sync.Mutex
	cursor client.CursorState
	clip   []string
	rects  []spice.CursorRect
	notes  []string
	agent  chan bool
}

func newRig(t *testing.T, so scriptspice.Options, co client.Options) *rig {
	t.Helper()
	srv, err := scriptspice.New(so)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(scriptspice.WSOptions{Ticket: "T"}))
	t.Cleanup(ts.Close)
	r := &rig{t: t, srv: srv, ts: ts, url: ts.URL + "/screens/1/channel?ticket=T", agent: make(chan bool, 16)}
	co.Dial = client.WSDialer(r.url, "")
	co.OnCursor = func(c client.CursorState) { r.mu.Lock(); r.cursor = c; r.mu.Unlock() }
	co.OnClipboard = func(s string) { r.mu.Lock(); r.clip = append(r.clip, s); r.mu.Unlock() }
	co.OnCursorRect = func(c spice.CursorRect) { r.mu.Lock(); r.rects = append(r.rects, c); r.mu.Unlock() }
	co.OnNotice = func(s string) { r.mu.Lock(); r.notes = append(r.notes, s); r.mu.Unlock() }
	co.OnAgent = func(c bool) {
		select {
		case r.agent <- c:
		default:
		}
	}
	if testing.Verbose() {
		co.Logf = t.Logf
	}
	r.cl = client.New(co)
	return r
}

func (r *rig) run() {
	r.t.Helper()
	if err := r.cl.Run(context.Background()); err != nil {
		r.t.Fatalf("run: %v", err)
	}
	r.t.Cleanup(r.cl.Close)
}

func (r *rig) waitSize(w, h int) {
	r.t.Helper()
	waitFor(r.t, "size", func() bool { gw, gh := r.cl.Size(); return gw == w && gh == h })
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// pixel returns the RGB of a framebuffer pixel.
func (r *rig) pixel(x, y int) [3]byte {
	var out [3]byte
	r.cl.Frame(func(pix []byte, w, h int) {
		if len(pix) == 0 || x >= w || y >= h {
			return
		}
		o := (y*w + x) * 4
		out = [3]byte{pix[o], pix[o+1], pix[o+2]}
	})
	return out
}

func (r *rig) waitPixel(x, y int, want [3]byte) {
	r.t.Helper()
	waitFor(r.t, "pixel", func() bool { return r.pixel(x, y) == want })
}

func (r *rig) event(prefix string, from int) string {
	r.t.Helper()
	e, ok := r.srv.WaitEvent(prefix, from, 5*time.Second)
	if !ok {
		r.t.Fatalf("no event %q; events: %v", prefix, r.srv.Events())
	}
	return e
}

func TestConnectDrawsFirstPicture(t *testing.T) {
	for _, lz4 := range []bool{false, true} {
		r := newRig(t, scriptspice.Options{Width: 320, Height: 240, LZ4: lz4}, client.Options{})
		r.run()
		r.waitSize(320, 240)
		r.waitPixel(300, 20, scriptspice.Green)
		r.waitPixel(20, 200, scriptspice.Blue)
		r.waitPixel(300, 200, scriptspice.White)
		if got := r.pixel(80, 60); got != scriptspice.Yellow {
			t.Fatalf("lz4=%v: marker pixel %v", lz4, got)
		}
		if st := r.cl.Stats.Snapshot(); st["unsupportedDraw"] != 0 || st["decodeErrors"] != 0 {
			t.Fatalf("stats %v", st)
		}
	}
}

func TestInputReachesTheGuest(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "inputs", r.cl.InputReady)
	n := len(r.srv.Events())
	// a, with the guest told when it goes down and up
	if err := r.cl.Key("KeyA", true); err != nil {
		t.Fatal(err)
	}
	r.event("key down 0x1e", n)
	if r.cl.PressedKeys() != 1 {
		t.Fatalf("pressed keys %d", r.cl.PressedKeys())
	}
	if err := r.cl.ReleaseAll(); err != nil {
		t.Fatal(err)
	}
	r.event("key up 0x9e", n)
	if r.cl.PressedKeys() != 0 {
		t.Fatalf("pressed keys %d after release", r.cl.PressedKeys())
	}
	if err := r.cl.Key("NoSuchKey", true); err == nil {
		t.Fatal("an unknown key was accepted")
	}
	// the Japanese keyboard's extra keys
	for code, want := range map[string]string{"IntlYen": "key down 0x7d", "IntlRo": "key down 0x73", "Convert": "key down 0x79", "NonConvert": "key down 0x7b"} {
		n = len(r.srv.Events())
		if err := r.cl.Key(code, true); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		r.event(want, n)
	}
	n = len(r.srv.Events())
	if err := r.cl.CtrlAltDel(); err != nil {
		t.Fatal(err)
	}
	r.event("key down 0x53e0", n) // Delete is an extended key: the E0 prefix is the low byte
	// pointer, absolute
	waitFor(t, "client mouse mode", func() bool { return r.cl.MouseMode() == uint16(spice.MouseModeClient) })
	n = len(r.srv.Events())
	if err := r.cl.MouseAbs(100, 50); err != nil {
		t.Fatal(err)
	}
	r.event("mouse pos 100,50 b=0", n)
	if err := r.cl.MouseButton(spice.ButtonLeft, true); err != nil {
		t.Fatal(err)
	}
	r.event("mouse press 1 b=1", n)
	if err := r.cl.MouseButton(spice.ButtonLeft, false); err != nil {
		t.Fatal(err)
	}
	r.event("mouse release 1 b=0", n)
	if err := r.cl.Wheel(-2); err != nil {
		t.Fatal(err)
	}
	r.event("mouse press 4", n)
}

// spice-server gives the pointer of a client-mode console to the guest agent, and not to the tablet, as soon as an agent
// has the channel open. The agent must do something with it (JOURNAL 2026-12-20: the Windows console's pointer that
// stopped when our agent opened the channel); the viewer sends the same messages either way.
func TestPointerGoesToTheAgentWhenOneHasTheChannel(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, AgentMouse: true}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "inputs", r.cl.InputReady)
	waitFor(t, "client mouse mode", func() bool { return r.cl.MouseMode() == uint16(spice.MouseModeClient) })
	n := len(r.srv.Events())
	_ = r.cl.MouseAbs(100, 50)
	r.event("agent mouse 100,50 b=0", n)
	_ = r.cl.MouseButton(spice.ButtonLeft, true)
	r.event("agent mouse 100,50 b=2", n)
	_ = r.cl.MouseButton(spice.ButtonLeft, false)
	r.event("agent mouse 100,50 b=0", n)
	_ = r.cl.Wheel(-1)
	r.event("agent mouse 100,50 b=16", n)
	for _, e := range r.srv.Events()[n:] {
		if strings.HasPrefix(e, "mouse ") {
			t.Fatalf("the tablet got %q", e)
		}
	}
}

func TestHeldButtonsAreReleased(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "inputs", r.cl.InputReady)
	n := len(r.srv.Events())
	_ = r.cl.MouseButton(spice.ButtonRight, true)
	_ = r.cl.Key("ShiftLeft", true)
	r.event("mouse press 3", n)
	if err := r.cl.ReleaseAll(); err != nil {
		t.Fatal(err)
	}
	r.event("mouse release 3", n)
	r.event("key up 0xaa", n)
}

func TestRelativeMouseAndPointerShape(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, RelativeOnly: true}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "cursor shape", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.cursor.RGBA != nil || r.cursor.Width == 16 })
	if m := r.cl.MouseMode(); m != uint16(spice.MouseModeServer) {
		t.Fatalf("mouse mode %d", m)
	}
	if err := r.cl.RequestMouseMode(spice.MouseModeClient); err == nil {
		t.Fatal("absolute mode was requested of a server that has none")
	}
	waitFor(t, "inputs", r.cl.InputReady)
	n := len(r.srv.Events())
	if err := r.cl.MouseRel(5, -3); err != nil {
		t.Fatal(err)
	}
	r.event("mouse motion 5,-3", n)
	waitFor(t, "pointer move", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.cursor.X == 5 })
}

func TestResizeThroughTheGuestAgent(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, can := r.cl.AgentInfo(); return c && can })
	if err := r.cl.Resize(800, 600); err != nil {
		t.Fatal(err)
	}
	r.event("agent monitors 800x600", 0)
	r.waitSize(800, 600)
	r.waitPixel(700, 500, scriptspice.White)
	if err := r.cl.Resize(100, 100); err == nil {
		t.Fatal("a size below the minimum was accepted")
	}
}

// QEMU gives the monitors config of a virtio-gpu machine to the device and not to the agent (found on a real Windows
// machine: JOURNAL, the entry on the VM console's screen size). A guest agent that announced the private resize hint is
// told the size as well; one that did not is not heard by anyone, and the screen stays as it is.
func TestResizeOfAVirtioGPUMachineGoesThroughTheHint(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, HostResizes: true, ResizeHint: true}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, can := r.cl.AgentInfo(); return c && can })
	if err := r.cl.Resize(800, 600); err != nil {
		t.Fatal(err)
	}
	r.event("host monitors 800x600", 0) // the device got the standard message
	r.event("agent resizehint 800x600", 0)
	r.waitSize(800, 600)
	r.waitPixel(700, 500, scriptspice.White)
}

func TestResizeOfAVirtioGPUMachineWithoutTheHintChangesNothing(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, HostResizes: true}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, can := r.cl.AgentInfo(); return c && can })
	if err := r.cl.Resize(800, 600); err != nil {
		t.Fatal(err)
	}
	r.event("host monitors 800x600", 0)
	time.Sleep(300 * time.Millisecond)
	for _, e := range r.srv.Events() {
		if strings.HasPrefix(e, "agent monitors") || strings.HasPrefix(e, "agent resizehint") {
			t.Fatalf("the agent heard %q", e)
		}
	}
}

// The agent is connected before it says what it can do; a page that says "the guest can't resize" at the moment of the
// connection says it of every guest. AgentCapsKnown tells the two moments apart.
func TestTheAgentsCapabilitiesAreKnownOnlyOnceAnnounced(t *testing.T) {
	for name, so := range map[string]scriptspice.Options{"with resize": {}, "without resize": {NoResize: true}} {
		so.Width, so.Height = 320, 240
		r := newRig(t, so, client.Options{})
		if r.cl.AgentCapsKnown() {
			t.Fatalf("%s: known before anything was connected", name)
		}
		r.run()
		r.waitSize(320, 240)
		waitFor(t, name+": the agent's capabilities", r.cl.AgentCapsKnown)
		if _, can := r.cl.AgentInfo(); can == so.NoResize {
			t.Fatalf("%s: can resize is %v", name, can)
		}
	}
}

func TestResizeWithoutAnAgentSaysSo(t *testing.T) {
	for _, so := range []scriptspice.Options{{NoAgent: true}, {NoResize: true}} {
		so.Width, so.Height = 320, 240
		r := newRig(t, so, client.Options{})
		r.run()
		r.waitSize(320, 240)
		time.Sleep(50 * time.Millisecond)
		err := r.cl.Resize(800, 600)
		if err == nil || !strings.Contains(err.Error(), "cannot resize") {
			t.Fatalf("%+v: %v", so, err)
		}
	}
}

func TestPasswordRefused(t *testing.T) {
	r := newRig(t, scriptspice.Options{Password: "secret"}, client.Options{Password: "wrong"})
	err := r.cl.Run(context.Background())
	if err == nil {
		t.Fatal("a wrong password connected")
	}
	if code, _ := client.Classify(err); code != client.CodePassword {
		t.Fatalf("code %q: %v", code, err)
	}
	<-r.cl.Done()
	r = newRig(t, scriptspice.Options{Password: "secret", Width: 320, Height: 240}, client.Options{Password: "secret"})
	r.run()
	r.waitSize(320, 240)
}

func TestCleanCloseReasonIsReported(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	r.event("channel cursor linked", 0)
	resp, err := httpPost(r.ts.URL + "/ctl/closeall?code=1000&reason=the+machine+stopped")
	if err != nil || resp != 204 {
		t.Fatalf("closeall: %v %d", err, resp)
	}
	select {
	case <-r.cl.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end")
	}
	code, msg := client.Classify(r.cl.Err())
	if code != client.CodeClosed || msg != "the machine stopped" {
		t.Fatalf("code %q message %q (%v)", code, msg, r.cl.Err())
	}
}

// The daemon's own reasons come in the WebSocket close frame: going away (1001), a refused session (1008),
// data it will not carry (1003). Each is an end with its words, not a lost connection.
func TestDaemonReasonsAreShown(t *testing.T) {
	for _, c := range []struct {
		code   string
		reason string
	}{{"1001", "the machine stopped"}, {"1008", "your login ended"}, {"1003", "that is not a SPICE channel"}} {
		r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
		r.run()
		r.waitSize(320, 240)
		r.event("channel cursor linked", 0)
		if _, err := httpPost(r.ts.URL + "/ctl/closeall?code=" + c.code + "&reason=" + strings.ReplaceAll(c.reason, " ", "+")); err != nil {
			t.Fatal(err)
		}
		select {
		case <-r.cl.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the session did not end", c.code)
		}
		code, msg := client.Classify(r.cl.Err())
		if code != client.CodeClosed || msg != c.reason {
			t.Fatalf("%s: code %q message %q", c.code, code, msg)
		}
	}
}

// A SPICE server says why before it ends a session, in a notify message followed by a disconnect; that is the
// reason shown, whichever channel the transport closes first.
func TestServersNotifyIsTheCloseReason(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	r.event("channel cursor linked", 0)
	if resp, err := httpPost(r.ts.URL + "/ctl/notify?disconnect=1&text=Another+viewer+took+over+this+desktop."); err != nil || resp != 204 {
		t.Fatalf("notify: %v %d", err, resp)
	}
	// the daemon closes the other channels first, perhaps
	_, _ = httpPost(r.ts.URL + "/ctl/closeall?code=1000&reason=the+session+ended")
	select {
	case <-r.cl.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end")
	}
	code, msg := client.Classify(r.cl.Err())
	if code != client.CodeClosed || msg != "Another viewer took over this desktop." {
		t.Fatalf("code %q message %q", code, msg)
	}
}

// A warning the server sends about the connection ("keyboard channel is insecure") is not why a session ended.
func TestWarningsAreNotTheCloseReason(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	r.event("channel cursor linked", 0)
	_, _ = httpPost(r.ts.URL + "/ctl/notify?text=keyboard+channel+is+insecure")
	_, _ = httpPost(r.ts.URL + "/ctl/closeall?code=1001&reason=the+machine+stopped")
	<-r.cl.Done()
	code, msg := client.Classify(r.cl.Err())
	if code != client.CodeClosed || msg != "the machine stopped" {
		t.Fatalf("code %q message %q", code, msg)
	}
}

// A failure is a failure whatever the server said before.
func TestNotifyDoesNotHideAFailure(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	r.event("channel cursor linked", 0)
	// a failure is a failure whatever the server said before
	_, _ = httpPost(r.ts.URL + "/ctl/notify?text=hello")
	_, _ = httpPost(r.ts.URL + "/ctl/closeall?code=1011&reason=the+daemon+failed")
	<-r.cl.Done()
	code, msg := client.Classify(r.cl.Err())
	if code != client.CodeNetwork || !strings.Contains(msg, "daemon failed") {
		t.Fatalf("code %q message %q", code, msg)
	}
}

func TestLostConnectionIsAFailure(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	r.event("channel cursor linked", 0)
	if _, err := httpPost(r.ts.URL + "/ctl/closeall?code=1011&reason=the+daemon+failed"); err != nil {
		t.Fatal(err)
	}
	<-r.cl.Done()
	code, msg := client.Classify(r.cl.Err())
	if code != client.CodeNetwork || !strings.Contains(msg, "daemon failed") {
		t.Fatalf("code %q message %q", code, msg)
	}
}

func TestBadTicketIsRefusedByNameOfTheConnection(t *testing.T) {
	r := newRig(t, scriptspice.Options{}, client.Options{})
	r.cl = client.New(client.Options{Dial: client.WSDialer(r.ts.URL+"/screens/1/channel?ticket=nope", "")})
	err := r.cl.Run(context.Background())
	if err == nil {
		t.Fatal("connected with a bad ticket")
	}
	if code, _ := client.Classify(err); code != client.CodeNetwork {
		t.Fatalf("code %q: %v", code, err)
	}
}

// dropPreference is a dialer whose clients never get to tell the display channel how to compress: the
// preference message is not written, as a client that sent it only after the init message, or not at all.
func dropPreference(d client.DialFunc) client.DialFunc {
	return func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
		rw, err := d(ctx, typ, id)
		if err != nil || typ != spice.ChannelDisplay {
			return rw, err
		}
		return skipWrite{rw}, nil
	}
}

type skipWrite struct{ io.ReadWriteCloser }

func (s skipWrite) Write(b []byte) (int, error) {
	// a mini header message of one byte: type 103 (preferred compression), size 1
	if len(b) == 7 && b[0] == byte(spice.MsgcDisplayPreferredCompression) && b[1] == 0 && b[2] == 1 && b[3] == 0 && b[4] == 0 && b[5] == 0 {
		return len(b), nil
	}
	return s.ReadWriteCloser.Write(b)
}

// QEMU answers the display init message with the whole picture, in QUIC when it hasn't been told otherwise, and this
// client can't decode QUIC. The preference goes before the init message, so the first picture is whole.
func TestFirstPictureIsWholeBecauseThePreferenceComesFirst(t *testing.T) {
	for _, c := range []struct {
		lz4  bool
		pref string
		pic  string
	}{{false, "6", "raw"}, {true, "7", "lz4"}} {
		r := newRig(t, scriptspice.Options{Width: 320, Height: 240, LZ4: c.lz4}, client.Options{})
		r.run()
		r.waitSize(320, 240)
		r.waitPixel(300, 20, scriptspice.Green)
		r.waitPixel(300, 200, scriptspice.White)
		r.event("display init: compression asked for "+c.pref+", picture "+c.pic, 0)
		if st := r.cl.Stats.Snapshot(); st["decodeErrors"] != 0 {
			t.Fatalf("lz4=%v: stats %v", c.lz4, st)
		}
	}
}

func TestAServerThatIsToldNothingSendsQuicAndTheUserIsTold(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, LZ4: true}, client.Options{})
	var noticed []string
	var mu sync.Mutex
	r.cl = client.New(client.Options{
		Dial:     dropPreference(client.WSDialer(r.url, "")),
		OnNotice: func(s string) { mu.Lock(); noticed = append(noticed, s); mu.Unlock() },
	})
	r.run()
	r.event("display init: compression asked for 0, picture quic", 0)
	waitFor(t, "the decode error", func() bool { return r.cl.Stats.Snapshot()["decodeErrors"] >= 1 })
	// the page is told why the picture is missing, once
	waitFor(t, "a notice", func() bool { mu.Lock(); defer mu.Unlock(); return len(noticed) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(noticed[0], "can't be decoded") || !strings.Contains(noticed[0], "quic") {
		t.Fatalf("notice %q", noticed[0])
	}
	if got := r.pixel(300, 20); got == scriptspice.Green {
		t.Fatal("a picture that could not be decoded was drawn")
	}
}

func TestAServerThatCannotBeToldHowToCompressKeepsWorking(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, NoPrefCompression: true}, client.Options{})
	r.run()
	r.waitPixel(300, 20, scriptspice.Green)
	r.event("display init: compression asked for 0, picture raw", 0)
}

func TestACompressionThatCannotBeDecodedIsRefusedByName(t *testing.T) {
	for _, c := range []struct {
		o    client.Options
		want string
	}{
		{client.Options{PreferredCompression: spice.ImageCompressionQuic}, "PreferredCompression 4"},
		{client.Options{PreferredCompression: spice.ImageCompressionAutoGlz}, "PreferredCompression 2"},
		{client.Options{PreferredCompression: spice.ImageCompressionLz4, NoLZ4: true}, "conflicts with NoLZ4"},
	} {
		c.o.Dial = func(context.Context, uint8, uint8) (io.ReadWriteCloser, error) {
			return nil, errors.New("must not dial")
		}
		err := client.New(c.o).Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%+v: %v", c.o, err)
		}
	}
}

// The viewer's Performance panel reads these: a picture that was drawn is counted (messages, pixels, time), LZ4
// decoding is timed only when LZ4 is what came, and the window of per-message times is bounded and drained.
func TestDrawCountersForThePerformancePanel(t *testing.T) {
	for _, lz4 := range []bool{false, true} {
		r := newRig(t, scriptspice.Options{Width: 320, Height: 240, LZ4: lz4}, client.Options{})
		r.run()
		r.waitSize(320, 240)
		r.waitPixel(300, 200, scriptspice.White)
		st := r.cl.Stats.Snapshot()
		if st["damagedMsgs"] == 0 || st["damagePx"] < 320*240 || st["decodeNanos"] <= 0 {
			t.Fatalf("lz4=%v: stats %v", lz4, st)
		}
		if lz4 && st["lz4Nanos"] <= 0 || !lz4 && st["lz4Nanos"] != 0 {
			t.Fatalf("lz4=%v: lz4Nanos %d", lz4, st["lz4Nanos"])
		}
		times := r.cl.DrainDrawTimes()
		if len(times) == 0 || len(times) > 1024 || int64(len(times)) > st["damagedMsgs"] {
			t.Fatalf("lz4=%v: %d times for %d messages", lz4, len(times), st["damagedMsgs"])
		}
		if again := r.cl.DrainDrawTimes(); len(again) != 0 {
			t.Fatalf("a drained window is empty, got %d", len(again))
		}
	}
}

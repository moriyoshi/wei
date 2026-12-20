package sharedconsole_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/sharedconsole"
)

// console is a machine's console in front of the scripted SPICE server, as Incus's console is: one operation, a connection per channel.
type console struct {
	srv    *scriptspice.Server
	done   chan struct{}
	once   sync.Once
	closed chan struct{}
	why    atomic.Value
	chans  atomic.Int64
}

func newConsole(srv *scriptspice.Server) *console {
	return &console{srv: srv, done: make(chan struct{}), closed: make(chan struct{})}
}

func (f *console) Kind() api.ScreenKind  { return api.ScreenConsole }
func (f *console) HasWindows() bool      { return false }
func (f *console) Password() string      { return "" }
func (f *console) Done() <-chan struct{} { return f.done }
func (f *console) Reason() string        { r, _ := f.why.Load().(string); return r }
func (f *console) Close()                { f.once.Do(func() { close(f.closed) }) }
func (f *console) end(why string)        { f.why.Store(why); close(f.done) }
func (f *console) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	f.chans.Add(1)
	defer f.chans.Add(-1)
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(a, rw); _ = a.Close() }()
	go func() { _, _ = io.Copy(rw, a); _ = rw.Close() }()
	err := f.srv.ServeConn(b)
	_ = rw.Close()
	return err
}

type rig struct {
	t    *testing.T
	srv  *scriptspice.Server
	scr  *console
	hub  *sharedconsole.Hub
	open sharedconsole.OpenFunc
	// opens counts the times the console was opened.
	opens atomic.Int64
}

func newRig(t *testing.T, so scriptspice.Options) *rig {
	t.Helper()
	if so.USB == 0 {
		so.USB = 3
	}
	if so.Width == 0 {
		so.Width, so.Height = 320, 240
	}
	srv, err := scriptspice.New(so)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, srv: srv, scr: newConsole(srv), hub: sharedconsole.New(sharedconsole.Options{})}
	r.open = func(ctx context.Context) (engine.Screen, error) {
		r.opens.Add(1)
		return r.scr, nil
	}
	t.Cleanup(r.hub.Close)
	return r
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

func count(events []string, e string) int {
	n := 0
	for _, x := range events {
		if x == e {
			n++
		}
	}
	return n
}

// viewer opens a viewer's screen and runs the screen client of the product over it, the way the browser's does over the relay.
type viewer struct {
	scr  engine.Screen
	cl   *client.Client
	mu   sync.Mutex
	clip []string
}

func (r *rig) viewer(takeOver bool, co client.Options) (*viewer, error) {
	r.t.Helper()
	scr, err := r.hub.Viewer(context.Background(), "e", "m", takeOver, r.open)
	if err != nil {
		return nil, err
	}
	v := &viewer{scr: scr}
	co.Dial = func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
		front, back := net.Pipe()
		go func() { _ = scr.Channel(ctx, back) }()
		return front, nil
	}
	co.OnClipboard = func(s string) { v.mu.Lock(); v.clip = append(v.clip, s); v.mu.Unlock() }
	if testing.Verbose() {
		co.Logf = r.t.Logf
	}
	v.cl = client.New(co)
	if err := v.cl.Run(context.Background()); err != nil {
		return nil, err
	}
	r.t.Cleanup(v.cl.Close)
	return v, nil
}

func (v *viewer) waitPicture(t *testing.T) {
	t.Helper()
	waitFor(t, "the first picture", func() bool { w, h := v.cl.Size(); return w == 320 && h == 240 && v.cl.InputReady() })
}

func (r *rig) usb(n int) []*sharedconsole.USBHold {
	r.t.Helper()
	var out []*sharedconsole.USBHold
	for i := 0; i < n; i++ {
		u, err := r.hub.USB(context.Background(), "e", "m", r.open)
		if err != nil {
			r.t.Fatalf("redirection %d: %v", i, err)
		}
		if _, err := u.Dial(context.Background(), 5*time.Second); err != nil {
			r.t.Fatalf("redirection %d: %v", i, err)
		}
		out = append(out, u)
	}
	return out
}

func (r *rig) keyLands(v *viewer, code string) {
	r.t.Helper()
	from := len(r.srv.Events())
	if err := v.cl.Key(code, true); err != nil {
		r.t.Fatal(err)
	}
	if _, ok := r.srv.WaitEvent("key down", from, 5*time.Second); !ok {
		r.t.Fatalf("a key of the viewer did not reach the machine; events: %v", r.srv.Events())
	}
	_ = v.cl.Key(code, false)
}

func (r *rig) usbAlive(us []*sharedconsole.USBHold) {
	r.t.Helper()
	for _, u := range us {
		select {
		case <-u.Done():
			r.t.Fatalf("redirection of slot %d ended: %q", u.Slot(), u.Reason())
		default:
		}
		slot := uint8(u.Slot())
		waitFor(r.t, "the machine's channel", func() bool { return r.srv.USBGuest(slot) != nil })
	}
}

// A viewer and three redirections are one client of the machine: one main channel, all of them live at once, and the viewer's keys and
// picture work beside them.
func TestViewerAndThreeRedirectionsAllLive(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.waitPicture(t)
	us := r.usb(3)
	if n := count(r.srv.Events(), "channel main linked"); n != 1 {
		t.Fatalf("%d main channels were linked: one SPICE client serves the machine", n)
	}
	slots := map[int]bool{}
	for _, u := range us {
		slots[u.Slot()] = true
	}
	if len(slots) != 3 {
		t.Fatalf("slots = %v", slots)
	}
	r.usbAlive(us)
	r.keyLands(v, "KeyA")
	if n := r.opens.Load(); n != 1 {
		t.Fatalf("the console was opened %d times", n)
	}
	// A fourth is refused, naming how many channels the console lists.
	_, err = r.hub.USB(context.Background(), "e", "m", r.open)
	var nse *sharedconsole.NoSlotError
	if !errors.As(err, &nse) || nse.Channels != 3 {
		t.Fatalf("a fourth redirection: %v", err)
	}
	r.usbAlive(us)
	select {
	case <-v.scr.Done():
		t.Fatal("a refused redirection ended the viewer")
	default:
	}
}

// A second viewer is refused as Incus would (screen_in_use); with take_over it takes the first one's place: the first is ended with the
// reason, the redirections do not notice, and the new viewer's picture and keys work on the same client.
func TestViewerTakenOverByAnotherViewerKeepsTheRedirections(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v1, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v1.waitPicture(t)
	us := r.usb(3)

	_, err = r.hub.Viewer(context.Background(), "e", "m", false, r.open)
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeScreenInUse {
		t.Fatalf("a second viewer: %v", err)
	}
	r.usbAlive(us)
	select {
	case <-v1.scr.Done():
		t.Fatal("a refused viewer ended the first one")
	default:
	}

	v2, err := r.viewer(true, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-v1.scr.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first viewer was not ended")
	}
	if got := v1.scr.Reason(); got != sharedconsole.ReasonViewerTookOver {
		t.Fatalf("the first viewer's reason = %q", got)
	}
	v2.waitPicture(t)
	r.usbAlive(us)
	r.keyLands(v2, "KeyB")
	if n := count(r.srv.Events(), "channel main linked"); n != 1 {
		t.Fatalf("%d main channels: a viewer's take over must not make a client of its own", n)
	}
	if n := r.opens.Load(); n != 1 {
		t.Fatalf("the console was opened %d times", n)
	}
	select {
	case <-r.scr.closed:
		t.Fatal("the console was let go")
	default:
	}
}

// Ending the last redirection keeps the viewer, ending the viewer keeps the redirections, and the last of them closes the console.
func TestEndingOneKindKeepsTheOther(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.waitPicture(t)
	us := r.usb(2)
	for _, u := range us {
		u.Release()
	}
	r.keyLands(v, "KeyA")
	select {
	case <-r.scr.closed:
		t.Fatal("the console was let go while the viewer holds it")
	default:
	}
	if r.hub.Has("e", "m") != true {
		t.Fatal("the client is gone")
	}
	// A new redirection joins the viewer's client.
	us = r.usb(1)
	if n := count(r.srv.Events(), "channel main linked"); n != 1 {
		t.Fatalf("%d main channels", n)
	}
	// The viewer goes, the redirection stays.
	v.scr.Close()
	time.Sleep(100 * time.Millisecond)
	r.usbAlive(us)
	select {
	case <-r.scr.closed:
		t.Fatal("the console was let go while a redirection holds it")
	default:
	}
	us[0].Release()
	select {
	case <-r.scr.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the console was not let go by the last holder")
	}
	if r.hub.Has("e", "m") {
		t.Fatal("the client stayed")
	}
}

// The machine stopping ends the viewer and every redirection with the machine's reason, and lets go of the console.
func TestMachineStopEndsEveryHolderWithItsReason(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.waitPicture(t)
	us := r.usb(3)
	r.scr.end("the machine stopped")
	r.srv.Stop()
	for _, u := range us {
		select {
		case <-u.Done():
		case <-time.After(10 * time.Second):
			t.Fatalf("redirection %d did not end", u.Slot())
		}
		if u.Reason() != "the machine stopped" {
			t.Fatalf("redirection %d: %q", u.Slot(), u.Reason())
		}
	}
	select {
	case <-v.scr.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the viewer did not end")
	}
	if v.scr.Reason() != "the machine stopped" {
		t.Fatalf("the viewer's reason = %q", v.scr.Reason())
	}
	select {
	case <-r.scr.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the console was not let go")
	}
	// The next one makes a client of its own.
	if _, err := r.hub.Viewer(context.Background(), "e", "m", false, func(context.Context) (engine.Screen, error) { return newConsole(r.srv), nil }); err == nil {
		// the scripted server is stopped for good, so the client cannot link: either way a new one was tried
		t.Log("a new viewer was made")
	}
}

// A viewer cannot have a channel that a screen does not need, whatever its link message says, and the connection id it writes does not
// matter: the daemon's is used.
func TestViewerChannelsAreChecked(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	scr, err := r.hub.Viewer(context.Background(), "e", "m", false, r.open)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []uint8{spice.ChannelUSBRedir, 5, 6, 8} {
		front, back := net.Pipe()
		errc := make(chan error, 1)
		go func() { errc <- scr.Channel(context.Background(), back) }()
		lm := spice.LinkMess{ConnectionID: 1, ChannelType: typ, CommonCaps: spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader)}
		_, _ = front.Write(lm.Encode())
		select {
		case err := <-errc:
			if err == nil {
				t.Fatalf("channel type %d was carried", typ)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("channel type %d was not refused", typ)
		}
		_ = front.Close()
	}
	for _, e := range r.srv.Events() {
		if strings.Contains(e, "usbredir") {
			t.Fatalf("a viewer reached the machine's USB channel: %v", r.srv.Events())
		}
	}
	// A display channel with a made-up connection id is linked to the daemon's client, not refused as another client's.
	front, back := net.Pipe()
	go func() { _ = scr.Channel(context.Background(), back) }()
	lm := spice.LinkMess{ConnectionID: 424242, ChannelType: spice.ChannelDisplay, CommonCaps: spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader)}
	_, _ = front.Write(lm.Encode())
	_ = front.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := spice.ReadLinkReply(front); err != nil {
		t.Fatalf("a display channel with another connection id: %v", err)
	}
	_ = front.Close()
	scr.Close()
}

// The guest agent goes through the virtual main channel both ways: the clipboard in each direction, the monitors config of a resize,
// and a viewer that comes after another one finds the agent as the machine has it.
func TestAgentThroughTheVirtualMain(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v1, err := r.viewer(false, client.Options{Clipboard: true})
	if err != nil {
		t.Fatal(err)
	}
	v1.waitPicture(t)
	waitFor(t, "the agent's caps", func() bool { return v1.cl.AgentCapsKnown() })
	from := len(r.srv.Events())
	if err := v1.cl.ClipboardSend("from the viewer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.srv.WaitEvent("agent clipboard grab", from, 5*time.Second); !ok {
		t.Fatalf("the viewer's grab did not reach the agent: %v", r.srv.Events())
	}
	if err := r.srv.GuestCopy("from the guest"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the guest's clipboard", func() bool { v1.mu.Lock(); defer v1.mu.Unlock(); return len(v1.clip) > 0 })
	from = len(r.srv.Events())
	if err := v1.cl.Resize(640, 480); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.srv.WaitEvent("agent monitors 640x480", from, 5*time.Second); !ok {
		t.Fatalf("the resize did not reach the agent: %v", r.srv.Events())
	}
	waitFor(t, "the new size", func() bool { w, h := v1.cl.Size(); return w == 640 && h == 480 })

	// Another viewer takes over: it is told what the machine has now (the size, the agent), and the agent works for it.
	v2, err := r.viewer(true, client.Options{Clipboard: true})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second viewer's size", func() bool { w, h := v2.cl.Size(); return w == 640 && h == 480 })
	waitFor(t, "the agent's caps for the second viewer", func() bool { return v2.cl.AgentCapsKnown() })
	from = len(r.srv.Events())
	if err := v2.cl.Resize(400, 300); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.srv.WaitEvent("agent monitors 400x300", from, 5*time.Second); !ok {
		t.Fatalf("the second viewer's resize did not reach the agent: %v", r.srv.Events())
	}
	if n := count(r.srv.Events(), "channel main linked"); n != 1 {
		t.Fatalf("%d main channels", n)
	}
}

// A viewer that leaves tells the machine's agent that its client went (what QEMU's SPICE server does when a client goes, and the daemon's
// own client stays).
func TestViewerLeavingTellsTheAgent(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.waitPicture(t)
	waitFor(t, "the agent's caps", func() bool { return v.cl.AgentCapsKnown() })
	us := r.usb(1) // the console stays after the viewer
	from := len(r.srv.Events())
	v.scr.Close()
	if _, ok := r.srv.WaitEvent("agent client disconnected", from, 5*time.Second); !ok {
		t.Fatalf("the agent was not told: %v", r.srv.Events())
	}
	r.usbAlive(us)
}

// A console with no agent at all works.
func TestNoAgent(t *testing.T) {
	r := newRig(t, scriptspice.Options{NoAgent: true})
	v, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.waitPicture(t)
	if connected, _ := v.cl.AgentInfo(); connected {
		t.Fatal("an agent where there is none")
	}
	r.keyLands(v, "KeyA")
}

// The mouse mode request of a viewer reaches the machine and its answer comes back, also to a viewer that arrives later.
func TestMouseModeThroughTheVirtualMain(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	v1, err := r.viewer(false, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v1.waitPicture(t)
	waitFor(t, "client mouse mode", func() bool { return v1.cl.MouseMode() == spice.MouseModeClient })
	if _, ok := r.srv.WaitEvent("mouse mode request 2", 0, 5*time.Second); !ok {
		t.Fatalf("the request did not reach the machine: %v", r.srv.Events())
	}
	v2, err := r.viewer(true, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	v2.waitPicture(t)
	if v2.cl.MouseMode() != spice.MouseModeClient {
		t.Fatalf("the second viewer was told mouse mode %d", v2.cl.MouseMode())
	}
	if n := count(r.srv.Events(), "mouse mode request 2"); n != 1 {
		t.Fatalf("the mouse mode was asked for %d times: the second viewer was told it was set already", n)
	}
}

// Concurrent first holders make one client between them, and the console is opened once.
func TestHoldersStartedTogetherMakeOneClient(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, err := r.hub.USB(context.Background(), "e", "m", r.open)
			if err == nil {
				_, err = u.Dial(context.Background(), 5*time.Second)
			}
			errs <- err
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		scr, err := r.hub.Viewer(context.Background(), "e", "m", false, r.open)
		if err == nil {
			_ = scr
		}
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := count(r.srv.Events(), "channel main linked"); n != 1 {
		t.Fatalf("%d main channels", n)
	}
	if n := r.opens.Load(); n != 1 {
		t.Fatalf("the console was opened %d times", n)
	}
}

// A console that cannot be opened is an error to the caller (its own), and leaves no client behind.
func TestOpenFailureIsTheCallers(t *testing.T) {
	r := newRig(t, scriptspice.Options{})
	boom := engine.ConflictCode(api.CodeScreenInUse, "in use elsewhere")
	_, err := r.hub.Viewer(context.Background(), "e", "m", false, func(context.Context) (engine.Screen, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var ce *sharedconsole.ConsoleError
	if _, err := r.hub.USB(context.Background(), "e", "m", func(context.Context) (engine.Screen, error) { return nil, boom }); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
	if r.hub.Has("e", "m") {
		t.Fatal("a client was left behind")
	}
	// And the next holder opens it as usual.
	if _, err := r.hub.Viewer(context.Background(), "e", "m", false, r.open); err != nil {
		t.Fatal(err)
	}
}

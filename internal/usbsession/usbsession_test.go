package usbsession_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/sharedconsole"
	"github.com/moriyoshi/wei/internal/usbredir"
	"github.com/moriyoshi/wei/internal/usbsession"
)

// fakeScreen is a machine's console in front of the scripted SPICE server, as Incus's console is.
type fakeScreen struct {
	srv    *scriptspice.Server
	done   chan struct{}
	once   sync.Once
	closed chan struct{}
	mu     sync.Mutex
	why    string
}

func newScreen(srv *scriptspice.Server) *fakeScreen {
	return &fakeScreen{srv: srv, done: make(chan struct{}), closed: make(chan struct{})}
}

func (f *fakeScreen) Kind() api.ScreenKind  { return api.ScreenConsole }
func (f *fakeScreen) HasWindows() bool      { return false }
func (f *fakeScreen) Password() string      { return "" }
func (f *fakeScreen) Done() <-chan struct{} { return f.done }
func (f *fakeScreen) Reason() string        { f.mu.Lock(); defer f.mu.Unlock(); return f.why }
func (f *fakeScreen) end(why string)        { f.mu.Lock(); f.why = why; f.mu.Unlock(); close(f.done) }
func (f *fakeScreen) Close()                { f.once.Do(func() { close(f.closed) }) }
func (f *fakeScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(a, rw); _ = a.Close() }()
	go func() { _, _ = io.Copy(rw, a); _ = rw.Close() }()
	err := f.srv.ServeConn(b)
	_ = rw.Close()
	return err
}

// wsConn is the browser's WebSocket.
type wsConn struct {
	in     chan []byte
	out    chan []byte
	closed chan struct{}
	once   sync.Once
	code   int
	reason string
}

func newWS() *wsConn {
	return &wsConn{in: make(chan []byte, 64), out: make(chan []byte, 256), closed: make(chan struct{})}
}

func (w *wsConn) Read(ctx context.Context) ([]byte, error) {
	select {
	case b, ok := <-w.in:
		if !ok {
			return nil, io.EOF
		}
		return b, nil
	case <-w.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (w *wsConn) Write(ctx context.Context, b []byte) error {
	select {
	case w.out <- append([]byte(nil), b...):
		return nil
	case <-w.closed:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (w *wsConn) Close(code int, reason string) {
	w.once.Do(func() { w.code, w.reason = code, reason; close(w.closed) })
}

type changes struct {
	mu sync.Mutex
	l  []api.ChangeEntry
}

func (c *changes) Add(e api.ChangeEntry) { c.mu.Lock(); c.l = append(c.l, e); c.mu.Unlock() }
func (c *changes) actions() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var s []string
	for _, e := range c.l {
		s = append(s, e.Action)
	}
	return strings.Join(s, ",")
}

type rig struct {
	t   *testing.T
	srv *scriptspice.Server
	m   *usbsession.Manager
	ch  *changes
	scr *fakeScreen
	hub *sharedconsole.Hub
}

func newRig(t *testing.T) *rig { return newRigLimits(t, usbredir.Limits{}) }

func newRigLimits(t *testing.T, lim usbredir.Limits) *rig {
	t.Helper()
	srv, err := scriptspice.New(scriptspice.Options{USB: 3})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, srv: srv, ch: &changes{}, scr: newScreen(srv), hub: sharedconsole.New(sharedconsole.Options{})}
	t.Cleanup(r.hub.Close)
	r.m = usbsession.New(usbsession.Options{
		Changes: r.ch, Hub: r.hub,
		Open:    func(ctx context.Context, env, machine string) (engine.Screen, error) { return r.scr, nil },
		AckWait: 200 * time.Millisecond, HelloTimeout: 3 * time.Second, Limits: lim,
	})
	t.Cleanup(r.m.Close)
	return r
}

func grantReq() api.USBRedirectRequest {
	return api.USBRedirectRequest{VendorID: "1209", ProductID: "7e10", Name: "Echo", ClassID: 0xff, Configuration: 1,
		Interfaces: []api.USBRedirectInterface{{Number: 0, ClassID: 0xff}}}
}

// attach makes a redirection, links it and starts Run with a browser-side Host over a fake device.
func (r *rig) attach(req api.USBRedirectRequest) (*usbsession.Session, *wsConn, *usbredir.FakeDevice) {
	r.t.Helper()
	c, err := r.m.Create("web", "alice", "e", "m", req)
	if err != nil {
		r.t.Fatal(err)
	}
	s, _ := r.m.Get(c.ID, "e", "m")
	l, err := s.Attach(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	ws := newWS()
	go l.Run(context.Background(), ws)
	d, c2 := usbredir.VendorEchoDescriptors()
	dev, err := usbredir.NewFakeDevice(d, c2)
	if err != nil {
		r.t.Fatal(err)
	}
	return s, ws, dev
}

// host runs the browser's usb-host over ws.
func host(ctx context.Context, ws *wsConn, dev *usbredir.FakeDevice, g usbredir.Grant) {
	h := usbredir.NewHost(dev, g, usbredir.HostOptions{AckWait: time.Second})
	a, b := net.Pipe()
	go func() {
		defer a.Close()
		for {
			buf := make([]byte, 64<<10)
			n, err := a.Read(buf)
			if err != nil {
				return
			}
			select {
			case ws.in <- append([]byte(nil), buf[:n]...):
			case <-ws.closed:
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case m := <-ws.out:
				if _, err := a.Write(m); err != nil {
					return
				}
			case <-ws.closed:
				_ = a.Close()
				return
			}
		}
	}()
	go func() { _ = h.Run(ctx, b) }()
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func realGrant() usbredir.Grant {
	return usbredir.Grant{VendorID: 0x1209, ProductID: 0x7e10, Class: 0xff, Configuration: 1, Interfaces: []usbredir.GrantInterface{{Number: 0, Class: 0xff}}}
}

func TestRedirectEndToEnd(t *testing.T) {
	r := newRig(t)
	s, ws, dev := r.attach(grantReq())
	host(context.Background(), ws, dev, realGrant())
	waitFor(t, "the guest", func() bool { return r.srv.USBGuest(0) != nil })
	g := r.srv.USBGuest(0)
	if _, ok := g.WaitConnected(5 * time.Second); !ok {
		t.Fatal("the machine did not get the device")
	}
	ctx := context.Background()
	if st, err := g.BulkOut(ctx, 1, []byte("hello usb")); err != nil || st != usbredir.StatusSuccess {
		t.Fatalf("bulk out = %v, %v", st, err)
	}
	if st, in, err := g.BulkIn(ctx, 0x81, 64); err != nil || st != usbredir.StatusSuccess || string(in) != "hello usb" {
		t.Fatalf("echo = %q, %v, %v", in, st, err)
	}
	if got := r.m.List("e", "m"); len(got) != 1 || got[0].State != api.USBRedirectAttached || got[0].Slot == nil {
		t.Fatalf("list = %+v", got)
	}
	if len(r.srv.Aborts()) != 0 {
		t.Fatal("QEMU aborted")
	}
	// The browser goes away: the device is given back and the redirection ends.
	ws.Close(1001, "page closed")
	_ = s
	waitFor(t, "the redirection to end", func() bool { return len(r.m.List("e", "m")) == 0 })
	if a := r.ch.actions(); a != "redirect,unredirect" {
		t.Fatalf("change log = %s", a)
	}
	select {
	case <-r.scr.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the console was not let go")
	}
	if !g.WaitDisconnected(2 * time.Second) {
		t.Fatal("the machine was not told the device left")
	}
}

func TestHostileBadLengthIsRefusedBeforeQEMU(t *testing.T) {
	r := newRig(t)
	_, ws, _ := r.attach(grantReq())
	waitFor(t, "the guest's hello", func() bool { return r.srv.USBGuest(0) != nil })
	// The browser speaks a hello of the right caps, and then an interface_info of 132 bytes where QEMU wants 132: a 288-byte one.
	ws.in <- usbredir.AppendHello(nil, "evil", usbredir.OurCaps)
	time.Sleep(50 * time.Millisecond)
	bad := usbredir.AppendPacket(nil, usbredir.TypeInterfaceInfo, 0, make([]byte, 288), nil)
	ws.in <- bad
	select {
	case <-ws.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the channel was not closed")
	}
	if ws.code != 1008 {
		t.Fatalf("close code = %d (%s)", ws.code, ws.reason)
	}
	time.Sleep(100 * time.Millisecond)
	if a := r.srv.Aborts(); len(a) != 0 {
		t.Fatalf("QEMU aborted: %v", a)
	}
	_ = errors.New
}

func TestWithoutGuardQEMUWouldAbort(t *testing.T) {
	// The same bytes straight to the scripted QEMU stop the machine: this is what the daemon's check is for.
	srv, err := scriptspice.New(scriptspice.Options{USB: 1})
	if err != nil {
		t.Fatal(err)
	}
	scr := newScreen(srv)
	m := usbsession.New(usbsession.Options{Open: func(ctx context.Context, env, machine string) (engine.Screen, error) { return scr, nil }, Unguarded: true})
	defer m.Close()
	c, err := m.Create("web", "", "e", "m", grantReq())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(c.ID, "e", "m")
	l, err := s.Attach(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ws := newWS()
	go l.Run(context.Background(), ws)
	waitFor(t, "hello", func() bool { return srv.USBGuest(0) != nil })
	time.Sleep(100 * time.Millisecond)
	ws.in <- usbredir.AppendHello(nil, "evil", usbredir.OurCaps)
	time.Sleep(50 * time.Millisecond)
	ws.in <- usbredir.AppendPacket(nil, usbredir.TypeInterfaceInfo, 0, make([]byte, 288), nil)
	waitFor(t, "QEMU to abort", func() bool { return len(srv.Aborts()) > 0 })
}

func TestFourthDeviceRefused(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 3; i++ {
		if _, err := r.m.Create("web", "alice", "e", "m", grantReq()); err != nil {
			t.Fatal(err)
		}
	}
	_, err := r.m.Create("web", "alice", "e", "m", grantReq())
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeUSBRedirectSlots || len(ee.Fields) == 0 || !strings.Contains(ee.Fields[0].Pointer, "usb_slots") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(r.ch.actions(), "refused") {
		t.Fatalf("change log = %s", r.ch.actions())
	}
	// Another machine has its own.
	if _, err := r.m.Create("web", "alice", "e", "other", grantReq()); err != nil {
		t.Fatal(err)
	}
}

func TestTicketAndOwner(t *testing.T) {
	r := newRig(t)
	c, _ := r.m.Create("web", "alice", "e", "m", grantReq())
	s, _ := r.m.Get(c.ID, "e", "m")
	if !s.CheckTicket(c.Ticket) || s.CheckTicket("x") {
		t.Fatal("ticket")
	}
	if r.m.Delete(c.ID, "e", "m", "bob") {
		t.Fatal("another login ended it")
	}
	r.m.CloseOwner("alice")
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("not ended by the login")
	}
}

func TestMachineStopEndsOnChannelEOF(t *testing.T) {
	r := newRig(t)
	s, ws, dev := r.attach(grantReq())
	host(context.Background(), ws, dev, realGrant())
	waitFor(t, "the guest", func() bool { return r.srv.USBGuest(0) != nil })
	if _, ok := r.srv.USBGuest(0).WaitConnected(5 * time.Second); !ok {
		t.Fatal("no device")
	}
	r.srv.Stop() // the console's Done() does not fire
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the redirection did not end on the channel's EOF")
	}
	select {
	case <-ws.closed:
	case <-time.After(time.Second):
		t.Fatal("the WebSocket was not closed")
	}
}

func TestFirstConnectTimeout(t *testing.T) {
	srv, _ := scriptspice.New(scriptspice.Options{USB: 3})
	_ = srv
	m := usbsession.New(usbsession.Options{FirstConnect: 50 * time.Millisecond})
	defer m.Close()
	c, _ := m.Create("socket", "", "e", "m", grantReq())
	s, _ := m.Get(c.ID, "e", "m")
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("no timeout")
	}
}

// A link that sends faster than its budget is slowed to it and not closed: the daemon stops reading until the budget is back, and every
// packet gets through, in order (found on a real Incus: four threads of 16 KiB bulk reached 34 MB/s and the redirection was closed).
func TestRateCapThrottlesAndDoesNotClose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lim     usbredir.Limits
		size    int
		rounds  int
		atLeast time.Duration
	}{
		// 600 packets a direction against 200 a second: a second's worth is the burst, the other 400 take two.
		{"packets", usbredir.Limits{PacketsPerSec: 200}, 8, 300, 1500 * time.Millisecond},
		// 2 KiB a round each way against 100 KB a second: 240 KB is a second's burst and 1.4 seconds more.
		{"bytes", usbredir.Limits{BytesPerSec: 100000}, 2048, 120, 1000 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRigLimits(t, tc.lim)
			_, ws, dev := r.attach(grantReq())
			host(context.Background(), ws, dev, realGrant())
			waitFor(t, "the guest", func() bool { return r.srv.USBGuest(0) != nil })
			g := r.srv.USBGuest(0)
			if _, ok := g.WaitConnected(5 * time.Second); !ok {
				t.Fatal("the machine did not get the device")
			}
			ctx := context.Background()
			start := time.Now()
			for i := 0; i < tc.rounds; i++ {
				out := make([]byte, tc.size)
				for j := range out {
					out[j] = byte(i + j)
				}
				if st, err := g.BulkOut(ctx, 1, out); err != nil || st != usbredir.StatusSuccess {
					t.Fatalf("round %d out = %v, %v", i, st, err)
				}
				st, in, err := g.BulkIn(ctx, 0x81, tc.size)
				if err != nil || st != usbredir.StatusSuccess {
					t.Fatalf("round %d in = %v, %v", i, st, err)
				}
				if string(in) != string(out) { // a packet lost or out of order is a different echo
					t.Fatalf("round %d: the echo is not what was sent", i)
				}
			}
			took := time.Since(start)
			select {
			case <-ws.closed:
				t.Fatalf("the redirection was closed: %d %q", ws.code, ws.reason)
			default:
			}
			if took < tc.atLeast {
				t.Fatalf("%d rounds took %v: not slowed to the budget (at least %v)", tc.rounds, took, tc.atLeast)
			}
			if len(r.srv.Aborts()) != 0 {
				t.Fatal("QEMU aborted")
			}
			got := r.m.List("e", "m")
			if len(got) != 1 || got[0].State != api.USBRedirectAttached {
				t.Fatalf("list = %+v", got)
			}
			// The two directions take turns waiting (a round trip is one packet each way), so what is held back is the sum.
			if got[0].Stats.ThrottledMsToMachine+got[0].Stats.ThrottledMsFromMachine < 500 {
				t.Fatalf("stats say little throttling: %+v", got[0].Stats)
			}
			if got[0].Stats.PacketsToMachine < int64(2*tc.rounds) {
				t.Fatalf("packets to the machine = %d", got[0].Stats.PacketsToMachine)
			}
		})
	}
}

// A side that does not wait when told to, far over its budget, is closed, and the reason names the limit and its value. (The daemon stops
// reading a side that is over its budget, so only one message with a great many packets in it gets there.)
func TestFarOverTheRateCloses(t *testing.T) {
	r := newRigLimits(t, usbredir.Limits{PacketsPerSec: 3, AbuseSeconds: 1})
	_, ws, _ := r.attach(grantReq())
	waitFor(t, "the guest", func() bool { return r.srv.USBGuest(0) != nil })
	time.Sleep(100 * time.Millisecond) // the machine's hello reaches the Guard
	msg := usbredir.AppendHello(nil, "burst", usbredir.OurCaps)
	for i := 0; i < 20; i++ {
		msg = usbredir.AppendPacket(msg, usbredir.TypeIsoStreamStatus, 0, []byte{0, 0x81}, nil)
	}
	ws.in <- msg
	select {
	case <-ws.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel was not closed")
	}
	if ws.code != 1008 || !strings.Contains(ws.reason, "usb far over its packet rate (3/s)") {
		t.Fatalf("close = %d %q", ws.code, ws.reason)
	}
}

// attachN makes redirections 0..n-1 of the machine and runs the browser's usb-host of each.
func (r *rig) attachN(n int) ([]*usbsession.Session, []*wsConn) {
	r.t.Helper()
	var ss []*usbsession.Session
	var wss []*wsConn
	for i := 0; i < n; i++ {
		s, ws, dev := r.attach(grantReq())
		host(context.Background(), ws, dev, realGrant())
		ss = append(ss, s)
		wss = append(wss, ws)
		waitFor(r.t, "the guest", func() bool { return r.srv.USBGuest(uint8(i)) != nil })
		if _, ok := r.srv.USBGuest(uint8(i)).WaitConnected(5 * time.Second); !ok {
			r.t.Fatalf("redirection %d: the machine did not get the device", i)
		}
	}
	return ss, wss
}

func echoes(t *testing.T, r *rig, id uint8, word string) {
	t.Helper()
	g := r.srv.USBGuest(id)
	if g == nil {
		t.Fatalf("usbredir %d has no guest", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if st, err := g.BulkOut(ctx, 1, []byte(word)); err != nil || st != usbredir.StatusSuccess {
		t.Fatalf("usbredir %d bulk out = %v, %v", id, st, err)
	}
	if st, in, err := g.BulkIn(ctx, 0x81, 64); err != nil || st != usbredir.StatusSuccess || string(in) != word {
		t.Fatalf("usbredir %d echo = %q, %v, %v", id, in, st, err)
	}
}

func mainLinks(r *rig) int {
	n := 0
	for _, e := range r.srv.Events() {
		if e == "channel main linked" {
			n++
		}
	}
	return n
}

// A machine's redirections share one SPICE client: three at once, one main channel, a fourth refused naming the field, and ending one
// keeps the others (found on a real Incus: each redirection's own main channel ended the one before).
func TestThreeRedirectionsAtOnceShareOneClient(t *testing.T) {
	r := newRig(t)
	ss, wss := r.attachN(3)
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels were linked: one SPICE client serves the machine", n)
	}
	slots := map[int]bool{}
	for _, v := range r.m.List("e", "m") {
		if v.Slot == nil || v.State != api.USBRedirectAttached {
			t.Fatalf("redirection %+v", v)
		}
		slots[*v.Slot] = true
	}
	if len(slots) != 3 {
		t.Fatalf("slots = %v", slots)
	}
	for i, w := range []string{"zero", "one", "two"} {
		echoes(t, r, uint8(i), w)
	}
	for i, ws := range wss {
		select {
		case <-ws.closed:
			t.Fatalf("redirection %d ended: %d %q", i, ws.code, ws.reason)
		default:
		}
	}

	// A fourth is refused, naming the field.
	_, err := r.m.Create("web", "alice", "e", "m", grantReq())
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeUSBRedirectSlots || len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/machine/usb_slots" {
		t.Fatalf("a fourth redirection: %v", err)
	}

	// Ending the middle one keeps the others, and the console client stays.
	ws1 := wss[1]
	ws1.Close(1001, "page closed")
	waitFor(t, "the second to end", func() bool { return len(r.m.List("e", "m")) == 2 })
	echoes(t, r, 0, "still zero")
	echoes(t, r, 2, "still two")
	select {
	case <-r.scr.closed:
		t.Fatal("the console was let go while two redirections hold it")
	default:
	}
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels after one ended", n)
	}
	// A new one takes the free slot, on the same client.
	s4, ws4, dev4 := r.attach(grantReq())
	host(context.Background(), ws4, dev4, realGrant())
	waitFor(t, "the guest of slot 1", func() bool { return r.srv.USBGuest(1) != nil })
	if _, ok := r.srv.USBGuest(1).WaitConnected(5 * time.Second); !ok {
		t.Fatal("the new redirection did not get its device")
	}
	if v := r.m.List("e", "m"); len(v) != 3 {
		t.Fatalf("list = %+v", v)
	}
	echoes(t, r, 1, "new one")
	echoes(t, r, 0, "zero again")
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels after a new one joined", n)
	}
	_ = s4
	_ = ss

	// The last one to go closes the client and lets go of the console.
	for _, ws := range []*wsConn{wss[0], wss[2], ws4} {
		ws.Close(1001, "page closed")
	}
	waitFor(t, "all to end", func() bool { return len(r.m.List("e", "m")) == 0 })
	select {
	case <-r.scr.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the console was not let go by the last redirection")
	}
	// And the next redirection makes a client of its own.
	_, ws5, dev5 := r.attach(grantReq())
	host(context.Background(), ws5, dev5, realGrant())
	waitFor(t, "a second client", func() bool { return mainLinks(r) == 2 })
	if a := r.ch.actions(); !strings.HasPrefix(a, "redirect,redirect,redirect") {
		t.Fatalf("change log = %s", a)
	}
}

// Redirections started at the same moment still make one client between them.
func TestRedirectionsStartedTogetherMakeOneClient(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		c, err := r.m.Create("web", "alice", "e", "m", grantReq())
		if err != nil {
			t.Fatal(err)
		}
		s, _ := r.m.Get(c.ID, "e", "m")
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := s.Attach(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			go l.Run(context.Background(), newWS())
		}()
	}
	wg.Wait()
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels", n)
	}
	waitFor(t, "three channels", func() bool {
		return r.srv.USBGuest(0) != nil && r.srv.USBGuest(1) != nil && r.srv.USBGuest(2) != nil
	})
}

// The machine going away (its console's main channel ends) ends every redirection of it with the machine's reason.
func TestTheMachineStoppingEndsAllRedirections(t *testing.T) {
	r := newRig(t)
	_, wss := r.attachN(3)
	r.srv.Stop()
	for i, ws := range wss {
		select {
		case <-ws.closed:
		case <-time.After(10 * time.Second):
			t.Fatalf("redirection %d did not end", i)
		}
		if ws.code != 1001 {
			t.Fatalf("redirection %d: %d %q", i, ws.code, ws.reason)
		}
	}
	waitFor(t, "the list to empty", func() bool { return len(r.m.List("e", "m")) == 0 })
	select {
	case <-r.scr.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the console was not let go")
	}
}

// openViewer opens a screen viewer's session of the machine (the hub's screen, in the relay's session manager), as the REST layer does.
func (r *rig) openViewer(sm *screensession.Manager, takeOver bool) (*screensession.Session, error) {
	r.t.Helper()
	scr, err := r.hub.Viewer(context.Background(), "e", "m", takeOver, func(ctx context.Context) (engine.Screen, error) { return r.scr, nil })
	if err != nil {
		return nil, err
	}
	view, err := sm.Open("alice", "e", "m", scr)
	if err != nil {
		return nil, err
	}
	vs, _ := sm.Get(view.ID, "e", "m")
	return vs, nil
}

// A screen viewer and the redirections are on one SPICE client of the machine, and none of them ends another: three redirections beside
// an open viewer all work; another viewer's take over ends the first viewer (with its reason) and not a redirection; ending the last
// redirection leaves the viewer; and the machine stopping ends every one of them, with the machine's reason.
func TestViewerAndRedirectionsAreOneSession(t *testing.T) {
	r := newRig(t)
	sm := screensession.New(screensession.Options{})
	t.Cleanup(sm.Close)
	vs, err := r.openViewer(sm, false)
	if err != nil {
		t.Fatal(err)
	}
	_, wss := r.attachN(3)
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels were linked: the viewer and the redirections are one client", n)
	}
	for i, w := range []string{"zero", "one", "two"} {
		echoes(t, r, uint8(i), w)
	}
	select {
	case <-vs.Done():
		t.Fatal("a redirection ended the viewer: " + vs.Reason())
	default:
	}
	// A plain second viewer is refused; with take_over it ends the first viewer and no redirection.
	if _, err := r.openViewer(sm, false); err == nil {
		t.Fatal("a second viewer was let in")
	}
	vs2, err := r.openViewer(sm, true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-vs.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first viewer was not ended by the take over")
	}
	if vs.Reason() != sharedconsole.ReasonViewerTookOver {
		t.Fatalf("the first viewer's reason = %q", vs.Reason())
	}
	for i, ws := range wss {
		select {
		case <-ws.closed:
			t.Fatalf("redirection %d was ended by a viewer's take over: %d %q", i, ws.code, ws.reason)
		default:
		}
	}
	echoes(t, r, 0, "after the take over")
	echoes(t, r, 2, "after the take over")
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels after the take over", n)
	}
	// Ending every redirection keeps the viewer, and the console.
	for _, ws := range wss {
		ws.Close(1001, "page closed")
	}
	waitFor(t, "the redirections to end", func() bool { return len(r.m.List("e", "m")) == 0 })
	select {
	case <-vs2.Done():
		t.Fatal("the last redirection ending ended the viewer: " + vs2.Reason())
	case <-r.scr.closed:
		t.Fatal("the console was let go while the viewer holds it")
	case <-time.After(300 * time.Millisecond):
	}
	// A redirection again, on the viewer's client; then the machine stops.
	_, wss = r.attachN(1)
	if n := mainLinks(r); n != 1 {
		t.Fatalf("%d main channels", n)
	}
	r.scr.end("the machine stopped")
	r.srv.Stop()
	select {
	case <-vs2.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the viewer did not end with the machine")
	}
	if vs2.Reason() != "the machine stopped" {
		t.Fatalf("the viewer's reason = %q", vs2.Reason())
	}
	select {
	case <-wss[0].closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the redirection did not end with the machine")
	}
	if wss[0].code != 1001 || wss[0].reason != "the machine stopped" {
		t.Fatalf("the redirection's close = %d %q", wss[0].code, wss[0].reason)
	}
}

// A redirection that arrives while a viewer is open does not end it, and the change log has no word of a viewer.
func TestARedirectionDoesNotEndTheViewer(t *testing.T) {
	r := newRig(t)
	sm := screensession.New(screensession.Options{})
	t.Cleanup(sm.Close)
	vs, err := r.openViewer(sm, false)
	if err != nil {
		t.Fatal(err)
	}
	r.attachN(1)
	select {
	case <-vs.Done():
		t.Fatal("the viewer was ended: " + vs.Reason())
	case <-time.After(200 * time.Millisecond):
	}
	echoes(t, r, 0, "works")
	r.ch.mu.Lock()
	defer r.ch.mu.Unlock()
	for _, e := range r.ch.l {
		if strings.Contains(e.Detail, "viewer") {
			t.Fatalf("the change log speaks of a viewer: %+v", e)
		}
	}
}

func TestTheBrowserGivingTheDeviceBackEndsIt(t *testing.T) {
	r := newRig(t)
	_, ws, dev := r.attach(grantReq())
	d := usbredir.NewHost(dev, realGrant(), usbredir.HostOptions{AckWait: time.Second})
	a, b := net.Pipe()
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := a.Read(buf)
			if err != nil {
				return
			}
			ws.in <- append([]byte(nil), buf[:n]...)
		}
	}()
	go func() {
		for {
			select {
			case m := <-ws.out:
				if _, err := a.Write(m); err != nil {
					return
				}
			case <-ws.closed:
				return
			}
		}
	}()
	go func() { _ = d.Run(context.Background(), b) }()
	waitFor(t, "the guest", func() bool { return r.srv.USBGuest(0) != nil })
	if _, ok := r.srv.USBGuest(0).WaitConnected(5 * time.Second); !ok {
		t.Fatal("no device")
	}
	d.Disconnect()
	select {
	case <-ws.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("not closed")
	}
	if ws.code != 1000 || ws.reason != usbsession.ReasonDeviceGivenB {
		t.Fatalf("close = %d %q", ws.code, ws.reason)
	}
}

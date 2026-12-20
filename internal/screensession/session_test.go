package screensession

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// --- Fakes ---------------------------------------------------------------------------

// fakeScreen is an engine.Screen that answers a link message with a link
// reply and then echoes what it is sent.
type fakeScreen struct {
	kind     api.ScreenKind
	password string

	mu       sync.Mutex
	linked   [][]byte // what each channel was given first
	closed   int
	opened   int
	live     int
	done     chan struct{}
	doneOnce sync.Once
	why      string
	// hold makes Channel read nothing, to see what a stuck screen costs.
	hold chan struct{}
	// flood makes Channel write this many chunks of 64 KiB at once.
	flood   int
	flooded atomic.Int64
	// leave makes Channel return (as a screen whose machine went away does)
	// when closed, after the link.
	leave chan struct{}
}

func newScreen() *fakeScreen {
	return &fakeScreen{kind: api.ScreenConsole, done: make(chan struct{})}
}

func (s *fakeScreen) Kind() api.ScreenKind  { return s.kind }
func (s *fakeScreen) Password() string      { return s.password }
func (s *fakeScreen) HasWindows() bool      { return false }
func (s *fakeScreen) Done() <-chan struct{} { return s.done }
func (s *fakeScreen) Reason() string        { s.mu.Lock(); defer s.mu.Unlock(); return s.why }
func (s *fakeScreen) Close() {
	s.mu.Lock()
	s.closed++
	s.mu.Unlock()
}
func (s *fakeScreen) end(reason string) {
	s.doneOnce.Do(func() { s.mu.Lock(); s.why = reason; s.mu.Unlock(); close(s.done) })
}
func (s *fakeScreen) closes() int { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }
func (s *fakeScreen) channels() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened
}
func (s *fakeScreen) liveChannels() int { s.mu.Lock(); defer s.mu.Unlock(); return s.live }

func (s *fakeScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()
	s.mu.Lock()
	s.opened++
	s.live++
	hold, flood := s.hold, s.flood
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.live--; s.mu.Unlock() }()
	go func() { <-ctx.Done(); rw.Close() }()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// The link message first, as the SPICE server would read it.
	lm, raw, err := spice.ReadLinkMess(rw)
	if err != nil {
		return err
	}
	_ = lm
	s.mu.Lock()
	s.linked = append(s.linked, raw)
	s.mu.Unlock()
	if flood > 0 {
		chunk := make([]byte, 64<<10)
		for i := 0; i < flood; i++ {
			if _, err := rw.Write(chunk); err != nil {
				return nil
			}
			s.flooded.Add(1)
		}
		return nil
	}
	_, _ = rw.Write([]byte("LINKOK"))
	if s.leave != nil {
		select {
		case <-s.leave:
			return nil
		case <-ctx.Done():
			return nil
		}
	}
	_, err = io.Copy(rw, rw) // echo
	if err == io.ErrClosedPipe {
		return nil
	}
	return err
}

// fakeConn is a WebSocket for the manager: the test pushes the client's
// messages and reads what the daemon sent.
type fakeConn struct {
	in  chan []byte
	out chan []byte

	mu     sync.Mutex
	closed chan struct{}
	code   int
	reason string
	reads  atomic.Int64
}

func newConn() *fakeConn {
	return &fakeConn{in: make(chan []byte), out: make(chan []byte, 1024), closed: make(chan struct{}), code: -1}
}

func (c *fakeConn) Read(ctx context.Context) ([]byte, error) {
	select {
	case b := <-c.in:
		c.reads.Add(1)
		if b == nil {
			return nil, ErrText
		}
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, io.EOF
	}
}

func (c *fakeConn) Write(ctx context.Context, b []byte) error {
	select {
	case c.out <- append([]byte(nil), b...):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return io.ErrClosedPipe
	}
}

func (c *fakeConn) Close(code int, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
		return
	default:
	}
	c.code, c.reason = code, reason
	close(c.closed)
}

func (c *fakeConn) status() (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.code, c.reason
}

// send delivers one client message, failing the test if the daemon doesn't take it.
func (c *fakeConn) send(t *testing.T, b []byte) {
	t.Helper()
	select {
	case c.in <- b:
	case <-c.closed:
		t.Fatalf("closed before the message was taken: %d %q", c.code, c.reason)
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon did not take the message")
	}
}

func (c *fakeConn) waitClosed(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-c.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection was not closed")
	}
	return c.status()
}

func link(typ uint8) []byte {
	return spice.LinkMess{ChannelType: typ, ChannelID: 0, CommonCaps: spice.CapWords(spice.CommonCapMiniHeader)}.Encode()
}

// open starts a session with a fresh screen.
func open(t *testing.T, m *Manager, owner string) (*Session, *fakeScreen, api.ScreenSession) {
	t.Helper()
	scr := newScreen()
	info, err := m.Open(owner, "env", "vm", scr)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := m.Get(info.ID, "env", "vm")
	if !ok {
		t.Fatal("session not found")
	}
	return s, scr, info
}

// serve runs a channel in the background and returns its connection and a
// function that waits for Serve to return.
func serve(t *testing.T, s *Session) (*fakeConn, func()) {
	t.Helper()
	ch, err := s.Reserve()
	if err != nil {
		t.Fatal(err)
	}
	c := newConn()
	done := make(chan struct{})
	go func() { ch.Serve(context.Background(), c); close(done) }()
	return c, func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not return")
		}
	}
}

func fast() Options {
	return Options{FirstChannel: time.Hour, Idle: time.Hour, LinkTimeout: 2 * time.Second}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// goroutines checks, at the end of a test, that what it started has ended.
func goroutines(t *testing.T) {
	t.Helper()
	before := runtime.NumGoroutine()
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if runtime.NumGoroutine() <= before {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		buf := make([]byte, 1<<16)
		n := runtime.Stack(buf, true)
		t.Errorf("goroutines leaked: %d before, %d after\n%s", before, runtime.NumGoroutine(), buf[:n])
	})
}

// --- Tests ---------------------------------------------------------------------------

func TestLinkThenBytesBothWays(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)

	lm := link(spice.ChannelMain)
	c.send(t, lm)
	if got := <-c.out; string(got) != "LINKOK" {
		t.Fatalf("got %q", got)
	}
	c.send(t, []byte("hello"))
	if got := <-c.out; string(got) != "hello" {
		t.Fatalf("got %q", got)
	}
	scr.mu.Lock()
	if len(scr.linked) != 1 || !bytes.Equal(scr.linked[0], lm) {
		t.Fatalf("the screen was given %x, want the link message %x", scr.linked, lm)
	}
	scr.mu.Unlock()

	s.end("test over")
	code, reason := c.waitClosed(t)
	if code != CloseGoingAway || reason != "test over" {
		t.Fatalf("%d %q", code, reason)
	}
	wait()
}

// Message boundaries mean nothing: a link message in pieces of one byte, with
// the first bytes after it in the same message as its end, works.
func TestLinkInPiecesAndWithTrailingBytes(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)

	lm := link(spice.ChannelDisplay)
	for _, b := range lm[:len(lm)-1] {
		c.send(t, []byte{b})
	}
	c.send(t, append([]byte{lm[len(lm)-1]}, []byte("tail")...))
	if got := <-c.out; string(got) != "LINKOK" {
		t.Fatalf("got %q", got)
	}
	if got := <-c.out; string(got) != "tail" {
		t.Fatalf("the bytes after the link message were lost: %q", got)
	}
	scr.mu.Lock()
	if !bytes.Equal(scr.linked[0], lm) {
		t.Fatalf("the screen's link message differs: %x", scr.linked[0])
	}
	scr.mu.Unlock()
	s.end("")
	c.waitClosed(t)
	wait()
}

func TestOnlyFiveChannelTypesPass(t *testing.T) {
	goroutines(t)
	for typ := 0; typ < 256; typ++ {
		typ := uint8(typ)
		t.Run("", func(t *testing.T) {
			m := New(fast())
			s, scr, _ := open(t, m, "")
			c, wait := serve(t, s)
			c.send(t, link(typ))
			allowed := typ >= 1 && typ <= 5 // main, display, inputs, cursor, playback (record, 6, is a microphone)
			if allowed {
				if got := <-c.out; string(got) != "LINKOK" {
					t.Fatalf("type %d refused: %q", typ, got)
				}
				s.end("")
				c.waitClosed(t)
				wait()
				return
			}
			code, reason := c.waitClosed(t)
			wait()
			if code != ClosePolicy || reason != ReasonChannelNotAllowed {
				t.Fatalf("type %d: %d %q", typ, code, reason)
			}
			if scr.channels() != 0 {
				t.Fatalf("type %d reached the screen", typ)
			}
			s.end("")
		})
		if testing.Short() && typ > 12 {
			break
		}
	}
}

func TestBadLinkMessagesAreRefusedBeforeTheScreenSeesAnything(t *testing.T) {
	goroutines(t)
	good := link(spice.ChannelMain)
	bad := map[string][]byte{
		"wrong magic":   append([]byte("XXXX"), good[4:]...),
		"wrong version": func() []byte { b := append([]byte(nil), good...); b[4] = 9; return b }(),
		"oversized": func() []byte {
			b := append([]byte(nil), good[:16]...)
			b[12], b[13], b[14], b[15] = 0xff, 0xff, 0xff, 0x7f
			return b
		}(),
		"caps out of range": func() []byte {
			b := append([]byte(nil), good...)
			b[16+6], b[16+7], b[16+8], b[16+9] = 0xff, 0xff, 0xff, 0x00 // number of caps
			return b
		}(),
		"zero size": func() []byte {
			b := append([]byte(nil), good[:16]...)
			b[12], b[13], b[14], b[15] = 0, 0, 0, 0
			return b
		}(),
	}
	for name, msg := range bad {
		t.Run(name, func(t *testing.T) {
			m := New(fast())
			s, scr, _ := open(t, m, "")
			c, wait := serve(t, s)
			c.send(t, msg)
			code, reason := c.waitClosed(t)
			wait()
			if code != ClosePolicy || reason != ReasonBadLink {
				t.Fatalf("%d %q", code, reason)
			}
			if scr.channels() != 0 {
				t.Fatal("the screen was reached")
			}
			s.end("")
		})
	}
}

func TestTextMessageIsRefused(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, nil) // the fake's text message
	code, reason := c.waitClosed(t)
	wait()
	if code != CloseUnsupported || reason != ReasonTextMessage || scr.channels() != 0 {
		t.Fatalf("%d %q %d", code, reason, scr.channels())
	}
	s.end("")
}

func TestLinkMustComeInTime(t *testing.T) {
	goroutines(t)
	o := fast()
	o.LinkTimeout = 80 * time.Millisecond
	m := New(o)
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain)[:10]) // not all of it
	code, reason := c.waitClosed(t)
	wait()
	if code != ClosePolicy || reason != ReasonLinkTimeout {
		t.Fatalf("%d %q", code, reason)
	}
	if scr.channels() != 0 {
		t.Fatal("a half link message reached the screen")
	}
	s.end("")
}

func TestAtMostEightChannels(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, _, _ := open(t, m, "")
	var chans []*Channel
	for i := 0; i < api.ScreenMaxChannels; i++ {
		ch, err := s.Reserve()
		if err != nil {
			t.Fatalf("channel %d: %v", i, err)
		}
		chans = append(chans, ch)
	}
	if _, err := s.Reserve(); !errors.Is(err, ErrTooManyChannels) {
		t.Fatalf("the ninth channel: %v", err)
	}
	chans[0].Release()
	ch, err := s.Reserve()
	if err != nil {
		t.Fatalf("a place was not given back: %v", err)
	}
	chans[0] = ch
	for _, c := range chans {
		c.Release()
	}
	s.end("")
}

func TestFirstChannelWithinTheLimit(t *testing.T) {
	goroutines(t)
	o := fast()
	o.FirstChannel = 60 * time.Millisecond
	m := New(o)
	s, scr, info := open(t, m, "")
	if d := time.Until(info.ExpiresAt); d <= 0 || d > time.Second {
		t.Fatalf("expires_at is %v away", d)
	}
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a session nobody connected to was not ended")
	}
	if scr.closes() != 1 || m.Count() != 0 || !strings.Contains(s.Reason(), "no channel") {
		t.Fatalf("closes=%d count=%d reason=%q", scr.closes(), m.Count(), s.Reason())
	}
	if _, err := s.Reserve(); !errors.Is(err, ErrEnded) {
		t.Fatalf("%v", err)
	}
	if _, ok := m.Get(info.ID, "env", "vm"); ok {
		t.Fatal("an ended session can still be found")
	}
}

func TestIdleSessionEndsAndReconnectingKeepsItAlive(t *testing.T) {
	goroutines(t)
	o := fast()
	o.Idle = 150 * time.Millisecond
	m := New(o)
	s, scr, _ := open(t, m, "")

	// A channel that leaves and comes back within the idle time.
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	c.Close(CloseNormal, "") // the viewer goes
	wait()
	time.Sleep(60 * time.Millisecond)
	c2, wait2 := serve(t, s)
	c2.send(t, link(spice.ChannelMain))
	<-c2.out
	time.Sleep(250 * time.Millisecond) // longer than the idle time, with a channel open
	select {
	case <-s.Done():
		t.Fatal("ended with a channel open")
	default:
	}

	// Now everyone leaves.
	c2.Close(CloseNormal, "")
	wait2()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not ended after the idle time")
	}
	if scr.closes() != 1 || !strings.Contains(s.Reason(), "no channel was open") {
		t.Fatalf("closes=%d %q", scr.closes(), s.Reason())
	}
}

func TestDeleteEndsTheSessionAndItsChannels(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, info := open(t, m, "login-1")
	var conns []*fakeConn
	var waits []func()
	for i := 0; i < 3; i++ {
		c, w := serve(t, s)
		c.send(t, link(uint8(i%4+1)))
		<-c.out
		conns, waits = append(conns, c), append(waits, w)
	}
	if m.Delete(info.ID, "env", "vm", "login-2") {
		t.Fatal("another login closed it")
	}
	if m.Delete(info.ID, "env", "other", "login-1") {
		t.Fatal("deleted through another machine")
	}
	if !m.Delete(info.ID, "env", "vm", "login-1") {
		t.Fatal("the owner could not close it")
	}
	for _, c := range conns {
		if code, reason := c.waitClosed(t); code != CloseGoingAway || reason != "session closed" {
			t.Fatalf("%d %q", code, reason)
		}
	}
	for _, w := range waits {
		w()
	}
	if scr.closes() != 1 || m.Count() != 0 || scr.liveChannels() != 0 {
		t.Fatalf("closes=%d count=%d live=%d", scr.closes(), m.Count(), scr.liveChannels())
	}
	if m.Delete(info.ID, "env", "vm", "login-1") {
		t.Fatal("a second delete found it")
	}
}

func TestSocketMayCloseAnySession(t *testing.T) {
	m := New(fast())
	_, _, info := open(t, m, "login-1")
	if !m.Delete(info.ID, "env", "vm", "") {
		t.Fatal("the socket (no owner) can't close a session")
	}
}

func TestLogoutEndsThatLoginsSessionsOnly(t *testing.T) {
	m := New(fast())
	a, sa, _ := open(t, m, "login-1")
	b, sb, _ := open(t, m, "login-2")
	m.CloseOwner("login-1")
	select {
	case <-a.Done():
	default:
		t.Fatal("login 1's session is still open")
	}
	select {
	case <-b.Done():
		t.Fatal("login 2's session was ended")
	default:
	}
	if a.Reason() != "login ended" || sa.closes() != 1 || sb.closes() != 0 {
		t.Fatalf("%q %d %d", a.Reason(), sa.closes(), sb.closes())
	}
	m.CloseOwner("") // the socket's sessions have no login
	select {
	case <-b.Done():
		t.Fatal("an empty owner ended everything")
	default:
	}
	b.end("")
}

func TestScreenEndingEndsTheSession(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	scr.end("the console was taken over")
	code, reason := c.waitClosed(t)
	wait()
	if code != CloseGoingAway || reason != "the console was taken over" {
		t.Fatalf("%d %q", code, reason)
	}
	if scr.closes() != 1 || m.Count() != 0 {
		t.Fatalf("closes=%d count=%d", scr.closes(), m.Count())
	}
}

func TestTicketComparison(t *testing.T) {
	m := New(fast())
	s, _, info := open(t, m, "")
	defer s.end("")
	if !s.CheckTicket(info.Ticket) {
		t.Fatal("the right ticket was refused")
	}
	for _, bad := range []string{"", " ", info.Ticket[:len(info.Ticket)-1], info.Ticket + "x", strings.ToUpper(info.Ticket), info.ID, info.Password, strings.Repeat(info.Ticket, 100)} {
		if s.CheckTicket(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
	// One ticket serves every channel, as often as it is shown.
	for i := 0; i < 5; i++ {
		if !s.CheckTicket(info.Ticket) {
			t.Fatalf("ticket refused on use %d", i)
		}
	}
	// Another session's ticket is not this one's.
	_, _, other := open(t, m, "")
	if s.CheckTicket(other.Ticket) || other.Ticket == info.Ticket {
		t.Fatal("tickets are not per session")
	}
}

func TestSecretsAreNotLogged(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := fast()
	o.Log = log
	m := New(o)
	scr := newScreen()
	scr.password = "hunter2-spice-password"
	info, err := m.Open("owner-hash", "env", "vm", scr)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(info.ID, "env", "vm")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelRecord))
	c.waitClosed(t)
	wait()
	s.end("done")
	out := buf.String()
	if out == "" {
		t.Fatal("nothing was logged at all")
	}
	for _, secret := range []string{info.Ticket, info.Password, scr.password} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log contains a secret:\n%s", out)
		}
	}
}

func TestSessionLimit(t *testing.T) {
	o := fast()
	o.MaxSessions = 2
	m := New(o)
	open(t, m, "")
	open(t, m, "")
	scr := newScreen()
	if _, err := m.Open("", "env", "vm", scr); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("%v", err)
	}
	if scr.closes() != 1 {
		t.Fatal("a refused screen was not closed")
	}
	m.Close()
	if _, err := m.Open("", "env", "vm", newScreen()); !errors.Is(err, ErrEnded) {
		t.Fatalf("a closed manager opened a session: %v", err)
	}
	if m.Count() != 0 {
		t.Fatal("sessions remain")
	}
}

// A viewer that sends faster than the screen reads is held up, not buffered.
func TestUpstreamBackpressure(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	release := make(chan struct{})
	scr.hold = release // the screen reads nothing
	c, wait := serve(t, s)

	go func() {
		for i := 0; i < 1000; i++ {
			select {
			case c.in <- make([]byte, 64<<10):
			case <-c.closed:
				return
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)
	if n := c.reads.Load(); n > 4 {
		t.Fatalf("%d messages (%d KiB) were taken from a viewer while the screen read nothing", n, n*64)
	}
	s.end("")
	c.waitClosed(t)
	wait()
}

// A screen that produces faster than the viewer reads is held up, too.
func TestDownstreamBackpressure(t *testing.T) {
	goroutines(t)
	o := fast()
	m := New(o)
	s, scr, _ := open(t, m, "")
	scr.flood = 1000
	c := newConn()
	c.out = make(chan []byte) // the viewer reads nothing
	ch, _ := s.Reserve()
	done := make(chan struct{})
	go func() { ch.Serve(context.Background(), c); close(done) }()
	c.send(t, link(spice.ChannelDisplay))
	time.Sleep(200 * time.Millisecond)
	if n := scr.flooded.Load(); n > 3 {
		t.Fatalf("the screen wrote %d chunks of 64 KiB while the viewer read nothing", n)
	}
	s.end("")
	c.waitClosed(t)
	<-done
}

func TestChannelCountsFollowTheirLife(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	var cs []*fakeConn
	var ws []func()
	for i := 1; i <= 4; i++ {
		c, w := serve(t, s)
		c.send(t, link(uint8(i)))
		<-c.out
		cs, ws = append(cs, c), append(ws, w)
	}
	if scr.liveChannels() != 4 {
		t.Fatalf("%d", scr.liveChannels())
	}
	cs[1].Close(CloseNormal, "") // one viewer channel goes
	ws[1]()
	eventually(t, "its backend to end", func() bool { return scr.liveChannels() == 3 })
	m.Close()
	for i, c := range cs {
		if i == 1 {
			continue
		}
		if code, reason := c.waitClosed(t); code != CloseGoingAway || reason != "the daemon is shutting down" {
			t.Fatalf("%d %q", code, reason)
		}
	}
	for i, w := range ws {
		if i != 1 {
			w()
		}
	}
	eventually(t, "every backend to end", func() bool { return scr.liveChannels() == 0 })
}

// The channel of a screen that went away ends before the session has noticed
// why; the viewer still hears the reason.
func TestScreenGoingAwayReportsTheSessionsReason(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	scr.leave = make(chan struct{})
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	close(scr.leave) // the channel ends first...
	time.Sleep(50 * time.Millisecond)
	s.end("the machine stopped") // ...and the session learns why a moment later
	code, reason := c.waitClosed(t)
	wait()
	if code != CloseGoingAway || reason != "the machine stopped" {
		t.Fatalf("%d %q", code, reason)
	}
}

// If nothing explains it, the channel ends normally after the grace.
func TestScreenGoingAwayWithoutReason(t *testing.T) {
	goroutines(t)
	m := New(fast())
	s, scr, _ := open(t, m, "")
	scr.leave = make(chan struct{})
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	close(scr.leave)
	code, _ := c.waitClosed(t)
	wait()
	if code != CloseNormal {
		t.Fatalf("%d", code)
	}
	s.end("")
}

// The takeover by an AI client: the people who had the screen are told, with
// their own code, only once the client has it; a failed open leaves them be.
func TestTakeoverEndsPeopleWithItsCodeOnlyWhenTheClientHasTheScreen(t *testing.T) {
	goroutines(t)
	m := New(fast())
	defer m.Close()
	s, scr, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out

	m.BeginTakeover("env", "vm", api.ScreenConsole, "an AI client took the console over")(false)
	time.Sleep(50 * time.Millisecond)
	if s.Reason() != "" {
		t.Fatalf("a takeover that failed ended the session: %q", s.Reason())
	}

	finish := m.BeginTakeover("env", "vm", api.ScreenConsole, "an AI client took the console over")
	scr.end("the guest let go of the screen") // the takeover itself cuts the person's connection
	finish(true)
	code, reason := c.waitClosed(t)
	wait()
	if code != api.ScreenCloseTakenOver || reason != "an AI client took the console over" {
		t.Fatalf("%d %q", code, reason)
	}
}

// A watch is not a person: it doesn't count as using the screen, has its own
// limit, and a takeover leaves it alone.
func TestWatchesAreNotPeopleAndHaveTheirOwnLimit(t *testing.T) {
	goroutines(t)
	o := fast()
	o.MaxSessions, o.MaxWatches = 1, 2
	m := New(o)
	defer m.Close()
	var ws []api.ScreenSession
	for i := 0; i < 2; i++ {
		ss, err := m.OpenWatch("o", "env", "vm", newScreen())
		if err != nil || !ss.ReadOnly {
			t.Fatalf("%v %+v", err, ss)
		}
		ws = append(ws, ss)
	}
	if _, err := m.OpenWatch("o", "env", "vm", newScreen()); err != ErrTooManyWatches {
		t.Fatalf("a third watch: %v", err)
	}
	if m.InUse("env", "vm", api.ScreenConsole) || m.RecentInput("env", "vm", api.ScreenConsole, time.Hour) {
		t.Fatal("watches count as a person")
	}
	// The one session the limit allows is still available.
	if _, err := m.Open("o", "env", "vm", newScreen()); err != nil {
		t.Fatalf("a session with the watches open: %v", err)
	}
	m.BeginTakeover("env", "vm", api.ScreenConsole, "x")(true)
	for _, w := range ws {
		if s, ok := m.Get(w.ID, "env", "vm"); !ok || s.Reason() != "" {
			t.Fatalf("a takeover ended a watch: %v", w.ID)
		}
	}
}

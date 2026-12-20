package screenwatch

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// Watch is one watcher: a read-only SPICE server over the hub's copy. It is
// an engine.Screen, so the screen sessions carry it like any other, and
// spiceserver.Source, the screen it serves. Its input methods do nothing.
type Watch struct {
	hub *Hub
	srv *spiceserver.Server

	// fmu serialises offers to the server, which come from the hub's
	// goroutine and from the server's own (SinkReady).
	fmu sync.Mutex

	mu   sync.Mutex
	sink compositor.Sink
	busy bool // the sink refused a frame: wait for SinkReady
	// notBefore is when the next update may be sent (the pixel rate), and
	// timer is what sends it if nothing else does.
	notBefore time.Time
	timer     *time.Timer
	pend      []compositor.Rect
	gen       uint64
	curSeq    uint64
	ptrSeq    uint64
	sentCur   bool
	conns     map[net.Conn]struct{}
	closed    bool
	done      chan struct{}
	code      int
	why       string
}

func newWatch(h *Hub) *Watch {
	w := &Watch{hub: h, done: make(chan struct{}), conns: map[net.Conn]struct{}{}}
	w.srv = spiceserver.New((*source)(w), spiceserver.Options{ReadOnly: true, Key: h.o.Key, Encoder: h.enc.encode})
	return w
}

// source is the Watch as a spiceserver.Source: it can be shown and nothing
// else. A viewer's keys, pointer, clipboard, size requests and text go
// nowhere because there is nowhere for them to go: this type holds no
// reference to the client's viewer or the machine.
type source Watch

func (s *source) OnClipboard(func(compositor.ClipboardEvent)) {}
func (s *source) OnTextInput(func(compositor.TextInputState)) {}
func (s *source) Key(uint32, bool)                            {}
func (s *source) ReleaseAllKeys()                             {}
func (s *source) SetLocks(bool, bool)                         {}
func (s *source) PointerMotion(int, int)                      {}
func (s *source) PointerButton(uint32, bool)                  {}
func (s *source) PointerScroll(int, int)                      {}
func (s *source) Resize(int, int)                             {}
func (s *source) ClipboardOffer(any, func() ([]byte, error))  {}
func (s *source) ClipboardRelease(any)                        {}
func (s *source) ClipboardGet(bool) (string, error)           { return "", errors.New("read-only") }
func (s *source) IMEPreedit(string, int32, int32)             {}
func (s *source) IMECommit(string)                            {}

func (s *source) SetSink(k compositor.Sink) {
	w := (*Watch)(s)
	w.mu.Lock()
	w.sink = k
	w.busy = false
	w.gen = 0 // a new viewer is shown the whole picture
	w.curSeq, w.ptrSeq, w.sentCur = 0, 0, false
	w.pend = nil
	w.mu.Unlock()
	go w.flush()
}

func (s *source) DetachSink(k compositor.Sink) {
	w := (*Watch)(s)
	w.mu.Lock()
	if w.sink == k {
		w.sink = nil
		w.busy = false
		w.pend = nil
	}
	w.mu.Unlock()
}

func (s *source) SinkReady() {
	w := (*Watch)(s)
	w.mu.Lock()
	w.busy = false
	w.mu.Unlock()
	go w.flush()
}

// offer adds the hub's damage to what this watcher still has to be shown and
// tries to show it.
func (w *Watch) offer(dmg []compositor.Rect) {
	w.mu.Lock()
	if w.sink != nil && !w.closed {
		for _, r := range dmg {
			w.pend = addRect(w.pend, r)
		}
	}
	w.mu.Unlock()
	w.flush()
}

// flush shows the watcher the newest picture it has not seen, without
// blocking: a sink that can't take it now keeps the damage until SinkReady.
func (w *Watch) flush() {
	w.fmu.Lock()
	defer w.fmu.Unlock()
	h := w.hub

	h.mu.Lock()
	cur, curVis, curSeq := h.cur, h.curVis, h.curSeq
	px, py, ptrSeq := h.px, h.py, h.ptrSeq
	h.mu.Unlock()

	h.mirMu.RLock()
	defer h.mirMu.RUnlock()
	f, gen := h.frame, h.gen
	w.mu.Lock()
	sink := w.sink
	if sink == nil || w.closed || f == nil {
		w.mu.Unlock()
		return // nothing to show yet: the first picture has not come
	}
	resize := w.gen != gen
	if resize {
		w.gen = gen
		w.pend = []compositor.Rect{{X0: 0, Y0: 0, X1: f.W, Y1: f.H}}
	}
	cursorChanged := !w.sentCur || w.curSeq != curSeq
	pointerChanged := w.ptrSeq != ptrSeq || !w.sentCur
	w.curSeq, w.ptrSeq, w.sentCur = curSeq, ptrSeq, true
	var dmg []compositor.Rect
	if !w.busy {
		if wait := time.Until(w.notBefore); wait > 0 && len(w.pend) > 0 {
			// Over the pixel rate: what is pending goes together, later.
			if w.timer == nil {
				w.timer = time.AfterFunc(wait, w.flush)
			} else {
				w.timer.Reset(wait)
			}
		} else {
			dmg = append(dmg, w.pend...)
		}
	}
	w.mu.Unlock()

	if resize {
		sink.Resized(f.W, f.H)
	}
	if cursorChanged {
		if curVis && cur != nil {
			sink.SetCursor(cur)
		} else {
			sink.SetCursor(nil)
		}
	}
	if pointerChanged {
		w.srv.MovePointer(px, py)
	}
	if len(dmg) == 0 {
		return
	}
	if sink.Present(f, dmg) {
		w.mu.Lock()
		px := 0
		for _, r := range dmg {
			px += r.W() * r.H()
		}
		if d := time.Duration(int64(px) * int64(time.Second) / int64(h.o.PixelRate)); d > time.Millisecond {
			w.notBefore = time.Now().Add(min(d, time.Second))
		}
		// What came in meanwhile was added after the rectangles just shown.
		if n := len(dmg); len(w.pend) >= n {
			w.pend = append(w.pend[:0:0], w.pend[n:]...)
		}
		w.mu.Unlock()
		return
	}
	w.mu.Lock()
	w.busy = true
	w.mu.Unlock()
}

// ---- engine.Screen ----

// Kind implements engine.Screen.
func (w *Watch) Kind() api.ScreenKind { return w.hub.o.Kind }

// HasWindows implements engine.Screen.
func (w *Watch) HasWindows() bool { return w.hub.o.HasWindows != nil && w.hub.o.HasWindows() }

// Password implements engine.Screen: a watch has none; the session's ticket
// is what lets a viewer in.
func (w *Watch) Password() string { return "" }

// Done implements engine.Screen: closed when the client's screen ended.
func (w *Watch) Done() <-chan struct{} { return w.done }

// Reason implements engine.Screen.
func (w *Watch) Reason() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.why
}

// EndCode is the close code the end calls for (api.ScreenClose*, or 0 for the
// session's ordinary one).
func (w *Watch) EndCode() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.code
}

func (w *Watch) finish(code int, why string) {
	w.mu.Lock()
	select {
	case <-w.done:
		w.mu.Unlock()
		return
	default:
	}
	w.code, w.why = code, why
	close(w.done)
	w.mu.Unlock()
}

// Close implements engine.Screen: it ends the watch and its channels.
func (w *Watch) Close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	conns := make([]net.Conn, 0, len(w.conns))
	for c := range w.conns {
		conns = append(conns, c)
	}
	w.sink = nil
	w.pend = nil
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.hub.remove(w)
	for _, c := range conns {
		c.Close()
	}
}

// Channel implements engine.Screen: it serves one SPICE channel on rw.
func (w *Watch) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	conn, ok := rw.(net.Conn)
	if !ok {
		conn = &deadlineless{rw}
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		conn.Close()
		return ErrEnded
	}
	w.conns[conn] = struct{}{}
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.conns, conn)
		w.mu.Unlock()
		conn.Close()
	}()
	end := make(chan struct{})
	go func() {
		w.srv.ServeConn(conn)
		close(end)
	}()
	select {
	case <-end:
	case <-ctx.Done():
		conn.Close()
		<-end
	case <-w.done:
		conn.Close()
		<-end
	}
	return nil
}

// deadlineless makes a plain stream a net.Conn whose deadlines do nothing.
type deadlineless struct{ io.ReadWriteCloser }

func (deadlineless) LocalAddr() net.Addr              { return pipeAddr{} }
func (deadlineless) RemoteAddr() net.Addr             { return pipeAddr{} }
func (deadlineless) SetDeadline(time.Time) error      { return nil }
func (deadlineless) SetReadDeadline(time.Time) error  { return nil }
func (deadlineless) SetWriteDeadline(time.Time) error { return nil }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "watch" }

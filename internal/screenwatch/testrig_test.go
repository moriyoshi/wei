package screenwatch

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// spyGuest stands for the machine: a SPICE server over a source that shows a
// picture and counts every input that reaches it.
type spyGuest struct {
	w, h int

	mu    sync.Mutex
	sink  compositor.Sink
	frame *compositor.Frame
	calls map[string]int
	srv   *spiceserver.Server
}

func newSpyGuest(w, h int) *spyGuest {
	g := &spyGuest{w: w, h: h, calls: map[string]int{}}
	g.frame = &compositor.Frame{W: w, H: h, Pix: make([]uint32, w*h)}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			g.frame.Pix[y*w+x] = uint32(x&255) | uint32(y&255)<<8 | 0x40<<16
		}
	}
	g.srv = spiceserver.New((*spy)(g), spiceserver.Options{})
	return g
}

func (g *spyGuest) count(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[name]
}

// inputs is how many calls of the input kind reached the guest.
func (g *spyGuest) inputs() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]int{}
	for k, v := range g.calls {
		out[k] = v
	}
	return out
}

// draw fills a rectangle and shows it.
func (g *spyGuest) draw(r compositor.Rect, col uint32) {
	g.mu.Lock()
	for y := r.Y0; y < r.Y1; y++ {
		for x := r.X0; x < r.X1; x++ {
			g.frame.Pix[y*g.frame.W+x] = col
		}
	}
	sink := g.sink
	f := g.frame
	g.mu.Unlock()
	if sink != nil {
		sink.Present(f, []compositor.Rect{r})
	}
}

func (g *spyGuest) resize(w, h int) {
	g.mu.Lock()
	g.frame = &compositor.Frame{W: w, H: h, Pix: make([]uint32, w*h)}
	for i := range g.frame.Pix {
		g.frame.Pix[i] = 0x00336699
	}
	sink := g.sink
	f := g.frame
	g.mu.Unlock()
	if sink != nil {
		sink.Resized(w, h)
		sink.Present(f, []compositor.Rect{{X0: 0, Y0: 0, X1: w, Y1: h}})
	}
}

func (g *spyGuest) setCursor(c *compositor.Cursor) {
	g.mu.Lock()
	sink := g.sink
	g.mu.Unlock()
	if sink != nil {
		sink.SetCursor(c)
	}
}

type spy spyGuest

func (s *spy) note(n string) {
	g := (*spyGuest)(s)
	g.mu.Lock()
	g.calls[n]++
	g.mu.Unlock()
}
func (s *spy) OnClipboard(func(compositor.ClipboardEvent)) {}
func (s *spy) OnTextInput(func(compositor.TextInputState)) {}
func (s *spy) Key(uint32, bool)                            { s.note("Key") }
func (s *spy) ReleaseAllKeys()                             { s.note("ReleaseAllKeys") }
func (s *spy) SetLocks(bool, bool)                         { s.note("SetLocks") }
func (s *spy) PointerMotion(int, int)                      { s.note("PointerMotion") }
func (s *spy) PointerButton(uint32, bool)                  { s.note("PointerButton") }
func (s *spy) PointerScroll(int, int)                      { s.note("PointerScroll") }
func (s *spy) Resize(int, int)                             { s.note("Resize") }
func (s *spy) ClipboardOffer(any, func() ([]byte, error))  { s.note("ClipboardOffer") }
func (s *spy) ClipboardRelease(any)                        { s.note("ClipboardRelease") }
func (s *spy) ClipboardGet(bool) (string, error)           { s.note("ClipboardGet"); return "", nil }
func (s *spy) IMEPreedit(string, int32, int32)             { s.note("IMEPreedit") }
func (s *spy) IMECommit(string)                            { s.note("IMECommit") }
func (s *spy) SetSink(k compositor.Sink) {
	g := (*spyGuest)(s)
	g.mu.Lock()
	g.sink = k
	f := g.frame
	g.mu.Unlock()
	if k != nil {
		k.Resized(f.W, f.H)
		k.Present(f, []compositor.Rect{{X0: 0, Y0: 0, X1: f.W, Y1: f.H}})
	}
}
func (s *spy) DetachSink(k compositor.Sink) {
	g := (*spyGuest)(s)
	g.mu.Lock()
	if g.sink == k {
		g.sink = nil
	}
	g.mu.Unlock()
}
func (s *spy) SinkReady() {
	g := (*spyGuest)(s)
	g.mu.Lock()
	sink, f := g.sink, g.frame
	g.mu.Unlock()
	if sink != nil {
		sink.Present(f, []compositor.Rect{{X0: 0, Y0: 0, X1: f.W, Y1: f.H}})
	}
}

// aiViewer is the daemon's own viewer of the guest, as package mcpscreen has
// it, with the hub's feeds hooked up.
type aiViewer struct {
	*client.Client
	hub *Hub
}

func connectAI(t *testing.T, g *spyGuest, hubOpt Options) *aiViewer {
	t.Helper()
	av := &aiViewer{}
	av.hub = NewHub(feedFunc{
		size: func() (int, int) {
			if av.Client == nil {
				return 0, 0
			}
			return av.Client.Size()
		},
		copyRect: func(dst []byte, x, y, w, h int) int {
			if av.Client == nil {
				return 0
			}
			return av.Client.CopyRect(dst, x, y, w, h)
		},
	}, hubOpt)
	av.Client = client.New(client.Options{
		Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			front, back := sockPair(t)
			go g.srv.ServeConn(back)
			return front, nil
		},
		OnDamageRect: av.hub.Damage,
		OnResize:     func(int, int) { av.hub.Resized() },
		OnPointer:    av.hub.SetPointer,
		OnCursor: func(c client.CursorState) {
			if c.ShapeChanged {
				av.hub.SetCursorShape(c.RGBA, c.Width, c.Height, c.HotX, c.HotY)
			}
			av.hub.SetCursorVisible(c.Visible)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); av.Client.Close() })
	if err := av.Client.Run(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the AI viewer's first picture", func() bool { w, _ := av.Size(); return w > 0 })
	return av
}

type feedFunc struct {
	size     func() (int, int)
	copyRect func(dst []byte, x, y, w, h int) int
}

func (f feedFunc) Size() (int, int)                        { return f.size() }
func (f feedFunc) CopyRect(dst []byte, x, y, w, h int) int { return f.copyRect(dst, x, y, w, h) }

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// watcher is a viewer of a Watch, as the page's would be.
type watcher struct {
	*client.Client
	w *Watch
}

func connectWatcher(t *testing.T, h *Hub, o ...func(*client.Options)) *watcher {
	t.Helper()
	w, err := h.NewWatch()
	if err != nil {
		t.Fatal(err)
	}
	return viewWatch(t, w, o...)
}

func viewWatch(t *testing.T, w *Watch, o ...func(*client.Options)) *watcher {
	t.Helper()
	opt := client.Options{
		Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			front, back := sockPair(t)
			go w.Channel(ctx, back)
			return front, nil
		},
		TextInput: true,
		Clipboard: true,
	}
	for _, f := range o {
		f(&opt)
	}
	v := client.New(opt)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); v.Close(); w.Close() })
	if err := v.Run(ctx); err != nil {
		t.Fatal(err)
	}
	return &watcher{Client: v, w: w}
}

var _ = atomic.Int32{}

// stuckSink is a viewer's display queue that is full and never drains.
type stuckSink struct{ presented atomic.Int32 }

func (s *stuckSink) Present(*compositor.Frame, []compositor.Rect) bool {
	s.presented.Add(1)
	return false
}
func (s *stuckSink) SetCursor(*compositor.Cursor) {}
func (s *stuckSink) Resized(int, int)             {}

// sockPair is a connected pair of buffered stream connections: net.Pipe has
// no buffer, and two SPICE ends that both speak first would wait for each
// other (the daemon pumps each direction on a goroutine of its own).
func sockPair(t testing.TB) (net.Conn, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() { c, err := l.Accept(); ch <- res{c, err} }()
	a, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	return a, r.c
}

func rect(x0, y0, x1, y1 int) compositor.Rect { return compositor.Rect{X0: x0, Y0: y0, X1: x1, Y1: y1} }

func newServer(g *spyGuest, readOnly bool) *spiceserver.Server {
	return spiceserver.New((*spy)(g), spiceserver.Options{ReadOnly: readOnly})
}

package screenwatch

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

// pixel is the viewer's pixel at x, y as 0xRRGGBB.
func pixel(c *client.Client, x, y int) uint32 {
	var v uint32
	c.Frame(func(pix []byte, w, h int) {
		if w == 0 || y >= h || x >= w {
			return
		}
		p := pix[(y*w+x)*4:]
		v = uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2])
	})
	return v
}

func TestWatcherSeesTheClientsPictureAndChanges(t *testing.T) {
	g := newSpyGuest(320, 200)
	ai := connectAI(t, g, Options{Kind: api.ScreenDesktop})
	wt := connectWatcher(t, ai.hub)
	waitFor(t, 5*time.Second, "the watcher's first picture", func() bool { w, _ := wt.Size(); return w == 320 })
	// the guest's gradient: B = x, G = y, R = 0x40
	waitFor(t, 5*time.Second, "the guest's picture", func() bool { return pixel(wt.Client, 100, 50) == uint32(0x40<<16|50<<8|100) })
	g.draw(compositor.Rect{X0: 10, Y0: 10, X1: 60, Y1: 40}, 0x00ff8000)
	waitFor(t, 5*time.Second, "a change", func() bool { return pixel(wt.Client, 20, 20) == 0xff8000 })
	if got := pixel(wt.Client, 200, 150); got != 0x40<<16|150<<8|200 {
		t.Fatalf("an untouched pixel changed: %06x", got)
	}
}

func TestSizeChangesReachTheWatcher(t *testing.T) {
	g := newSpyGuest(320, 200)
	ai := connectAI(t, g, Options{})
	wt := connectWatcher(t, ai.hub)
	waitFor(t, 5*time.Second, "first", func() bool { w, _ := wt.Size(); return w == 320 })
	g.resize(640, 480)
	waitFor(t, 5*time.Second, "the new size", func() bool { w, h := wt.Size(); return w == 640 && h == 480 })
	waitFor(t, 5*time.Second, "the new picture", func() bool { return pixel(wt.Client, 600, 400) == 0x336699 })
}

func TestCursorShapeAndPointerPosition(t *testing.T) {
	g := newSpyGuest(320, 200)
	ai := connectAI(t, g, Options{})
	cur := &compositor.Cursor{W: 4, H: 4, HotX: 1, HotY: 2, Pix: make([]uint32, 16)}
	for i := range cur.Pix {
		cur.Pix[i] = 0xff00ff00
	}
	got := make(chan client.CursorState, 64)
	wt := connectWatcher(t, ai.hub, func(o *client.Options) {
		o.OnCursor = func(c client.CursorState) {
			select {
			case got <- c:
			default:
			}
		}
	})
	_ = wt
	g.setCursor(cur)
	if err := ai.MouseAbs(120, 70); err != nil {
		// the AI's inputs channel may not be linked yet
		waitFor(t, 5*time.Second, "inputs", ai.InputReady)
		ai.MouseAbs(120, 70)
	}
	var shape, moved bool
	deadline := time.After(5 * time.Second)
	for !(shape && moved) {
		select {
		case c := <-got:
			if c.ShapeChanged && c.Width == 4 && c.HotX == 1 && c.HotY == 2 {
				shape = true
			}
			if c.X == 120 && c.Y == 70 {
				moved = true
			}
		case <-deadline:
			t.Fatalf("shape %v moved %v", shape, moved)
		}
	}
	if m := wt.MouseMode(); m != 1 {
		t.Fatalf("mouse mode %d, want the server's (1)", m)
	}
}

func TestEndCarriesItsCodeAndRefusesNewWatches(t *testing.T) {
	g := newSpyGuest(64, 64)
	ai := connectAI(t, g, Options{})
	w, err := ai.hub.NewWatch()
	if err != nil {
		t.Fatal(err)
	}
	ai.hub.End(api.ScreenCloseClientFinished, "the client closed it")
	select {
	case <-w.Done():
	case <-time.After(time.Second):
		t.Fatal("the watch did not end")
	}
	if w.EndCode() != api.ScreenCloseClientFinished || w.Reason() != "the client closed it" {
		t.Fatalf("%d %q", w.EndCode(), w.Reason())
	}
	if _, err := ai.hub.NewWatch(); !errors.Is(err, ErrEnded) {
		t.Fatalf("a new watch after the end: %v", err)
	}
}

func TestWatchersAreLimited(t *testing.T) {
	g := newSpyGuest(64, 64)
	ai := connectAI(t, g, Options{MaxWatchers: 3})
	var ws []*Watch
	for i := 0; i < 3; i++ {
		w, err := ai.hub.NewWatch()
		if err != nil {
			t.Fatal(err)
		}
		ws = append(ws, w)
	}
	if _, err := ai.hub.NewWatch(); !errors.Is(err, ErrFull) {
		t.Fatalf("the fourth: %v", err)
	}
	ws[0].Close()
	if _, err := ai.hub.NewWatch(); err != nil {
		t.Fatalf("after one left: %v", err)
	}
}

func TestAWatchBeforeTheFirstPictureWaitsForIt(t *testing.T) {
	g := newSpyGuest(200, 100)
	// The hub exists before the viewer connects (the session registers first).
	var ai atomic.Pointer[aiViewer]
	hub := NewHub(feedFunc{
		size: func() (int, int) {
			if v := ai.Load(); v != nil {
				return v.Size()
			}
			return 0, 0
		},
		copyRect: func(dst []byte, x, y, w, h int) int {
			if v := ai.Load(); v != nil {
				return v.CopyRect(dst, x, y, w, h)
			}
			return 0
		},
	}, Options{})
	wt := connectWatcher(t, hub)
	time.Sleep(150 * time.Millisecond)
	if w, _ := wt.Size(); w != 0 {
		t.Fatalf("a picture before there is one: %d", w)
	}
	v := connectAI(t, g, Options{})
	ai.Store(v)
	hub.Resized() // what the session's first picture does
	waitFor(t, 5*time.Second, "the picture once there is one", func() bool { w, _ := wt.Size(); return w == 200 })
}

func TestSlowWatcherCostsNothingAndNeverBlocksOthers(t *testing.T) {
	g := newSpyGuest(1280, 720)
	ai := connectAI(t, g, Options{})
	fast := connectWatcher(t, ai.hub)
	waitFor(t, 5*time.Second, "first", func() bool { w, _ := fast.Size(); return w == 1280 })

	// A watcher that never reads: its connection is a pipe nobody drains.
	slow, err := ai.hub.NewWatch()
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	sink := &stuckSink{}
	(*source)(slow).SetSink(sink)

	t0 := time.Now()
	for i := 0; i < 300; i++ {
		g.draw(compositor.Rect{X0: (i * 7) % 1200, Y0: (i * 13) % 650, X1: (i*7)%1200 + 50, Y1: (i*13)%650 + 40}, uint32(i)*0x010203)
	}
	g.draw(compositor.Rect{X0: 0, Y0: 0, X1: 20, Y1: 20}, 0x00abcdef)
	waitFor(t, 5*time.Second, "the fast watcher to have the last picture", func() bool { return pixel(fast.Client, 5, 5) == 0xabcdef })
	if d := time.Since(t0); d > 4*time.Second {
		t.Fatalf("the fast watcher was held up by the stuck one: %s", d)
	}
	slow.mu.Lock()
	n := len(slow.pend)
	slow.mu.Unlock()
	if n > maxRects {
		t.Fatalf("the stuck watcher's damage list is %d long", n)
	}
	if sink.presented.Load() > 2 {
		t.Fatalf("a sink that refuses frames was offered %d times", sink.presented.Load())
	}
}

// A feed that announces a size beyond the limits of the viewer costs nothing:
// no picture is kept, and a watcher waits as for a first picture.
func TestAHostileSizeIsNeverAllocated(t *testing.T) {
	var big atomic.Bool
	big.Store(true)
	hub := NewHub(feedFunc{
		size: func() (int, int) {
			if big.Load() {
				return 1 << 30, 1 << 30
			}
			return 64, 64
		},
		copyRect: func(dst []byte, x, y, w, h int) int { t.Error("a rectangle was copied"); return 0 },
	}, Options{})
	wt := connectWatcher(t, hub)
	hub.Resized()
	time.Sleep(200 * time.Millisecond)
	if w, _ := wt.Size(); w != 0 {
		t.Fatalf("a picture of %d", w)
	}
	hub.mirMu.RLock()
	f := hub.frame
	hub.mirMu.RUnlock()
	if f != nil && len(f.Pix) > 0 {
		t.Fatalf("a picture of %d pixels was kept", len(f.Pix))
	}
}

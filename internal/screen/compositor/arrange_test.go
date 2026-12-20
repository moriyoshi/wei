package compositor

import (
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func ip(v int) *int { return &v }

// arrangeWindow opens a window of w by h (content) that follows configures
// when follow is set, and returns it with its id.
func arrangeWindow(t *testing.T, c *Compositor, path string, decorate, follow bool, w, h int) (*wltest.Client, *wltest.Window, uint32) {
	t.Helper()
	cl, err := wltest.Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	cl.Decorate = decorate
	win, err := cl.OpenWindow("T", "t.app", w, h, 0x336699)
	if err != nil {
		t.Fatal(err)
	}
	if follow {
		win.Follow(nil)
	}
	ws := c.Windows()
	return cl, win, ws[len(ws)-1].ID
}

func winInfo(t *testing.T, c *Compositor, id uint32) WindowInfo {
	t.Helper()
	for _, w := range c.Windows() {
		if w.ID == id {
			return w
		}
	}
	t.Fatalf("window %d is gone", id)
	return WindowInfo{}
}

func TestArrangeResizeCSD(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	cl, win, id := arrangeWindow(t, c, path, false, true, 300, 200)
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(420), Height: ip(260)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pending || res.Window.Rect.Dx() != 420 || res.Window.Rect.Dy() != 260 {
		t.Fatalf("%+v", res)
	}
	if w, h := win.Size(); w != 420 || h != 260 {
		t.Fatalf("the client drew %dx%d", w, h)
	}
	// only the width: the height stays
	res, err = c.Arrange(ArrangeRequest{ID: id, Width: ip(500)})
	if err != nil || res.Window.Rect.Dx() != 500 || res.Window.Rect.Dy() != 260 || res.Pending {
		t.Fatalf("%+v %v", res, err)
	}
	if e := cl.Err(); len(e) > 0 {
		t.Fatal(e)
	}
}

// The size is that of the frame we draw, title bar included.
func TestArrangeResizeServerDecorated(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, true, true, 300, 200)
	before := winInfo(t, c, id)
	if !before.ServerDecorated {
		t.Fatal("the window should be decorated by us")
	}
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500), Height: ip(400)})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Window.Rect
	if res.Pending || r.Dx() != 500 || r.Dy() != 400 {
		t.Fatalf("rect %v pending %v", r, res.Pending)
	}
	if w, h := win.Size(); w != 500-2*borderW || h != 400-titleH-2*borderW {
		t.Fatalf("the client drew %dx%d", w, h)
	}
	// the top left corner did not move
	if r.Min != before.Rect.Min {
		t.Fatalf("moved from %v to %v", before.Rect.Min, r.Min)
	}
}

// A terminal snaps to whole cells: the answer is the real size.
func TestArrangeClientSnaps(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, true, false, 300, 200)
	win.Follow(func(w, h int) (int, int) { return w / 9 * 9, h / 17 * 17 })
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(600), Height: ip(400)})
	if err != nil {
		t.Fatal(err)
	}
	cw, ch := (600-2*borderW)/9*9, (400-titleH-2*borderW)/17*17
	if res.Pending || res.Window.Rect.Dx() != cw+2*borderW || res.Window.Rect.Dy() != ch+titleH+2*borderW {
		t.Fatalf("rect %v, want content %dx%d", res.Window.Rect, cw, ch)
	}
	// the same request again does not need an answer, and returns the same
	res2, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(600), Height: ip(400)})
	if err != nil || res2.Pending || res2.Window.Rect != res.Window.Rect {
		t.Fatalf("%+v %v", res2, err)
	}
}

// A client that never answers the configure: Arrange returns after the wait,
// with what is true, and says so.
func TestArrangeClientSilent(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, false, false, 300, 200)
	before := winInfo(t, c, id)
	start := time.Now()
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500), Height: ip(400), Wait: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Fatalf("returned after %v", d)
	}
	if !res.Pending || res.Window.Rect != before.Rect {
		t.Fatalf("%+v, before %v", res, before.Rect)
	}
	if w, h, _, _ := win.Configure(); w != 500 || h != 400 {
		t.Fatalf("the client was asked for %dx%d", w, h)
	}
	// the client answers late: the window then has the new size
	win.Follow(nil)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && winInfo(t, c, id).Rect.Dx() != 500 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := winInfo(t, c, id).Rect; got.Dx() != 300 && got.Dx() != 500 {
		t.Fatalf("%v", got)
	}
}

func TestArrangeHonoursMinMax(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, false, true, 300, 200)
	if err := win.SetMinMax(250, 180, 600, 450); err != nil {
		t.Fatal(err)
	}
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(100), Height: ip(100)})
	if err != nil || res.Pending || res.Window.Rect.Dx() != 250 || res.Window.Rect.Dy() != 180 {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, Width: ip(3000), Height: ip(3000)})
	if err != nil || res.Pending || res.Window.Rect.Dx() != 600 || res.Window.Rect.Dy() != 450 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestArrangeRefusals(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, true, true, 300, 200)

	if _, err := c.Arrange(ArrangeRequest{ID: id + 100, Width: ip(400)}); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(400), Maximize: true}); !errors.Is(err, ErrBadArrange) {
		t.Fatalf("resize with maximize: %v", err)
	}
	if _, err := c.Arrange(ArrangeRequest{ID: id, X: ip(4), Maximize: true}); !errors.Is(err, ErrBadArrange) {
		t.Fatalf("move with maximize: %v", err)
	}
	if _, err := c.Arrange(ArrangeRequest{ID: id, Maximize: true, Restore: true}); !errors.Is(err, ErrBadArrange) {
		t.Fatalf("maximize with restore: %v", err)
	}
	if _, err := c.Arrange(ArrangeRequest{ID: id}); !errors.Is(err, ErrBadArrange) {
		t.Fatalf("nothing: %v", err)
	}
	if _, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(0)}); !errors.Is(err, ErrBadArrange) {
		t.Fatalf("width 0: %v", err)
	}

	// a fixed size, as a dialog has it
	if err := win.SetMinMax(300, 200, 300, 200); err != nil {
		t.Fatal(err)
	}
	for _, r := range []ArrangeRequest{{ID: id, Width: ip(400)}, {ID: id, Height: ip(400)}, {ID: id, Maximize: true}} {
		if _, err := c.Arrange(r); !errors.Is(err, ErrFixedSize) {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	// moving it is fine
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(100), Y: ip(120)})
	if err != nil || res.Window.Rect.Min.X != 100 || res.Window.Rect.Min.Y != 120 {
		t.Fatalf("%+v %v", res, err)
	}
	// a window that is gone
	win.Follow(nil)
}

func TestArrangeMaximizeRestore(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, true, true, 300, 200)
	orig := winInfo(t, c, id).Rect

	res, err := c.Arrange(ArrangeRequest{ID: id, Maximize: true})
	if err != nil || res.Pending || !res.Window.Maximized {
		t.Fatalf("%+v %v", res, err)
	}
	if r := res.Window.Rect; r.Dx() != 800 || r.Dy() != 600 {
		t.Fatalf("maximized rect %v", r)
	}
	if w, h := win.Size(); w != 800-2*borderW || h != 600-titleH-2*borderW {
		t.Fatalf("the client drew %dx%d", w, h)
	}
	// maximizing again changes nothing
	if res, err = c.Arrange(ArrangeRequest{ID: id, Maximize: true}); err != nil || res.Pending || !res.Window.Maximized {
		t.Fatalf("%+v %v", res, err)
	}

	res, err = c.Arrange(ArrangeRequest{ID: id, Restore: true})
	if err != nil || res.Pending || res.Window.Maximized || res.Window.Rect != orig {
		t.Fatalf("%+v %v, want %v", res, err, orig)
	}

	// resizing a maximized window restores it first, then resizes
	if _, err = c.Arrange(ArrangeRequest{ID: id, Maximize: true}); err != nil {
		t.Fatal(err)
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, Width: ip(400), Height: ip(300)})
	if err != nil || res.Pending || res.Window.Maximized || res.Window.Rect.Dx() != 400 || res.Window.Rect.Dy() != 300 {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Window.Rect.Min != orig.Min {
		t.Fatalf("restored to %v, was at %v", res.Window.Rect.Min, orig.Min)
	}
	// moving a maximized window restores it too
	if _, err = c.Arrange(ArrangeRequest{ID: id, Maximize: true}); err != nil {
		t.Fatal(err)
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, X: ip(60), Y: ip(70)})
	if err != nil || res.Window.Maximized || res.Window.Rect.Min.X != 60 || res.Window.Rect.Min.Y != 70 ||
		res.Window.Rect.Dx() != 400 || res.Window.Rect.Dy() != 300 {
		t.Fatalf("%+v %v", res, err)
	}
	// restoring a window that is not maximized is not an error
	if res, err = c.Arrange(ArrangeRequest{ID: id, Restore: true}); err != nil || res.Pending {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestArrangeFullscreen(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, true, true, 300, 200)
	orig := winInfo(t, c, id).Rect
	c.Do(func() { c.findWindow(id).setFullscreen(true) })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && winInfo(t, c, id).Rect.Dx() != 800 {
		time.Sleep(10 * time.Millisecond)
	}
	if r := winInfo(t, c, id).Rect; r.Dx() != 800 || r.Dy() != 600 {
		t.Fatalf("fullscreen %v", r)
	}
	res, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(360), Height: ip(240)})
	if err != nil || res.Pending || res.Window.Fullscreen || res.Window.Rect.Dx() != 360 || res.Window.Rect.Dy() != 240 {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Window.Rect.Min != orig.Min {
		t.Fatalf("at %v, was %v", res.Window.Rect.Min, orig.Min)
	}
	if _, _, _, full := win.Configure(); full {
		t.Fatal("the client was still told fullscreen")
	}
	// fullscreen, then maximize: the window comes out of fullscreen
	c.Do(func() { c.findWindow(id).setFullscreen(true) })
	res, err = c.Arrange(ArrangeRequest{ID: id, Maximize: true})
	if err != nil || res.Window.Fullscreen || !res.Window.Maximized {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, Restore: true})
	if err != nil || res.Window.Maximized || res.Window.Rect.Dx() != 360 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestArrangeKeepsTitleReachable(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	for _, decorate := range []bool{true, false} {
		_, _, id := arrangeWindow(t, c, path, decorate, true, 300, 200)
		res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(-5000), Y: ip(-300)})
		if err != nil {
			t.Fatal(err)
		}
		r := res.Window.Rect
		if r.Min.Y != 0 || r.Max.X < reach {
			t.Fatalf("decorate=%v: %v", decorate, r)
		}
		res, err = c.Arrange(ArrangeRequest{ID: id, X: ip(9000), Y: ip(9000)})
		if err != nil {
			t.Fatal(err)
		}
		r = res.Window.Rect
		if r.Min.X != 800-reach || r.Min.Y != 600-titleH {
			t.Fatalf("decorate=%v: %v", decorate, r)
		}
		// a size that puts the window out of reach: the position is moved in
		res, err = c.Arrange(ArrangeRequest{ID: id, X: ip(-100), Width: ip(150)})
		if err != nil || res.Window.Rect.Max.X < reach {
			t.Fatalf("%+v %v", res, err)
		}
	}
}

// Position only: nothing is asked of the client.
func TestArrangeMoveOnly(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, false, true, 300, 200)
	n := win.Answers()
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(20), Y: ip(30)})
	if err != nil || res.Pending || res.Window.Rect.Min.X != 20 || res.Window.Rect.Min.Y != 30 ||
		res.Window.Rect.Dx() != 300 || res.Window.Rect.Dy() != 200 {
		t.Fatalf("%+v %v", res, err)
	}
	if win.Answers() != n {
		t.Fatal("a move sent a configure")
	}
	res, err = c.Arrange(ArrangeRequest{ID: id, Y: ip(50)})
	if err != nil || res.Window.Rect.Min.X != 20 || res.Window.Rect.Min.Y != 50 {
		t.Fatalf("%+v %v", res, err)
	}
}

// A person who is dragging the window wins.
func TestArrangePersonDragging(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, _, id := arrangeWindow(t, c, path, true, true, 300, 200)
	_, _, other := arrangeWindow(t, c, path, true, true, 300, 200)
	for name, start := range map[string]func(w *Window){
		"move":   func(w *Window) { c.seat.startMove(w) },
		"resize": func(w *Window) { c.seat.startResize(w, 8) },
	} {
		c.Do(func() { start(c.findWindow(id)) })
		before := winInfo(t, c, id)
		_, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500)})
		if !errors.Is(err, ErrUserBusy) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := c.Arrange(ArrangeRequest{ID: id, X: ip(5)}); !errors.Is(err, ErrUserBusy) {
			t.Fatalf("%s move: %v", name, err)
		}
		if _, err := c.Arrange(ArrangeRequest{ID: id, Maximize: true}); !errors.Is(err, ErrUserBusy) {
			t.Fatalf("%s maximize: %v", name, err)
		}
		if after := winInfo(t, c, id); after.Rect != before.Rect {
			t.Fatalf("%s: the window changed", name)
		}
		// another window is not affected
		if _, err := c.Arrange(ArrangeRequest{ID: other, Width: ip(500)}); err != nil {
			t.Fatalf("%s: other window: %v", name, err)
		}
		c.Do(func() {
			g := c.seat.grab
			c.seat.grab = grabState{}
			c.seat.endGrabState(g.win)
		})
		if _, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500)}); err != nil {
			t.Fatalf("%s after the drag: %v", name, err)
		}
	}
}

func TestArrangeWindowClosedWhileWaiting(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	cl, _, id := arrangeWindow(t, c, path, false, false, 300, 200)
	go func() {
		time.Sleep(100 * time.Millisecond)
		cl.Close()
	}()
	_, err := c.Arrange(ArrangeRequest{ID: id, Width: ip(500), Wait: 10 * time.Second})
	if !errors.Is(err, ErrNoWindow) {
		t.Fatalf("%v", err)
	}
}

// The client may draw smaller than asked; the window is then moved in, so that
// it is not out of reach with its real size.
func TestArrangeReachWithTheRealSize(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	_, win, id := arrangeWindow(t, c, path, false, false, 300, 200)
	win.Follow(func(w, h int) (int, int) { return 64, h })
	res, err := c.Arrange(ArrangeRequest{ID: id, X: ip(-150), Width: ip(200)})
	if err != nil || res.Pending {
		t.Fatalf("%+v %v", res, err)
	}
	if r := res.Window.Rect; r.Dx() != 64 || r.Max.X < reach {
		t.Fatalf("%v", r)
	}
}

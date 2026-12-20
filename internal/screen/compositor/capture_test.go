package compositor

import (
	"encoding/binary"
	"errors"
	"image"
	"os"
	"testing"
	"time"
)

const (
	colRed   = 0x00ff0000
	colBlue  = 0x000000ff
	colGreen = 0x0000ff00
	colWhite = 0x00ffffff
)

// paint fills a window's pool with one colour and commits it again.
func paint(t *testing.T, tc *testClient, f *os.File, base uint32, w, h int, col uint32) {
	b := make([]byte, w*h*4)
	for i := 0; i < w*h; i++ {
		binary.LittleEndian.PutUint32(b[i*4:], 0xff000000|col)
	}
	if _, err := f.WriteAt(b, 0); err != nil {
		t.Fatal(err)
	}
	var m wire
	m.msg(base, 1, uint32(base+4), 0, 0) // attach
	m.msg(base, 2, 0, 0, w, h)           // damage
	m.msg(base, 6)                       // commit
	tc.write(m.b)
	tc.roundtrip()
}

// openPopup maps a w*h popup of the window whose xdg_surface is parentXS, with
// its top left at (x, y) from the parent's geometry origin. ids base..base+5.
func openPopup(t *testing.T, tc *testClient, base, parentXS uint32, x, y, w, h int, col uint32) *os.File {
	surf, xs, pop, pos, pool, buf := base, base+1, base+2, base+3, base+4, base+5
	var m wire
	m.msg(idWm, 1, pos)              // create_positioner
	m.msg(pos, 1, w, h)              // set_size
	m.msg(pos, 2, x, y, 1, 1)        // set_anchor_rect
	m.msg(pos, 3, uint32(5))         // set_anchor: top left
	m.msg(pos, 4, uint32(8))         // set_gravity: bottom right
	m.msg(idComp, 0, surf)           // create_surface
	m.msg(idWm, 2, xs, surf)         // get_xdg_surface
	m.msg(xs, 2, pop, parentXS, pos) // get_popup
	m.msg(surf, 6)                   // commit: initial
	tc.write(m.b)
	tc.roundtrip()
	var serial uint32
	for _, e := range tc.evs {
		if e.obj == xs && e.op == 0 {
			serial = binary.LittleEndian.Uint32(e.body)
		}
	}
	if serial == 0 {
		t.Fatalf("the popup got no configure; errors %v", tc.errs)
	}
	f := memfd(t, w*h*4)
	var m2 wire
	m2.msg(idShm, 0, pool)
	m2.b = binary.LittleEndian.AppendUint32(m2.b, uint32(w*h*4))
	patchSize(&m2)
	tc.write(m2.b, int(f.Fd()))
	var m3 wire
	m3.msg(xs, 4, serial)
	m3.msg(pool, 0, buf, 0, w, h, w*4, 1)
	tc.write(m3.b)
	paintBuf(t, tc, f, surf, buf, w, h, col)
	return f
}

func paintBuf(t *testing.T, tc *testClient, f *os.File, surf, buf uint32, w, h int, col uint32) {
	b := make([]byte, w*h*4)
	for i := 0; i < w*h; i++ {
		binary.LittleEndian.PutUint32(b[i*4:], 0xff000000|col)
	}
	if _, err := f.WriteAt(b, 0); err != nil {
		t.Fatal(err)
	}
	var m wire
	m.msg(surf, 1, buf, 0, 0)
	m.msg(surf, 2, 0, 0, w, h)
	m.msg(surf, 6)
	tc.write(m.b)
	tc.roundtrip()
}

func count(p *Picture, col uint32) int {
	n := 0
	for _, px := range p.Pix {
		if px == col {
			n++
		}
	}
	return n
}

func at(p *Picture, x, y int) uint32 {
	return p.Pix[(y-p.Rect.Min.Y)*p.Rect.Dx()+(x-p.Rect.Min.X)]
}

// A window is captured by itself: covered by another window or not, the other
// windows are not in the picture, but its own popups are, even where they stick
// out of it.
func TestCaptureWindowAloneWithOwnPopups(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	ta := dialClient(t, path)
	defer ta.close()
	tb := dialClient(t, path)
	defer tb.close()
	var m wire
	c.setupWire(&m)
	ta.write(m.b)
	tb.write(m.b)
	fa := openMapped(t, ta, c, idFirst, 200, 150)
	fb := openMapped(t, tb, c, idFirst, 200, 150)
	paint(t, ta, fa, idFirst, 200, 150, colRed)
	paint(t, tb, fb, idFirst, 200, 150, colBlue)
	fp := openPopup(t, ta, idFirst+10, idFirst+1, 150, 100, 120, 100, colGreen)
	_ = fp

	var ids []uint32
	var ra, rb Rect
	c.Do(func() {
		for _, w := range c.windows {
			ids = append(ids, w.id)
		}
		// B exactly over A, and on top
		c.windows[0].x, c.windows[0].y = 100, 80
		c.windows[1].x, c.windows[1].y = 100, 80
		ra, rb = c.windows[0].contentRect(), c.windows[1].contentRect()
		c.dmg.Add(Rect{0, 0, c.w, c.h})
		c.scheduleFrame()
	})
	if len(ids) != 2 || ids[0] == ids[1] || ids[0] == 0 {
		t.Fatalf("window ids %v", ids)
	}
	if ra != rb {
		t.Fatalf("windows not stacked: %v %v", ra, rb)
	}
	if len(ta.errs)+len(tb.errs) > 0 {
		t.Fatalf("protocol errors %v %v", ta.errs, tb.errs)
	}

	// the whole desktop shows B over A, and A's popup over both
	scr, err := c.CaptureScreen(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := at(scr, ra.X0+10, ra.Y0+10); got != colBlue {
		t.Fatalf("desktop at the windows: %#x", got)
	}
	if got := at(scr, ra.X0+160, ra.Y0+110); got != colGreen {
		t.Fatalf("desktop at the popup: %#x", got)
	}

	// A is covered but its picture shows A, and its popup
	pa, err := c.CaptureWindow(ids[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	want := image.Rect(ra.X0, ra.Y0, ra.X0+270, ra.Y0+200)
	if pa.Rect != want {
		t.Fatalf("A: picture at %v, want %v", pa.Rect, want)
	}
	if n := count(pa, colBlue); n != 0 {
		t.Fatalf("A: %d pixels of the window on top", n)
	}
	if got := at(pa, ra.X0+10, ra.Y0+10); got != colRed {
		t.Fatalf("A: %#x", got)
	}
	if got := at(pa, ra.X0+160, ra.Y0+110); got != colGreen {
		t.Fatalf("A popup: %#x", got)
	}
	if got := at(pa, ra.X0+260, ra.Y0+10); got != bgColor {
		t.Fatalf("A: outside the window and the popup: %#x", got)
	}
	if n := count(pa, colRed); n != 200*150-(200-150)*(150-100) {
		t.Fatalf("A: %d red pixels, want %d (the popup covers the corner)", n, 200*150-(200-150)*(150-100))
	}

	// B's picture has no part of A or of A's popup
	pb, err := c.CaptureWindow(ids[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	if pb.Rect != image.Rect(rb.X0, rb.Y0, rb.X1, rb.Y1) {
		t.Fatalf("B: picture at %v", pb.Rect)
	}
	if count(pb, colBlue) != 200*150 || len(pb.Pix) != 200*150 {
		t.Fatalf("B: %d blue of %d", count(pb, colBlue), len(pb.Pix))
	}

	// a region of A, in the picture's own coordinates: the popup's corner
	reg := image.Rect(145, 95, 165, 115)
	pr, err := c.CaptureWindow(ids[0], &reg)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Rect != reg.Add(image.Pt(ra.X0, ra.Y0)) || len(pr.Pix) != 400 {
		t.Fatalf("region: %v %d", pr.Rect, len(pr.Pix))
	}
	if at(pr, ra.X0+146, ra.Y0+96) != colRed || at(pr, ra.X0+155, ra.Y0+105) != colGreen {
		t.Fatal("region has the wrong pixels")
	}
	for _, bad := range []image.Rectangle{image.Rect(-1, 0, 10, 10), image.Rect(0, 0, 271, 10), image.Rect(5, 5, 5, 9), image.Rect(0, 0, 10, 201)} {
		if _, err := c.CaptureWindow(ids[0], &bad); err == nil {
			t.Fatalf("region %v was accepted", bad)
		}
	}

	// a region of the desktop
	sr := image.Rect(ra.X0+195, ra.Y0+145, ra.X0+205, ra.Y0+155)
	ps, err := c.CaptureScreen(&sr)
	if err != nil || len(ps.Pix) != 100 {
		t.Fatalf("%v", err)
	}
	for _, bad := range []image.Rectangle{image.Rect(-1, 0, 10, 10), image.Rect(0, 0, 801, 10), image.Rect(3, 3, 3, 3)} {
		if _, err := c.CaptureScreen(&bad); err == nil {
			t.Fatalf("desktop region %v was accepted", bad)
		}
	}

	// ids are not reused; a window that is gone is an error, not another window
	if _, err := c.CaptureWindow(ids[1]+100, nil); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("unknown id: %v", err)
	}
	tb.close()
	settle1 := func() int { _, _, w, _ := c.Counts(); return w }
	// the close travels over the socket: wait for the compositor to see it, not for a number of turns
	for end := time.Now().Add(3 * time.Second); settle1() != 1 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		c.Do(func() {})
	}
	if _, err := c.CaptureWindow(ids[1], nil); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("closed window: %v", err)
	}
	if _, err := c.CaptureWindow(ids[0], nil); err != nil {
		t.Fatal(err)
	}

	// the compositor's own picture was not touched by the captures
	after, _ := c.CaptureScreen(nil)
	if after.Rect.Dx() != 800 {
		t.Fatal("the desktop changed size")
	}
}

// A window with a frame we draw is captured with the frame.
func TestCaptureWindowWithFrame(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	ta := dialClient(t, path)
	defer ta.close()
	var m wire
	c.setupWire(&m)
	ta.write(m.b)
	fa := openMapped(t, ta, c, idFirst, 200, 150)
	paint(t, ta, fa, idFirst, 200, 150, colRed)
	var id uint32
	var cr Rect
	c.Do(func() {
		w := c.windows[0]
		w.deco = true
		id, cr = w.id, w.contentRect()
		w.frameChanged()
	})
	p, err := c.CaptureWindow(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rect.Dx() != 200+2*borderW || p.Rect.Dy() != 150+titleH+2*borderW {
		t.Fatalf("framed picture is %v", p.Rect)
	}
	if at(p, cr.X0+5, cr.Y0+5) != colRed || at(p, cr.X0+5, cr.Y0-5) == colRed {
		t.Fatal("the frame is not around the contents")
	}
}

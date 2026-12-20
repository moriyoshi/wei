package spiceserver_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

// lrig is a desktop (compositor, SPICE server) with a program that has windows on it.
type lrig struct {
	t    *testing.T
	comp *compositor.Compositor
	srv  *spiceserver.Server
	dial func() (net.Conn, error)
	cli  *wltest.Client
	clk  *vclock // nil: the wall clock
	stop func()
}

func newLRig(t *testing.T, w, h int, opt spiceserver.Options) *lrig {
	dir, err := os.MkdirTemp("", "lossy")
	if err != nil {
		t.Fatal(err)
	}
	comp := compositor.New(compositor.Config{Width: w, Height: h}, nil)
	srv := spiceserver.New(comp, opt)
	sock := filepath.Join(dir, "spice")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { comp.Run(ctx); close(done) }()
	go srv.Serve(ctx, l)
	wsock := filepath.Join(dir, "wayland-0")
	if err := comp.Listen(wsock); err != nil {
		t.Fatal(err)
	}
	cli, err := wltest.Dial(wsock)
	if err != nil {
		t.Fatal(err)
	}
	r := &lrig{t: t, comp: comp, srv: srv, dial: func() (net.Conn, error) { return net.Dial("unix", sock) }, cli: cli}
	r.stop = func() { cli.Close(); cancel(); l.Close(); <-done; os.RemoveAll(dir) }
	t.Cleanup(r.stop)
	return r
}

func (r *lrig) window(title string, w, h int) *wltest.Window {
	win, err := r.cli.OpenWindow(title, "lossytest", w, h, 0x202020)
	if err != nil {
		r.t.Fatal(err)
	}
	win.Follow(nil)
	return win
}

// moveTo puts the window titled title with its top left at x, y.
func (r *lrig) moveTo(title string, x, y int) {
	for _, wi := range r.comp.Windows() {
		if wi.Title == title {
			if _, err := r.comp.Arrange(compositor.ArrangeRequest{ID: wi.ID, X: &x, Y: &y}); err != nil {
				r.t.Fatal(err)
			}
			return
		}
	}
	r.t.Fatalf("no window %q", title)
}

func (r *lrig) rectOf(title string) compositor.Rect {
	for _, wi := range r.comp.Windows() {
		if wi.Title == title {
			return compositor.Rect{X0: wi.X, Y0: wi.Y, X1: wi.X + wi.W, Y1: wi.Y + wi.H}
		}
	}
	r.t.Fatalf("no window %q", title)
	return compositor.Rect{}
}

// photoPixels is the perfdesk animation: content that does not compress, at step n.
func photoPixels(px []byte, w, h, n int) {
	t := n * 3
	for y := 0; y < h; y++ {
		row := px[y*w*4:]
		for x := 0; x < w; x++ {
			v := uint32(x*7+y*13+t*5) * 2654435761
			row[x*4+0] = byte(x + t + int(v>>29))
			row[x*4+1] = byte(y*2 - t + int(v>>30))
			row[x*4+2] = byte((x+y)/2 + t*2)
			row[x*4+3] = 0xff
		}
	}
}

// textPixels is text-like content (two colours and an edge grey) scrolled by n lines.
func textPixels(px []byte, w, h, n int) {
	for y := 0; y < h; y++ {
		line := y/10 + n
		for x := 0; x < w; x++ {
			c := [3]byte{0x18, 0x10, 0x10}
			hh := uint32(line*7919+x/6*104729) * 2654435761
			if y%10 >= 2 && y%10 < 8 && x%6 < 4 && hh>>28 < 11 {
				c = [3]byte{0xd0, 0xd0, 0xd0}
				if x%6 == 0 {
					c = [3]byte{0x78, 0x70, 0x70}
				}
			}
			o := (y*w + x) * 4
			px[o], px[o+1], px[o+2], px[o+3] = c[0], c[1], c[2], 0xff
		}
	}
}

// playRows paints the window at hz, telling the compositor only a band of 20 rows moving down changed, as a terminal does.
func playRows(ctx context.Context, win *wltest.Window, w, h, hz int) *sync.WaitGroup {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		px := make([]byte, w*h*4)
		tk := time.NewTicker(time.Second / time.Duration(hz))
		defer tk.Stop()
		for n := 0; ; n++ {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
			textPixels(px, w, h, n/10)
			y0 := n * 20 % (h - 20)
			if win.PaintPixelsDamage(px, y0, y0+20) != nil {
				return
			}
		}
	}()
	return &wg
}

// play paints the window at hz until the context ends.
func play(ctx context.Context, win *wltest.Window, w, h, hz int, f func(px []byte, w, h, n int)) *sync.WaitGroup {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		px := make([]byte, w*h*4)
		tk := time.NewTicker(time.Second / time.Duration(hz))
		defer tk.Stop()
		for n := 0; ; n++ {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
			f(px, w, h, n)
			if win.PaintPixels(px) != nil {
				return
			}
		}
	}()
	return &wg
}

// sameAsDesktop waits until the viewer's picture equals the desktop's, and says what differs if it does not. With a
// virtual clock (useClock) every poll moves it on by 50 ms, which is what lets the refinement come due.
func (r *lrig) sameAsDesktop(c *probe.Client, within time.Duration) error {
	var last string
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		pic, err := r.comp.CaptureScreen(nil)
		if err != nil {
			return err
		}
		img := c.Image()
		bad, first := 0, -1
		for i, p := range pic.Pix {
			if img.Pix[i*4] != byte(p>>16) || img.Pix[i*4+1] != byte(p>>8) || img.Pix[i*4+2] != byte(p) {
				if first < 0 {
					first = i
				}
				bad++
			}
		}
		if bad == 0 {
			return nil
		}
		last = fmt.Sprintf("%d pixels differ, the first at %d,%d", bad, first%pic.ScreenW, first/pic.ScreenW)
		if r.clk != nil {
			r.clk.advance(50 * time.Millisecond)
		}
	}
	return fmt.Errorf("%s", last)
}

// vclock is a test's clock for the lossy picture. It stands still until the test moves it, so that what the server
// sees as "30 frames a second" is the test's frame rate and not what a loaded machine managed.
type vclock struct{ ns atomic.Int64 }

func (v *vclock) now() int64 { return v.ns.Load() }

func (v *vclock) advance(d time.Duration) { v.ns.Add(int64(d)) }

// useClock gives the server a virtual clock. Call it before a viewer connects.
func (r *lrig) useClock() *vclock {
	r.clk = &vclock{}
	r.clk.ns.Store(int64(time.Second)) // 0 means "never" to the classifier
	r.srv.TestSetLossyClock(r.clk.now)
	return r.clk
}

// settleLimit is how long a step of a test may take in real time. It is only a bound for a hang: what a step waits
// for happens in a few milliseconds on an idle machine and in a few seconds on a loaded one.
const settleLimit = 2 * time.Minute

// step moves the virtual clock on by dt, lets paint draw the next frame of the video, and returns when the server has
// started to send a frame (so that it is done with the one before). A painted frame is a presented frame, whatever the
// machine does meanwhile, unless paint draws in more than one window and a frame falls between two of them.
func (r *lrig) step(n int, dt time.Duration, paint func()) {
	r.t.Helper()
	before := r.srv.Stats().Frames
	r.clk.advance(dt)
	paint()
	for end := time.Now().Add(settleLimit); r.srv.Stats().Frames == before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("frame %d was not sent", n)
		}
	}
}

// stepPaint is step for a video of one window.
func (r *lrig) stepPaint(win *wltest.Window, px []byte, w, h, n int, dt time.Duration, f func(px []byte, w, h, n int)) {
	r.t.Helper()
	r.step(n, dt, func() {
		f(px, w, h, n)
		if err := win.PaintPixels(px); err != nil {
			r.t.Fatal(err)
		}
	})
}

type drawLog struct {
	mu   sync.Mutex
	jpeg []spice.Rect
	all  int
}

func (d *drawLog) on(dc spice.DrawCopy) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.all++
	if dc.Image != nil && dc.Image.Type == spice.ImageJPEG {
		d.jpeg = append(d.jpeg, dc.Base.Box)
	}
}

// boxes is a copy of the boxes of the JPEG draws so far.
func (d *drawLog) boxes() []spice.Rect {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]spice.Rect(nil), d.jpeg...)
}

// quiet waits until f has said the same thing five times in a row, 20 ms apart.
func quiet(f func() int64) {
	for last, n := int64(-1), 0; n < 5; time.Sleep(20 * time.Millisecond) {
		if v := f(); v == last {
			n++
		} else {
			last, n = v, 0
		}
	}
}

// playback plays the animation for frames frames of 1/hz s each on the server's virtual clock and returns the display
// bytes of the second half, per second of that clock. It counts frames, not wall time: how long the machine took does
// not change what the server sees.
func playback(t *testing.T, mode uint8, lossy bool, frames, hz int) (bps float64, c *probe.Client, log *drawLog, r *lrig) {
	r = newLRig(t, 800, 600, spiceserver.Options{})
	r.useClock()
	win := r.window("video", 640, 390)
	log = &drawLog{}
	c = &probe.Client{Dial: r.dial, Lossy: lossy, Picture: mode, OnDraw: log.on}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	// what the window and the viewer's start sent is behind us before the first painted frame is counted
	quiet(func() int64 { return r.srv.Stats().Frames })
	dt := time.Second / time.Duration(hz)
	px := make([]byte, 640*390*4)
	var b0 int64
	for n := 0; n < frames; n++ {
		if n == frames/2 {
			quiet(func() int64 { return r.srv.Stats().DisplayBytes }) // the writer is done with the frame before
			b0 = r.srv.Stats().DisplayBytes
		}
		r.stepPaint(win, px, 640, 390, n, dt, photoPixels)
	}
	quiet(func() int64 { return r.srv.Stats().DisplayBytes })
	b1 := r.srv.Stats().DisplayBytes
	return float64(b1-b0) / (time.Duration(frames-frames/2) * dt).Seconds(), c, log, r
}

func TestLossyVideoCostsFarFewerBytesAndEndsExact(t *testing.T) {
	// 3 s of a 30 Hz video on the server's clock; the second half is steady state
	sharp, _, slog, _ := playback(t, spice.PictureSharp, true, 90, 30)
	bal, c, blog, r := playback(t, spice.PictureBalanced, true, 90, 30)
	t.Logf("steady state: sharp %.2f MB/s, balanced %.2f MB/s (%.1fx less)", sharp/1e6, bal/1e6, sharp/bal)
	if len(slog.boxes()) != 0 {
		t.Fatalf("sharp sent %d JPEG draws", len(slog.boxes()))
	}
	if len(blog.boxes()) == 0 || c.JPEGImages.Load() == 0 {
		t.Fatalf("balanced sent no JPEG")
	}
	if bal > 1.5e6 {
		t.Errorf("balanced costs %.2f MB/s, want under 1.5", bal/1e6)
	}
	if bal*10 > sharp {
		t.Errorf("balanced %.2f MB/s is not 10x under sharp %.2f MB/s", bal/1e6, sharp/1e6)
	}
	w, h := c.Size()
	for _, b := range blog.boxes() {
		if b.Left%16 != 0 || b.Top%16 != 0 || (b.Right%16 != 0 && int(b.Right) != w) || (b.Bottom%16 != 0 && int(b.Bottom) != h) {
			t.Fatalf("JPEG box %+v is not on the 16 pixel grid", b)
		}
	}
	// Once the video stops the picture becomes exact. The server's clock moves on while we wait: the refinement is due
	// 250 ms after the last frame and sends 4 MB a second, which on that clock is 0.5 s or so, however loaded the
	// machine is. The limit is real time, for a hang.
	if err := r.sameAsDesktop(c, settleLimit); err != nil {
		t.Fatalf("the picture did not become exact after the video stopped: %v", err)
	}
	if c.RefineImages.Load() == 0 {
		t.Errorf("no refinement images were flagged")
	}
	st := r.srv.Stats()
	if st.LossyBytes == 0 || st.RefineBytes == 0 {
		t.Errorf("stats by encoding: %+v", st)
	}
}

func TestOldViewerGetsNoJPEG(t *testing.T) {
	bps, c, log, _ := playback(t, spice.PictureBalanced, false, 90, 30) // does not announce JPEG
	t.Logf("%.2f MB/s", bps/1e6)
	if len(log.boxes()) != 0 || c.JPEGImages.Load() != 0 {
		t.Fatalf("a viewer without the capability was sent %d JPEG draws", len(log.boxes()))
	}
	select {
	case err := <-c.Errs:
		t.Fatal(err)
	default:
	}
	if bps < 5e6 {
		t.Errorf("only %.2f MB/s: the workload did not play", bps/1e6)
	}
}

func TestReadOnlyServerNeverSendsJPEG(t *testing.T) {
	r := newLRig(t, 800, 600, spiceserver.Options{ReadOnly: true})
	win := r.window("video", 640, 390)
	log := &drawLog{}
	c := &probe.Client{Dial: r.dial, Lossy: true, Picture: spice.PictureBalanced, OnDraw: log.on}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	wg := play(ctx, win, 640, 390, 30, photoPixels)
	time.Sleep(2 * time.Second)
	cancel()
	wg.Wait()
	if len(log.boxes()) != 0 {
		t.Fatalf("a read-only server sent JPEG")
	}
}

func TestTextAreaIsNeverLossyBesideVideo(t *testing.T) {
	r := newLRig(t, 1100, 600, spiceserver.Options{})
	r.useClock()
	video := r.window("video", 480, 360)
	term := r.window("term", 480, 360)
	r.moveTo("video", 540, 40)
	r.moveTo("term", 20, 40)
	vr, tr := r.rectOf("video"), r.rectOf("term")
	if !vr.Intersect(tr).Empty() {
		t.Fatalf("the windows overlap: %v %v", vr, tr)
	}
	log := &drawLog{}
	c := &probe.Client{Dial: r.dial, Lossy: true, Picture: spice.PictureBalanced, OnDraw: log.on}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	vpx, tpx := make([]byte, 480*360*4), make([]byte, 480*360*4)
	quiet(func() int64 { return r.srv.Stats().Frames })
	for n := 0; n < 105; n++ { // 3.5 s at 30 Hz of the server's clock
		r.step(n, time.Second/30, func() {
			textPixels(tpx, 480, 360, n)
			photoPixels(vpx, 480, 360, n)
			if err := term.PaintPixels(tpx); err != nil {
				t.Fatal(err)
			}
			if err := video.PaintPixels(vpx); err != nil {
				t.Fatal(err)
			}
		})
	}
	// the picture is exact once everything is still, which also means that every draw has arrived
	if err := r.sameAsDesktop(c, settleLimit); err != nil {
		t.Fatalf("the picture is not exact once everything is still: %v", err)
	}
	boxes := log.boxes()
	for _, b := range boxes {
		br := compositor.Rect{X0: int(b.Left), Y0: int(b.Top), X1: int(b.Right), Y1: int(b.Bottom)}
		if !br.Intersect(tr).Empty() {
			t.Fatalf("JPEG %v covers the text window %v", br, tr)
		}
	}
	if len(boxes) == 0 {
		t.Fatalf("the video never went lossy (windows %v %v)", vr, tr)
	}
}

func TestPictureSettingChangesAtRunTime(t *testing.T) {
	r := newLRig(t, 800, 600, spiceserver.Options{})
	r.useClock()
	win := r.window("video", 640, 390)
	var full, armed atomic.Bool
	c := &probe.Client{Dial: r.dial, Lossy: true, Picture: spice.PictureBalanced, OnDraw: func(dc spice.DrawCopy) {
		if armed.Load() && dc.Base.Box.Left == 0 && dc.Base.Box.Top == 0 && dc.Base.Box.Right == 800 {
			full.Store(true)
		}
	}}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	px := make([]byte, 640*390*4)
	n := 0
	frame := func() {
		r.stepPaint(win, px, 640, 390, n, time.Second/30, photoPixels)
		n++
	}
	quiet(func() int64 { return r.srv.Stats().Frames })
	for c.JPEGImages.Load() == 0 {
		if n > 300 {
			t.Fatal("no JPEG in 10 s of video")
		}
		frame()
	}
	// The viewer asks for the whole picture with the new setting: the draws are in order, so when that picture has
	// arrived everything the old setting made is behind us, and the server has the new one.
	armed.Store(true)
	c.SetPicture(spice.PictureSharp, true)
	for i := 0; !full.Load(); i++ {
		if i > 300 {
			t.Fatal("the picture of the new setting did not arrive")
		}
		frame()
	}
	k := c.JPEGImages.Load()
	for i := 0; i < 45; i++ {
		frame()
	}
	quiet(func() int64 { return r.srv.Stats().DisplayBytes })
	if c.JPEGImages.Load() != k {
		t.Fatalf("JPEG kept coming after the setting went to sharp: %d -> %d", k, c.JPEGImages.Load())
	}
	c.SetPicture(spice.PictureFast, false)
	for i := 0; c.JPEGImages.Load() == k; i++ {
		if i > 300 {
			t.Fatal("no JPEG again in fast")
		}
		frame()
	}
}

func TestResyncSendsTheWholePictureExact(t *testing.T) {
	r := newLRig(t, 800, 600, spiceserver.Options{})
	r.window("still", 400, 300)
	log := &drawLog{}
	var full, armed atomic.Bool
	c := &probe.Client{Dial: r.dial, Lossy: true, Picture: spice.PictureBalanced, OnDraw: func(dc spice.DrawCopy) {
		log.on(dc)
		if armed.Load() && dc.Base.Box.Top == 0 && dc.Base.Box.Left == 0 && dc.Base.Box.Right == 800 {
			full.Store(true)
		}
	}}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.Sleep(500 * time.Millisecond)
	armed.Store(true)
	c.SetPicture(spice.PictureBalanced, true)
	waitFor(t, "the whole picture again", func() bool { return full.Load() })
}

func TestUnknownPictureModeEndsTheChannel(t *testing.T) {
	r := newLRig(t, 800, 600, spiceserver.Options{})
	c := &probe.Client{Dial: r.dial, Lossy: true, Picture: spice.PictureBalanced}
	if err := c.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetPicture(9, false)
	select {
	case <-c.Errs:
	case <-time.After(3 * time.Second):
		t.Fatal("a picture mode that is not known was accepted")
	}
}

type hintSink struct {
	mu    sync.Mutex
	hints []compositor.Rect
}

func (h *hintSink) Present(f *compositor.Frame, _ []compositor.Rect) bool {
	h.mu.Lock()
	h.hints = append([]compositor.Rect(nil), f.Hints...)
	h.mu.Unlock()
	return true
}
func (h *hintSink) SetCursor(*compositor.Cursor) {}
func (h *hintSink) Resized(int, int)             {}
func (h *hintSink) get() []compositor.Rect {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]compositor.Rect(nil), h.hints...)
}

func TestCompositorHintsAVideoSurfaceNotATerminal(t *testing.T) {
	r := newLRig(t, 1100, 600, spiceserver.Options{})
	video := r.window("video", 480, 360)
	term := r.window("term", 480, 360)
	r.moveTo("video", 540, 40)
	r.moveTo("term", 20, 40)
	vr, tr := r.rectOf("video"), r.rectOf("term")
	sink := &hintSink{}
	r.comp.SetSink(sink)
	ctx, cancel := context.WithCancel(context.Background())
	w1 := play(ctx, video, 480, 360, 30, photoPixels)
	w2 := playRows(ctx, term, 480, 360, 30)
	defer func() { cancel(); w1.Wait(); w2.Wait() }()
	waitFor(t, "a hint", func() bool { return len(sink.get()) > 0 })
	for _, h := range sink.get() {
		if h.Intersect(tr).Empty() == false && h.Intersect(vr).Empty() {
			t.Fatalf("hint %v is on the terminal %v", h, tr)
		}
		if h.Intersect(vr).Empty() {
			t.Fatalf("hint %v is not on the video %v", h, vr)
		}
	}
}

// realViewer is the product's own client (what the browser runs, and the daemon's screenshot viewer) on the rig.
func realViewer(t *testing.T, r *lrig, opt client.Options) *client.Client {
	opt.Dial = func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) { return r.dial() }
	c := client.New(opt)
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func clientSame(r *lrig, c *client.Client, within time.Duration) error {
	var last string
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		pic, err := r.comp.CaptureScreen(nil)
		if err != nil {
			return err
		}
		bad := 0
		c.Frame(func(pix []byte, w, h int) {
			for i, p := range pic.Pix {
				if pix[i*4] != byte(p>>16) || pix[i*4+1] != byte(p>>8) || pix[i*4+2] != byte(p) {
					bad++
				}
			}
		})
		if bad == 0 {
			return nil
		}
		last = fmt.Sprintf("%d pixels differ", bad)
		if r.clk != nil {
			r.clk.advance(50 * time.Millisecond)
		}
	}
	return fmt.Errorf("%s", last)
}

// TestScreenshotViewerNeverGetsLossyPictures: the daemon's own viewer (the source of an AI client's screenshots)
// does not announce JPEG, so every pixel it holds is the desktop's, even while a video plays; the browser's viewer
// does, gets JPEG while it plays, and is exact once it stops.
func TestScreenshotViewerNeverGetsLossyPictures(t *testing.T) {
	for _, lossy := range []bool{false, true} {
		t.Run(fmt.Sprintf("lossy=%v", lossy), func(t *testing.T) {
			r := newLRig(t, 800, 600, spiceserver.Options{})
			r.useClock()
			win := r.window("video", 640, 390)
			c := realViewer(t, r, client.Options{Lossy: lossy, Picture: spice.PictureBalanced})
			px := make([]byte, 640*390*4)
			quiet(func() int64 { return r.srv.Stats().Frames })
			for n := 0; n < 75; n++ { // 2.5 s at 30 Hz of the server's clock
				r.stepPaint(win, px, 640, 390, n, time.Second/30, photoPixels)
			}
			// While it plays the viewer's picture equals a desktop capture taken right after, row for row, at the
			// moments the video is between frames; what matters is that nothing is ever lossy: check at rest.
			if err := clientSame(r, c, settleLimit); err != nil {
				t.Fatalf("not exact after the video stopped: %v", err)
			}
			st := c.Stats.Snapshot() // everything has arrived: the picture is the desktop's
			if lossy && st["bytesJPEG"] == 0 {
				t.Errorf("the browser's viewer got no JPEG: %v", st)
			}
			if !lossy && (st["bytesJPEG"] != 0 || st["img:jpeg"] != 0) {
				t.Errorf("the screenshot viewer got JPEG: %v", st)
			}
			if st["jpegDrops"] != 0 || st["decodeErrors"] != 0 {
				t.Errorf("drops: %v", st)
			}
			if lossy && st["bytesRefine"] == 0 {
				t.Errorf("no refinement was counted: %v", st)
			}
		})
	}
}

// Package screenwatch lets people watch a screen that an AI client holds,
// without touching the client's session or the machine.
//
// The daemon already has a viewer of its own for such a screen (package
// mcpscreen: a SPICE client whose framebuffer the client's tools read). A
// Hub keeps one copy of that framebuffer for all the watchers of the screen,
// fed by the viewer's damage rectangles, and each watcher gets a SPICE server
// of its own (package spiceserver) that serves the copy: so the page's viewer
// runs unchanged, with scaling, cursor shape and position and size changes,
// and the machine's own SPICE server is not asked for anything.
//
// What a watcher can reach. A watch has no way to the client's viewer or the
// machine: its server runs read-only (it drops every input and agent message
// unread), its source's input methods do nothing, and all it holds is the
// picture. The picture is the guest's content, but only pixels leave: they
// are copied out of the viewer's framebuffer and encoded again, never passed
// on as the guest sent them. The copy's size is the viewer's own surface
// size, which package client bounds.
//
// Slow watchers. Each watcher has a short list of damaged rectangles (at most
// maxRects, then one bounding box) and a server that holds at most two
// frames, so a watcher that does not keep up gets fewer, bigger updates of
// the newest picture and costs a fixed amount of memory. It never makes the
// hub wait: the hub copies the damage once, then hands every watcher a
// non-blocking offer.
package screenwatch

import (
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Errors of NewWatch.
var (
	ErrFull  = errors.New("the screen has the most watchers it allows")
	ErrEnded = errors.New("the screen has ended")
)

// Feed is what a hub reads of the AI client's viewer.
type Feed interface {
	// Size is the primary surface's size; 0, 0 before the first picture.
	Size() (w, h int)
	// CopyRect copies a rectangle of the surface, tightly packed RGBA, into
	// dst and returns the number of bytes (0 if the rectangle is not inside
	// the surface).
	CopyRect(dst []byte, x, y, w, h int) int
}

// Options configure a Hub; the zero value is usable.
type Options struct {
	Kind api.ScreenKind
	// HasWindows is what the watch answers to engine.Screen.HasWindows.
	HasWindows func() bool
	// MaxWatchers per hub (default api.ScreenMaxWatchersPerScreen).
	MaxWatchers int
	// PixelRate is how many pixels a second a watcher is sent at most
	// (default 24 million: a full HD picture about 11 times a second). A watcher
	// asking for more gets fewer, larger updates: the cost of a watcher is in
	// its own encoding, and this bounds it.
	PixelRate int
	// Interval is the shortest time between two updates of the copy
	// (default 25 ms, 40 pictures a second).
	Interval time.Duration
	// Key is the SPICE server key all watchers share (made when nil).
	Key *spice.ServerKey
	Log *slog.Logger
}

// maxRects is how many damaged rectangles one watcher remembers before it
// settles for their bounding box.
const maxRects = 32

// maxCursorDim bounds the pointer image taken from the viewer.
const maxCursorDim = 512

// Hub is the shared copy of one held screen and the watchers of it.
type Hub struct {
	o    Options
	feed Feed
	enc  *encCache // the LZ4 encoding that the watchers share

	// active says that there are watchers: events are collected only then.
	active atomic.Bool

	// mu guards what the viewer's events and the watchers' set change. It is
	// a leaf lock: nothing is called while it is held, because the events
	// arrive with the viewer's own lock held.
	mu       sync.Mutex
	watchers map[*Watch]struct{}
	dmg      []compositor.Rect
	resized  bool
	cur      *compositor.Cursor
	curVis   bool
	curSeq   uint64
	px, py   int
	ptrSeq   uint64
	ended    bool
	endCode  int
	endWhy   string
	running  bool
	stop     chan struct{}
	exited   chan struct{} // closed when the last goroutine of run has returned
	wake     chan struct{}

	// mirMu guards frame and gen, which only the hub's goroutine changes.
	// A watcher reads them, and offers the frame to its server, under RLock.
	mirMu sync.RWMutex
	frame *compositor.Frame
	gen   uint64
}

// NewHub makes a hub that reads feed.
func NewHub(feed Feed, o Options) *Hub {
	if o.MaxWatchers <= 0 {
		o.MaxWatchers = api.ScreenMaxWatchersPerScreen
	}
	if o.PixelRate <= 0 {
		o.PixelRate = 24_000_000
	}
	if o.Interval <= 0 {
		o.Interval = 25 * time.Millisecond
	}
	if o.Key == nil {
		k, err := spice.NewServerKey()
		if err != nil {
			panic("screenwatch: no key: " + err.Error()) // randomness failing is not a state to go on in
		}
		o.Key = k
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Hub{o: o, feed: feed, watchers: map[*Watch]struct{}{}, wake: make(chan struct{}, 1), enc: newEncCache()}
}

// Watchers is how many watches are open.
func (h *Hub) Watchers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.watchers)
}

// ---- events from the viewer. They must be quick: they come with the
// viewer's lock held. ----

// Damage says that a rectangle of the picture changed.
func (h *Hub) Damage(x, y, w, hgt int) {
	if !h.active.Load() {
		return
	}
	r := compositor.Rect{X0: x, Y0: y, X1: x + w, Y1: y + hgt}
	h.mu.Lock()
	h.dmg = addRect(h.dmg, r)
	h.mu.Unlock()
	h.kick()
}

// Resized says that the picture has a new size (or was made again).
func (h *Hub) Resized() {
	if !h.active.Load() {
		return
	}
	h.mu.Lock()
	h.resized = true
	h.mu.Unlock()
	h.kick()
}

// SetCursorShape records a new pointer image (straight RGBA, w*h*4 bytes).
// An image that is too large or does not fit its size is dropped.
func (h *Hub) SetCursorShape(rgba []byte, w, hgt, hotX, hotY int) {
	if w <= 0 || hgt <= 0 || w > maxCursorDim || hgt > maxCursorDim || len(rgba) != w*hgt*4 {
		return
	}
	c := &compositor.Cursor{W: w, H: hgt, HotX: hotX, HotY: hotY, Pix: make([]uint32, w*hgt)}
	for i := range c.Pix {
		p := rgba[i*4:]
		c.Pix[i] = uint32(p[3])<<24 | uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2])
	}
	h.mu.Lock()
	h.cur = c
	h.curSeq++
	h.mu.Unlock()
	h.kick()
}

// SetCursorVisible says whether the pointer is shown.
func (h *Hub) SetCursorVisible(v bool) {
	h.mu.Lock()
	changed := h.curVis != v
	h.curVis = v
	if changed {
		h.curSeq++
	}
	h.mu.Unlock()
	if changed {
		h.kick()
	}
}

// SetPointer records where the client moved the pointer.
func (h *Hub) SetPointer(x, y int) {
	h.mu.Lock()
	changed := h.px != x || h.py != y
	h.px, h.py = x, y
	if changed {
		h.ptrSeq++
	}
	h.mu.Unlock()
	if changed {
		h.kick()
	}
}

func (h *Hub) kick() {
	if !h.active.Load() {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// End ends every watch, with a close code and a reason in words (see
// api.ScreenClose*), and refuses new ones.
func (h *Hub) End(code int, reason string) {
	h.mu.Lock()
	if h.ended {
		h.mu.Unlock()
		return
	}
	h.ended, h.endCode, h.endWhy = true, code, reason
	ws := make([]*Watch, 0, len(h.watchers))
	for w := range h.watchers {
		ws = append(ws, w)
	}
	h.mu.Unlock()
	for _, w := range ws {
		w.finish(code, reason)
	}
}

// NewWatch adds a watcher.
func (h *Hub) NewWatch() (*Watch, error) {
	h.mu.Lock()
	if h.ended {
		h.mu.Unlock()
		return nil, ErrEnded
	}
	if len(h.watchers) >= h.o.MaxWatchers {
		h.mu.Unlock()
		return nil, ErrFull
	}
	w := newWatch(h)
	h.watchers[w] = struct{}{}
	start := !h.running
	prev := h.exited
	if start {
		h.running = true
		h.stop = make(chan struct{})
		h.exited = make(chan struct{})
		h.active.Store(true)
		h.resized = true // the first copy is of the whole picture
	}
	stop, exited := h.stop, h.exited
	h.mu.Unlock()
	if start {
		go h.run(stop, exited, prev)
	}
	h.kick()
	return w, nil
}

// remove drops a watcher; the last one stops the hub's goroutine and frees
// the copy.
func (h *Hub) remove(w *Watch) {
	h.mu.Lock()
	if _, ok := h.watchers[w]; !ok {
		h.mu.Unlock()
		return
	}
	delete(h.watchers, w)
	if len(h.watchers) == 0 {
		h.enc.reset()
	}
	if len(h.watchers) == 0 && h.running {
		h.running = false
		h.active.Store(false)
		close(h.stop)
		h.dmg, h.resized = nil, false
	}
	h.mu.Unlock()
}

// run keeps the copy up to date while there are watchers.
func (h *Hub) run(stop chan struct{}, exited, prev chan struct{}) {
	// One goroutine writes the copy at a time: a hub that was stopped and is
	// started again waits for the one before.
	if prev != nil {
		<-prev
	}
	t := time.NewTimer(h.o.Interval)
	defer t.Stop()
	var scratch []byte
	defer func() {
		h.mirMu.Lock()
		h.frame = nil
		h.mirMu.Unlock()
		close(exited)
	}()
	for {
		select {
		case <-h.wake:
		case <-stop:
			return
		}
		// A short pause lets a burst of drawing become one update.
		t.Reset(h.o.Interval)
		select {
		case <-t.C:
		case <-stop:
			return
		}
		scratch = h.sync(scratch)
	}
}

// sync brings the copy up to date and offers it to every watcher.
func (h *Hub) sync(scratch []byte) []byte {
	h.mu.Lock()
	dmg, resized := h.dmg, h.resized
	h.dmg, h.resized = nil, false
	ws := make([]*Watch, 0, len(h.watchers))
	for w := range h.watchers {
		ws = append(ws, w)
	}
	h.mu.Unlock()

	w, hgt := h.feed.Size()
	if w > spice.MaxSurfaceDim || hgt > spice.MaxSurfaceDim || uint64(w)*uint64(hgt)*4 > spice.MaxSurfaceBytes {
		// The guest's own limits are the viewer's (it refuses such a size), but
		// the copy does not rely on that: nothing larger is ever allocated.
		w, hgt = 0, 0
	}
	if w <= 0 || hgt <= 0 {
		// No picture yet: try again at the next event, which the viewer's
		// first picture is.
		h.mu.Lock()
		h.resized = true
		h.mu.Unlock()
		return scratch
	}
	full := compositor.Rect{X0: 0, Y0: 0, X1: w, Y1: hgt}
	if h.frame == nil || h.frame.W != w || h.frame.H != hgt || resized {
		// Only this goroutine writes h.frame, so reading it here needs no lock.
		nf := &compositor.Frame{W: w, H: hgt, Pix: make([]uint32, w*hgt)}
		dmg = []compositor.Rect{full}
		h.mirMu.Lock()
		h.frame = nf
		h.gen++
		h.mirMu.Unlock()
	}
	if len(dmg) > 0 {
		h.mirMu.Lock()
		f := h.frame
		for _, r := range dmg {
			r = r.Intersect(full)
			if r.Empty() {
				continue
			}
			need := r.W() * r.H() * 4
			if cap(scratch) < need {
				scratch = make([]byte, need)
			}
			buf := scratch[:need]
			if h.feed.CopyRect(buf, r.X0, r.Y0, r.W(), r.H()) == 0 {
				continue
			}
			for y := 0; y < r.H(); y++ {
				row := f.Pix[(r.Y0+y)*w+r.X0 : (r.Y0+y)*w+r.X1]
				src := buf[y*r.W()*4:]
				for i := range row {
					row[i] = uint32(src[i*4+2]) | uint32(src[i*4+1])<<8 | uint32(src[i*4])<<16
				}
			}
		}
		h.mirMu.Unlock()
	}
	for _, wt := range ws {
		wt.offer(dmg)
	}
	return scratch
}

// addRect adds a rectangle to a short list of damage: one inside another is
// absorbed, and more than maxRects become their bounding box.
func addRect(list []compositor.Rect, r compositor.Rect) []compositor.Rect {
	if r.Empty() {
		return list
	}
	for i := 0; i < len(list); i++ {
		e := list[i]
		if contains(e, r) {
			return list
		}
		if contains(r, e) {
			list = append(list[:i], list[i+1:]...)
			i--
		}
	}
	list = append(list, r)
	if len(list) > maxRects {
		b := list[0]
		for _, e := range list[1:] {
			b = union(b, e)
		}
		return []compositor.Rect{b}
	}
	return list
}

func contains(a, b compositor.Rect) bool {
	return a.X0 <= b.X0 && a.Y0 <= b.Y0 && a.X1 >= b.X1 && a.Y1 >= b.Y1
}

func union(a, b compositor.Rect) compositor.Rect {
	return compositor.Rect{X0: min(a.X0, b.X0), Y0: min(a.Y0, b.Y0), X1: max(a.X1, b.X1), Y1: max(a.Y1, b.Y1)}
}

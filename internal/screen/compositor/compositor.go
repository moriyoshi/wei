// Package compositor is a small headless Wayland compositor in pure Go. It
// composes with the CPU into one framebuffer and reports damage to a Sink (the
// SPICE server). Everything runs on one goroutine (Run); other goroutines use
// the exported methods, which post to it.
package compositor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// Frame is the composed screen: 0x00RRGGBB per pixel, row-major (bytes B,G,R,X
// on a little-endian machine, the SPICE xRGB format).
type Frame struct {
	W, H int
	Pix  []uint32
	// Hints are the screen rectangles of surfaces that look like video (damaged mostly, at 10 Hz or more, for a while).
	// A sink may use them to treat that area differently; they are valid during Present.
	Hints []Rect
}

// Cursor is a pointer image, straight (not premultiplied) alpha, 0xAARRGGBB.
type Cursor struct {
	W, H       int
	HotX, HotY int
	Pix        []uint32
}

// Sink receives the output. Called on the compositor goroutine; it must not
// block and must copy what it keeps.
type Sink interface {
	// Present is called with the damaged rectangles of f. It returns false when
	// it can't take a frame now (client too slow); the compositor then holds
	// the damage, delays frame callbacks, and presents when Ready is called.
	Present(f *Frame, damage []Rect) bool
	// SetCursor changes the pointer image; nil hides it.
	SetCursor(c *Cursor)
	// Resized is called after the output changed size (before the full redraw).
	Resized(w, h int)
}

// Config configures a Compositor.
type Config struct {
	Width, Height int
	Keymap        string // a layout of package keymaps ("us" by default)
	Logf          func(string, ...any)
	Limits        wl.Limits
	// IdleFrameInterval is the callback pace when no viewer is attached.
	IdleFrameInterval time.Duration
	// Fonts are font files (TrueType, OpenType, collections) tried for window
	// titles before the embedded font. Nil scans the usual directories.
	Fonts []string
}

const (
	frameInterval = 16 * time.Millisecond
	maxOutputW    = 7680
	maxOutputH    = 4320
)

// Compositor is the whole display server state.
type Compositor struct {
	// stopped is closed when Run has returned: nothing runs on the loop any more.
	stopped  chan struct{}
	stopOnce sync.Once
	cfg      Config
	srv      *wl.Server
	sink     Sink

	w, h      int
	fb        []uint32
	frame     Frame
	hints     map[*Surface]*surfHist // damage history of surfaces that damage a lot (videohint.go)
	dmg       Damage
	unsent    Damage
	deferred  []func()
	notice    []string
	fonts     *fontStack
	noticeBmp []*bitmap
	clipHook  func(ClipboardEvent)
	clipBar   time.Time // an AI client holds the screen until then: no person's text (ClipboardGuard)
	tiHook    func(TextInputState)
	tiTrace   func(string)
	tiLast    TextInputState
	noticeOn  bool
	dbgDamage int

	serial    uint32
	globals   []*global
	windows   []*Window // bottom to top
	lastWinID uint32
	useSeq    uint64 // counts the times a window was given the keyboard
	tokens    map[string]*actToken
	tokenFIFO []string
	popups    []*Popup // bottom to top
	surfaces  map[*Surface]struct{}

	seat *Seat

	timers     []*ctimer // see after
	timerC     *time.Timer
	frameTimer *time.Timer
	frameArmed bool
	lastFrame  time.Time
	sinkBusy   bool
	cbWaiting  []*pendingCb
	wmSeq      int
	shmFaults  int
	binds      map[string]map[string]int // interface -> comm -> count
	stats      Stats
	ctx        context.Context
	curCursor  *Cursor
}

// Stats are counters for tests and benchmarks (read them through Do).
type Stats struct {
	Frames, Composites int
	PixelsDrawn        int64
	Commits            int64
	ShmFaults          int
}

type pendingCb struct{ res *wl.Resource }

// New makes a compositor with the given sink (which may be nil).
func New(cfg Config, sink Sink) *Compositor {
	if cfg.Width <= 0 {
		cfg.Width = 1920
	}
	if cfg.Height <= 0 {
		cfg.Height = 1080
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.IdleFrameInterval == 0 {
		cfg.IdleFrameInterval = 100 * time.Millisecond
	}
	c := &Compositor{stopped: make(chan struct{}), cfg: cfg, sink: sink, surfaces: map[*Surface]struct{}{}, binds: map[string]map[string]int{}}
	c.fonts = newFontStack(cfg.Fonts, cfg.Logf)
	c.srv = wl.NewServer(cfg.Limits)
	c.srv.Logf = cfg.Logf
	c.srv.OnConnect = c.onConnect
	c.srv.OnDisconnect = c.onDisconnect
	c.w, c.h = cfg.Width, cfg.Height
	c.allocFB()
	c.seat = newSeat(c)
	c.initGlobals()
	c.frameTimer = time.NewTimer(time.Hour)
	c.frameTimer.Stop()
	c.timerC = time.NewTimer(time.Hour)
	c.timerC.Stop()
	return c
}

// Server exposes the Wayland server (for tests).
func (c *Compositor) Server() *wl.Server { return c.srv }

// Listen accepts Wayland clients on a Unix socket.
func (c *Compositor) Listen(path string) error { return c.srv.Listen(path) }

// ErrEnded is what a call into a compositor says once its loop has ended (the
// desktop is going away): it is not an answer about the desktop's state.
var ErrEnded = errors.New("the desktop has ended")

// Do runs f on the compositor goroutine and waits for it. It says whether f
// ran: when the loop has ended f never will, and a caller that reads what f
// would have set must say "the desktop has ended" (ErrEnded), not use zero
// values as an answer.
func (c *Compositor) Do(f func()) bool {
	done := make(chan struct{})
	c.srv.Post(func() { f(); close(done) })
	select {
	case <-done:
		return true
	case <-c.stopped:
		// f runs on the loop, which returns only after f has: if it ran, done is closed.
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

// Ended says whether the loop has ended.
func (c *Compositor) Ended() bool {
	select {
	case <-c.stopped:
		return true
	default:
		return false
	}
}

// later runs f after the current event, still on the compositor goroutine.
// Code that already runs on that goroutine must use it instead of Post: Post
// blocks when the event queue is full, and a client that floods the queue
// would then deadlock the compositor against itself.
func (c *Compositor) later(f func()) { c.deferred = append(c.deferred, f) }

func (c *Compositor) runLater() {
	for len(c.deferred) > 0 {
		f := c.deferred[0]
		c.deferred = c.deferred[1:]
		f()
	}
	c.deferred = nil
}

// Post runs f on the compositor goroutine.
func (c *Compositor) Post(f func()) { c.srv.Post(f) }

// Run is the event loop. It returns when ctx ends.
func (c *Compositor) Run(ctx context.Context) error {
	debug.SetPanicOnFault(true) // a shm file shrunk under us must not kill the process
	c.ctx = ctx
	defer c.stopOnce.Do(func() { close(c.stopped) }) // every way out of the loop, once
	for {
		select {
		case ev := <-c.srv.Events():
			c.srv.Handle(ev)
			c.runLater()
		case <-c.frameTimer.C:
			c.frameArmed = false
			c.onFrame()
		case <-c.timerC.C:
			c.runTimers()
		case <-ctx.Done():
			c.srv.Close()
			return ctx.Err()
		}
	}
}

func (c *Compositor) nextSerial() uint32 { c.serial++; return c.serial }

func (c *Compositor) allocFB() {
	c.fb = make([]uint32, c.w*c.h)
	c.frame = Frame{W: c.w, H: c.h, Pix: c.fb}
	for i := range c.fb {
		c.fb[i] = bgColor
	}
	c.dmg.Clear()
	c.unsent.Clear()
	c.dmg.Add(Rect{0, 0, c.w, c.h})
}

const bgColor = 0x00303a46

// SetSink attaches the output (nil detaches). Safe from any goroutine.
func (c *Compositor) SetSink(s Sink) {
	c.Post(func() {
		c.sink = s
		c.sinkBusy = false
		if s != nil {
			s.Resized(c.w, c.h)
			c.dmg.Clear()
			c.dmg.Add(Rect{0, 0, c.w, c.h})
			s.SetCursor(c.curCursor)
			c.scheduleFrame()
		}
	})
}

// SinkReady tells the compositor a busy sink can take frames again.
func (c *Compositor) SinkReady() {
	c.Post(func() {
		if c.sinkBusy {
			c.sinkBusy = false
			c.scheduleFrame()
		}
	})
}

// Refresh forces a full redraw (a new viewer connected).
func (c *Compositor) Refresh() {
	c.Post(func() {
		c.dmg.Clear()
		c.dmg.Add(Rect{0, 0, c.w, c.h})
		c.scheduleFrame()
	})
}

// Size reports the output size.
func (c *Compositor) Size() (int, int) {
	var w, h int
	c.Do(func() { w, h = c.w, c.h })
	return w, h
}

// Resize changes the output size (from the viewer's monitor configuration).
func (c *Compositor) Resize(w, h int) {
	c.Post(func() { c.resize(w, h) })
}

func (c *Compositor) resize(w, h int) {
	if w < 320 {
		w = 320
	}
	if h < 200 {
		h = 200
	}
	if w > maxOutputW {
		w = maxOutputW
	}
	if h > maxOutputH {
		h = maxOutputH
	}
	if w*h > 3840*2160*2 {
		return
	}
	if w == c.w && h == c.h {
		return
	}
	c.w, c.h = w, h
	c.allocFB()
	c.seat.clampPointer()
	for _, o := range c.seat.outputs() {
		c.sendOutputInfo(o)
	}
	for _, win := range c.windows {
		win.outputResized()
		if win.mapped && !win.maximized && !win.fullscreen {
			win.keepReachable() // a smaller screen must not leave a window out of reach
		}
	}
	if c.sink != nil {
		c.sink.Resized(w, h)
	}
	c.scheduleFrame()
}

// Stats returns a copy of the counters.
func (c *Compositor) GetStats() Stats {
	var s Stats
	c.Do(func() { s = c.stats; s.ShmFaults = c.shmFaults })
	return s
}

// Binds reports which program bound which global: interface -> program -> count.
func (c *Compositor) Binds() map[string]map[string]int {
	out := map[string]map[string]int{}
	c.Do(func() {
		for i, m := range c.binds {
			out[i] = map[string]int{}
			for k, v := range m {
				out[i][k] = v
			}
		}
	})
	return out
}

func (c *Compositor) logf(f string, a ...any) { c.cfg.Logf(f, a...) }

// Screenshot returns a copy of the framebuffer.
func (c *Compositor) Screenshot() (int, int, []uint32) {
	var w, h int
	var px []uint32
	c.Do(func() {
		c.flushFrame()
		w, h = c.w, c.h
		px = append([]uint32(nil), c.fb...)
	})
	return w, h, px
}

// ---- client bookkeeping ----

type clientState struct {
	cl         *wl.Client
	comm       string
	pointers   []*wl.Resource
	keyboards  []*wl.Resource
	dataDevs   []*wl.Resource
	primDevs   []*wl.Resource
	textInputs []*TextInput
	outputs    []*wl.Resource
	xdgOutputs []*wl.Resource
	poolBytes  int64
	surfBytes  int64
	surfaces   int
}

func cs(cl *wl.Client) *clientState { return cl.Data.(*clientState) }

func (c *Compositor) onConnect(cl *wl.Client) {
	st := &clientState{cl: cl}
	if cl.PID > 0 {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cl.PID)); err == nil && len(b) > 0 {
			st.comm = string(b[:len(b)-1])
		}
	}
	cl.Data = st
	cl.Display.Impl = &displayImpl{c: c}
}

func (c *Compositor) onDisconnect(cl *wl.Client) {
	c.seat.clientGone(cl)
	// surfaces are removed by their resources' OnDestroy
	c.scheduleFrame()
}

// ---- wl_display ----

type displayImpl struct {
	wl.WlDisplayBase
	c *Compositor
}

func (d *displayImpl) Sync(self *wl.Resource, cb *wl.Resource) {
	wl.WlCallbackDone(cb, d.c.nextSerial())
	cb.Destroy()
}

func (d *displayImpl) GetRegistry(self *wl.Resource, reg *wl.Resource) {
	reg.Impl = &registryImpl{c: d.c}
	for _, g := range d.c.globals {
		wl.WlRegistryGlobal(reg, g.name, g.iface, g.version)
	}
}

type global struct {
	name    uint32
	iface   string
	version uint32
	bind    func(r *wl.Resource)
}

func (c *Compositor) addGlobal(iface string, version uint32, bind func(r *wl.Resource)) {
	if v := uint32(wl.Interfaces[iface].Version); version > v {
		version = v
	}
	c.globals = append(c.globals, &global{name: uint32(len(c.globals) + 1), iface: iface, version: version, bind: bind})
}

type registryImpl struct {
	wl.WlRegistryBase
	c *Compositor
}

func (g *registryImpl) Bind(self *wl.Resource, name uint32, iface string, version uint32, id uint32) {
	if name == 0 || int(name) > len(g.c.globals) {
		self.PostError(wl.WlDisplay_Error_InvalidObject, "no global %d", name)
		return
	}
	gl := g.c.globals[name-1]
	if gl.iface != iface || version == 0 || version > gl.version {
		self.PostError(wl.WlDisplay_Error_InvalidObject, "bad bind of %s version %d (have %s %d)", iface, version, gl.iface, gl.version)
		return
	}
	r, err := self.Client.NewResource(id, iface, version)
	if err != nil {
		self.PostError(wl.WlDisplay_Error_InvalidObject, "%v", err)
		return
	}
	st := cs(self.Client)
	m := g.c.binds[iface]
	if m == nil {
		m = map[string]int{}
		g.c.binds[iface] = m
	}
	m[st.comm]++
	gl.bind(r)
}

func (c *Compositor) initGlobals() {
	c.addGlobal("wl_compositor", 6, func(r *wl.Resource) { r.Impl = &compositorImpl{c: c} })
	c.addGlobal("wl_subcompositor", 1, func(r *wl.Resource) { r.Impl = &subcompositorImpl{c: c} })
	c.addGlobal("wl_shm", 1, func(r *wl.Resource) {
		r.Impl = &shmImpl{c: c}
		wl.WlShmFormat(r, wl.WlShm_Format_Argb8888)
		wl.WlShmFormat(r, wl.WlShm_Format_Xrgb8888)
	})
	c.addGlobal("wl_output", 4, c.bindOutput)
	c.addGlobal("wl_seat", 8, c.seat.bind)
	c.addGlobal("wl_data_device_manager", 3, func(r *wl.Resource) { r.Impl = &ddmImpl{c: c} })
	c.addGlobal("xdg_wm_base", 6, func(r *wl.Resource) { r.Impl = &wmBaseImpl{c: c} })
	c.addGlobal("zxdg_decoration_manager_v1", 1, func(r *wl.Resource) { r.Impl = &decoMgrImpl{c: c} })
	c.addGlobal("wp_viewporter", 1, func(r *wl.Resource) { r.Impl = &viewporterImpl{c: c} })
	c.addGlobal("wp_fractional_scale_manager_v1", 1, func(r *wl.Resource) { r.Impl = &fracMgrImpl{c: c} })
	c.addGlobal("wp_cursor_shape_manager_v1", 1, func(r *wl.Resource) { r.Impl = &cursorShapeMgrImpl{c: c} })
	c.addGlobal("zwp_primary_selection_device_manager_v1", 1, func(r *wl.Resource) { r.Impl = &primMgrImpl{c: c} })
	c.addGlobal("zwp_text_input_manager_v3", 1, func(r *wl.Resource) { r.Impl = &tiMgrImpl{c: c} })
	c.addGlobal("zxdg_output_manager_v1", 3, func(r *wl.Resource) { r.Impl = &xdgOutputMgrImpl{c: c} })
	c.addGlobal("wp_single_pixel_buffer_manager_v1", 1, func(r *wl.Resource) { r.Impl = &singlePixelMgrImpl{c: c} })
	c.addGlobal("xdg_wm_dialog_v1", 1, func(r *wl.Resource) { r.Impl = &wmDialogImpl{c: c} })
	c.addGlobal("xdg_activation_v1", 1, func(r *wl.Resource) { r.Impl = &activationImpl{c: c} })
	c.addGlobal("zwp_idle_inhibit_manager_v1", 1, func(r *wl.Resource) { r.Impl = &idleInhibitImpl{c: c} })
}

// ---- wl_compositor ----

type compositorImpl struct {
	wl.WlCompositorBase
	c *Compositor
}

func (ci *compositorImpl) CreateSurface(self *wl.Resource, id *wl.Resource) {
	st := cs(self.Client)
	if st.surfaces >= maxSurfacesPerClient {
		self.PostError(wl.WlDisplay_Error_NoMemory, "too many surfaces")
		return
	}
	st.surfaces++
	ci.c.newSurface(id)
}

func (ci *compositorImpl) CreateRegion(self *wl.Resource, id *wl.Resource) {
	id.Impl = &regionImpl{}
}

type regionImpl struct {
	wl.WlRegionBase
	reg Region
}

func (g *regionImpl) Add(self *wl.Resource, x, y, w, h int32) {
	g.reg.Add(rectFromWire(x, y, w, h))
}
func (g *regionImpl) Subtract(self *wl.Resource, x, y, w, h int32) {
	g.reg.Subtract(rectFromWire(x, y, w, h))
}

const (
	maxSurfacesPerClient = 4096
	maxCoord             = 1 << 20
)

func clampCoord(v int32) int {
	if v > maxCoord {
		return maxCoord
	}
	if v < -maxCoord {
		return -maxCoord
	}
	return int(v)
}

func rectFromWire(x, y, w, h int32) Rect {
	if w <= 0 || h <= 0 {
		return Rect{}
	}
	return xywh(clampCoord(x), clampCoord(y), clampCoord(w), clampCoord(h))
}

// DetachSink removes s as the output if it is the current one.
func (c *Compositor) DetachSink(s Sink) {
	c.Post(func() {
		if c.sink == s {
			c.sink = nil
			c.sinkBusy = false
			c.unsent.Clear()
		}
	})
}

// LogDamage logs the damage rectangles of the next n compositions.
func (c *Compositor) LogDamage(n int) { c.Post(func() { c.dbgDamage = n }) }

// SetNotice sets the text shown, centred, while no window is mapped.
func (c *Compositor) SetNotice(lines []string) {
	cp := append([]string(nil), lines...)
	c.Post(func() {
		c.notice = cp
		c.noticeBmp = nil
		c.noticeOn = false // recomputed by the next composition
		c.dmg.Add(Rect{0, 0, c.w, c.h})
		c.scheduleFrame()
	})
}

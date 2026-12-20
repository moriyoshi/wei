package compositor

import (
	"image"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// Frame metrics for server-side decorations.
const (
	borderW = 3
	titleH  = 28
	btnW    = 28
)

// Window is an xdg_toplevel.
type Window struct {
	c   *Compositor
	xs  *xdgSurface
	s   *Surface
	res *wl.Resource

	id           uint32 // never reused in this compositor's life
	title, appID string
	parent       *Window
	decoRes      *wl.Resource
	deco         bool // server-side decorations (we draw the frame)

	mapped                 bool
	x, y                   int // screen position of the geometry origin
	w, h                   int // geometry size (last commit)
	minW, minH, maxW, maxH int

	maximized, fullscreen, activated, resizing bool
	modal                                      bool // a modal dialog of its parent (xdg_dialog_v1)
	dialog                                     *wl.Resource
	useSeq                                     uint64 // when it last had the keyboard (Compositor.useSeq at that time)
	restore                                    Rect
	cfgW, cfgH                                 int // size we last asked for (0: free)
	cfgs                                       []cfgRec
	resizeDirty                                bool
	drawnSerial                                uint32 // the last configure that a committed buffer answers
	resizeEdges                                uint32
	anchorX, anchorY                           int // right/bottom edge kept fixed while resizing from top/left

	titleBmp *bitmap
	hoverBtn int // 0 none, 1 maximize, 2 close
}

type cfgRec struct {
	serial     uint32
	w, h       int
	maximized  bool
	fullscreen bool
}

func (c *Compositor) newWindow(xs *xdgSurface, res *wl.Resource) *Window {
	c.lastWinID++
	w := &Window{c: c, xs: xs, s: xs.s, res: res, id: c.lastWinID}
	xs.win = w
	xs.s.role = w
	xs.s.kind = roleToplevel
	res.Impl = &toplevelImpl{w: w}
	res.OnDestroy = w.destroyed
	c.windows = append(c.windows, w)
	return w
}

func (w *Window) destroyed() {
	c := w.c
	old := w.frameRect()
	was := w.mapped
	w.mapped = false
	for i, q := range c.windows {
		if q == w {
			c.windows = append(c.windows[:i], c.windows[i+1:]...)
			break
		}
	}
	// popups of a window that goes away are dismissed by their clients; drop grab state
	c.seat.windowGone(w)
	w.xs.win = nil
	if w.s.role == w {
		w.s.role = nil
	}
	w.xs.unmapped()
	if was {
		c.dmg.Add(old)
		c.focusTop()
	}
	for _, o := range c.windows {
		if o.parent == w {
			o.parent = nil
		}
	}
	c.scheduleFrame()
}

func (w *Window) surfaceGone() {}

func (w *Window) setTitle(t string) {
	w.title = t
	w.titleBmp = nil
	w.frameChanged()
}

func (w *Window) frameChanged() {
	if w.mapped {
		w.c.dmg.Add(w.frameRect())
		w.c.scheduleFrame()
	}
}

// hasFrame reports whether we draw decorations for this window now.
func (w *Window) hasFrame() bool { return w.deco && !w.fullscreen }

// contentRect is the geometry rectangle on screen.
func (w *Window) contentRect() Rect { return xywh(w.x, w.y, w.w, w.h) }

// frameRect covers everything we draw or consider part of the window
// (for CSD windows: the whole surface tree including shadows).
func (w *Window) frameRect() Rect {
	if w.hasFrame() {
		return Rect{w.x - borderW, w.y - titleH - borderW, w.x + w.w + borderW, w.y + w.h + borderW}
	}
	ox, oy, ok := w.s.screenOrigin()
	if !ok {
		return w.contentRect()
	}
	return w.s.bounds().Add(ox, oy)
}

// visibleRect is the window as a person sees it.
func (w *Window) visibleRect() Rect {
	if r := w.contentRect(); !w.hasFrame() && !r.Empty() {
		return r
	}
	return w.frameRect()
}

func (w *Window) geoOffset() (int, int) {
	g := w.xs.geoRect()
	return g.X0, g.Y0
}

// committed runs on every commit of the toplevel's surface.
func (w *Window) committed(s *Surface) {
	xs := w.xs
	xs.commitGeometry()
	if !xs.configured {
		xs.configured = true
		if w.decoRes != nil {
			mode := uint32(wl.ZxdgToplevelDecorationV1_Mode_ClientSide)
			if w.deco {
				mode = wl.ZxdgToplevelDecorationV1_Mode_ServerSide
			}
			wl.ZxdgToplevelDecorationV1Configure(w.decoRes, mode)
		}
		w.sendConfigure()
		return
	}
	g := xs.geoRect()
	nw, nh := g.W(), g.H()
	if s.bw == 0 {
		if w.mapped {
			// unmapped by the client: hide until the next buffer
			w.c.dmg.Add(w.frameRect())
			w.mapped = false
			w.c.focusTop()
		}
		return
	}
	if !xs.acked {
		return // content before ack of the initial configure: ignore until acked
	}
	w.drawnSerial = xs.ackSerial
	oldFrame := w.frameRect()
	w.w, w.h = nw, nh
	if !w.mapped {
		w.mapped = true
		w.place()
		w.c.raise(w)
		w.c.seat.focusWindow(w)
		w.c.dmg.Add(w.frameRect())
		return
	}
	if w.resizing {
		if w.resizeEdges&(wl.XdgToplevel_ResizeEdge_Left) != 0 {
			w.x = w.anchorX - w.w
		}
		if w.resizeEdges&(wl.XdgToplevel_ResizeEdge_Top) != 0 {
			w.y = w.anchorY - w.h
		}
	}
	if f := w.frameRect(); f != oldFrame {
		w.c.dmg.Add(oldFrame)
		w.c.dmg.Add(f)
	}
}

// place chooses the first position of a window.
func (w *Window) place() {
	c := w.c
	if w.maximized || w.fullscreen {
		w.x, w.y = w.maxOrigin()
		return
	}
	if w.parent != nil && w.parent.mapped {
		p := w.parent
		w.x = p.x + (p.w-w.w)/2
		w.y = p.y + (p.h-w.h)/2
	} else {
		c.wmSeq++
		n := c.wmSeq % 8
		w.x = 48 + n*32 + borderW
		w.y = 48 + n*32 + titleH + borderW
	}
	if w.hasFrame() {
		w.x = max(w.x, borderW)
		w.y = max(w.y, titleH+borderW)
	}
	if w.x+w.w > c.w {
		w.x = max(0, c.w-w.w)
	}
	if w.y+w.h > c.h {
		w.y = max(0, c.h-w.h)
	}
}

func (w *Window) maxOrigin() (int, int) {
	if w.fullscreen || !w.hasFrame() {
		return 0, 0
	}
	return borderW, titleH + borderW
}

// maxSize is the content size of a maximized window.
func (w *Window) maxSize() (int, int) {
	if w.fullscreen || !w.hasFrame() {
		return w.c.w, w.c.h
	}
	return w.c.w - 2*borderW, w.c.h - titleH - 2*borderW
}

// sendConfigure sends the current desired size and state to the client.
func (w *Window) sendConfigure() {
	cw, ch := w.cfgW, w.cfgH
	if w.maximized || w.fullscreen {
		cw, ch = w.maxSize()
	}
	var states []uint32
	if w.maximized {
		states = append(states, wl.XdgToplevel_State_Maximized)
	}
	if w.fullscreen {
		states = append(states, wl.XdgToplevel_State_Fullscreen)
	}
	if w.resizing {
		states = append(states, wl.XdgToplevel_State_Resizing)
	}
	if w.activated {
		states = append(states, wl.XdgToplevel_State_Activated)
	}
	wl.XdgToplevelConfigure(w.res, int32(cw), int32(ch), statesArray(states...))
	serial := w.xs.sendConfigure()
	w.cfgs = append(w.cfgs, cfgRec{serial: serial, w: cw, h: ch, maximized: w.maximized, fullscreen: w.fullscreen})
	if len(w.cfgs) > 64 {
		w.cfgs = w.cfgs[len(w.cfgs)-64:]
	}
	w.resizeDirty = false
}

// acked runs when the client acks a configure.
func (w *Window) acked(serial uint32) {
	for i, r := range w.cfgs {
		if r.serial == serial {
			w.cfgs = w.cfgs[i+1:]
			break
		}
	}
	if w.resizeDirty && w.resizing && len(w.cfgs) == 0 {
		w.sendConfigure()
	}
}

func (w *Window) close() {
	wl.XdgToplevelClose(w.res)
}

func (w *Window) setActivated(a bool) {
	if w.activated == a {
		return
	}
	w.activated = a
	if w.xs.configured {
		w.sendConfigure()
	}
	w.frameChanged()
}

func (w *Window) setMaximized(m bool) {
	if w.maximized == m {
		if w.xs.configured {
			w.sendConfigure()
		}
		return
	}
	old := w.frameRect()
	w.applyMaximized(m)
	w.stateChanged(old)
}

// applyMaximized changes the state and the position, and asks nothing of the
// client yet: stateChanged does that.
func (w *Window) applyMaximized(m bool) {
	if m {
		w.restore = xywh(w.x, w.y, w.w, w.h)
		w.maximized = true
		if w.mapped {
			w.x, w.y = w.maxOrigin()
		}
	} else {
		w.maximized = false
		if w.restore.W() > 0 {
			w.cfgW, w.cfgH = w.restore.W(), w.restore.H()
			if w.mapped {
				w.x, w.y = w.restore.X0, w.restore.Y0
			}
		}
	}
}

// stateChanged tells the client and redraws after applyMaximized or
// applyFullscreen; old is the frame before.
func (w *Window) stateChanged(old Rect) {
	if w.xs.configured {
		w.sendConfigure()
	}
	if w.mapped {
		w.c.dmg.Add(old)
		w.c.dmg.Add(w.frameRect())
		w.c.scheduleFrame()
	}
}

func (w *Window) setFullscreen(f bool) {
	if w.fullscreen == f {
		if w.xs.configured {
			w.sendConfigure()
		}
		return
	}
	old := w.frameRect()
	w.applyFullscreen(f)
	w.stateChanged(old)
}

func (w *Window) applyFullscreen(f bool) {
	if f {
		w.restore = xywh(w.x, w.y, w.w, w.h)
		w.fullscreen = true
		if w.mapped {
			w.x, w.y = 0, 0
		}
	} else {
		w.fullscreen = false
		if w.restore.W() > 0 {
			w.cfgW, w.cfgH = w.restore.W(), w.restore.H()
			if w.mapped {
				w.x, w.y = w.restore.X0, w.restore.Y0
			}
		}
	}
}

func (w *Window) outputResized() {
	if w.maximized || w.fullscreen {
		if w.mapped {
			w.x, w.y = w.maxOrigin()
		}
		if w.xs.configured {
			w.sendConfigure()
		}
	}
}

// clampSize applies min/max size to a requested content size.
func (w *Window) clampSize(cw, ch int) (int, int) {
	if w.minW > 0 {
		cw = max(cw, w.minW)
	}
	if w.minH > 0 {
		ch = max(ch, w.minH)
	}
	if w.maxW > 0 {
		cw = min(cw, w.maxW)
	}
	if w.maxH > 0 {
		ch = min(ch, w.maxH)
	}
	return max(cw, 64), max(ch, 32)
}

// ---- stacking and focus (compositor level) ----

func (c *Compositor) raise(w *Window) {
	for i, q := range c.windows {
		if q == w {
			if i == len(c.windows)-1 {
				return
			}
			c.windows = append(append(c.windows[:i:i], c.windows[i+1:]...), w)
			break
		}
	}
	c.dmg.Add(w.frameRect())
	c.scheduleFrame()
}

func (c *Compositor) minimize(w *Window) {
	// no taskbar: a minimised window would be lost; keep it visible (documented limit)
}

// focusTop gives the focus to the topmost mapped window.
func (c *Compositor) focusTop() {
	for i := len(c.windows) - 1; i >= 0; i-- {
		if c.windows[i].mapped {
			c.seat.focusWindow(c.windows[i])
			return
		}
	}
	c.seat.focusWindow(nil)
}

// WindowInfo describes a toplevel for tests and the control socket.
type WindowInfo struct {
	ID           uint32 // stable while the window exists, never reused
	ParentID     uint32 // the window this one is a dialog of, or 0
	Title, AppID string
	X, Y, W, H   int
	// Rect is what a person sees as the window: the frame when we draw one,
	// otherwise the window geometry (without an application's own shadows).
	Rect                      image.Rectangle
	Active, Maximized, Mapped bool
	Fullscreen                bool
	ServerDecorated           bool
	Client                    string
	// PID is the process that owns the connection (0: unknown). LastUse grows
	// each time the window is given the keyboard.
	PID     int
	LastUse uint64
	Modal   bool // says it is a modal dialog of ParentID
}

func (w *Window) info() WindowInfo {
	wi := WindowInfo{ID: w.id, Title: w.title, AppID: w.appID, X: w.x, Y: w.y, W: w.w, H: w.h,
		Active: w.activated, Maximized: w.maximized, Fullscreen: w.fullscreen, Mapped: w.mapped,
		ServerDecorated: w.hasFrame(), Client: cs(w.s.cl).comm, PID: int(w.s.cl.PID), LastUse: w.useSeq, Modal: w.modal}
	r := w.visibleRect()
	wi.Rect = image.Rect(r.X0, r.Y0, r.X1, r.Y1)
	if w.parent != nil {
		wi.ParentID = w.parent.id
	}
	return wi
}

// Windows lists the toplevels, bottom to top.
func (c *Compositor) Windows() []WindowInfo {
	var out []WindowInfo
	c.Do(func() {
		for _, w := range c.windows {
			out = append(out, w.info())
		}
	})
	return out
}

// Counts reports object counts for leak tests.
func (c *Compositor) Counts() (clients, surfaces, windows, popups int) {
	c.Do(func() {
		clients, surfaces, windows, popups = c.srv.ClientCount(), len(c.surfaces), len(c.windows), len(c.popups)
	})
	return
}

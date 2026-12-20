package compositor

import (
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/keymaps"
	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// Linux input event codes used by the seat.
const (
	BtnLeft   = 0x110
	BtnRight  = 0x111
	BtnMiddle = 0x112
	BtnSide   = 0x113
	BtnExtra  = 0x114
)

type hitPart int

const (
	partNone hitPart = iota
	partClient
	partTitle
	partMax
	partClose
	partEdge
)

type hit struct {
	s      *Surface
	lx, ly int // surface-local
	win    *Window
	part   hitPart
	edges  uint32
}

type grabKind int

const (
	grabNone grabKind = iota
	grabMove
	grabResize
)

type grabState struct {
	kind   grabKind
	win    *Window
	sx, sy float64
	orig   Rect
	edges  uint32
}

// Seat is the one seat: pointer + keyboard.
type Seat struct {
	c *Compositor

	px, py         float64
	pfocus         *Surface // surface under the pointer
	buttons        map[uint32]bool
	btnSerial      uint32
	btnWin         *Window
	swallow        map[uint32]bool // buttons whose release we swallow
	grab           grabState
	inq            []inStep // what waits for a text input client: see imeOp
	lastTitleClick time.Time

	kfocus *Surface
	kwin   *Window
	keys   map[uint32]bool
	km     *keymaps.Layout
	ms     *keymaps.ModState
	group  uint32 // the locked group sent with the modifiers (a typed character of the second group)
	start  time.Time

	popupGrabs []*Popup
	drag       *dragState

	sel, prim *selSource

	cursorShape  uint32 // from the focused client's cursor-shape device (0: none)
	cursorSurf   *Surface
	cursorHot    [2]int
	cursorClient *wl.Client
	cursorHide   bool
	enterSerial  uint32
}

func newSeat(c *Compositor) *Seat {
	s := &Seat{c: c, buttons: map[uint32]bool{}, swallow: map[uint32]bool{}, keys: map[uint32]bool{}, start: time.Now()}
	s.km = c.loadLayout(c.cfg.Keymap)
	s.ms = s.km.NewModState()
	s.ms.SetLocked(modMod2) // NumLock on
	s.px, s.py = float64(c.w)/2, float64(c.h)/2
	return s
}

func (s *Seat) now() uint32 { return uint32(time.Since(s.start) / time.Millisecond) }

func (s *Seat) bind(r *wl.Resource) {
	r.Impl = &seatImpl{s: s}
	wl.WlSeatCapabilities(r, wl.WlSeat_Capability_Pointer|wl.WlSeat_Capability_Keyboard)
	wl.WlSeatName(r, "seat0")
}

type seatImpl struct {
	wl.WlSeatBase
	s *Seat
}

func (si *seatImpl) GetPointer(self *wl.Resource, id *wl.Resource) {
	st := cs(self.Client)
	st.pointers = append(st.pointers, id)
	id.Impl = &pointerImpl{s: si.s}
	id.OnDestroy = func() { st.pointers = removeRes(st.pointers, id) }
	if f := si.s.pfocus; f != nil && f.cl == self.Client {
		si.s.sendEnter(f)
	}
}

func (si *seatImpl) GetKeyboard(self *wl.Resource, id *wl.Resource) {
	st := cs(self.Client)
	st.keyboards = append(st.keyboards, id)
	id.Impl = &keyboardImpl{}
	id.OnDestroy = func() { st.keyboards = removeRes(st.keyboards, id) }
	si.s.sendKeymap(id)
	wl.WlKeyboardRepeatInfo(id, 25, 400)
	if f := si.s.kfocus; f != nil && f.cl == self.Client {
		si.s.kbEnter(id, f)
	}
}

func (si *seatImpl) GetTouch(self *wl.Resource, id *wl.Resource) {
	self.PostError(wl.WlSeat_Error_MissingCapability, "no touch")
}

func removeRes(l []*wl.Resource, r *wl.Resource) []*wl.Resource {
	for i, q := range l {
		if q == r {
			return append(l[:i], l[i+1:]...)
		}
	}
	return l
}

type keyboardImpl struct{ wl.WlKeyboardBase }

type pointerImpl struct {
	wl.WlPointerBase
	s *Seat
}

func (pi *pointerImpl) SetCursor(self *wl.Resource, serial uint32, surface *wl.Resource, hx, hy int32) {
	s := pi.s
	f := s.pfocus
	if f == nil || f.cl != self.Client || serial != s.enterSerial {
		return
	}
	s.cursorHide = surface == nil
	s.cursorShape = 0
	if surface != nil {
		surf := surface.Impl.(*surfaceImpl).s
		if surf.role != nil || !surf.roleFits(roleCursor) {
			if _, ok := surf.role.(*cursorRole); !ok {
				self.PostError(wl.WlPointer_Error_Role, "surface has another role")
				return
			}
		} else {
			surf.role = &cursorRole{s: surf, seat: s}
			surf.kind = roleCursor
			surf.cursor = true
		}
		s.cursorSurf = surf
		s.cursorHot = [2]int{clampCoord(hx), clampCoord(hy)}
		s.cursorClient = self.Client
	} else {
		s.cursorSurf = nil
	}
	s.updateCursor()
}

// ---- outputs of the focus ----

func (s *Seat) outputs() []*wl.Resource {
	var all []*wl.Resource
	for cl := range s.c.srvClients() {
		all = append(all, cs(cl).outputs...)
	}
	return all
}

func (c *Compositor) srvClients() map[*wl.Client]struct{} {
	out := map[*wl.Client]struct{}{}
	for s := range c.surfaces {
		out[s.cl] = struct{}{}
	}
	return out
}

func (s *Seat) clientGone(cl *wl.Client) {
	if d := s.drag; d != nil && d.originCl == cl {
		d.abort()
	}
	if s.cursorClient == cl {
		s.cursorClient = nil
		s.cursorSurf = nil
	}
	if s.sel != nil && s.sel.cl == cl {
		s.sel = nil
		s.broadcastSelection(false)
	}
	if s.prim != nil && s.prim.cl == cl {
		s.prim = nil
		s.broadcastSelection(true)
	}
}

func (s *Seat) clampPointer() {
	s.px = clampF(s.px, 0, float64(s.c.w-1))
	s.py = clampF(s.py, 0, float64(s.c.h-1))
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---- hit testing ----

func (s *Seat) hitTest(x, y int) hit {
	c := s.c
	grabCl := s.grabClient()
	for i := len(c.popups) - 1; i >= 0; i-- {
		p := c.popups[i]
		if !p.mapped {
			continue
		}
		if grabCl != nil && p.s.cl != grabCl {
			continue
		}
		ox, oy, ok := p.s.screenOrigin()
		if !ok {
			continue
		}
		if t, lx, ly := p.s.hit(x-ox, y-oy); t != nil {
			return hit{s: t, lx: lx, ly: ly, win: p.rootWindow(), part: partClient}
		}
	}
	for i := len(c.windows) - 1; i >= 0; i-- {
		w := c.windows[i]
		if !w.mapped {
			continue
		}
		if grabCl != nil && w.s.cl != grabCl {
			if w.frameRect().Contains(x, y) {
				return hit{win: w, part: partNone}
			}
			continue
		}
		if w.hasFrame() {
			fr := w.frameRect()
			if !fr.Contains(x, y) {
				continue
			}
			if !w.contentRect().Contains(x, y) {
				return w.hitFrame(x, y)
			}
		}
		ox, oy, ok := w.s.screenOrigin()
		if !ok {
			continue
		}
		if t, lx, ly := w.s.hit(x-ox, y-oy); t != nil {
			return hit{s: t, lx: lx, ly: ly, win: w, part: partClient}
		}
	}
	return hit{}
}

func (s *Seat) grabClient() *wl.Client {
	if len(s.popupGrabs) == 0 {
		return nil
	}
	return s.popupGrabs[0].s.cl
}

func (w *Window) hitFrame(x, y int) hit {
	fr := w.frameRect()
	const corner = 14
	var e uint32
	if x < fr.X0+borderW+1 {
		e |= wl.XdgToplevel_ResizeEdge_Left
	}
	if x >= fr.X1-borderW-1 {
		e |= wl.XdgToplevel_ResizeEdge_Right
	}
	if y < fr.Y0+borderW {
		e |= wl.XdgToplevel_ResizeEdge_Top
	}
	if y >= fr.Y1-borderW-1 {
		e |= wl.XdgToplevel_ResizeEdge_Bottom
	}
	if e == 0 { // corners reach into the title bar
		if y < fr.Y0+corner && x < fr.X0+corner {
			e = wl.XdgToplevel_ResizeEdge_TopLeft
		} else if y < fr.Y0+corner && x >= fr.X1-corner {
			e = wl.XdgToplevel_ResizeEdge_TopRight
		}
	}
	if e != 0 && !w.maximized {
		return hit{win: w, part: partEdge, edges: e}
	}
	if y >= fr.Y0+borderW && y < fr.Y0+borderW+titleH {
		right := fr.X1 - borderW
		if x >= right-btnW {
			return hit{win: w, part: partClose}
		}
		if x >= right-2*btnW {
			return hit{win: w, part: partMax}
		}
		return hit{win: w, part: partTitle}
	}
	return hit{win: w, part: partNone}
}

// ---- pointer ----

func (s *Seat) sendEnter(f *Surface) {
	ox, oy, ok := f.screenOrigin()
	if !ok {
		ox, oy = 0, 0
	}
	s.enterSerial = s.c.nextSerial()
	for _, p := range cs(f.cl).pointers {
		wl.WlPointerEnter(p, s.enterSerial, f.res, s.px-float64(ox), s.py-float64(oy))
		sendFrame(p)
	}
}

func sendFrame(p *wl.Resource) { wl.WlPointerFrame(p) }

func (s *Seat) setPointerFocus(h hit) {
	nf := h.s
	if nf == s.pfocus {
		return
	}
	if old := s.pfocus; old != nil {
		serial := s.c.nextSerial()
		for _, p := range cs(old.cl).pointers {
			wl.WlPointerLeave(p, serial, old.res)
			sendFrame(p)
		}
	}
	s.pfocus = nf
	s.cursorSurf, s.cursorShape, s.cursorHide = nil, 0, false
	if nf != nil {
		s.sendEnter(nf)
	}
	s.updateCursor()
}

// PointerMotion moves the pointer to screen coordinates.
func (c *Compositor) PointerMotion(x, y int) {
	c.Post(func() { c.seat.motion(float64(x), float64(y)) })
}

func (s *Seat) motion(x, y float64) {
	s.px, s.py = x, y
	s.clampPointer()
	if s.drag != nil {
		s.drag.motion()
		return
	}
	switch s.grab.kind {
	case grabMove:
		s.moveGrab()
		s.c.fireTextInput() // a moved window moves its text field
		return
	case grabResize:
		s.resizeGrab()
		s.c.fireTextInput()
		return
	}
	var h hit
	if len(s.buttons) > 0 && s.pfocus != nil {
		// implicit grab: keep the surface that got the press
		h = hit{s: s.pfocus}
		if ox, oy, ok := s.pfocus.screenOrigin(); ok {
			h.lx, h.ly = int(s.px)-ox, int(s.py)-oy
		}
	} else {
		h = s.hitTest(int(s.px), int(s.py))
		s.setPointerFocus(h)
		s.setHoverCursor(h)
		s.hover(h)
	}
	if s.pfocus != nil {
		ox, oy, ok := s.pfocus.screenOrigin()
		if ok {
			t := s.now()
			for _, p := range cs(s.pfocus.cl).pointers {
				wl.WlPointerMotion(p, t, s.px-float64(ox), s.py-float64(oy))
				sendFrame(p)
			}
		}
	}
}

// hover updates button highlight in the frame.
func (s *Seat) hover(h hit) {
	for _, w := range s.c.windows {
		nb := 0
		if w == h.win {
			switch h.part {
			case partMax:
				nb = 1
			case partClose:
				nb = 2
			}
		}
		if w.hoverBtn != nb {
			w.hoverBtn = nb
			w.frameChanged()
		}
	}
}

func (s *Seat) setHoverCursor(h hit) {
	if h.s != nil {
		return
	}
	s.cursorSurf = nil
	s.cursorShape = 0
	s.cursorHide = false
	if h.part == partEdge {
		s.cursorShape = edgeShape(h.edges)
	}
	s.updateCursor()
}

func edgeShape(e uint32) uint32 {
	switch e {
	case wl.XdgToplevel_ResizeEdge_Top:
		return 19
	case wl.XdgToplevel_ResizeEdge_Bottom:
		return 22
	case wl.XdgToplevel_ResizeEdge_Left:
		return 25
	case wl.XdgToplevel_ResizeEdge_Right:
		return 18
	case wl.XdgToplevel_ResizeEdge_TopLeft:
		return 21
	case wl.XdgToplevel_ResizeEdge_TopRight:
		return 20
	case wl.XdgToplevel_ResizeEdge_BottomLeft:
		return 24
	case wl.XdgToplevel_ResizeEdge_BottomRight:
		return 23
	}
	return 1
}

// PointerButton presses or releases a Linux button code.
func (c *Compositor) PointerButton(code uint32, pressed bool) {
	c.Post(func() { c.seat.button(code, pressed) })
}

func (s *Seat) button(code uint32, pressed bool) {
	c := s.c
	if d := s.drag; d != nil {
		// the buttons belong to the drag; it ends when the last one goes up
		if pressed {
			s.buttons[code] = true
			s.swallow[code] = true
		} else if s.buttons[code] || s.swallow[code] {
			delete(s.buttons, code)
			delete(s.swallow, code)
			if len(s.buttons) == 0 {
				d.release()
			}
		}
		return
	}
	if !pressed {
		if !s.buttons[code] && !s.swallow[code] {
			return
		}
		delete(s.buttons, code)
		if s.grab.kind != grabNone {
			gw := s.grab.win
			s.grab = grabState{}
			delete(s.swallow, code)
			s.endGrabState(gw)
			if len(s.buttons) == 0 {
				h := s.hitTest(int(s.px), int(s.py))
				s.setPointerFocus(h)
				s.setHoverCursor(h)
			}
			return
		}
		if s.swallow[code] {
			delete(s.swallow, code)
			return
		}
		if s.pfocus != nil {
			serial := c.nextSerial()
			t := s.now()
			for _, p := range cs(s.pfocus.cl).pointers {
				wl.WlPointerButton(p, serial, t, code, wl.WlPointer_ButtonState_Released)
				sendFrame(p)
			}
		}
		if len(s.buttons) == 0 {
			h := s.hitTest(int(s.px), int(s.py))
			s.setPointerFocus(h)
		}
		return
	}
	h := s.hitTest(int(s.px), int(s.py))
	if len(s.popupGrabs) > 0 {
		gc := s.grabClient()
		if h.s == nil || h.s.cl != gc {
			s.dismissPopups()
			s.swallow[code] = true
			s.buttons[code] = true
			return
		}
	}
	if len(s.buttons) == 0 {
		s.setPointerFocus(h)
	}
	s.buttons[code] = true
	if h.win != nil && h.part != partNone && h.win != s.kwin && !(h.s != nil && s.isPopupSurface(h.s)) {
		c.raise(h.win)
		s.focusWindow(h.win)
	}
	switch h.part {
	case partTitle, partEdge, partMax, partClose:
		w := h.win
		switch h.part {
		case partClose:
			s.swallow[code] = true
			if code == BtnLeft {
				w.close()
			}
		case partMax:
			s.swallow[code] = true
			if code == BtnLeft {
				w.setMaximized(!w.maximized)
			}
		case partTitle:
			s.swallow[code] = true
			if code != BtnLeft {
				return
			}
			now := time.Now()
			if now.Sub(s.lastTitleClick) < 400*time.Millisecond {
				w.setMaximized(!w.maximized)
				s.lastTitleClick = time.Time{}
				return
			}
			s.lastTitleClick = now
			if !w.maximized && !w.fullscreen {
				s.startMove(w)
			}
		case partEdge:
			s.swallow[code] = true
			if code == BtnLeft {
				s.startResize(w, h.edges)
			}
		}
		return
	case partNone:
		s.swallow[code] = true
		return
	}
	if s.pfocus != nil {
		serial := c.nextSerial()
		s.btnSerial = serial
		s.btnWin = h.win
		t := s.now()
		for _, p := range cs(s.pfocus.cl).pointers {
			wl.WlPointerButton(p, serial, t, code, wl.WlPointer_ButtonState_Pressed)
			sendFrame(p)
		}
	}
}

func (s *Seat) isPopupSurface(x *Surface) bool {
	_, ok := x.root().role.(*Popup)
	return ok
}

// PointerScroll scrolls by wheel steps (positive: down/right), each step is
// one notch.
func (c *Compositor) PointerScroll(dx, dy int) {
	c.Post(func() { c.seat.scroll(dx, dy) })
}

func (s *Seat) scroll(dx, dy int) {
	f := s.pfocus
	if f == nil {
		return
	}
	t := s.now()
	for _, p := range cs(f.cl).pointers {
		send := func(axis uint32, steps int) {
			if steps == 0 {
				return
			}
			wl.WlPointerAxisSource(p, wl.WlPointer_AxisSource_Wheel)
			wl.WlPointerAxis(p, t, axis, float64(steps)*15)
			if p.Version >= 8 {
				wl.WlPointerAxisValue120(p, axis, int32(steps)*120)
			} else {
				wl.WlPointerAxisDiscrete(p, axis, int32(steps))
			}
		}
		send(wl.WlPointer_Axis_VerticalScroll, dy)
		send(wl.WlPointer_Axis_HorizontalScroll, dx)
		sendFrame(p)
	}
}

// ---- popups ----

func (s *Seat) popupMapped(p *Popup) {
	if p.grab {
		s.popupGrabs = append(s.popupGrabs, p)
		s.setKeyboardFocus(p.s)
	}
}

func (s *Seat) popupGone(p *Popup) {
	for i, q := range s.popupGrabs {
		if q == p {
			s.popupGrabs = append(s.popupGrabs[:i], s.popupGrabs[i+1:]...)
			break
		}
	}
	if s.pfocus != nil && s.pfocus.root() == p.s {
		s.pfocus = nil
	}
	if s.kfocus == p.s {
		if n := len(s.popupGrabs); n > 0 {
			s.setKeyboardFocus(s.popupGrabs[n-1].s)
		} else if s.kwin != nil {
			s.setKeyboardFocus(s.kwin.s)
		} else {
			s.setKeyboardFocus(nil)
		}
	}
}

func (s *Seat) dismissPopups() {
	grabs := append([]*Popup(nil), s.popupGrabs...)
	for i := len(grabs) - 1; i >= 0; i-- {
		grabs[i].dismiss()
	}
	s.popupGrabs = nil
	if s.kwin != nil {
		s.setKeyboardFocus(s.kwin.s)
	}
}

func (s *Seat) windowGone(w *Window) {
	if s.kwin == w {
		s.kwin = nil
		if s.kfocus != nil && s.kfocus.root() == w.s {
			s.setKeyboardFocus(nil)
		}
	}
	if s.grab.win == w {
		s.grab = grabState{}
	}
	if s.btnWin == w {
		s.btnWin = nil
	}
	if s.pfocus != nil && s.pfocus.root() == w.s {
		s.pfocus = nil
	}
}

func (s *Seat) surfaceGone(x *Surface) {
	if d := s.drag; d != nil {
		if d.target == x {
			d.target, d.devs, d.offers, d.cur = nil, nil, nil, nil
			d.mime, d.chosen = "", 0
		}
		if d.icon == x {
			d.icon = nil
		}
	}
	if s.pfocus == x {
		s.pfocus = nil
	}
	if s.kfocus == x {
		s.kfocus = nil
	}
	if s.cursorSurf == x {
		s.cursorSurf = nil
		s.updateCursor()
	}
	if s.pfocus == nil && s.grab.kind == grabNone {
		s.c.later(func() {
			if len(s.buttons) == 0 {
				h := s.hitTest(int(s.px), int(s.py))
				s.setPointerFocus(h)
				s.setHoverCursor(h)
			}
		})
	}
}

// ---- interactive move and resize ----

func (s *Seat) validSerial(w *Window, serial uint32) bool {
	return serial == s.btnSerial && s.btnWin == w && len(s.buttons) > 0
}

func (s *Seat) beginMove(w *Window, serial uint32) {
	if !s.validSerial(w, serial) || w.maximized || w.fullscreen {
		return
	}
	s.startMove(w)
}

func (s *Seat) startMove(w *Window) {
	s.grab = grabState{kind: grabMove, win: w, sx: s.px, sy: s.py, orig: w.contentRect()}
	s.setPointerFocus(hit{})
}

func (s *Seat) beginResize(w *Window, serial uint32, edges uint32) {
	if !s.validSerial(w, serial) || w.maximized || w.fullscreen || edges > 10 || edges == 0 {
		return
	}
	s.startResize(w, edges)
}

func (s *Seat) startResize(w *Window, edges uint32) {
	s.grab = grabState{kind: grabResize, win: w, sx: s.px, sy: s.py, orig: w.contentRect(), edges: edges}
	w.resizing = true
	w.resizeEdges = edges
	w.anchorX, w.anchorY = w.x+w.w, w.y+w.h
	s.setPointerFocus(hit{})
	s.cursorShape = edgeShape(edges)
	s.updateCursor()
}

func (s *Seat) moveGrab() {
	g := s.grab
	w := g.win
	nx := g.orig.X0 + int(s.px-g.sx)
	ny := g.orig.Y0 + int(s.py-g.sy)
	// keep the title bar reachable
	ny = max(ny, titleH+borderW)
	ny = min(ny, s.c.h-8)
	nx = max(nx, 40-w.w)
	nx = min(nx, s.c.w-40)
	if nx == w.x && ny == w.y {
		return
	}
	old := w.frameRect()
	w.x, w.y = nx, ny
	s.c.dmg.Add(old)
	s.c.dmg.Add(w.frameRect())
	s.c.scheduleFrame()
}

func (s *Seat) resizeGrab() {
	g := s.grab
	w := g.win
	dx, dy := int(s.px-g.sx), int(s.py-g.sy)
	nw, nh := g.orig.W(), g.orig.H()
	if g.edges&wl.XdgToplevel_ResizeEdge_Right != 0 {
		nw += dx
	}
	if g.edges&wl.XdgToplevel_ResizeEdge_Left != 0 {
		nw -= dx
	}
	if g.edges&wl.XdgToplevel_ResizeEdge_Bottom != 0 {
		nh += dy
	}
	if g.edges&wl.XdgToplevel_ResizeEdge_Top != 0 {
		nh -= dy
	}
	nw, nh = w.clampSize(nw, nh)
	if nw == w.cfgW && nh == w.cfgH {
		return
	}
	w.cfgW, w.cfgH = nw, nh
	if len(w.cfgs) == 0 {
		w.sendConfigure()
	} else {
		w.resizeDirty = true
	}
}

// endResize clears the resizing state after the grab.
func (s *Seat) endGrabState(w *Window) {
	if w != nil && w.resizing {
		w.resizing = false
		if w.xs.configured {
			w.sendConfigure()
		}
	}
}

// ---- window focus ----

func (s *Seat) focusWindow(w *Window) {
	if s.kwin == w {
		if w != nil {
			// asking for the window that has it is a use
			s.c.useSeq++
			w.useSeq = s.c.useSeq
		}
		if w != nil && s.kfocus == nil {
			s.setKeyboardFocus(w.s)
		}
		return
	}
	if s.kwin != nil {
		s.kwin.setActivated(false)
	}
	s.kwin = w
	if w != nil {
		s.c.useSeq++
		w.useSeq = s.c.useSeq
		w.setActivated(true)
		if len(s.popupGrabs) == 0 {
			s.setKeyboardFocus(w.s)
		}
	} else if len(s.popupGrabs) == 0 {
		s.setKeyboardFocus(nil)
	}
}

// FocusWindowAt focuses (and raises) the window under a screen point.
func (c *Compositor) FocusNext() {
	c.Post(func() {
		n := len(c.windows)
		if n < 2 {
			return
		}
		c.raise(c.windows[0])
		c.focusTop()
	})
}

func (s *Seat) updateCursor() {
	c := s.c
	var cur *Cursor
	switch {
	case s.drag != nil:
		cur = s.dragCursor()
	case s.cursorSurf != nil && s.cursorSurf.bw > 0:
		cur = cursorFromSurface(s.cursorSurf, s.cursorHot[0], s.cursorHot[1])
	case s.cursorHide && s.pfocus != nil:
		cur = &Cursor{W: 1, H: 1, Pix: []uint32{0}}
	case s.cursorShape != 0:
		cur = builtinCursor(s.cursorShape)
	default:
		cur = builtinCursor(1)
	}
	c.setCursor(cur)
}

func (c *Compositor) setCursor(cur *Cursor) {
	c.curCursor = cur
	if c.sink != nil {
		c.sink.SetCursor(cur)
	}
}

// cursorRole is the role of a cursor surface.
type cursorRole struct {
	s    *Surface
	seat *Seat
}

func (cr *cursorRole) committed(s *Surface) {
	if cr.seat.cursorSurf == s {
		cr.seat.updateCursor()
	}
}

func (cr *cursorRole) offsetBy(dx, dy int) {
	cr.seat.cursorHot[0] -= dx
	cr.seat.cursorHot[1] -= dy
}

func (cr *cursorRole) surfaceGone() {}

func cursorFromSurface(s *Surface, hx, hy int) *Cursor {
	w, h := s.size()
	if w <= 0 || h <= 0 || w > 256 || h > 256 || s.pix == nil {
		return builtinCursor(1)
	}
	cur := &Cursor{W: w, H: h, HotX: hx, HotY: hy, Pix: make([]uint32, w*h)}
	sc := s.scale
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			sx, sy := min(x*sc, s.bw-1), min(y*sc, s.bh-1)
			p := s.pix[sy*s.bw+sx]
			if s.opaque {
				p |= 0xff000000
			}
			cur.Pix[y*w+x] = unpremultiply(p)
		}
	}
	return cur
}

func unpremultiply(p uint32) uint32 {
	a := p >> 24
	if a == 0 || a == 255 {
		return p
	}
	r := min((p>>16&255)*255/a, 255)
	g := min((p>>8&255)*255/a, 255)
	b := min((p&255)*255/a, 255)
	return a<<24 | r<<16 | g<<8 | b
}

package compositor

import (
	"encoding/binary"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

type wmBaseImpl struct {
	wl.XdgWmBaseBase
	c *Compositor
}

func (w *wmBaseImpl) CreatePositioner(self *wl.Resource, id *wl.Resource) {
	id.Impl = &positioner{}
}

func (w *wmBaseImpl) Pong(self *wl.Resource, serial uint32) {}

// xdgSurface is the xdg_surface of a wl_surface.
type xdgSurface struct {
	wl.XdgSurfaceBase
	c          *Compositor
	s          *Surface
	res        *wl.Resource
	win        *Window
	popup      *Popup
	geo        Rect // applied window geometry (valid when hasGeo)
	hasGeo     bool
	pgeo       Rect
	pgeoOK     bool
	configured bool // initial configure sent
	acked      bool // client acked at least one configure
	lastSerial uint32
	ackSerial  uint32
}

func (w *wmBaseImpl) GetXdgSurface(self *wl.Resource, id, surface *wl.Resource) {
	s := surface.Impl.(*surfaceImpl).s
	if s.xdg != nil || s.role != nil || s.bw > 0 || !(s.roleFits(roleToplevel) || s.roleFits(rolePopup)) {
		self.PostError(wl.XdgWmBase_Error_Role, "surface already has a role or buffer")
		return
	}
	xs := &xdgSurface{c: w.c, s: s, res: id}
	s.xdg = xs
	id.Impl = xs
	id.OnDestroy = func() {
		// destroying the xdg_surface before its role is a client error; be lenient
		s.xdg = nil
	}
}

// unmapped is what destroying the role object does to the xdg_surface and its
// wl_surface (xdg-shell, "unmapping"): the buffer is gone, the committed and
// pending state start over and the next role object waits for a first
// configure again, so a surface that is given a role again is like a new one.
func (x *xdgSurface) unmapped() {
	s := x.s
	if _, live := x.c.surfaces[s]; !live {
		return
	}
	s.setStore(0)
	s.pix, s.bw, s.bh = nil, 0, 0
	s.mapped = false
	s.cache = nil
	s.pend = surfPending{scale: 1}
	x.configured, x.acked, x.hasGeo, x.pgeoOK = false, false, false, false
	x.lastSerial, x.ackSerial = 0, 0
}

func (x *xdgSurface) SetWindowGeometry(self *wl.Resource, gx, gy, w, h int32) {
	if w <= 0 || h <= 0 {
		self.PostError(wl.XdgSurface_Error_InvalidSize, "bad geometry")
		return
	}
	x.pgeo = xywh(clampCoord(gx), clampCoord(gy), clampCoord(w), clampCoord(h))
	x.pgeoOK = true
}

func (x *xdgSurface) AckConfigure(self *wl.Resource, serial uint32) {
	x.acked = true
	x.ackSerial = serial
	if x.win != nil {
		x.win.acked(serial)
	}
}

// geoRect is the window geometry in surface coordinates.
func (x *xdgSurface) geoRect() Rect {
	if x.hasGeo {
		return x.geo
	}
	return x.s.bounds()
}

func (x *xdgSurface) sendConfigure() uint32 {
	serial := x.c.nextSerial()
	x.lastSerial = serial
	wl.XdgSurfaceConfigure(x.res, serial)
	return serial
}

// committed is called for every commit of the wl_surface with this xdg_surface.
func (x *xdgSurface) commitGeometry() {
	if x.pgeoOK {
		x.geo, x.hasGeo = x.pgeo, true
	}
}

// ---- toplevels ----

func (x *xdgSurface) GetToplevel(self *wl.Resource, id *wl.Resource) {
	if x.s.role != nil || x.win != nil || !x.s.roleFits(roleToplevel) {
		self.PostError(wl.XdgWmBase_Error_Role, "surface already has a role")
		return
	}
	x.c.newWindow(x, id)
}

// xdg_wm_dialog_v1: a toplevel that says it is a modal dialog of its parent
// (GTK 4 and Qt 6 do, for dialogs that block their window). Whether a window
// is modal decides who gets the keyboard when its parent is switched to.
type wmDialogImpl struct {
	wl.XdgWmDialogV1Base
	c *Compositor
}

type dialogImpl struct {
	wl.XdgDialogV1Base
	w *Window
}

func (d *wmDialogImpl) GetXdgDialog(self *wl.Resource, id, toplevel *wl.Resource) {
	t, ok := toplevel.Impl.(*toplevelImpl)
	if !ok {
		return
	}
	if t.w.dialog != nil {
		self.PostError(wl.XdgWmDialogV1_Error_AlreadyUsed, "the toplevel already has a dialog object")
		return
	}
	t.w.dialog = id
	id.Impl = &dialogImpl{w: t.w}
	id.OnDestroy = func() {
		if t.w.dialog == id {
			t.w.dialog, t.w.modal = nil, false
		}
	}
}

func (d *dialogImpl) SetModal(self *wl.Resource)   { d.w.modal = true }
func (d *dialogImpl) UnsetModal(self *wl.Resource) { d.w.modal = false }

type toplevelImpl struct {
	wl.XdgToplevelBase
	w *Window
}

func (t *toplevelImpl) SetParent(self *wl.Resource, parent *wl.Resource) {
	if parent == nil {
		t.w.parent = nil
		return
	}
	if ti, ok := parent.Impl.(*toplevelImpl); ok && ti.w != t.w {
		t.w.parent = ti.w
	}
}
func (t *toplevelImpl) SetTitle(self *wl.Resource, title string) {
	if len(title) > 512 {
		title = title[:512]
	}
	t.w.setTitle(title)
}
func (t *toplevelImpl) SetAppId(self *wl.Resource, id string) { t.w.appID = id }
func (t *toplevelImpl) Move(self *wl.Resource, seat *wl.Resource, serial uint32) {
	t.w.c.seat.beginMove(t.w, serial)
}
func (t *toplevelImpl) Resize(self *wl.Resource, seat *wl.Resource, serial uint32, edges uint32) {
	t.w.c.seat.beginResize(t.w, serial, edges)
}
func (t *toplevelImpl) SetMaxSize(self *wl.Resource, w, h int32) {
	if w < 0 || h < 0 {
		self.PostError(wl.XdgToplevel_Error_InvalidSize, "negative size")
		return
	}
	t.w.maxW, t.w.maxH = int(w), int(h)
}
func (t *toplevelImpl) SetMinSize(self *wl.Resource, w, h int32) {
	if w < 0 || h < 0 {
		self.PostError(wl.XdgToplevel_Error_InvalidSize, "negative size")
		return
	}
	t.w.minW, t.w.minH = int(w), int(h)
}
func (t *toplevelImpl) SetMaximized(self *wl.Resource)   { t.w.setMaximized(true) }
func (t *toplevelImpl) UnsetMaximized(self *wl.Resource) { t.w.setMaximized(false) }
func (t *toplevelImpl) SetFullscreen(self *wl.Resource, out *wl.Resource) {
	t.w.setFullscreen(true)
}
func (t *toplevelImpl) UnsetFullscreen(self *wl.Resource) { t.w.setFullscreen(false) }
func (t *toplevelImpl) SetMinimized(self *wl.Resource)    { t.w.c.minimize(t.w) }
func (t *toplevelImpl) ShowWindowMenu(self *wl.Resource, seat *wl.Resource, serial uint32, x, y int32) {
}

func statesArray(states ...uint32) []byte {
	b := make([]byte, 0, 4*len(states))
	for _, s := range states {
		b = binary.LittleEndian.AppendUint32(b, s)
	}
	return b
}

// ---- positioner ----

type positioner struct {
	wl.XdgPositionerBase
	w, h       int
	anchorRect Rect
	anchor     uint32
	gravity    uint32
	adjust     uint32
	offX, offY int
	reactive   bool
}

func (p *positioner) SetSize(self *wl.Resource, w, h int32) {
	if w <= 0 || h <= 0 {
		self.PostError(wl.XdgPositioner_Error_InvalidInput, "bad size")
		return
	}
	p.w, p.h = clampCoord(w), clampCoord(h)
}
func (p *positioner) SetAnchorRect(self *wl.Resource, x, y, w, h int32) {
	if w < 0 || h < 0 {
		self.PostError(wl.XdgPositioner_Error_InvalidInput, "bad anchor rect")
		return
	}
	p.anchorRect = xywh(clampCoord(x), clampCoord(y), clampCoord(w), clampCoord(h))
}
func (p *positioner) SetAnchor(self *wl.Resource, a uint32) {
	if a > 8 {
		self.PostError(wl.XdgPositioner_Error_InvalidInput, "bad anchor")
		return
	}
	p.anchor = a
}
func (p *positioner) SetGravity(self *wl.Resource, g uint32) {
	if g > 8 {
		self.PostError(wl.XdgPositioner_Error_InvalidInput, "bad gravity")
		return
	}
	p.gravity = g
}
func (p *positioner) SetConstraintAdjustment(self *wl.Resource, a uint32) { p.adjust = a }
func (p *positioner) SetOffset(self *wl.Resource, x, y int32) {
	p.offX, p.offY = clampCoord(x), clampCoord(y)
}
func (p *positioner) SetReactive(self *wl.Resource) { p.reactive = true }

// edge decomposition of anchor/gravity values: -1, 0, +1 for x and y.
func edgeDirs(v uint32) (int, int) {
	switch v {
	case wl.XdgPositioner_Anchor_Top:
		return 0, -1
	case wl.XdgPositioner_Anchor_Bottom:
		return 0, 1
	case wl.XdgPositioner_Anchor_Left:
		return -1, 0
	case wl.XdgPositioner_Anchor_Right:
		return 1, 0
	case wl.XdgPositioner_Anchor_TopLeft:
		return -1, -1
	case wl.XdgPositioner_Anchor_BottomLeft:
		return -1, 1
	case wl.XdgPositioner_Anchor_TopRight:
		return 1, -1
	case wl.XdgPositioner_Anchor_BottomRight:
		return 1, 1
	}
	return 0, 0
}

// place computes the popup rectangle relative to the parent geometry origin,
// before constraints, with the given anchor/gravity directions.
func (p *positioner) place(ax, ay, gx, gy int) Rect {
	var px, py int
	switch ax {
	case -1:
		px = p.anchorRect.X0
	case 1:
		px = p.anchorRect.X1
	default:
		px = (p.anchorRect.X0 + p.anchorRect.X1) / 2
	}
	switch ay {
	case -1:
		py = p.anchorRect.Y0
	case 1:
		py = p.anchorRect.Y1
	default:
		py = (p.anchorRect.Y0 + p.anchorRect.Y1) / 2
	}
	x, y := px, py
	switch gx {
	case -1:
		x -= p.w
	case 0:
		x -= p.w / 2
	}
	switch gy {
	case -1:
		y -= p.h
	case 0:
		y -= p.h / 2
	}
	x += p.offX
	y += p.offY
	return xywh(x, y, p.w, p.h)
}

// constrain applies constraint_adjustment against bounds, which is given
// relative to the parent geometry origin.
func (p *positioner) constrain(bounds Rect) Rect {
	ax, ay := edgeDirs(p.anchor)
	gx, gy := edgeDirs(p.gravity)
	r := p.place(ax, ay, gx, gy)
	adj := p.adjust
	overX := func(r Rect) bool { return r.X0 < bounds.X0 || r.X1 > bounds.X1 }
	overY := func(r Rect) bool { return r.Y0 < bounds.Y0 || r.Y1 > bounds.Y1 }
	if overX(r) && adj&wl.XdgPositioner_ConstraintAdjustment_FlipX != 0 {
		if f := p.place(-ax, ay, -gx, gy); !overX(f) {
			r = Rect{f.X0, r.Y0, f.X1, r.Y1}
			ax, gx = -ax, -gx
		}
	}
	if overY(r) && adj&wl.XdgPositioner_ConstraintAdjustment_FlipY != 0 {
		if f := p.place(ax, -ay, gx, -gy); !overY(f) {
			r = Rect{r.X0, f.Y0, r.X1, f.Y1}
		}
	}
	if overX(r) && adj&wl.XdgPositioner_ConstraintAdjustment_SlideX != 0 {
		if r.X1 > bounds.X1 {
			d := r.X1 - bounds.X1
			r.X0 -= d
			r.X1 -= d
		}
		if r.X0 < bounds.X0 {
			d := bounds.X0 - r.X0
			r.X0 += d
			r.X1 += d
		}
	}
	if overY(r) && adj&wl.XdgPositioner_ConstraintAdjustment_SlideY != 0 {
		if r.Y1 > bounds.Y1 {
			d := r.Y1 - bounds.Y1
			r.Y0 -= d
			r.Y1 -= d
		}
		if r.Y0 < bounds.Y0 {
			d := bounds.Y0 - r.Y0
			r.Y0 += d
			r.Y1 += d
		}
	}
	if overX(r) && adj&wl.XdgPositioner_ConstraintAdjustment_ResizeX != 0 {
		r.X0 = max(r.X0, bounds.X0)
		r.X1 = min(r.X1, bounds.X1)
		if r.X1 <= r.X0 {
			r.X1 = r.X0 + 1
		}
	}
	if overY(r) && adj&wl.XdgPositioner_ConstraintAdjustment_ResizeY != 0 {
		r.Y0 = max(r.Y0, bounds.Y0)
		r.Y1 = min(r.Y1, bounds.Y1)
		if r.Y1 <= r.Y0 {
			r.Y1 = r.Y0 + 1
		}
	}
	return r
}

// ---- popups ----

// Popup is an xdg_popup.
type Popup struct {
	wl.XdgPopupBase
	c      *Compositor
	xs     *xdgSurface
	s      *Surface
	res    *wl.Resource
	parent *xdgSurface
	pos    positioner
	rect   Rect // relative to the parent's geometry origin
	grab   bool
	mapped bool
	done   bool
}

func (x *xdgSurface) GetPopup(self *wl.Resource, id, parent, pos *wl.Resource) {
	if x.s.role != nil || x.popup != nil || !x.s.roleFits(rolePopup) {
		self.PostError(wl.XdgWmBase_Error_Role, "surface already has a role")
		return
	}
	var ps *xdgSurface
	if parent != nil {
		ps, _ = parent.Impl.(*xdgSurface)
	}
	if ps == nil {
		self.PostError(wl.XdgWmBase_Error_InvalidPopupParent, "popup needs a parent")
		return
	}
	pi, ok := pos.Impl.(*positioner)
	if !ok || pi.w == 0 || pi.h == 0 {
		self.PostError(wl.XdgWmBase_Error_InvalidPositioner, "incomplete positioner")
		return
	}
	p := &Popup{c: x.c, xs: x, s: x.s, res: id, parent: ps, pos: *pi}
	x.popup = p
	x.s.role = p
	x.s.kind = rolePopup
	id.Impl = p
	id.OnDestroy = p.destroyed
	x.c.popups = append(x.c.popups, p)
	p.rect = p.compute()
}

func (p *Popup) rootWindow() *Window {
	xs := p.parent
	for i := 0; xs != nil && i < 64; i++ {
		if xs.win != nil {
			return xs.win
		}
		if xs.popup != nil {
			xs = xs.popup.parent
			continue
		}
		break
	}
	return nil
}

// parentOrigin is the screen position of the parent's geometry origin.
func (p *Popup) parentOrigin() (int, int, bool) {
	ox, oy, ok := p.parent.s.screenOrigin()
	if !ok {
		return 0, 0, false
	}
	g := p.parent.geoRect()
	return ox + g.X0, oy + g.Y0, true
}

func (p *Popup) compute() Rect {
	ox, oy, ok := p.parentOrigin()
	if !ok {
		ax, ay := edgeDirs(p.pos.anchor)
		gx, gy := edgeDirs(p.pos.gravity)
		return p.pos.place(ax, ay, gx, gy)
	}
	bounds := Rect{-ox, -oy, p.c.w - ox, p.c.h - oy}
	return p.pos.constrain(bounds)
}

func (p *Popup) surfaceOrigin() (int, int, bool) {
	if !p.mapped {
		return 0, 0, false
	}
	ox, oy, ok := p.parentOrigin()
	if !ok {
		return 0, 0, false
	}
	g := p.xs.geoRect()
	return ox + p.rect.X0 - g.X0, oy + p.rect.Y0 - g.Y0, true
}

func (p *Popup) sendConfigure() {
	wl.XdgPopupConfigure(p.res, int32(p.rect.X0), int32(p.rect.Y0), int32(p.rect.W()), int32(p.rect.H()))
	p.xs.sendConfigure()
}

func (p *Popup) committed(s *Surface) {
	p.xs.commitGeometry()
	if !p.xs.configured {
		p.xs.configured = true
		p.rect = p.compute()
		p.sendConfigure()
		return
	}
	if s.bw > 0 && p.xs.acked && !p.mapped && !p.done {
		p.mapped = true
		p.c.seat.popupMapped(p)
		p.c.dmg.Add(s.damageBox())
	} else if s.bw == 0 && p.mapped {
		p.mapped = false
	}
}

func (p *Popup) Grab(self *wl.Resource, seat *wl.Resource, serial uint32) {
	if p.mapped {
		self.PostError(wl.XdgPopup_Error_InvalidGrab, "grab after map")
		return
	}
	p.grab = true
}

func (p *Popup) Reposition(self *wl.Resource, pos *wl.Resource, token uint32) {
	pi, ok := pos.Impl.(*positioner)
	if !ok || pi.w == 0 || pi.h == 0 {
		self.PostError(wl.XdgWmBase_Error_InvalidPositioner, "incomplete positioner")
		return
	}
	old := p.s.damageBox()
	p.pos = *pi
	p.rect = p.compute()
	wl.XdgPopupRepositioned(p.res, token)
	p.sendConfigure()
	p.c.dmg.Add(old)
	p.c.dmg.Add(p.s.damageBox())
	p.c.scheduleFrame()
}

// dismiss tells the client to close the popup.
func (p *Popup) dismiss() {
	if p.done {
		return
	}
	p.done = true
	wl.XdgPopupPopupDone(p.res)
}

func (p *Popup) destroyed() {
	p.done = true
	c := p.c
	old := p.s.damageBox()
	p.mapped = false
	for i, q := range c.popups {
		if q == p {
			c.popups = append(c.popups[:i], c.popups[i+1:]...)
			break
		}
	}
	c.seat.popupGone(p)
	p.xs.popup = nil
	if p.s.role == p {
		p.s.role = nil
	}
	p.xs.unmapped()
	c.dmg.Add(old)
	c.scheduleFrame()
}

func (p *Popup) surfaceGone() {}

// ---- decoration negotiation ----

type decoMgrImpl struct {
	wl.ZxdgDecorationManagerV1Base
	c *Compositor
}

type decoImpl struct {
	wl.ZxdgToplevelDecorationV1Base
	w *Window
	r *wl.Resource
}

func (d *decoMgrImpl) GetToplevelDecoration(self *wl.Resource, id, toplevel *wl.Resource) {
	ti, ok := toplevel.Impl.(*toplevelImpl)
	if !ok {
		return
	}
	w := ti.w
	if w.decoRes != nil {
		self.PostError(wl.ZxdgToplevelDecorationV1_Error_AlreadyConstructed, "decoration exists")
		return
	}
	di := &decoImpl{w: w, r: id}
	id.Impl = di
	w.decoRes = id
	w.deco = true
	id.OnDestroy = func() {
		if w.decoRes == id {
			w.decoRes = nil
			w.deco = false
			w.frameChanged()
		}
	}
	if w.xs.configured {
		wl.ZxdgToplevelDecorationV1Configure(id, wl.ZxdgToplevelDecorationV1_Mode_ServerSide)
		w.sendConfigure()
	}
}

func (d *decoImpl) SetMode(self *wl.Resource, mode uint32) {
	d.apply(mode != wl.ZxdgToplevelDecorationV1_Mode_ClientSide)
}

// UnsetMode returns to the compositor's choice, which is server-side.
func (d *decoImpl) UnsetMode(self *wl.Resource) { d.apply(true) }

// apply follows the client's wish: programs that draw their own frame (and
// say so) get none from us; everything else gets ours.
func (d *decoImpl) apply(server bool) {
	w := d.w
	old := w.frameRect()
	w.deco = server
	mode := uint32(wl.ZxdgToplevelDecorationV1_Mode_ClientSide)
	if server {
		mode = wl.ZxdgToplevelDecorationV1_Mode_ServerSide
	}
	if w.xs.configured {
		wl.ZxdgToplevelDecorationV1Configure(d.r, mode)
		w.sendConfigure()
		if w.mapped {
			w.c.dmg.Add(old)
			w.c.dmg.Add(w.frameRect())
			w.c.scheduleFrame()
		}
	}
}

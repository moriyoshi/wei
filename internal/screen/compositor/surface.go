package compositor

import (
	"math"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

type surfPending struct {
	bufSet   bool
	buf      *Buffer
	dx, dy   int
	damage   []Rect // surface coordinates
	bdamage  []Rect // buffer coordinates
	cbs      []*wl.Resource
	scaleSet bool
	scale    int
	trSet    bool
	tr       int
	inSet    bool
	input    *Region
	vpSrcSet bool
	vpSrc    [4]float64
	vpDstSet bool
	vpDst    [2]int
	vpGone   bool
}

// Surface is a wl_surface.
type Surface struct {
	c   *Compositor
	res *wl.Resource
	cl  *wl.Client

	pend  surfPending
	cache *surfPending // commit of a synchronized subsurface, applied with the parent

	// applied state
	pix    []uint32 // premultiplied ARGB, bw*bh
	bw, bh int
	opaque bool
	solid  bool
	scale  int
	tr     int
	input  *Region
	hasSrc bool
	src    [4]float64
	dstW   int
	dstH   int
	mapped bool
	cbWait []*wl.Resource
	store  int64

	role   any    // the live role object; nil when there is none (or its object was destroyed)
	kind   string // the role the surface has had; roles are permanent, so only the same kind may follow
	sub    *subsurface
	stack  []*Surface // self and subsurface children, bottom to top
	xdg    *xdgSurface
	frac   *wl.Resource
	vp     *wl.Resource
	cursor bool
}

type surfaceImpl struct {
	wl.WlSurfaceBase
	s *Surface
}

func (c *Compositor) newSurface(res *wl.Resource) *Surface {
	s := &Surface{c: c, res: res, cl: res.Client, scale: 1}
	s.stack = []*Surface{s}
	s.pend.scale = 1
	res.Impl = &surfaceImpl{s: s}
	res.OnDestroy = s.destroy
	c.surfaces[s] = struct{}{}
	wl.WlSurfacePreferredBufferScale(res, 1)
	wl.WlSurfacePreferredBufferTransform(res, 0)
	return s
}

func (s *Surface) destroy() {
	c := s.c
	st := cs(s.cl)
	st.surfaces--
	st.surfBytes -= s.store
	s.store = 0
	// damage where it was
	s.unmap()
	if r, ok := s.role.(interface{ surfaceGone() }); ok {
		r.surfaceGone()
	}
	if s.sub != nil {
		s.sub.detach()
	}
	for _, ch := range append([]*Surface(nil), s.stack...) {
		if ch != s && ch.sub != nil {
			ch.sub.parent = nil
		}
	}
	c.seat.surfaceGone(s)
	delete(c.surfaces, s)
	s.pix = nil
	s.pend = surfPending{}
	s.cache = nil
}

func (si *surfaceImpl) Attach(self *wl.Resource, buf *wl.Resource, x, y int32) {
	s := si.s
	s.pend.bufSet = true
	s.pend.buf = nil
	if buf != nil {
		if b, ok := buf.Impl.(*bufferImpl); ok {
			s.pend.buf = b.b
		}
	}
	if self.Version >= 5 && (x != 0 || y != 0) {
		self.PostError(wl.WlSurface_Error_InvalidOffset, "attach with offset in version %d", self.Version)
		return
	}
	s.pend.dx, s.pend.dy = clampCoord(x), clampCoord(y)
}

func (si *surfaceImpl) Offset(self *wl.Resource, x, y int32) {
	si.s.pend.dx, si.s.pend.dy = clampCoord(x), clampCoord(y)
}

func (si *surfaceImpl) Damage(self *wl.Resource, x, y, w, h int32) {
	if len(si.s.pend.damage) < 256 {
		si.s.pend.damage = append(si.s.pend.damage, rectFromWire(x, y, w, h))
	}
}

func (si *surfaceImpl) DamageBuffer(self *wl.Resource, x, y, w, h int32) {
	if len(si.s.pend.bdamage) < 256 {
		si.s.pend.bdamage = append(si.s.pend.bdamage, rectFromWire(x, y, w, h))
	}
}

func (si *surfaceImpl) Frame(self *wl.Resource, cb *wl.Resource) {
	if len(si.s.pend.cbs) < 64 {
		si.s.pend.cbs = append(si.s.pend.cbs, cb)
	} else {
		self.PostError(wl.WlDisplay_Error_NoMemory, "too many frame callbacks")
	}
}

func (si *surfaceImpl) SetOpaqueRegion(self *wl.Resource, region *wl.Resource) {}

func (si *surfaceImpl) SetInputRegion(self *wl.Resource, region *wl.Resource) {
	si.s.pend.inSet = true
	si.s.pend.input = nil
	if region != nil {
		if r, ok := region.Impl.(*regionImpl); ok {
			si.s.pend.input = r.reg.Clone()
		}
	}
}

func (si *surfaceImpl) SetBufferTransform(self *wl.Resource, t int32) {
	if t < 0 || t > 7 {
		self.PostError(wl.WlSurface_Error_InvalidTransform, "bad transform %d", t)
		return
	}
	si.s.pend.trSet, si.s.pend.tr = true, int(t)
}

func (si *surfaceImpl) SetBufferScale(self *wl.Resource, sc int32) {
	if sc <= 0 || sc > 16 {
		self.PostError(wl.WlSurface_Error_InvalidScale, "bad scale %d", sc)
		return
	}
	si.s.pend.scaleSet, si.s.pend.scale = true, int(sc)
}

func (si *surfaceImpl) Commit(self *wl.Resource) { si.s.commit() }

func (s *Surface) effectiveSync() bool {
	for p := s; p != nil && p.sub != nil; p = p.sub.parent {
		if p.sub.sync {
			return true
		}
	}
	return false
}

func (s *Surface) commit() {
	p := s.pend
	s.pend = surfPending{scale: p.scale}
	if s.sub != nil && s.effectiveSync() {
		// cached until the parent commits; keep the older cache's damage and callbacks
		if s.cache != nil {
			p = mergePending(*s.cache, p)
		}
		s.cache = &p
		return
	}
	s.apply(&p)
	s.applyCached()
}

// mergePending folds a newer pending state over an older, unapplied one.
func mergePending(old, nw surfPending) surfPending {
	out := nw
	if !nw.bufSet && old.bufSet {
		out.bufSet, out.buf, out.dx, out.dy = true, old.buf, old.dx, old.dy
	}
	out.damage = append(old.damage, nw.damage...)
	out.bdamage = append(old.bdamage, nw.bdamage...)
	out.cbs = append(old.cbs, nw.cbs...)
	if !nw.scaleSet && old.scaleSet {
		out.scaleSet, out.scale = true, old.scale
	}
	if !nw.trSet && old.trSet {
		out.trSet, out.tr = true, old.tr
	}
	if !nw.inSet && old.inSet {
		out.inSet, out.input = true, old.input
	}
	if !nw.vpSrcSet && old.vpSrcSet {
		out.vpSrcSet, out.vpSrc = true, old.vpSrc
	}
	if !nw.vpDstSet && old.vpDstSet {
		out.vpDstSet, out.vpDst = true, old.vpDst
	}
	return out
}

func (s *Surface) applyCached() {
	for _, ch := range s.stack {
		if ch == s || ch.sub == nil {
			continue
		}
		ch.sub.applyPos()
		if ch.cache != nil {
			p := ch.cache
			ch.cache = nil
			ch.apply(p)
		}
		ch.applyCached()
	}
}

// size is the surface size in surface coordinates.
func (s *Surface) size() (int, int) {
	if s.bw == 0 || s.bh == 0 {
		return 0, 0
	}
	if s.dstW > 0 {
		return s.dstW, s.dstH
	}
	if s.hasSrc {
		return int(math.Ceil(s.src[2])), int(math.Ceil(s.src[3]))
	}
	w, h := s.bw/s.scale, s.bh/s.scale
	if s.tr&1 == 1 && s.tr != 0 && (s.tr == 1 || s.tr == 3 || s.tr == 5 || s.tr == 7) {
		w, h = h, w
	}
	return w, h
}

func (s *Surface) apply(p *surfPending) {
	c := s.c
	c.stats.Commits++
	ox, oy, mapped := s.screenOrigin()
	oldW, oldH := s.size()
	oldRect := xywh(ox, oy, oldW, oldH)
	full := false

	if p.scaleSet {
		s.scale = p.scale
		full = true
	}
	if p.trSet {
		s.tr = p.tr
		full = true
	}
	if p.inSet {
		s.input = p.input
	}
	if p.vpSrcSet {
		s.hasSrc, s.src = p.vpSrc[2] > 0, p.vpSrc
		full = true
	}
	if p.vpDstSet {
		s.dstW, s.dstH = p.vpDst[0], p.vpDst[1]
		full = true
	}
	if p.vpGone {
		s.hasSrc, s.dstW, s.dstH = false, 0, 0
		full = true
	}
	if p.bufSet {
		if p.buf == nil || p.buf.dead {
			s.setStore(0)
			s.pix, s.bw, s.bh = nil, 0, 0
			full = true
		} else {
			b := p.buf
			st := cs(s.cl)
			newStore := int64(b.w) * int64(b.h) * 4
			if b.w != s.bw || b.h != s.bh || s.pix == nil {
				if st.surfBytes-s.store+newStore > maxSurfaceBytesPC {
					s.res.PostError(wl.WlDisplay_Error_NoMemory, "surface memory limit")
					return
				}
				s.setStore(newStore)
				s.pix = make([]uint32, b.w*b.h)
				s.bw, s.bh = b.w, b.h
				full = true
				p.bdamage = []Rect{{0, 0, b.w, b.h}}
			}
			s.opaque = b.opaque
			s.solid = b.solid
			rects := p.bdamage
			for _, d := range p.damage { // surface coords -> buffer coords (outward)
				sc := s.scale
				rects = append(rects, Rect{d.X0 * sc, d.Y0 * sc, d.X1 * sc, d.Y1 * sc})
			}
			if b.solid {
				rects = []Rect{{0, 0, 1, 1}}
			}
			resized := full
			for _, d := range rects {
				if !resized {
					td, err := b.diffTrim(s.pix, d)
					if err != nil {
						c.shmFaults++
						s.res.PostError(wl.WlShm_Error_InvalidFd, "cannot read buffer: %v", err)
						break
					}
					if td.Empty() {
						continue
					}
					d = td
				}
				if err := b.copyOut(s.pix, d); err != nil {
					c.shmFaults++
					s.res.PostError(wl.WlShm_Error_InvalidFd, "cannot read buffer: %v", err)
					break
				}
				if !full {
					c.damageSurfaceBuf(s, d)
				}
			}
			if b.res != nil && !b.res.Dead() {
				wl.WlBufferRelease(b.res)
			}
		}
	}
	if p.dx != 0 || p.dy != 0 {
		if r, ok := s.role.(interface{ offsetBy(dx, dy int) }); ok {
			r.offsetBy(p.dx, p.dy)
		}
	}
	nw, nh := s.size()
	if nw != oldW || nh != oldH {
		full = true
	}
	wasMapped := s.mapped
	s.mapped = s.bw > 0
	if s.mapped && !wasMapped {
		for _, o := range cs(s.cl).outputs {
			wl.WlSurfaceEnter(s.res, o)
		}
	}
	if r, ok := s.role.(interface{ committed(s *Surface) }); ok {
		r.committed(s)
	}
	nx, ny, nmapped := s.screenOrigin()
	if full || nx != ox || ny != oy || mapped != nmapped || wasMapped != s.mapped {
		c.dmg.Add(oldRect)
		if nmapped {
			c.dmg.Add(xywh(nx, ny, nw, nh))
		}
	}
	if len(p.cbs) > 0 {
		s.cbWait = append(s.cbWait, p.cbs...)
		for _, cb := range p.cbs {
			c.cbWaiting = append(c.cbWaiting, &pendingCb{res: cb})
		}
	}
	c.scheduleFrame()
}

func (s *Surface) setStore(n int64) {
	st := cs(s.cl)
	st.surfBytes += n - s.store
	s.store = n
}

// damageSurfaceBuf adds a buffer-space rectangle to the screen damage.
func (c *Compositor) damageSurfaceBuf(s *Surface, d Rect) {
	ox, oy, ok := s.screenOrigin()
	if !ok {
		return
	}
	var r Rect
	if s.dstW > 0 && !s.hasSrc && s.bw > 0 && s.bh > 0 {
		// viewporter destination without a crop: scale the rectangle
		// proportionally, rounding outwards plus one pixel for the filter.
		x0 := d.X0*s.dstW/s.bw - 1
		y0 := d.Y0*s.dstH/s.bh - 1
		x1 := (d.X1*s.dstW+s.bw-1)/s.bw + 1
		y1 := (d.Y1*s.dstH+s.bh-1)/s.bh + 1
		r = Rect{max(x0, 0), max(y0, 0), min(x1, s.dstW), min(y1, s.dstH)}.Add(ox, oy)
	} else if s.dstW > 0 || s.hasSrc {
		w, h := s.size()
		r = xywh(ox, oy, w, h)
	} else {
		sc := s.scale
		r = Rect{d.X0 / sc, d.Y0 / sc, (d.X1 + sc - 1) / sc, (d.Y1 + sc - 1) / sc}.Add(ox, oy)
	}
	c.dmg.Add(r)
	c.noteDamage(s, r, time.Now())
}

// unmap damages the area the surface covered.
func (s *Surface) unmap() {
	if ox, oy, ok := s.screenOrigin(); ok {
		w, h := s.size()
		s.c.dmg.Add(xywh(ox, oy, w, h))
		s.c.scheduleFrame()
	}
}

// screenOrigin is the top-left of the surface on the screen; ok is false when
// the surface isn't part of the scene (no window, or not mapped).
func (s *Surface) screenOrigin() (int, int, bool) {
	switch r := s.role.(type) {
	case *Window:
		if !r.mapped {
			return 0, 0, false
		}
		gx, gy := r.geoOffset()
		return r.x - gx, r.y - gy, true
	case *Popup:
		return r.surfaceOrigin()
	case *subsurface:
		if r.parent == nil {
			return 0, 0, false
		}
		px, py, ok := r.parent.screenOrigin()
		return px + r.x, py + r.y, ok
	}
	return 0, 0, false
}

// root returns the surface at the top of the subsurface chain.
func (s *Surface) root() *Surface {
	for s.sub != nil && s.sub.parent != nil {
		s = s.sub.parent
	}
	return s
}

// hit finds the surface (this or a subsurface) at surface-local x, y.
func (s *Surface) hit(x, y int) (*Surface, int, int) {
	for i := len(s.stack) - 1; i >= 0; i-- {
		ch := s.stack[i]
		if ch == s {
			w, h := s.size()
			if x < 0 || y < 0 || x >= w || y >= h {
				continue
			}
			if s.input != nil && !s.input.Contains(x, y) {
				continue
			}
			return s, x, y
		}
		if ch.sub == nil {
			continue
		}
		if t, tx, ty := ch.hit(x-ch.sub.x, y-ch.sub.y); t != nil {
			return t, tx, ty
		}
	}
	return nil, 0, 0
}

// bounds is the union of the surface and its subsurfaces, in local coordinates.
func (s *Surface) bounds() Rect {
	var u Rect
	w, h := s.size()
	if w > 0 {
		u = Rect{0, 0, w, h}
	}
	for _, ch := range s.stack {
		if ch != s && ch.sub != nil {
			u = u.Union(ch.bounds().Add(ch.sub.x, ch.sub.y))
		}
	}
	return u
}

// ---- subsurfaces ----

type subcompositorImpl struct {
	wl.WlSubcompositorBase
	c *Compositor
}

type subsurface struct {
	wl.WlSubsurfaceBase
	s      *Surface
	parent *Surface
	x, y   int
	px, py int
	sync   bool
}

func (sc *subcompositorImpl) GetSubsurface(self *wl.Resource, id, surface, parent *wl.Resource) {
	s := surface.Impl.(*surfaceImpl).s
	p := parent.Impl.(*surfaceImpl).s
	if s.role != nil || s.sub != nil || !s.roleFits(roleSubsurface) {
		self.PostError(wl.WlSubcompositor_Error_BadSurface, "surface already has a role")
		return
	}
	for q := p; q != nil; {
		if q == s {
			self.PostError(wl.WlSubcompositor_Error_BadParent, "cycle")
			return
		}
		if q.sub == nil {
			break
		}
		q = q.sub.parent
	}
	ss := &subsurface{s: s, parent: p, sync: true}
	s.sub = ss
	s.role = ss
	s.kind = roleSubsurface
	p.stack = append(p.stack, s)
	id.Impl = ss
	id.OnDestroy = func() { ss.detach(); ss.release() }
	s.c.dmg.Add(Rect{})
}

// Role kinds. A wl_surface keeps its role for good (wl_surface: "the role
// can't change"), but once the role object is destroyed the same role may be
// given again; only another role is an error.
const (
	roleSubsurface = "subsurface"
	roleToplevel   = "xdg_toplevel"
	rolePopup      = "xdg_popup"
	roleCursor     = "cursor"
	roleDndIcon    = "dnd_icon"
)

// roleFits reports whether the surface may take the role kind: it never had a
// role, or had that same one.
func (s *Surface) roleFits(kind string) bool { return s.kind == "" || s.kind == kind }

// release is the destroy of the wl_subsurface: the surface is a plain one
// again (it keeps its buffer and may get a subsurface role once more), with
// nothing left of the old object: no cached state, no focus.
func (ss *subsurface) release() {
	s := ss.s
	if s.sub == ss {
		s.sub = nil
	}
	if s.role == ss {
		s.role = nil
	}
	if _, live := s.c.surfaces[s]; !live {
		return
	}
	s.cache = nil
	s.mapped = false
	s.c.seat.surfaceGone(s)
	s.c.scheduleFrame()
}

func (ss *subsurface) detach() {
	if ss.parent == nil {
		return
	}
	ss.s.unmap()
	p := ss.parent
	for i, q := range p.stack {
		if q == ss.s {
			p.stack = append(p.stack[:i], p.stack[i+1:]...)
			break
		}
	}
	ss.parent = nil
	ss.s.mapped = false
}

func (ss *subsurface) SetPosition(self *wl.Resource, x, y int32) {
	ss.px, ss.py = clampCoord(x), clampCoord(y)
	if !ss.sync {
		ss.applyPos()
	}
}

func (ss *subsurface) applyPos() {
	if ss.px == ss.x && ss.py == ss.y {
		return
	}
	ss.s.unmap()
	ss.x, ss.y = ss.px, ss.py
	if ss.s.bw > 0 {
		ss.s.c.dmg.Add(ss.s.damageBox())
	}
}

func (s *Surface) damageBox() Rect {
	ox, oy, ok := s.screenOrigin()
	if !ok {
		return Rect{}
	}
	w, h := s.size()
	return xywh(ox, oy, w, h)
}

// committed is called when the surface commits: apply the pending position.
func (ss *subsurface) committed(s *Surface) { ss.applyPos() }

func (ss *subsurface) restack(sibling *wl.Resource, above bool) {
	p := ss.parent
	if p == nil {
		return
	}
	sib := sibling.Impl.(*surfaceImpl).s
	idx := -1
	for i, q := range p.stack {
		if q == sib {
			idx = i
		}
	}
	if idx < 0 || sib == ss.s {
		return
	}
	for i, q := range p.stack {
		if q == ss.s {
			p.stack = append(p.stack[:i], p.stack[i+1:]...)
			break
		}
	}
	for i, q := range p.stack {
		if q == sib {
			idx = i
		}
	}
	if above {
		idx++
	}
	p.stack = append(p.stack[:idx], append([]*Surface{ss.s}, p.stack[idx:]...)...)
	ss.s.c.dmg.Add(ss.s.damageBox())
	ss.s.c.scheduleFrame()
}

func (ss *subsurface) PlaceAbove(self *wl.Resource, sibling *wl.Resource) { ss.restack(sibling, true) }
func (ss *subsurface) PlaceBelow(self *wl.Resource, sibling *wl.Resource) { ss.restack(sibling, false) }
func (ss *subsurface) SetSync(self *wl.Resource)                          { ss.sync = true }
func (ss *subsurface) SetDesync(self *wl.Resource) {
	ss.sync = false
	if ss.s.cache != nil && !ss.s.effectiveSync() {
		p := ss.s.cache
		ss.s.cache = nil
		ss.s.apply(p)
	}
	ss.applyPos()
}

// ---- viewporter ----

type viewporterImpl struct {
	wl.WpViewporterBase
	c *Compositor
}

type viewportImpl struct {
	wl.WpViewportBase
	s *Surface
}

func (v *viewporterImpl) GetViewport(self *wl.Resource, id, surface *wl.Resource) {
	s := surface.Impl.(*surfaceImpl).s
	if s.vp != nil {
		self.PostError(wl.WpViewporter_Error_ViewportExists, "surface already has a viewport")
		return
	}
	s.vp = id
	id.Impl = &viewportImpl{s: s}
	id.OnDestroy = func() {
		if s.vp == id {
			s.vp = nil
			s.pend.vpGone = true
		}
	}
}

func (v *viewportImpl) SetSource(self *wl.Resource, x, y, w, h float64) {
	if w == -1 && h == -1 && x == -1 && y == -1 {
		v.s.pend.vpSrcSet, v.s.pend.vpSrc = true, [4]float64{}
		return
	}
	if x < 0 || y < 0 || w <= 0 || h <= 0 || w > 1<<20 || h > 1<<20 {
		self.PostError(wl.WpViewport_Error_BadValue, "bad source rectangle")
		return
	}
	v.s.pend.vpSrcSet, v.s.pend.vpSrc = true, [4]float64{x, y, w, h}
}

func (v *viewportImpl) SetDestination(self *wl.Resource, w, h int32) {
	if w == -1 && h == -1 {
		v.s.pend.vpDstSet, v.s.pend.vpDst = true, [2]int{}
		return
	}
	if w <= 0 || h <= 0 || w > maxCoord || h > maxCoord {
		self.PostError(wl.WpViewport_Error_BadValue, "bad destination size")
		return
	}
	v.s.pend.vpDstSet, v.s.pend.vpDst = true, [2]int{int(w), int(h)}
}

// ---- fractional scale ----

type fracMgrImpl struct {
	wl.WpFractionalScaleManagerV1Base
	c *Compositor
}

func (f *fracMgrImpl) GetFractionalScale(self *wl.Resource, id, surface *wl.Resource) {
	s := surface.Impl.(*surfaceImpl).s
	if s.frac != nil {
		self.PostError(wl.WpFractionalScaleManagerV1_Error_FractionalScaleExists, "exists")
		return
	}
	s.frac = id
	id.Impl = &fracImpl{}
	id.OnDestroy = func() { s.frac = nil }
	wl.WpFractionalScaleV1PreferredScale(id, 120) // scale 1.0
}

type fracImpl struct{ wl.WpFractionalScaleV1Base }

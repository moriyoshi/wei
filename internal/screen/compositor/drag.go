package compositor

import (
	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// Drag and drop inside the desktop (wl_data_device.start_drag). Both ends are
// guest programs; the viewer only moves the pointer. Files do not cross the
// link, and nothing here talks to the viewer except the cursor image, which
// is the drag icon while a drag runs.

// dragState is the drag in progress, or the drop that waits for its finish.
type dragState struct {
	seat     *Seat
	src      *selSource // nil: a drag without data (within one client)
	originCl *wl.Client
	icon     *Surface
	iconHot  [2]int

	target  *Surface
	offers  []*wl.Resource
	devs    []*wl.Resource
	cur     *dataOfferImpl // the offer whose accept and actions count
	mime    string         // accepted by the target, "" for none
	dstActs uint32
	pref    uint32
	chosen  uint32

	dropped  bool // drop sent, waiting for finish
	finished bool
}

const dndAll = wl.WlDataDeviceManager_DndAction_Copy | wl.WlDataDeviceManager_DndAction_Move | wl.WlDataDeviceManager_DndAction_Ask

// dndIconRole is the role of a drag icon surface.
type dndIconRole struct {
	s    *Surface
	seat *Seat
}

func (r *dndIconRole) committed(s *Surface) {
	if d := r.seat.drag; d != nil && d.icon == s {
		r.seat.updateCursor()
	}
}

func (r *dndIconRole) offsetBy(dx, dy int) {
	if d := r.seat.drag; d != nil && d.icon == r.s {
		d.iconHot[0] -= dx
		d.iconHot[1] -= dy
	}
}

func (r *dndIconRole) surfaceGone() {
	if d := r.seat.drag; d != nil && d.icon == r.s {
		d.icon = nil
		r.seat.updateCursor()
	}
}

func (d *dataDeviceImpl) StartDrag(self *wl.Resource, source, origin, icon *wl.Resource, serial uint32) {
	s := d.c.seat
	var src *selSource
	if source != nil {
		if ds, ok := source.Impl.(*dataSourceImpl); ok {
			src = ds.src
		}
	}
	fail := func() {
		if src != nil {
			src.cancel()
		}
	}
	osurf, _ := origin.Impl.(*surfaceImpl)
	if osurf == nil || s.drag != nil || len(s.buttons) == 0 || serial != s.btnSerial || s.pfocus == nil ||
		s.pfocus.root() != osurf.s.root() || s.pfocus.cl != self.Client || s.grab.kind != grabNone || len(s.popupGrabs) > 0 {
		fail()
		return
	}
	dr := &dragState{seat: s, src: src, originCl: self.Client}
	if src != nil && src.actions == 0 {
		src.actions = wl.WlDataDeviceManager_DndAction_Copy // a source from before version 3
	}
	if icon != nil {
		is, _ := icon.Impl.(*surfaceImpl)
		if is == nil {
			fail()
			return
		}
		if is.s.role != nil || !is.s.roleFits(roleDndIcon) {
			if _, ok := is.s.role.(*dndIconRole); !ok {
				self.PostError(wl.WlDataDevice_Error_Role, "surface has another role")
				fail()
				return
			}
		} else {
			is.s.role = &dndIconRole{s: is.s, seat: s}
			is.s.kind = roleDndIcon
		}
		dr.icon = is.s
	}
	// the pointer leaves the origin surface: the buttons now belong to the drag
	s.setPointerFocus(hit{})
	s.drag = dr
	if src != nil {
		src.drag = dr
	}
	dr.motion()
}

// dragMotion moves a running drag to the pointer position.
func (d *dragState) motion() {
	s := d.seat
	h := s.hitTest(int(s.px), int(s.py))
	var t *Surface
	if h.part == partClient && h.s != nil && h.s.cl != nil {
		t = h.s
	}
	if t != d.target {
		d.leave()
		if t != nil {
			d.enter(t, h.lx, h.ly)
		}
	} else if t != nil {
		now := s.now()
		for _, dev := range d.devs {
			wl.WlDataDeviceMotion(dev, now, float64(h.lx), float64(h.ly))
		}
	}
	s.updateCursor()
}

func (d *dragState) enter(t *Surface, lx, ly int) {
	st := cs(t.cl)
	if len(st.dataDevs) == 0 {
		return
	}
	d.target = t
	serial := d.seat.c.nextSerial()
	for _, dev := range st.dataDevs {
		off := t.cl.NewServerResource("wl_data_offer", dev.Version)
		oi := &dataOfferImpl{src: d.src, drag: d, res: off}
		off.Impl = oi
		off.OnDestroy = func() { d.offerGone(oi) }
		d.offers = append(d.offers, off)
		d.devs = append(d.devs, dev)
		wl.WlDataDeviceDataOffer(dev, off)
		if d.src != nil {
			for _, m := range d.src.mimes {
				wl.WlDataOfferOffer(off, m)
			}
			wl.WlDataOfferSourceActions(off, d.src.actions)
		}
		wl.WlDataDeviceEnter(dev, serial, t.res, float64(lx), float64(ly), off)
		if d.cur == nil {
			d.cur = oi
		}
	}
}

// leave tells the target the drag went away and the source that nobody accepts.
func (d *dragState) leave() {
	if d.target == nil {
		return
	}
	for _, dev := range d.devs {
		if !dev.Dead() {
			wl.WlDataDeviceLeave(dev)
		}
	}
	d.target, d.devs, d.offers, d.cur = nil, nil, nil, nil
	d.mime, d.dstActs, d.pref, d.chosen = "", 0, 0, 0
	if d.src != nil && !d.dropped && d.src.res != nil && !d.src.res.Dead() {
		wl.WlDataSourceTargetNone(d.src.res)
		wl.WlDataSourceAction(d.src.res, 0)
	}
}

// choose picks the action of the target's mask and preferred action that the
// source allows, and tells both ends.
func (d *dragState) choose(o *dataOfferImpl, mask, pref uint32) {
	if d.cur != o {
		return
	}
	d.dstActs, d.pref = mask, pref
	avail := d.dstActs & dndAll
	if d.src != nil {
		avail &= d.src.actions
	}
	var act uint32
	switch {
	case pref != 0 && avail&pref == pref:
		act = pref
	case avail&wl.WlDataDeviceManager_DndAction_Copy != 0:
		act = wl.WlDataDeviceManager_DndAction_Copy
	case avail&wl.WlDataDeviceManager_DndAction_Move != 0:
		act = wl.WlDataDeviceManager_DndAction_Move
	case avail&wl.WlDataDeviceManager_DndAction_Ask != 0:
		act = wl.WlDataDeviceManager_DndAction_Ask
	}
	if act == d.chosen {
		return
	}
	d.chosen = act
	if d.src != nil && d.src.res != nil && !d.src.res.Dead() {
		wl.WlDataSourceAction(d.src.res, act)
	}
	for _, off := range d.offers {
		if !off.Dead() {
			wl.WlDataOfferAction(off, act)
		}
	}
}

// release ends the drag when the last button goes up: drop where something
// accepted, cancel otherwise.
func (d *dragState) release() {
	s := d.seat
	s.drag = nil
	canDrop := d.target != nil && d.mime != "" && (d.chosen != 0 || d.cur == nil || d.cur.version() < 3)
	if canDrop {
		for _, dev := range d.devs {
			wl.WlDataDeviceDrop(dev)
		}
		d.dropped = true
		if d.src != nil && d.src.res != nil && !d.src.res.Dead() {
			wl.WlDataSourceDndDropPerformed(d.src.res)
			if d.cur != nil && d.cur.version() < 3 {
				d.dropped = false // no finish request in this version
				d.finished = true
			}
		}
		d.target, d.devs = nil, nil
	} else {
		d.leave()
		if d.src != nil {
			d.src.cancel()
			d.src.drag = nil
		}
		d.finished = true
	}
	d.icon = nil
	h := s.hitTest(int(s.px), int(s.py))
	s.setPointerFocus(h)
	s.setHoverCursor(h)
	s.updateCursor()
}

// abort ends the drag without a drop (the source or its client went away).
func (d *dragState) abort() {
	s := d.seat
	if s.drag == d {
		s.drag = nil
		d.leave()
		d.icon = nil
		h := s.hitTest(int(s.px), int(s.py))
		s.setPointerFocus(h)
		s.updateCursor()
	}
	if d.src != nil {
		d.src.drag = nil
	}
	d.finished = true
}

// offerGone: the offer was destroyed. A drop that was not finished is cancelled.
func (d *dragState) offerGone(o *dataOfferImpl) {
	if d.cur == o {
		d.cur = nil
	}
	if d.dropped && !d.finished {
		d.finished = true
		if d.src != nil {
			d.src.cancel()
			d.src.drag = nil
		}
	}
}

func (d *dragState) finish(o *dataOfferImpl, self *wl.Resource) {
	if !d.dropped || d.finished || d.cur != o || d.mime == "" || d.chosen == 0 {
		self.PostError(wl.WlDataOffer_Error_InvalidFinish, "finish without a drop that was accepted")
		return
	}
	d.finished = true
	if d.src != nil {
		if d.src.res != nil && !d.src.res.Dead() {
			wl.WlDataSourceDndFinished(d.src.res)
		}
		d.src.drag = nil
	}
}

func (o *dataOfferImpl) version() uint32 {
	if o.res != nil {
		return o.res.Version
	}
	return 1
}

// dragIconCursor is the cursor image while a drag runs, or nil.
func (s *Seat) dragCursor() *Cursor {
	d := s.drag
	if d == nil {
		return nil
	}
	if d.icon != nil && d.icon.bw > 0 {
		return cursorFromSurface(d.icon, d.iconHot[0], d.iconHot[1])
	}
	return builtinCursor(1)
}

// sourceGone: the source object was destroyed. During a drag that ends it; after
// the drop the target may still read the data until it finishes.
func (d *dragState) sourceGone() {
	if d.seat.drag == d {
		d.abort()
	}
}

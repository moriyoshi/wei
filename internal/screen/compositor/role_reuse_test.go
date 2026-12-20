package compositor

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

// Roles are permanent, but once the role object is destroyed the same role
// may be given again (wl_surface, "a surface may be re-assigned the same
// role"). Chrome creates, destroys and recreates a wl_subsurface on one
// wl_surface, and the compositor answered with "surface already has a role"
// (wl_subcompositor.bad_surface), which kills the connection.

const idSubc = 8 // wl_subcompositor, bound next to the helper's globals

// roleClient is a client with a mapped toplevel (parent, ids base..base+4).
type roleClient struct {
	t      *testing.T
	c      *Compositor
	tc     *testClient
	parent uint32
	next   uint32
}

func newRoleClient(t *testing.T) (*roleClient, func()) {
	c, path, stop := startCompositor(t)
	tc := dialClient(t, path)
	var m wire
	c.setupWire(&m)
	m.msg(idReg, 0, c.globalName("wl_subcompositor"), "wl_subcompositor", uint32(1), uint32(idSubc))
	tc.write(m.b)
	rc := &roleClient{t: t, c: c, tc: tc, parent: 20, next: 40}
	openMapped(t, tc, c, rc.parent, 64, 64)
	return rc, func() { tc.close(); stop() }
}

func (rc *roleClient) id() uint32 { rc.next++; return rc.next }

func (rc *roleClient) send(w *wire) bool {
	rc.tc.wait = time.Second // a protocol error ends the answers
	rc.tc.write(w.b)
	return rc.tc.roundtrip()
}

func (rc *roleClient) surface() uint32 {
	s := rc.id()
	rc.send((&wire{}).msg(idComp, 0, s))
	return s
}

// buffer attaches a 16x16 buffer to surface s and commits.
func (rc *roleClient) buffer(s uint32) {
	pool, buf := rc.id(), rc.id()
	var w wire
	w.msg(idShm, 0, pool)
	w.b = binary.LittleEndian.AppendUint32(w.b, 16*16*4)
	patchSize(&w)
	f := memfd(rc.t, 16*16*4)
	defer f.Close()
	rc.tc.write(w.b, int(f.Fd()))
	var p wire
	p.msg(pool, 0, buf, 0, 16, 16, 64, 1)
	p.msg(s, 1, buf, 0, 0)
	p.msg(s, 2, 0, 0, 16, 16)
	p.msg(s, 6)
	rc.send(&p)
}

func (rc *roleClient) commitParent() { rc.send((&wire{}).msg(rc.parent, 6)) }

func (rc *roleClient) errs() string { return strings.Join(rc.tc.errs, "; ") }

func (rc *roleClient) surf(id uint32) (s *Surface) {
	rc.c.Do(func() {
		for q := range rc.c.surfaces {
			if q.res.ID == id {
				s = q
			}
		}
	})
	return
}

// TestSubsurfaceRoleReuse is Chrome's sequence: get_subsurface, buffers and
// commits, destroy the wl_subsurface, get_subsurface again on the same
// wl_surface.
func TestSubsurfaceRoleReuse(t *testing.T) {
	rc, done := newRoleClient(t)
	defer done()
	s := rc.surface()
	sub1 := rc.id()
	rc.send((&wire{}).msg(idSubc, 1, sub1, s, rc.parent))
	rc.send((&wire{}).msg(sub1, 1, 5, 6)) // set_position
	rc.buffer(s)
	rc.commitParent()
	rc.send((&wire{}).msg(sub1, 0)) // destroy the wl_subsurface

	q := rc.surf(s)
	var live bool
	rc.c.Do(func() { live = q.sub != nil || q.role != nil || q.cache != nil })
	if live {
		t.Fatal("state of the destroyed wl_subsurface is still on the surface")
	}

	sub2 := rc.id()
	if !rc.send((&wire{}).msg(idSubc, 1, sub2, s, rc.parent)) {
		t.Fatalf("connection closed: %s", rc.errs())
	}
	rc.buffer(s)
	rc.commitParent()
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
	rc.c.Do(func() {
		if q.sub == nil || q.sub.x != 0 || q.sub.y != 0 || !q.sub.sync || q.sub.parent == nil {
			t.Errorf("the new subsurface is not fresh: %+v", q.sub)
		}
		if n := len(q.sub.parent.stack); n != 2 {
			t.Errorf("parent stack has %d surfaces, want 2", n)
		}
		if !q.mapped {
			t.Error("the reused subsurface is not mapped after its commit and the parent's")
		}
	})
	// and again, a few times
	for i := 0; i < 3; i++ {
		rc.send((&wire{}).msg(sub2, 0))
		sub2 = rc.id()
		rc.send((&wire{}).msg(idSubc, 1, sub2, s, rc.parent))
	}
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
	rc.c.Do(func() {
		if n := len(q.sub.parent.stack); n != 2 {
			t.Errorf("parent stack has %d surfaces after reuse, want 2", n)
		}
	})
}

// A subsurface destroyed while its parent is gone (the parent surface was
// destroyed first) can be reused under a new parent.
func TestSubsurfaceReuseAfterParentDestroyed(t *testing.T) {
	rc, done := newRoleClient(t)
	defer done()
	p1 := rc.surface()
	s := rc.surface()
	sub1 := rc.id()
	rc.send((&wire{}).msg(idSubc, 1, sub1, s, p1))
	rc.buffer(s)
	rc.send((&wire{}).msg(p1, 0)) // destroy the parent surface; the child is inert
	rc.send((&wire{}).msg(sub1, 0))
	sub2 := rc.id()
	if !rc.send((&wire{}).msg(idSubc, 1, sub2, s, rc.parent)) {
		t.Fatalf("connection closed: %s", rc.errs())
	}
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
	q := rc.surf(s)
	rc.c.Do(func() {
		if q.sub == nil || q.sub.parent == nil || len(q.sub.parent.stack) != 2 {
			t.Errorf("not reattached")
		}
	})
}

// A live wl_subsurface still holds the role.
func TestSubsurfaceTwiceRefused(t *testing.T) {
	rc, done := newRoleClient(t)
	defer done()
	s := rc.surface()
	rc.send((&wire{}).msg(idSubc, 1, rc.id(), s, rc.parent))
	rc.send((&wire{}).msg(idSubc, 1, rc.id(), s, rc.parent))
	if e := rc.errs(); !strings.Contains(e, "already has a role") {
		t.Fatalf("errors %q, want a role error", e)
	}
}

func (rc *roleClient) xdgToplevel(s uint32) (xs, tl uint32) {
	xs, tl = rc.id(), rc.id()
	rc.send((&wire{}).msg(idWm, 2, xs, s))
	rc.send((&wire{}).msg(xs, 1, tl))
	return
}

func (rc *roleClient) xdgPopup(s uint32) (xs, pp uint32) {
	xs, pp = rc.id(), rc.id()
	pos := rc.id()
	rc.send((&wire{}).msg(idWm, 1, pos).msg(pos, 1, 8, 8).msg(pos, 2, 0, 0, 4, 4))
	rc.send((&wire{}).msg(idWm, 2, xs, s))
	rc.send((&wire{}).msg(xs, 2, pp, rc.parent+1, pos))
	return
}

// events counts the events op of object obj.
func (rc *roleClient) events(obj, op uint32) (n int) {
	for _, e := range rc.tc.evs {
		if e.obj == obj && e.op == op {
			n++
		}
	}
	return
}

// TestToplevelRoleReuse: xdg_toplevel and xdg_surface destroyed, then both
// made again on the same wl_surface. The window is gone in between, and the
// new one waits for its first configure like any other.
func TestToplevelRoleReuse(t *testing.T) {
	rc, done := newRoleClient(t)
	defer done()
	s := rc.surface()
	xs1, tl1 := rc.xdgToplevel(s)
	rc.send((&wire{}).msg(s, 6))
	if rc.events(xs1, 0) == 0 {
		t.Fatal("no first configure")
	}
	rc.send((&wire{}).msg(xs1, 4, rc.tc.lastSerial(xs1)))
	rc.buffer(s)
	_, _, wins, _ := rc.c.Counts()
	if wins != 2 {
		t.Fatalf("%d windows, want 2", wins)
	}
	rc.send((&wire{}).msg(tl1, 0).msg(xs1, 0))
	_, _, wins, _ = rc.c.Counts()
	if wins != 1 {
		t.Fatalf("%d windows after destroying the toplevel, want 1", wins)
	}
	q := rc.surf(s)
	rc.c.Do(func() {
		if q.bw != 0 || q.pix != nil || q.role != nil || q.xdg != nil {
			t.Errorf("surface keeps state of the old window: bw=%d role=%v xdg=%v", q.bw, q.role, q.xdg)
		}
	})
	xs2, _ := rc.xdgToplevel(s)
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
	rc.send((&wire{}).msg(s, 6))
	if rc.events(xs2, 0) == 0 {
		t.Error("the new xdg_surface got no first configure")
	}
	rc.c.Do(func() {
		if x := q.xdg; x == nil || x.acked || !x.configured {
			t.Errorf("xdg state not fresh: %+v", x)
		}
	})
	rc.send((&wire{}).msg(xs2, 4, rc.tc.lastSerial(xs2)))
	rc.buffer(s)
	_, _, wins, _ = rc.c.Counts()
	if wins != 2 {
		t.Fatalf("%d windows after reuse, want 2", wins)
	}
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
}

func (tc *testClient) lastSerial(obj uint32) uint32 {
	for i := len(tc.evs) - 1; i >= 0; i-- {
		if e := tc.evs[i]; e.obj == obj && e.op == 0 && len(e.body) >= 4 {
			return binary.LittleEndian.Uint32(e.body)
		}
	}
	return 0
}

// TestPopupRoleReuse: the same for xdg_popup.
func TestPopupRoleReuse(t *testing.T) {
	rc, done := newRoleClient(t)
	defer done()
	s := rc.surface()
	xs1, pp1 := rc.xdgPopup(s)
	rc.send((&wire{}).msg(s, 6))
	rc.send((&wire{}).msg(xs1, 4, rc.tc.lastSerial(xs1)))
	rc.buffer(s)
	rc.send((&wire{}).msg(pp1, 0).msg(xs1, 0))
	if _, _, _, p := rc.c.Counts(); p != 0 {
		t.Fatalf("%d popups after destroy", p)
	}
	xs2, _ := rc.xdgPopup(s)
	rc.send((&wire{}).msg(s, 6))
	if e := rc.errs(); e != "" {
		t.Fatalf("protocol errors: %s", e)
	}
	if rc.events(xs2, 0) == 0 {
		t.Error("the new popup got no configure")
	}
	if _, _, _, p := rc.c.Counts(); p != 1 {
		t.Fatalf("%d popups after reuse, want 1", p)
	}
}

// Real role changes stay errors.
func TestRoleChangeRefused(t *testing.T) {
	type step func(rc *roleClient, s uint32)
	destroyedSub := func(rc *roleClient, s uint32) {
		sub := rc.id()
		rc.send((&wire{}).msg(idSubc, 1, sub, s, rc.parent))
		rc.send((&wire{}).msg(sub, 0))
	}
	destroyedToplevel := func(rc *roleClient, s uint32) {
		xs, tl := rc.xdgToplevel(s)
		rc.send((&wire{}).msg(tl, 0).msg(xs, 0))
	}
	destroyedPopup := func(rc *roleClient, s uint32) {
		xs, pp := rc.xdgPopup(s)
		rc.send((&wire{}).msg(pp, 0).msg(xs, 0))
	}
	getSub := func(rc *roleClient, s uint32) { rc.send((&wire{}).msg(idSubc, 1, rc.id(), s, rc.parent)) }
	getXdg := func(rc *roleClient, s uint32) { rc.send((&wire{}).msg(idWm, 2, rc.id(), s)) }
	getTop := func(rc *roleClient, s uint32) {
		xs := rc.id()
		rc.send((&wire{}).msg(idWm, 2, xs, s))
		rc.send((&wire{}).msg(xs, 1, rc.id()))
	}
	getPop := func(rc *roleClient, s uint32) { rc.xdgPopup(s) }
	for _, tt := range []struct {
		name      string
		first, do step
	}{
		{"subsurface to xdg_surface", destroyedSub, getXdg},
		{"toplevel to subsurface", destroyedToplevel, getSub},
		{"popup to subsurface", destroyedPopup, getSub},
		{"toplevel to popup", destroyedToplevel, getPop},
		{"popup to toplevel", destroyedPopup, getTop},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rc, done := newRoleClient(t)
			defer done()
			s := rc.surface()
			tt.first(rc, s)
			if e := rc.errs(); e != "" {
				t.Fatalf("setup: %s", e)
			}
			tt.do(rc, s)
			if e := rc.errs(); !strings.Contains(e, "role") {
				t.Fatalf("errors %q, want a role error", e)
			}
		})
	}
}

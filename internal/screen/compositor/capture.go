package compositor

import (
	"errors"
	"fmt"
	"image"
)

// ErrNoWindow means the window asked for does not exist (any more) or is not
// on the desktop.
var ErrNoWindow = errors.New("no such window")

// Picture is a part of the desktop as pixels, 0x00RRGGBB, row by row.
type Picture struct {
	// Rect is where the picture is on the desktop (the window's frame, or
	// the region asked for).
	Rect             image.Rectangle
	Pix              []uint32
	ScreenW, ScreenH int
}

// CaptureScreen returns the desktop as it is now, all of it or the region
// (in desktop coordinates, which must lie inside it).
func (c *Compositor) CaptureScreen(region *image.Rectangle) (*Picture, error) {
	var pic *Picture
	var err error
	if !c.Do(func() {
		c.flushFrame()
		r := Rect{0, 0, c.w, c.h}
		if region != nil {
			q := Rect{region.Min.X, region.Min.Y, region.Max.X, region.Max.Y}
			if q.Empty() || q.Intersect(r) != q {
				err = fmt.Errorf("region %v is not inside the desktop (%dx%d)", *region, c.w, c.h)
				return
			}
			r = q
		}
		pic = c.copyOut(r)
	}) {
		return nil, ErrEnded
	}
	return pic, err
}

// CaptureWindow draws one window by itself, as if nothing covered it and
// nothing else were on the desktop: its frame (when we draw one), its
// subsurfaces and its own popups and their popups, over the background
// colour. Other windows, including dialogs of this one, are not in the
// picture. The picture is cropped to the desktop. region, if not nil, is in
// the picture's own coordinates (its top left is 0,0).
func (c *Compositor) CaptureWindow(id uint32, region *image.Rectangle) (*Picture, error) {
	var pic *Picture
	var err error
	if !c.Do(func() {
		var w *Window
		for _, q := range c.windows {
			if q.id == id && q.mapped {
				w = q
			}
		}
		if w == nil {
			err = ErrNoWindow
			return
		}
		screen := Rect{0, 0, c.w, c.h}
		r := w.visibleRect()
		var own []*Popup
		for _, p := range c.popups {
			if !p.mapped || p.rootWindow() != w {
				continue
			}
			if ox, oy, ok := p.parentOrigin(); ok {
				r = r.Union(p.rect.Add(ox, oy))
				own = append(own, p)
			}
		}
		r = r.Intersect(screen)
		if r.Empty() {
			err = fmt.Errorf("window %d is outside the desktop", id)
			return
		}
		// what is asked for, in desktop coordinates
		want := r
		if region != nil {
			q := Rect{region.Min.X + r.X0, region.Min.Y + r.Y0, region.Max.X + r.X0, region.Max.Y + r.Y0}
			if region.Min.X < 0 || region.Min.Y < 0 || q.Empty() || q.Intersect(r) != q {
				err = fmt.Errorf("region %v is not inside window %d (%dx%d)", *region, id, r.W(), r.H())
				return
			}
			want = q
		}
		// draw into a buffer of the desktop's size, which every drawing
		// function takes as c.fb
		saved := c.fb
		c.fb = make([]uint32, c.w*c.h)
		defer func() { c.fb = saved }()
		c.fill(want, bgColor)
		c.drawWindow(w, want)
		for _, p := range own {
			if ox, oy, ok := p.s.screenOrigin(); ok {
				c.drawTree(p.s, ox, oy, want)
			}
		}
		pic = c.copyOut(want)
	}) {
		return nil, ErrEnded
	}
	return pic, err
}

// copyOut copies r out of c.fb with the alpha byte cleared.
func (c *Compositor) copyOut(r Rect) *Picture {
	pix := make([]uint32, r.W()*r.H())
	for y := r.Y0; y < r.Y1; y++ {
		dst := pix[(y-r.Y0)*r.W() : (y-r.Y0+1)*r.W()]
		src := c.fb[y*c.w+r.X0 : y*c.w+r.X1]
		for i, p := range src {
			dst[i] = p & 0x00ffffff
		}
	}
	return &Picture{Rect: image.Rect(r.X0, r.Y0, r.X1, r.Y1), Pix: pix, ScreenW: c.w, ScreenH: c.h}
}

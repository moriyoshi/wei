package client

import (
	"fmt"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Drawing. QEMU with a plain VGA or virtio device only ever sends
// DRAW_COPY (and surface and cursor messages); a guest driver for the QXL
// device can send the other operations. All of them that have an exact,
// documented meaning are drawn here. Those without one (strokes, text,
// composites, an opaque draw with a brush) are refused by name: the picture
// would be wrong, so the user is told (OnNotice) instead of being shown it.

// unsupported counts, logs and reports a draw operation that is refused.
func (c *Client) unsupported(what string) {
	c.Stats.UnsupportedDraw.Add(1)
	if !c.display.warned["unsup:"+what] {
		c.display.warned["unsup:"+what] = true
		c.logf("unsupported draw: %s", what)
		if c.opt.OnNotice != nil {
			cb := c.opt.OnNotice
			c.mu.Unlock()
			cb("The screen shows something this viewer can't draw (" + what + "); the picture may be incomplete.")
			c.mu.Lock()
		}
	}
}

// undecodable tells the user, once, that a picture could not be decoded: without it the area stays as it was,
// which is black for a first picture, and nothing says why. c.mu is held.
func (c *Client) undecodable(err error) {
	if c.display.warned["undecodable"] {
		return
	}
	c.display.warned["undecodable"] = true
	if c.opt.OnNotice != nil {
		cb := c.opt.OnNotice
		c.mu.Unlock()
		cb("A picture from the machine can't be decoded here (" + err.Error() + "); parts of the screen may be missing or out of date.")
		c.mu.Lock()
	}
}

// draw handles one DRAW_* message. c.mu is held.
func (c *Client) draw(typ uint16, body []byte) (bool, error) {
	switch typ {
	case spice.MsgDisplayDrawFill:
		m, err := spice.DecodeDrawFill(body)
		if err != nil {
			return false, err
		}
		return c.drawFill(m), nil
	case spice.MsgDisplayDrawCopy, spice.MsgDisplayDrawBlend:
		m, err := spice.DecodeDrawCopy(body)
		if err != nil {
			return false, err
		}
		return c.drawCopy(m), nil
	case spice.MsgDisplayDrawOpaque:
		m, err := spice.DecodeDrawOpaque(body)
		if err != nil {
			return false, err
		}
		if m.Brush.Type != spice.BrushNone {
			c.unsupported("opaque copy with a brush")
			return false, nil
		}
		return c.drawCopy(m), nil
	case spice.MsgDisplayDrawBlackness, spice.MsgDisplayDrawWhiteness, spice.MsgDisplayDrawInvers:
		m, err := spice.DecodeDrawMask(body)
		if err != nil {
			return false, err
		}
		op := spice.RopOpBlackness
		switch typ {
		case spice.MsgDisplayDrawWhiteness:
			op = spice.RopOpWhiteness
		case spice.MsgDisplayDrawInvers:
			op = spice.RopOpInvers
		}
		return c.paint(m.Base, m.Mask, func(x, y int, d []byte) { ropPixel(op, nil, nil, d) }), nil
	case spice.MsgDisplayDrawRop3:
		m, err := spice.DecodeDrawRop3(body)
		if err != nil {
			return false, err
		}
		return c.drawRop3(m), nil
	case spice.MsgDisplayDrawTransparent:
		m, err := spice.DecodeDrawTransparent(body)
		if err != nil {
			return false, err
		}
		return c.drawTransparent(m), nil
	case spice.MsgDisplayDrawAlphaBlend:
		m, err := spice.DecodeDrawAlphaBlend(body)
		if err != nil {
			return false, err
		}
		return c.drawAlphaBlend(m), nil
	case spice.MsgDisplayDrawStroke:
		c.unsupported("stroke")
	case spice.MsgDisplayDrawText:
		c.unsupported("text")
	case spice.MsgDisplayDrawComposite:
		c.unsupported("composite")
	}
	return false, nil
}

// ---- masks ----

// maskView reads the bits of a 1-bit mask bitmap.
type maskView struct {
	w, h, stride int
	data         []byte
	topDown, be  bool
	invert       bool
	offX, offY   int // surface point that sits on mask pixel (0,0)
}

// newMask prepares a mask for a draw whose box starts at box. ok is false
// if the mask image is of a kind that can't be read.
func (c *Client) newMask(m spice.Mask, box spice.Rect) (mv *maskView, ok bool) {
	if m.Image == nil {
		return nil, true
	}
	im := m.Image
	if im.Type != spice.ImageBitmap || (im.Format != spice.BitmapFmt1BitLE && im.Format != spice.BitmapFmt1BitBE) {
		c.unsupported("a mask that is not a 1-bit bitmap")
		return nil, false
	}
	if im.Stride < (im.Width+7)/8 || uint64(im.Stride)*uint64(im.Height) > uint64(len(im.Data)) {
		c.logf("mask bitmap is shorter than its size")
		return nil, false
	}
	return &maskView{w: int(im.Width), h: int(im.Height), stride: int(im.Stride), data: im.Data,
		topDown: im.BFlags&spice.BitmapTopDown != 0, be: im.Format == spice.BitmapFmt1BitBE,
		invert: m.Flags&spice.MaskInvers != 0,
		// mask pixel (pos.x, pos.y) is under the top-left corner of the box
		offX: int(box.Left) - int(m.Pos.X), offY: int(box.Top) - int(m.Pos.Y)}, true
}

func (mv *maskView) at(x, y int) bool {
	if mv == nil {
		return true
	}
	mx, my := x-mv.offX, y-mv.offY
	bit := false
	if mx >= 0 && my >= 0 && mx < mv.w && my < mv.h {
		row := my
		if !mv.topDown {
			row = mv.h - 1 - my
		}
		b := mv.data[row*mv.stride+mx>>3]
		if mv.be {
			bit = b>>(7-uint(mx&7))&1 != 0
		} else {
			bit = b>>uint(mx&7)&1 != 0
		}
	}
	return bit != mv.invert
}

// paint calls fn for every pixel of the draw's box that is inside the clip
// and the mask, and records the damage.
func (c *Client) paint(base spice.DrawBase, m spice.Mask, fn func(x, y int, dst []byte)) bool {
	s := c.display.surfaces[base.SurfaceID]
	if s == nil {
		return false
	}
	mv, ok := c.newMask(m, base.Box)
	if !ok {
		return false
	}
	any := false
	for _, r := range regions(s, base.Box, base.Clip) {
		for y := int(r.Top); y < int(r.Bottom); y++ {
			row := s.pix[(y*int(s.w))*4:]
			for x := int(r.Left); x < int(r.Right); x++ {
				if mv.at(x, y) {
					fn(x, y, row[x*4:x*4+4])
				}
			}
		}
		c.addDamage(r)
		any = true
	}
	return any
}

// ---- raster operations ----

// ropPixel combines src (and brush, for the inverse flags) with dst per the
// SPICE rop descriptor: invert flags, then one operation, then INVERS_RES.
// src is the colour the operation uses (the brush for a fill, the image
// pixel for a copy); nil means black (only the constant operations).
func ropPixel(ropd uint16, src, _ []byte, dst []byte) {
	for i := 0; i < 3; i++ {
		var sv byte
		if src != nil {
			sv = src[i]
		}
		if ropd&(spice.RopInversSrc|spice.RopInversBrush) != 0 {
			sv = ^sv
		}
		dv := dst[i]
		if ropd&spice.RopInversDest != 0 {
			dv = ^dv
		}
		var r byte
		switch {
		case ropd&spice.RopOpPut != 0:
			r = sv
		case ropd&spice.RopOpOr != 0:
			r = dv | sv
		case ropd&spice.RopOpAnd != 0:
			r = dv & sv
		case ropd&spice.RopOpXor != 0:
			r = dv ^ sv
		case ropd&spice.RopOpBlackness != 0:
			r = 0
		case ropd&spice.RopOpWhiteness != 0:
			r = 0xFF
		case ropd&spice.RopOpInvers != 0:
			r = ^dv
		default:
			r = dv
		}
		if ropd&spice.RopInversRes != 0 {
			r = ^r
		}
		dst[i] = r
	}
	dst[3] = 255
}

// rop3 evaluates a Windows-style ternary raster operation bitwise: bit
// (p<<2 | s<<1 | d) of the code is the result for those input bits.
func rop3(code, p, s, d byte) byte {
	var r byte
	for i := uint(0); i < 8; i++ {
		if code>>i&1 == 0 {
			continue
		}
		t := byte(0xFF)
		if i&4 != 0 {
			t &= p
		} else {
			t &= ^p
		}
		if i&2 != 0 {
			t &= s
		} else {
			t &= ^s
		}
		if i&1 != 0 {
			t &= d
		} else {
			t &= ^d
		}
		r |= t
	}
	return r
}

// brushPixel returns the brush colour at surface point (x, y).
func (c *Client) brushReader(b spice.Brush) (func(x, y int) []byte, bool) {
	switch b.Type {
	case spice.BrushNone:
		return func(int, int) []byte { return []byte{0, 0, 0, 255} }, true
	case spice.BrushSolid:
		col := []byte{byte(b.Color >> 16), byte(b.Color >> 8), byte(b.Color), 255}
		return func(int, int) []byte { return col }, true
	case spice.BrushPattern:
		rgba, w, h, err := c.imageRGBA(b.Pattern)
		if err != nil || w == 0 || h == 0 {
			c.logf("pattern brush: %v", err)
			return nil, false
		}
		pat := append([]byte(nil), rgba...) // the scratch buffer is reused by the next image
		return func(x, y int) []byte {
			px := ((x-int(b.PatPos.X))%w + w) % w
			py := ((y-int(b.PatPos.Y))%h + h) % h
			return pat[(py*w+px)*4:][:4]
		}, true
	}
	return nil, false
}

func (c *Client) drawFill(m spice.DrawFill) bool {
	// the common case: a solid fill, no mask, a plain put
	if m.Brush.Type == spice.BrushSolid && m.Mask.Image == nil && m.Rop == spice.RopOpPut {
		return c.fillSolid(m)
	}
	br, ok := c.brushReader(m.Brush)
	if !ok {
		return false
	}
	rop := m.Rop
	return c.paint(m.Base, m.Mask, func(x, y int, d []byte) { ropPixel(rop, br(x, y), nil, d) })
}

func (c *Client) fillSolid(m spice.DrawFill) bool {
	s := c.display.surfaces[m.Base.SurfaceID]
	if s == nil {
		return false
	}
	col := [4]byte{byte(m.Brush.Color >> 16), byte(m.Brush.Color >> 8), byte(m.Brush.Color), 255}
	any := false
	for _, r := range regions(s, m.Base.Box, m.Base.Clip) {
		w := r.Width()
		first := s.pix[(int(r.Top)*int(s.w)+int(r.Left))*4:]
		row := first[:w*4]
		for x := 0; x < w; x++ {
			copy(row[x*4:], col[:])
		}
		for y := int(r.Top) + 1; y < int(r.Bottom); y++ {
			copy(s.pix[(y*int(s.w)+int(r.Left))*4:], row)
		}
		c.addDamage(r)
		any = true
	}
	return any
}

// source is an image placed into a draw's box (nearest neighbour scaling).
type source struct {
	rgba           []byte
	iw             int
	src, box       spice.Rect
	sw, sh, bw, bh int
}

// newSource decodes im and checks the source area. ok is false (and the
// reason logged) if the draw can't be done.
func (c *Client) newSource(im *spice.Image, src, box spice.Rect) (*source, bool) {
	if im == nil || box.Empty() {
		return nil, false
	}
	rgba, iw, ih, err := c.imageRGBA(im)
	if err != nil {
		c.Stats.DecodeErrors.Add(1)
		c.logf("draw: %v", err)
		c.undecodable(err)
		return nil, false
	}
	if src.Left < 0 || src.Top < 0 || int(src.Right) > iw || int(src.Bottom) > ih || src.Empty() {
		c.logf("draw: source area %+v outside %dx%d image", src, iw, ih)
		return nil, false
	}
	return &source{rgba: rgba, iw: iw, src: src, box: box, sw: src.Width(), sh: src.Height(), bw: box.Width(), bh: box.Height()}, true
}

func (sc *source) at(x, y int) []byte {
	sx := int(sc.src.Left) + (x-int(sc.box.Left))*sc.sw/sc.bw
	sy := int(sc.src.Top) + (y-int(sc.box.Top))*sc.sh/sc.bh
	return sc.rgba[(sy*sc.iw+sx)*4:][:4]
}

func (c *Client) drawCopy(m spice.DrawCopy) bool {
	s := c.display.surfaces[m.Base.SurfaceID]
	if s == nil || m.Image == nil {
		return false
	}
	sc, ok := c.newSource(m.Image, m.SrcArea, m.Base.Box)
	if !ok {
		return false
	}
	// the common case: a 1:1 put with no mask
	if m.Rop == spice.RopOpPut && m.Mask.Image == nil && sc.sw == sc.bw && sc.sh == sc.bh {
		any := false
		for _, r := range regions(s, m.Base.Box, m.Base.Clip) {
			w := r.Width()
			for y := int(r.Top); y < int(r.Bottom); y++ {
				sy := int(sc.src.Top) + y - int(sc.box.Top)
				sx := int(sc.src.Left) + int(r.Left) - int(sc.box.Left)
				copy(s.pix[(y*int(s.w)+int(r.Left))*4:][:w*4], sc.rgba[(sy*sc.iw+sx)*4:][:w*4])
			}
			c.addDamage(r)
			any = true
		}
		return any
	}
	rop := m.Rop
	return c.paint(m.Base, m.Mask, func(x, y int, d []byte) { ropPixel(rop, sc.at(x, y), nil, d) })
}

func (c *Client) drawRop3(m spice.DrawRop3) bool {
	br, ok := c.brushReader(m.Brush)
	if !ok {
		return false
	}
	var sc *source
	if m.Image != nil {
		if sc, ok = c.newSource(m.Image, m.SrcArea, m.Base.Box); !ok {
			return false
		}
	}
	black := []byte{0, 0, 0, 255}
	code := m.Rop3
	return c.paint(m.Base, m.Mask, func(x, y int, d []byte) {
		p, sp := br(x, y), black
		if sc != nil {
			sp = sc.at(x, y)
		}
		for i := 0; i < 3; i++ {
			d[i] = rop3(code, p[i], sp[i], d[i])
		}
		d[3] = 255
	})
}

func (c *Client) drawTransparent(m spice.DrawTransparent) bool {
	sc, ok := c.newSource(m.Image, m.SrcArea, m.Base.Box)
	if !ok {
		return false
	}
	key := [3]byte{byte(m.TrueColor >> 16), byte(m.TrueColor >> 8), byte(m.TrueColor)}
	return c.paint(m.Base, spice.Mask{}, func(x, y int, d []byte) {
		p := sc.at(x, y)
		if p[0] == key[0] && p[1] == key[1] && p[2] == key[2] {
			return
		}
		d[0], d[1], d[2], d[3] = p[0], p[1], p[2], 255
	})
}

func (c *Client) drawAlphaBlend(m spice.DrawAlphaBlend) bool {
	sc, ok := c.newSource(m.Image, m.SrcArea, m.Base.Box)
	if !ok {
		return false
	}
	// A source with its own alpha (an RGBA bitmap) has it multiplied in.
	perPixel := m.Image.Type == spice.ImageBitmap && m.Image.Format == spice.BitmapFmtRGBA
	ga := int(m.Alpha)
	return c.paint(m.Base, spice.Mask{}, func(x, y int, d []byte) {
		p := sc.at(x, y)
		a := ga
		if perPixel {
			a = a * int(p[3]) / 255
		}
		for i := 0; i < 3; i++ {
			d[i] = byte((int(p[i])*a + int(d[i])*(255-a) + 127) / 255)
		}
		d[3] = 255
	})
}

var _ = fmt.Sprint

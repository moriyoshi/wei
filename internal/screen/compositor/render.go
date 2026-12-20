package compositor

import (
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// ---- frame pacing ----

func (c *Compositor) scheduleFrame() {
	if c.frameArmed || c.sinkBusy {
		return
	}
	if c.dmg.Empty() && len(c.cbWaiting) == 0 && c.unsent.Empty() {
		return
	}
	if c.sink == nil && len(c.cbWaiting) == 0 {
		return
	}
	d := frameInterval - time.Since(c.lastFrame)
	if c.sink == nil {
		d = max(d, c.cfg.IdleFrameInterval)
	}
	if d < 0 {
		d = 0
	}
	c.frameTimer.Reset(d)
	c.frameArmed = true
}

// onFrame is the output's "vblank": compose what changed, hand it to the
// sink, and only then release the clients' frame callbacks. A sink that is
// behind makes clients wait.
func (c *Compositor) onFrame() {
	c.lastFrame = time.Now()
	if c.sink != nil {
		if c.sinkBusy {
			return
		}
		if !c.dmg.Empty() {
			c.compose()
		}
		if !c.unsent.Empty() {
			rects := append([]Rect(nil), c.unsent.Rects...)
			c.frame.Hints = c.videoHints(c.lastFrame)
			if !c.sink.Present(&c.frame, rects) {
				c.sinkBusy = true // SinkReady resumes
				return
			}
			c.unsent.Clear()
			c.stats.Frames++
		}
	}
	c.sendFrameCallbacks()
	c.scheduleFrame()
}

// flushFrame composes pending damage without a sink (screenshots).
func (c *Compositor) flushFrame() {
	if !c.dmg.Empty() {
		c.compose()
	}
}

func (c *Compositor) sendFrameCallbacks() {
	if len(c.cbWaiting) == 0 {
		return
	}
	t := c.seat.now()
	cbs := c.cbWaiting
	c.cbWaiting = nil
	for _, cb := range cbs {
		if cb.res.Dead() {
			continue
		}
		wl.WlCallbackDone(cb.res, t)
		cb.res.Destroy()
	}
}

// ---- composition ----

func (c *Compositor) compose() {
	c.stats.Composites++
	if c.dbgDamage > 0 {
		c.dbgDamage--
		c.logf("compose damage %v", c.dmg.Rects)
	}
	screen := Rect{0, 0, c.w, c.h}
	if want := len(c.notice) > 0 && !c.anyMapped(); want != c.noticeOn {
		c.noticeOn = want
		c.dmg.Add(screen)
	}
	for _, r := range c.dmg.Rects {
		r = r.Intersect(screen)
		if r.Empty() {
			continue
		}
		c.stats.PixelsDrawn += int64(r.Area())
		c.fill(r, bgColor)
		for _, w := range c.windows {
			if !w.mapped || w.frameRect().Intersect(r).Empty() {
				continue
			}
			c.drawWindow(w, r)
		}
		for _, p := range c.popups {
			if !p.mapped {
				continue
			}
			ox, oy, ok := p.s.screenOrigin()
			if ok {
				c.drawTree(p.s, ox, oy, r)
			}
		}
		if c.noticeOn {
			c.drawNotice(r)
		}
		c.unsent.Add(r)
	}
	c.dmg.Clear()
}

func (c *Compositor) anyMapped() bool {
	for _, w := range c.windows {
		if w.mapped {
			return true
		}
	}
	return false
}

// drawNotice draws the lines of SetNotice centred on the empty desktop: the
// first line large, the others at normal size, an empty line is a gap.
func (c *Compositor) drawNotice(clip Rect) {
	if c.noticeBmp == nil {
		c.noticeBmp = make([]*bitmap, len(c.notice))
		for i, l := range c.notice {
			sc := 1
			if i == 0 {
				sc = 2
			}
			c.noticeBmp[i] = c.fonts.render(l, sc)
		}
	}
	const gap = 8
	total := 0
	for i, b := range c.noticeBmp {
		if c.notice[i] == "" {
			total += gap * 2
		} else {
			total += b.h + gap
		}
	}
	y := max(8, (c.h-total)/2)
	for i, b := range c.noticeBmp {
		if c.notice[i] == "" {
			y += gap * 2
			continue
		}
		x := max(8, (c.w-b.w)/2)
		col := uint32(0x00dde3ea)
		if i == 0 {
			col = 0x00ffffff
		}
		c.drawText(b, x, y, c.w-16, col, clip)
		y += b.h + gap
	}
}

func (c *Compositor) fill(r Rect, col uint32) {
	r = r.Intersect(Rect{0, 0, c.w, c.h})
	for y := r.Y0; y < r.Y1; y++ {
		row := c.fb[y*c.w+r.X0 : y*c.w+r.X1]
		for i := range row {
			row[i] = col
		}
	}
}

func (c *Compositor) drawWindow(w *Window, clip Rect) {
	if w.hasFrame() {
		c.drawFrame(w, clip)
		cr := w.contentRect().Intersect(clip)
		c.fill(cr, 0x00101010)
	}
	ox, oy, ok := w.s.screenOrigin()
	if !ok {
		return
	}
	c.drawTree(w.s, ox, oy, clip)
}

func (c *Compositor) drawTree(s *Surface, ox, oy int, clip Rect) {
	for _, ch := range s.stack {
		if ch == s {
			c.blit(s, ox, oy, clip)
		} else if ch.sub != nil {
			c.drawTree(ch, ox+ch.sub.x, oy+ch.sub.y, clip)
		}
	}
}

func blend(d, s uint32) uint32 {
	a := s >> 24
	if a == 255 {
		return s
	}
	if a == 0 {
		return d
	}
	ia := 255 - a
	rb := (d & 0x00ff00ff) * ia
	rb = ((rb + (rb>>8)&0x00ff00ff + 0x00800080) >> 8) & 0x00ff00ff
	ag := (d >> 8 & 0x00ff00ff) * ia
	ag = (ag + (ag>>8)&0x00ff00ff + 0x00800080) & 0xff00ff00
	return s + (rb | ag)
}

func (c *Compositor) blit(s *Surface, ox, oy int, clip Rect) {
	if s.pix == nil {
		return
	}
	w, h := s.size()
	dr := xywh(ox, oy, w, h).Intersect(clip).Intersect(Rect{0, 0, c.w, c.h})
	if dr.Empty() {
		return
	}
	unscaled := !s.hasSrc && s.dstW == 0 && s.scale == 1
	if unscaled && !(s.tr&1 == 1) {
		for y := dr.Y0; y < dr.Y1; y++ {
			sy := y - oy
			src := s.pix[sy*s.bw+(dr.X0-ox) : sy*s.bw+(dr.X1-ox)]
			dst := c.fb[y*c.w+dr.X0 : y*c.w+dr.X1]
			if s.opaque {
				copy(dst, src)
			} else {
				for i, p := range src {
					dst[i] = blend(dst[i], p)
				}
			}
		}
		return
	}
	// scaled or cropped: nearest neighbour
	sx0, sy0, sw, sh := 0.0, 0.0, float64(s.bw), float64(s.bh)
	if s.hasSrc {
		sc := float64(s.scale)
		sx0, sy0, sw, sh = s.src[0]*sc, s.src[1]*sc, s.src[2]*sc, s.src[3]*sc
	}
	fx := sw / float64(w)
	fy := sh / float64(h)
	for y := dr.Y0; y < dr.Y1; y++ {
		sy := int(sy0 + (float64(y-oy)+0.5)*fy)
		if sy < 0 {
			sy = 0
		}
		if sy >= s.bh {
			sy = s.bh - 1
		}
		row := s.pix[sy*s.bw : (sy+1)*s.bw]
		dst := c.fb[y*c.w : (y+1)*c.w]
		for x := dr.X0; x < dr.X1; x++ {
			sx := int(sx0 + (float64(x-ox)+0.5)*fx)
			if sx < 0 {
				sx = 0
			}
			if sx >= s.bw {
				sx = s.bw - 1
			}
			p := row[sx]
			if s.opaque {
				dst[x] = p
			} else {
				dst[x] = blend(dst[x], p)
			}
		}
	}
}

// ---- decorations ----

type bitmap struct {
	w, h int
	a    []uint8
}

func (c *Compositor) drawText(b *bitmap, x, y int, maxW int, col uint32, clip Rect) {
	if b == nil || b.w == 0 {
		return
	}
	for by := 0; by < b.h; by++ {
		py := y + by
		if py < clip.Y0 || py >= clip.Y1 {
			continue
		}
		for bx := 0; bx < min(b.w, maxW); bx++ {
			px := x + bx
			if px < clip.X0 || px >= clip.X1 {
				continue
			}
			a := uint32(b.a[by*b.w+bx])
			if a == 0 {
				continue
			}
			i := py*c.w + px
			c.fb[i] = blend(c.fb[i], (col&0xffffff)*0+scaleAlpha(col, a))
		}
	}
}

// scaleAlpha premultiplies colour col (0x00RRGGBB) by alpha a.
func scaleAlpha(col, a uint32) uint32 {
	r := (col >> 16 & 255) * a / 255
	g := (col >> 8 & 255) * a / 255
	b := (col & 255) * a / 255
	return a<<24 | r<<16 | g<<8 | b
}

func (c *Compositor) rect(r Rect, col uint32, clip Rect) {
	c.fill(r.Intersect(clip), col)
}

func (c *Compositor) drawFrame(w *Window, clip Rect) {
	fr := w.frameRect()
	border, titleBg, fg := uint32(0x00555b63), uint32(0x00555b63), uint32(0x00d0d0d0)
	if w.activated {
		border, titleBg, fg = 0x00386fa4, 0x00386fa4, 0x00ffffff
	}
	c.rect(fr, border, clip)
	tb := Rect{fr.X0 + borderW, fr.Y0 + borderW, fr.X1 - borderW, fr.Y0 + borderW + titleH}
	c.rect(tb, titleBg, clip)
	if w.titleBmp == nil {
		w.titleBmp = c.fonts.render(w.title, 1)
	}
	right := tb.X1
	c.drawText(w.titleBmp, tb.X0+8, tb.Y0+(titleH-w.titleBmp.h)/2, max(0, right-2*btnW-tb.X0-12), fg, clip)
	// buttons
	cb := Rect{right - btnW, tb.Y0, right, tb.Y1}
	mb := Rect{right - 2*btnW, tb.Y0, right - btnW, tb.Y1}
	if w.hoverBtn == 2 {
		c.rect(cb, 0x00c0392b, clip)
	}
	if w.hoverBtn == 1 {
		c.rect(mb, 0x004a86c5, clip)
	}
	cx, cy := (cb.X0+cb.X1)/2, (cb.Y0+cb.Y1)/2
	for i := -5; i <= 5; i++ { // ×
		c.putPx(cx+i, cy+i, 0x00ffffff, clip)
		c.putPx(cx+i, cy-i, 0x00ffffff, clip)
		c.putPx(cx+i+1, cy+i, 0x00ffffff, clip)
		c.putPx(cx+i+1, cy-i, 0x00ffffff, clip)
	}
	mx, my := (mb.X0+mb.X1)/2, (mb.Y0+mb.Y1)/2
	if w.maximized {
		for i := -4; i <= 3; i++ {
			c.putPx(mx+i, my-2, 0x00ffffff, clip)
			c.putPx(mx+i, my+5, 0x00ffffff, clip)
			c.putPx(mx-4, my-2+i+2, 0x00ffffff, clip)
			c.putPx(mx+3, my-2+i+2, 0x00ffffff, clip)
		}
	} else {
		for i := -5; i <= 5; i++ {
			c.putPx(mx+i, my-5, 0x00ffffff, clip)
			c.putPx(mx+i, my-4, 0x00ffffff, clip)
			c.putPx(mx+i, my+5, 0x00ffffff, clip)
			c.putPx(mx-5, my+i, 0x00ffffff, clip)
			c.putPx(mx+5, my+i, 0x00ffffff, clip)
		}
	}
}

func (c *Compositor) putPx(x, y int, col uint32, clip Rect) {
	if clip.Contains(x, y) && x >= 0 && y >= 0 && x < c.w && y < c.h {
		c.fb[y*c.w+x] = col
	}
}

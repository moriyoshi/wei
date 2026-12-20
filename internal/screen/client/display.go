package client

import (
	"fmt"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

type surface struct {
	id, w, h uint32
	format   uint32
	pix      []byte // RGBA, w*h*4
}

type cached struct {
	rgba []byte
	w, h int
}

type displayState struct {
	surfaces   map[uint32]*surface
	primary    *surface
	cache      map[uint64]*cached
	cachePix   int64
	cacheLimit int64
	rawBuf     []byte // reusable decode buffers
	rgbaBuf    []byte
	warned     map[string]bool
	streams    map[uint32]*Stream // the video streams that are shown
}

func (d *displayState) init() {
	d.surfaces = map[uint32]*surface{}
	d.cache = map[uint64]*cached{}
	d.warned = map[string]bool{}
}

func (d *displayState) cacheClear() {
	d.cache = map[uint64]*cached{}
	d.cachePix = 0
}

// Frame calls fn with the primary surface (RGBA, stride w*4) while holding
// the lock. fn must not keep pix.
func (c *Client) Frame(fn func(pix []byte, w, h int)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.display.primary; p != nil {
		fn(p.pix, int(p.w), int(p.h))
	} else {
		fn(nil, 0, 0)
	}
}

// Size returns the size of the primary surface.
func (c *Client) Size() (w, h int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.display.primary; p != nil {
		return int(p.w), int(p.h)
	}
	return 0, 0
}

// TakeDamage returns and resets the union of the changed region.
func (c *Client) TakeDamage() (x, y, w, h int, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasDamage {
		return 0, 0, 0, 0, false
	}
	d := c.damage
	c.hasDamage = false
	c.Arrivals.Painted()
	return int(d.Left), int(d.Top), d.Width(), d.Height(), true
}

// CopyRect copies a rectangle of the framebuffer to dst (tightly packed
// RGBA) and returns its size.
func (c *Client) CopyRect(dst []byte, x, y, w, h int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.display.primary
	if p == nil || x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > int(p.w) || y+h > int(p.h) || len(dst) < w*h*4 {
		return 0
	}
	for r := 0; r < h; r++ {
		copy(dst[r*w*4:(r+1)*w*4], p.pix[((y+r)*int(p.w)+x)*4:])
	}
	return w * h * 4
}

func (c *Client) addDamage(r spice.Rect) {
	if r.Empty() {
		return
	}
	c.Stats.DamagePx.Add(int64(r.Width()) * int64(r.Height()))
	if cb := c.opt.OnDamageRect; cb != nil {
		cb(int(r.Left), int(r.Top), r.Width(), r.Height())
	}
	if c.hasDamage {
		c.damage.Top = min(c.damage.Top, r.Top)
		c.damage.Left = min(c.damage.Left, r.Left)
		c.damage.Bottom = max(c.damage.Bottom, r.Bottom)
		c.damage.Right = max(c.damage.Right, r.Right)
	} else {
		c.damage, c.hasDamage = r, true
	}
}

func (c *Client) warnOnce(key string, format string, args ...any) {
	if !c.display.warned[key] {
		c.display.warned[key] = true
		c.logf(format, args...)
	}
}

func (c *Client) handleDisplay(ch *channel, typ uint16, body []byte) error {
	d := &c.display
	start := time.Now()
	c.mu.Lock()
	damaged := false
	err := func() error {
		switch typ {
		case spice.MsgDisplayMode:
			m, err := spice.DecodeDisplayMode(body)
			if err != nil {
				return err
			}
			// old style mode message: a primary surface without id
			return c.createSurface(spice.SurfaceCreate{SurfaceID: 0, Width: m.XRes, Height: m.YRes, Format: spice.SurfaceFmt32_xRGB, Flags: spice.SurfaceFlagPrimary})
		case spice.MsgDisplayMark:
		case spice.MsgDisplayReset:
			d.cacheClear()
			if d.primary != nil {
				for i := range d.primary.pix {
					d.primary.pix[i] = byte(0xFF * (i & 3 / 3))
				}
				c.addDamage(spice.Rect{Right: int32(d.primary.w), Bottom: int32(d.primary.h)})
				damaged = true
			}
		case spice.MsgDisplaySurfaceCreate:
			m, err := spice.DecodeSurfaceCreate(body)
			if err != nil {
				return err
			}
			if err := c.createSurface(m); err != nil {
				return err
			}
			damaged = true
		case spice.MsgDisplaySurfaceDestroy:
			id, err := spice.DecodeSurfaceDestroy(body)
			if err != nil {
				return err
			}
			if s := d.surfaces[id]; s != nil {
				if d.primary == s {
					d.primary = nil
				}
				delete(d.surfaces, id)
			}
		case spice.MsgDisplayMonitorsConfig:
			m, err := spice.DecodeMonitorsConfig(body)
			if err != nil {
				return err
			}
			c.logf("monitors config: %d heads max %d: %+v", len(m.Heads), m.MaxAllowed, m.Heads)
		case spice.MsgDisplayDrawFill, spice.MsgDisplayDrawOpaque, spice.MsgDisplayDrawCopy, spice.MsgDisplayDrawBlend,
			spice.MsgDisplayDrawBlackness, spice.MsgDisplayDrawWhiteness, spice.MsgDisplayDrawInvers,
			spice.MsgDisplayDrawRop3, spice.MsgDisplayDrawTransparent, spice.MsgDisplayDrawAlphaBlend,
			spice.MsgDisplayDrawStroke, spice.MsgDisplayDrawText, spice.MsgDisplayDrawComposite:
			c.Stats.Draws.Add(1)
			var err error
			damaged, err = c.draw(typ, body)
			if err != nil {
				c.Stats.DecodeErrors.Add(1)
				return err
			}
		case spice.MsgDisplayCopyBits:
			m, err := spice.DecodeCopyBits(body)
			if err != nil {
				return err
			}
			c.Stats.Draws.Add(1)
			damaged = c.copyBits(m)
		case spice.MsgDisplayInvalList:
			m, err := spice.DecodeInvalList(body)
			if err != nil {
				return err
			}
			for _, r := range m.Resources {
				if e := d.cache[r.ID]; e != nil {
					d.cachePix -= int64(e.w * e.h)
					delete(d.cache, r.ID)
				}
			}
		case spice.MsgDisplayInvalAllPixmaps:
			d.cacheClear()
		case spice.MsgDisplayInvalPalette, spice.MsgDisplayInvalAllPalettes:
		case spice.MsgDisplayStreamCreate, spice.MsgDisplayStreamData, spice.MsgDisplayStreamDataSized, spice.MsgDisplayStreamClip,
			spice.MsgDisplayStreamDestroy, spice.MsgDisplayStreamDestroyAll, spice.MsgDisplayStreamActivateReport:
			return c.streamMsg(typ, body)
		default:
			c.warnOnce(fmt.Sprint("msg", typ), "display: ignoring message %d", typ)
		}
		return nil
	}()
	if damaged {
		d := int64(time.Since(start))
		c.Stats.DecodeNanos.Add(d)
		c.Stats.DamagedMsgs.Add(1)
		c.drawTimes[c.drawTimesN%drawTimesKept] = d
		c.drawTimesN++
	}
	cb := c.opt.OnDamage
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if damaged && cb != nil {
		cb()
	}
	return nil
}

// Limits for surfaces a server can make us allocate.
const (
	maxSurfaces     = 32
	maxTotalSurface = 512 << 20
)

func (c *Client) createSurface(m spice.SurfaceCreate) error {
	d := &c.display
	if m.Width == 0 || m.Height == 0 || m.Width > spice.MaxSurfaceDim || m.Height > spice.MaxSurfaceDim ||
		uint64(m.Width)*uint64(m.Height)*4 > spice.MaxSurfaceBytes {
		return fmt.Errorf("surface %dx%d refused", m.Width, m.Height)
	}
	total := uint64(m.Width) * uint64(m.Height) * 4
	for id, s := range d.surfaces {
		if id != m.SurfaceID {
			total += uint64(len(s.pix))
		}
	}
	if total > maxTotalSurface || (len(d.surfaces) >= maxSurfaces && d.surfaces[m.SurfaceID] == nil) {
		return fmt.Errorf("too many or too large surfaces")
	}
	if m.Format != spice.SurfaceFmt32_xRGB && m.Format != spice.SurfaceFmt32_ARGB {
		c.warnOnce(fmt.Sprint("fmt", m.Format), "surface format %d treated as 32 bit", m.Format)
	}
	s := &surface{id: m.SurfaceID, w: m.Width, h: m.Height, format: m.Format, pix: make([]byte, int(m.Width)*int(m.Height)*4)}
	for i := 3; i < len(s.pix); i += 4 {
		s.pix[i] = 255
	}
	d.surfaces[m.SurfaceID] = s
	if m.Flags&spice.SurfaceFlagPrimary != 0 || (d.primary == nil && m.SurfaceID == 0) {
		d.primary = s
		c.damage, c.hasDamage = spice.Rect{Right: int32(s.w), Bottom: int32(s.h)}, true
		if c.opt.OnResize != nil {
			cb := c.opt.OnResize
			c.mu.Unlock()
			cb(int(s.w), int(s.h))
			c.mu.Lock()
		}
	}
	return nil
}

// regions intersects box and the clip with the surface bounds.
func regions(s *surface, box spice.Rect, clip spice.Clip) []spice.Rect {
	bounds := spice.Rect{Right: int32(s.w), Bottom: int32(s.h)}
	b := intersect(box, bounds)
	if b.Empty() {
		return nil
	}
	if clip.Type != spice.ClipRects {
		return []spice.Rect{b}
	}
	var out []spice.Rect
	for _, r := range clip.Rects {
		if x := intersect(b, r); !x.Empty() {
			out = append(out, x)
		}
	}
	return out
}

func intersect(a, b spice.Rect) spice.Rect {
	return spice.Rect{Top: max(a.Top, b.Top), Left: max(a.Left, b.Left), Bottom: min(a.Bottom, b.Bottom), Right: min(a.Right, b.Right)}
}

func (c *Client) copyBits(m spice.CopyBits) bool {
	s := c.display.surfaces[m.Base.SurfaceID]
	if s == nil {
		return false
	}
	any := false
	box := m.Base.Box
	dx, dy := int(m.Src.X)-int(box.Left), int(m.Src.Y)-int(box.Top)
	for _, r := range regions(s, box, m.Base.Clip) {
		sr := spice.Rect{Top: r.Top + int32(dy), Left: r.Left + int32(dx), Bottom: r.Bottom + int32(dy), Right: r.Right + int32(dx)}
		if sr.Left < 0 || sr.Top < 0 || int(sr.Right) > int(s.w) || int(sr.Bottom) > int(s.h) {
			continue
		}
		w := r.Width() * 4
		stride := int(s.w) * 4
		if dy > 0 || (dy == 0 && dx > 0) { // copy bottom-up so overlapping rows survive
			for y := r.Height() - 1; y >= 0; y-- {
				copy(s.pix[(int(r.Top)+y)*stride+int(r.Left)*4:][:w], s.pix[(int(sr.Top)+y)*stride+int(sr.Left)*4:][:w])
			}
		} else {
			for y := 0; y < r.Height(); y++ {
				copy(s.pix[(int(r.Top)+y)*stride+int(r.Left)*4:][:w], s.pix[(int(sr.Top)+y)*stride+int(sr.Left)*4:][:w])
			}
		}
		c.addDamage(r)
		any = true
	}
	return any
}

func imageTypeName(t uint8) string {
	switch t {
	case spice.ImageBitmap:
		return "bitmap"
	case spice.ImageQuic:
		return "quic"
	case spice.ImageLZPlt:
		return "lz_plt"
	case spice.ImageLZRGB:
		return "lz_rgb"
	case spice.ImageGLZRGB:
		return "glz_rgb"
	case spice.ImageFromCache, spice.ImageFromCacheLossless:
		return "from_cache"
	case spice.ImageSurface:
		return "surface"
	case spice.ImageJPEG:
		return "jpeg"
	case spice.ImageZlibGLZRGB:
		return "zlib_glz_rgb"
	case spice.ImageJPEGAlpha:
		return "jpeg_alpha"
	case spice.ImageLZ4:
		return "lz4"
	}
	return fmt.Sprint("type", t)
}

// imageRGBA returns the image as RGBA (w*h*4, top-down). The slice may be
// the shared scratch buffer or a cache entry: copy before keeping it.
func (c *Client) imageRGBA(im *spice.Image) (rgba []byte, w, h int, err error) {
	d := &c.display
	c.Stats.inc(&c.Stats.ImagesByType, imageTypeName(im.Type))
	switch im.Type {
	case spice.ImageFromCache, spice.ImageFromCacheLossless:
		e := d.cache[im.ID]
		if e == nil {
			c.Stats.CacheMiss.Add(1)
			return nil, 0, 0, fmt.Errorf("image %d not in cache", im.ID)
		}
		c.Stats.CacheHits.Add(1)
		return e.rgba, e.w, e.h, nil
	case spice.ImageSurface:
		s := d.surfaces[im.SurfaceID]
		if s == nil {
			return nil, 0, 0, fmt.Errorf("image from missing surface %d", im.SurfaceID)
		}
		return s.pix, int(s.w), int(s.h), nil
	case spice.ImageBitmap:
		rgba, err = spice.BitmapToRGBAInto(d.rgbaBuf, im.Data, int(im.Width), int(im.Height), int(im.Stride), im.Format, im.BFlags&spice.BitmapTopDown != 0, im.Palette)
		if err == nil {
			d.rgbaBuf = rgba[:cap(rgba)]
		}
	case spice.ImageLZ4:
		t0 := time.Now()
		rgba, d.rawBuf, err = spice.DecodeLZ4ImageBuf(im.Data, int(im.Width), int(im.Height), d.rawBuf, d.rgbaBuf)
		c.Stats.LZ4Nanos.Add(int64(time.Since(t0)))
		if err == nil {
			d.rgbaBuf = rgba[:cap(rgba)]
		}
	case spice.ImageLZRGB:
		rgba, err = spice.DecodeLZImage(im.Data, int(im.Width), int(im.Height))
	case spice.ImageJPEG, spice.ImageJPEGAlpha:
		t0 := time.Now()
		rgba, err = c.decodeJPEG(im)
		c.Stats.JPEGNanos.Add(int64(time.Since(t0)))
		if err != nil {
			// Only this draw is lost. The area is out of date until it is drawn again, so ask for the whole picture.
			c.Stats.JPEGDrops.Add(1)
			c.requestResync()
		}
	default:
		c.warnOnce("img"+imageTypeName(im.Type), "image type %s is not supported", imageTypeName(im.Type))
		return nil, 0, 0, fmt.Errorf("image type %s not supported", imageTypeName(im.Type))
	}
	if err != nil {
		return nil, 0, 0, err
	}
	switch {
	case im.Type == spice.ImageJPEG || im.Type == spice.ImageJPEGAlpha:
		c.Stats.BytesJPEG.Add(int64(len(im.Data)))
	case im.Type == spice.ImageLZ4 && im.Flags&spice.ImageFlagRefine != 0:
		c.Stats.BytesRefine.Add(int64(len(im.Data)))
	case im.Type == spice.ImageLZ4:
		c.Stats.BytesLZ4.Add(int64(len(im.Data)))
	}
	w, h = int(im.Width), int(im.Height)
	if im.Flags&spice.ImageFlagCacheMe != 0 && d.cacheLimit > 0 {
		d.cachePix += int64(w * h)
		if d.cachePix <= d.cacheLimit*2 { // the server evicts at cacheLimit; hold some slack
			if old := d.cache[im.ID]; old != nil {
				d.cachePix -= int64(old.w * old.h)
			}
			d.cache[im.ID] = &cached{rgba: append([]byte(nil), rgba...), w: w, h: h}
		} else {
			d.cachePix -= int64(w * h)
			c.warnOnce("cachefull", "image cache over its limit; not caching")
		}
	}
	return rgba, w, h, nil
}

// drawTimesKept is how many of the latest per-message times are kept.
const drawTimesKept = 1024

// DrainDrawTimes returns and clears the latest per-message decode+draw times in
// nanoseconds (only messages that changed pixels), oldest first, at most
// drawTimesKept of them: a bounded window, so a viewer that never asks costs nothing.
func (c *Client) DrainDrawTimes() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := min(c.drawTimesN, drawTimesKept)
	out := make([]int64, n)
	for i := 0; i < n; i++ {
		out[i] = c.drawTimes[(c.drawTimesN-n+i)%drawTimesKept]
	}
	c.drawTimesN = 0
	return out
}

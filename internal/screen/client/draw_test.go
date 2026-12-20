package client

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// msgBuilder writes a draw message whose images follow the fixed part.
type msgBuilder struct {
	w     spice.Writer
	fixup []struct {
		at int
		im spice.Image
	}
}

func (b *msgBuilder) base(box spice.Rect, clip spice.Clip) {
	b.w.U32(0)
	b.w.Rect(box)
	b.w.Clip(clip)
}

// image writes an offset that finish fills in.
func (b *msgBuilder) image(im *spice.Image) {
	if im == nil {
		b.w.U32(0)
		return
	}
	b.fixup = append(b.fixup, struct {
		at int
		im spice.Image
	}{len(b.w.B), *im})
	b.w.U32(0)
}

func (b *msgBuilder) brush(br spice.Brush, pat *spice.Image, pos spice.Point) {
	b.w.U32(br.Type)
	switch br.Type {
	case spice.BrushSolid:
		b.w.U32(br.Color)
	case spice.BrushPattern:
		b.image(pat)
		b.w.Point(pos)
	}
}

func (b *msgBuilder) mask(flags uint8, pos spice.Point, im *spice.Image) {
	b.w.U8(flags)
	b.w.Point(pos)
	b.image(im)
}

func (b *msgBuilder) finish() []byte {
	for _, f := range b.fixup {
		off := uint32(len(b.w.B))
		b.w.B[f.at], b.w.B[f.at+1], b.w.B[f.at+2], b.w.B[f.at+3] = byte(off), byte(off>>8), byte(off>>16), byte(off>>24)
		b.w.Bytes(f.im.Encode())
	}
	return b.w.B
}

func rect(l, t, r, b int) spice.Rect {
	return spice.Rect{Left: int32(l), Top: int32(t), Right: int32(r), Bottom: int32(b)}
}

// bgrx is a w x h image of one colour, as a 32-bit bitmap.
func bgrx(w, h int, rgb [3]byte) *spice.Image {
	px := make([]byte, w*h*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2] = rgb[2], rgb[1], rgb[0]
	}
	return &spice.Image{ID: 7, Type: spice.ImageBitmap, Width: uint32(w), Height: uint32(h), Format: spice.BitmapFmt32Bit, BFlags: spice.BitmapTopDown, Stride: uint32(w * 4), Data: px}
}

// mask1 is a 1-bit mask (most significant bit first) from rows of "#" and ".".
func mask1(rows ...string) *spice.Image {
	w, h := len(rows[0]), len(rows)
	stride := (w + 7) / 8
	data := make([]byte, stride*h)
	for y, row := range rows {
		for x, c := range row {
			if c == '#' {
				data[y*stride+x/8] |= 0x80 >> uint(x%8)
			}
		}
	}
	return &spice.Image{ID: 9, Type: spice.ImageBitmap, Width: uint32(w), Height: uint32(h), Format: spice.BitmapFmt1BitBE, BFlags: spice.BitmapTopDown, Stride: uint32(stride), Data: data}
}

type drawRig struct {
	t     *testing.T
	c     *Client
	ch    *channel
	notes []string
}

func newDrawRig(t *testing.T) *drawRig {
	t.Helper()
	r := &drawRig{t: t}
	r.c, r.ch = testClient(t) // 64x48 primary surface, alpha 255
	r.c.opt.OnNotice = func(s string) { r.notes = append(r.notes, s) }
	r.fill(rect(0, 0, 64, 48), [3]byte{10, 20, 30})
	return r
}

func (r *drawRig) do(typ uint16, body []byte) {
	r.t.Helper()
	if err := r.c.handleDisplay(r.ch, typ, body); err != nil {
		r.t.Fatalf("message %d: %v", typ, err)
	}
}

func (r *drawRig) fill(box spice.Rect, rgb [3]byte) {
	r.do(spice.MsgDisplayDrawFill, spice.DrawFill{Base: spice.DrawBase{Box: box},
		Brush: spice.Brush{Type: spice.BrushSolid, Color: uint32(rgb[0])<<16 | uint32(rgb[1])<<8 | uint32(rgb[2])}, Rop: spice.RopOpPut}.Encode())
}

func (r *drawRig) px(x, y int) [3]byte {
	var out [3]byte
	r.c.Frame(func(pix []byte, w, h int) { o := (y*w + x) * 4; out = [3]byte{pix[o], pix[o+1], pix[o+2]} })
	return out
}

func (r *drawRig) want(x, y int, rgb [3]byte, why string) {
	r.t.Helper()
	if got := r.px(x, y); got != rgb {
		r.t.Fatalf("%s: pixel (%d,%d) is %v, want %v", why, x, y, got, rgb)
	}
}

func fillMsg(box spice.Rect, clip spice.Clip, br spice.Brush, pat *spice.Image, pos spice.Point, rop uint16, maskFlags uint8, maskPos spice.Point, mask *spice.Image) []byte {
	var b msgBuilder
	b.base(box, clip)
	b.brush(br, pat, pos)
	b.w.U16(rop)
	b.mask(maskFlags, maskPos, mask)
	return b.finish()
}

var (
	red   = [3]byte{255, 0, 0}
	green = [3]byte{0, 255, 0}
	back  = [3]byte{10, 20, 30}
)

func solid(c [3]byte) spice.Brush {
	return spice.Brush{Type: spice.BrushSolid, Color: uint32(c[0])<<16 | uint32(c[1])<<8 | uint32(c[2])}
}

func TestFillClipRects(t *testing.T) {
	r := newDrawRig(t)
	clip := spice.Clip{Type: spice.ClipRects, Rects: []spice.Rect{rect(2, 2, 4, 4), rect(10, 10, 12, 12)}}
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(0, 0, 20, 20), clip, solid(red), nil, spice.Point{}, spice.RopOpPut, 0, spice.Point{}, nil))
	r.want(3, 3, red, "inside the first clip rectangle")
	r.want(11, 11, red, "inside the second")
	r.want(6, 6, back, "between them")
}

func TestFillThroughAMask(t *testing.T) {
	r := newDrawRig(t)
	m := mask1("#.#.", ".#.#")
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(8, 8, 12, 10), spice.Clip{}, solid(red), nil, spice.Point{}, spice.RopOpPut, 0, spice.Point{}, m))
	r.want(8, 8, red, "mask bit set")
	r.want(9, 8, back, "mask bit clear")
	r.want(9, 9, red, "second row")
	r.want(8, 9, back, "second row, clear")
	// inverted
	r.fill(rect(0, 0, 64, 48), back)
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(8, 8, 12, 10), spice.Clip{}, solid(red), nil, spice.Point{}, spice.RopOpPut, spice.MaskInvers, spice.Point{}, m))
	r.want(8, 8, back, "inverted mask, bit set")
	r.want(9, 8, red, "inverted mask, bit clear")
	// the mask's origin moved by pos: mask pixel (1,0) is under the box's corner
	r.fill(rect(0, 0, 64, 48), back)
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(8, 8, 10, 9), spice.Clip{}, solid(red), nil, spice.Point{}, spice.RopOpPut, 0, spice.Point{X: 1}, m))
	r.want(8, 8, back, "mask pos: (1,0) is clear")
	r.want(9, 8, red, "mask pos: (2,0) is set")
	// outside the mask bitmap nothing is drawn
	r.fill(rect(0, 0, 64, 48), back)
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(8, 8, 16, 12), spice.Clip{}, solid(red), nil, spice.Point{}, spice.RopOpPut, 0, spice.Point{}, m))
	r.want(14, 11, back, "outside the mask bitmap")
}

func TestFillWithRasterOperations(t *testing.T) {
	r := newDrawRig(t)
	box := rect(0, 0, 4, 4)
	cases := []struct {
		name string
		rop  uint16
		want [3]byte
	}{
		{"xor", spice.RopOpXor, [3]byte{10 ^ 0xF0, 20 ^ 0x0F, 30 ^ 0xAA}},
		{"or", spice.RopOpOr, [3]byte{10 | 0xF0, 20 | 0x0F, 30 | 0xAA}},
		{"and", spice.RopOpAnd, [3]byte{10 & 0xF0, 20 & 0x0F, 30 & 0xAA}},
		{"put with inverted brush", spice.RopOpPut | spice.RopInversBrush, [3]byte{^byte(0xF0), ^byte(0x0F), ^byte(0xAA)}},
		{"invers", spice.RopOpInvers, [3]byte{^byte(10), ^byte(20), ^byte(30)}},
		{"put, result inverted", spice.RopOpPut | spice.RopInversRes, [3]byte{^byte(0xF0), ^byte(0x0F), ^byte(0xAA)}},
		{"or with inverted dest", spice.RopOpOr | spice.RopInversDest, [3]byte{^byte(10) | 0xF0, ^byte(20) | 0x0F, ^byte(30) | 0xAA}},
		{"blackness", spice.RopOpBlackness, [3]byte{}},
		{"whiteness", spice.RopOpWhiteness, [3]byte{255, 255, 255}},
	}
	for _, tc := range cases {
		r.fill(rect(0, 0, 64, 48), back)
		r.do(spice.MsgDisplayDrawFill, fillMsg(box, spice.Clip{}, solid([3]byte{0xF0, 0x0F, 0xAA}), nil, spice.Point{}, tc.rop, 0, spice.Point{}, nil))
		r.want(1, 1, tc.want, tc.name)
	}
}

func TestBlacknessWhitenessInvers(t *testing.T) {
	r := newDrawRig(t)
	body := func(m *spice.Image) []byte {
		var b msgBuilder
		b.base(rect(0, 0, 4, 2), spice.Clip{})
		b.mask(0, spice.Point{}, m)
		return b.finish()
	}
	r.do(spice.MsgDisplayDrawBlackness, body(nil))
	r.want(1, 1, [3]byte{}, "blackness")
	r.do(spice.MsgDisplayDrawWhiteness, body(mask1("#...", "....")))
	r.want(0, 0, [3]byte{255, 255, 255}, "whiteness through a mask")
	r.want(1, 0, [3]byte{}, "whiteness outside the mask")
	r.do(spice.MsgDisplayDrawInvers, body(nil))
	r.want(0, 0, [3]byte{}, "invers of white")
	r.want(1, 0, [3]byte{255, 255, 255}, "invers of black")
}

func TestFillWithAPatternBrush(t *testing.T) {
	r := newDrawRig(t)
	// a 2x1 pattern: red then green, anchored at x=1
	pat := bgrx(2, 1, red)
	pat.Data[4], pat.Data[5], pat.Data[6] = 0, 255, 0
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(0, 0, 6, 1), spice.Clip{}, spice.Brush{Type: spice.BrushPattern}, pat, spice.Point{X: 1}, spice.RopOpPut, 0, spice.Point{}, nil))
	r.want(1, 0, red, "pattern origin")
	r.want(2, 0, green, "second pattern pixel")
	r.want(3, 0, red, "tiled")
	r.want(0, 0, green, "tiled to the left of the origin")
}

func copyMsg(box spice.Rect, im *spice.Image, src spice.Rect, rop uint16, mask *spice.Image) []byte {
	var b msgBuilder
	b.base(box, spice.Clip{})
	b.image(im)
	b.w.Rect(src)
	b.w.U16(rop)
	b.w.U8(1) // nearest
	b.mask(0, spice.Point{}, mask)
	return b.finish()
}

func TestCopyWithRasterOperationsAndMask(t *testing.T) {
	r := newDrawRig(t)
	im := bgrx(4, 4, [3]byte{0xF0, 0x0F, 0xAA})
	full := rect(0, 0, 4, 4)
	r.do(spice.MsgDisplayDrawCopy, copyMsg(rect(4, 4, 8, 8), im, full, spice.RopOpPut, nil))
	r.want(5, 5, [3]byte{0xF0, 0x0F, 0xAA}, "put")
	r.do(spice.MsgDisplayDrawCopy, copyMsg(rect(4, 4, 8, 8), im, full, spice.RopOpXor, nil))
	r.want(5, 5, [3]byte{}, "xor with itself")
	r.do(spice.MsgDisplayDrawBlend, copyMsg(rect(4, 4, 8, 8), im, full, spice.RopOpPut|spice.RopInversSrc, nil))
	r.want(5, 5, [3]byte{^byte(0xF0), ^byte(0x0F), ^byte(0xAA)}, "blend with an inverted source")
	// scaled up, nearest
	two := bgrx(2, 1, red)
	two.Data[4], two.Data[5], two.Data[6] = 0, 255, 0
	r.do(spice.MsgDisplayDrawCopy, copyMsg(rect(20, 20, 24, 22), two, rect(0, 0, 2, 1), spice.RopOpPut, nil))
	r.want(20, 20, red, "scaled, left")
	r.want(21, 21, red, "scaled, left")
	r.want(22, 20, green, "scaled, right")
	// through a mask
	r.fill(rect(0, 0, 64, 48), back)
	r.do(spice.MsgDisplayDrawCopy, copyMsg(rect(0, 0, 4, 1), bgrx(4, 1, red), rect(0, 0, 4, 1), spice.RopOpPut, mask1("#.#.")))
	r.want(0, 0, red, "masked copy, set")
	r.want(1, 0, back, "masked copy, clear")
}

func TestRop3(t *testing.T) {
	r := newDrawRig(t)
	src := bgrx(2, 2, [3]byte{0xCC, 0xCC, 0xCC})
	brush := solid([3]byte{0xF0, 0xF0, 0xF0})
	do := func(code uint8) {
		var b msgBuilder
		b.base(rect(0, 0, 2, 2), spice.Clip{})
		b.image(src)
		b.w.Rect(rect(0, 0, 2, 2))
		b.brush(brush, nil, spice.Point{})
		b.w.U8(code)
		b.w.U8(1)
		b.mask(0, spice.Point{}, nil)
		r.do(spice.MsgDisplayDrawRop3, b.finish())
	}
	for _, tc := range []struct {
		name string
		code uint8
		want byte
	}{
		{"SRCCOPY", 0xCC, 0xCC}, {"PATCOPY", 0xF0, 0xF0}, {"BLACKNESS", 0x00, 0x00}, {"WHITENESS", 0xFF, 0xFF},
		{"SRCINVERT", 0x66, 0xCC ^ 0x80}, {"PATINVERT", 0x5A, 0xF0 ^ 0x80}, {"DSTINVERT", 0x55, ^byte(0x80)},
		{"SRCAND", 0x88, 0xCC & 0x80}, {"MERGECOPY", 0xC0, 0xF0 & 0xCC},
	} {
		r.fill(rect(0, 0, 64, 48), [3]byte{0x80, 0x80, 0x80})
		do(tc.code)
		r.want(1, 1, [3]byte{tc.want, tc.want, tc.want}, tc.name)
	}
}

func TestTransparent(t *testing.T) {
	r := newDrawRig(t)
	im := bgrx(2, 1, red)
	im.Data[4], im.Data[5], im.Data[6] = 0, 255, 0 // second pixel green
	var b msgBuilder
	b.base(rect(0, 0, 2, 1), spice.Clip{})
	b.image(im)
	b.w.Rect(rect(0, 0, 2, 1))
	key := uint32(0x00FF0000) // red is transparent
	b.w.U32(key)
	b.w.U32(key)
	r.do(spice.MsgDisplayDrawTransparent, b.finish())
	r.want(0, 0, back, "the key colour lets the background through")
	r.want(1, 0, green, "other colours are drawn")
}

func TestAlphaBlend(t *testing.T) {
	r := newDrawRig(t)
	r.fill(rect(0, 0, 4, 1), [3]byte{0, 0, 0})
	alpha := func(im *spice.Image, a uint8) {
		var b msgBuilder
		b.base(rect(0, 0, 2, 1), spice.Clip{})
		b.w.U16(0)
		b.w.U8(a)
		b.image(im)
		b.w.Rect(rect(0, 0, 2, 1))
		r.do(spice.MsgDisplayDrawAlphaBlend, b.finish())
	}
	alpha(bgrx(2, 1, [3]byte{200, 200, 200}), 128)
	if got := r.px(0, 0); got[0] < 99 || got[0] > 101 {
		t.Fatalf("half of 200 over black is %v", got)
	}
	alpha(bgrx(2, 1, [3]byte{255, 255, 255}), 255)
	r.want(1, 0, [3]byte{255, 255, 255}, "full alpha")
	// a source with its own alpha: global 255, pixel alpha 0 leaves the background
	r.fill(rect(0, 0, 4, 1), [3]byte{0, 0, 0})
	rgba := &spice.Image{ID: 3, Type: spice.ImageBitmap, Width: 2, Height: 1, Format: spice.BitmapFmtRGBA, BFlags: spice.BitmapTopDown, Stride: 8,
		Data: []byte{255, 255, 255, 0, 255, 255, 255, 255}}
	alpha(rgba, 255)
	r.want(0, 0, [3]byte{}, "a transparent source pixel")
	r.want(1, 0, [3]byte{255, 255, 255}, "an opaque source pixel")
}

func TestWhatCannotBeDrawnIsReportedByName(t *testing.T) {
	r := newDrawRig(t)
	var b msgBuilder
	b.base(rect(0, 0, 4, 4), spice.Clip{})
	body := append([]byte(nil), b.finish()...)
	for typ, name := range map[uint16]string{spice.MsgDisplayDrawStroke: "stroke", spice.MsgDisplayDrawText: "text", spice.MsgDisplayDrawComposite: "composite"} {
		r.do(typ, body)
		r.do(typ, body) // only the first is reported
		found := 0
		for _, n := range r.notes {
			if strings.Contains(n, "("+name+")") {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("%s: %d notices %q", name, found, r.notes)
		}
	}
	// an opaque copy with a brush
	var o msgBuilder
	o.base(rect(0, 0, 2, 2), spice.Clip{})
	o.image(bgrx(2, 2, red))
	o.w.Rect(rect(0, 0, 2, 2))
	o.brush(solid(green), nil, spice.Point{})
	o.w.U16(spice.RopOpPut)
	o.w.U8(1)
	o.mask(0, spice.Point{}, nil)
	r.do(spice.MsgDisplayDrawOpaque, o.finish())
	r.want(0, 0, back, "an opaque draw with a brush is refused, not drawn wrongly")
	// a mask that is not a 1-bit bitmap
	bad := bgrx(4, 1, red)
	r.do(spice.MsgDisplayDrawFill, fillMsg(rect(0, 0, 4, 1), spice.Clip{}, solid(green), nil, spice.Point{}, spice.RopOpPut, 0, spice.Point{}, bad))
	r.want(0, 0, back, "an unreadable mask draws nothing")
	if r.c.Stats.UnsupportedDraw.Load() < 5 {
		t.Fatalf("unsupported draws counted: %d", r.c.Stats.UnsupportedDraw.Load())
	}
}

func TestOpaqueWithoutABrushIsACopy(t *testing.T) {
	r := newDrawRig(t)
	var o msgBuilder
	o.base(rect(0, 0, 2, 2), spice.Clip{})
	o.image(bgrx(2, 2, red))
	o.w.Rect(rect(0, 0, 2, 2))
	o.brush(spice.Brush{Type: spice.BrushNone}, nil, spice.Point{})
	o.w.U16(spice.RopOpPut)
	o.w.U8(1)
	o.mask(0, spice.Point{}, nil)
	r.do(spice.MsgDisplayDrawOpaque, o.finish())
	r.want(1, 1, red, "opaque copy")
}

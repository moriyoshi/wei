package spice

import "fmt"

// Display channel messages. Layouts checked against
// spice-native/src/wire/parsers.rs and display_draw.rs of
// github.com/hyecompany/ararat-web (Apache-2.0),
// Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.

// Limits for untrusted display messages.
const (
	MaxSurfaceDim   = 16384
	MaxSurfaceBytes = 256 << 20
	MaxMonitors     = 64
	MaxInvalList    = 1 << 16
)

type DisplayMode struct{ XRes, YRes, Bits uint32 }

func (m DisplayMode) Encode() []byte {
	var w Writer
	w.U32(m.XRes)
	w.U32(m.YRes)
	w.U32(m.Bits)
	return w.B
}
func DecodeDisplayMode(b []byte) (DisplayMode, error) {
	r := NewReader(b)
	m := DisplayMode{r.U32(), r.U32(), r.U32()}
	return m, r.Err()
}

type SurfaceCreate struct {
	SurfaceID, Width, Height, Format, Flags uint32
}

func (m SurfaceCreate) Encode() []byte {
	var w Writer
	w.U32(m.SurfaceID)
	w.U32(m.Width)
	w.U32(m.Height)
	w.U32(m.Format)
	w.U32(m.Flags)
	return w.B
}
func DecodeSurfaceCreate(b []byte) (SurfaceCreate, error) {
	r := NewReader(b)
	m := SurfaceCreate{r.U32(), r.U32(), r.U32(), r.U32(), r.U32()}
	if r.Err() == nil && (m.Width == 0 || m.Height == 0 || m.Width > MaxSurfaceDim || m.Height > MaxSurfaceDim || uint64(m.Width)*uint64(m.Height)*4 > MaxSurfaceBytes) {
		return m, fmt.Errorf("spice: surface %dx%d too large", m.Width, m.Height)
	}
	return m, r.Err()
}

func EncodeSurfaceDestroy(id uint32) []byte         { return EncodeU32(id) }
func DecodeSurfaceDestroy(b []byte) (uint32, error) { return DecodeU32(b) }

type MonitorHead struct {
	MonitorID, SurfaceID, Width, Height, X, Y, Flags uint32
}
type MonitorsConfig struct {
	MaxAllowed uint16
	Heads      []MonitorHead
}

func (m MonitorsConfig) Encode() []byte {
	var w Writer
	w.U16(uint16(len(m.Heads)))
	w.U16(m.MaxAllowed)
	for _, h := range m.Heads {
		for _, v := range []uint32{h.MonitorID, h.SurfaceID, h.Width, h.Height, h.X, h.Y, h.Flags} {
			w.U32(v)
		}
	}
	return w.B
}
func DecodeMonitorsConfig(b []byte) (MonitorsConfig, error) {
	r := NewReader(b)
	n := r.Count(uint32(r.U16()), 28)
	var m MonitorsConfig
	m.MaxAllowed = r.U16()
	if n > MaxMonitors {
		return m, ErrTooLarge
	}
	for i := 0; i < n; i++ {
		m.Heads = append(m.Heads, MonitorHead{r.U32(), r.U32(), r.U32(), r.U32(), r.U32(), r.U32(), r.U32()})
	}
	return m, r.Err()
}

// ---- drawing ----

// DrawBase is the common prefix of all draw messages.
type DrawBase struct {
	SurfaceID uint32
	Box       Rect
	Clip      Clip
}

func (b DrawBase) encode(w *Writer) { w.U32(b.SurfaceID); w.Rect(b.Box); w.Clip(b.Clip) }
func (r *Reader) drawBase() DrawBase {
	return DrawBase{SurfaceID: r.U32(), Box: r.Rect(), Clip: r.Clip()}
}

// Mask is a draw mask: a 1-bit bitmap, placed so that Pos is under the
// top-left corner of the draw box. Image is nil if there is no mask.
type Mask struct {
	Flags  uint8 // MaskInvers
	Pos    Point
	Bitmap uint32 // offset of the mask image in the message, 0 if none
	Image  *Image
}

// MaskInvers inverts the mask.
const MaskInvers uint8 = 1

func (m Mask) encode(w *Writer) { w.U8(m.Flags); w.Point(m.Pos); w.U32(m.Bitmap) }
func (r *Reader) mask() Mask {
	m := Mask{Flags: r.U8(), Pos: r.Point(), Bitmap: r.U32()}
	if r.Err() == nil && m.Bitmap != 0 {
		im, err := DecodeImage(r.B, m.Bitmap)
		if err != nil {
			r.Fail(err)
		} else {
			m.Image = &im
		}
	}
	return m
}

// Brush types.
const (
	BrushNone    uint32 = 0
	BrushSolid   uint32 = 1
	BrushPattern uint32 = 2
)

// Brush is a solid colour or a tiled pattern image (Pos is the pattern's
// origin on the surface).
type Brush struct {
	Type    uint32
	Color   uint32 // solid: 0x00RRGGBB
	Pattern *Image
	PatPos  Point
	patOff  uint32
}

func (b Brush) encode(w *Writer) {
	w.U32(b.Type)
	switch b.Type {
	case BrushSolid:
		w.U32(b.Color)
	case BrushPattern:
		w.U32(b.patOff)
		w.Point(b.PatPos)
	}
}
func (r *Reader) brush() Brush {
	b := Brush{Type: r.U32()}
	switch b.Type {
	case BrushNone:
	case BrushSolid:
		b.Color = r.U32()
	case BrushPattern:
		b.patOff = r.U32()
		b.PatPos = r.Point()
		if r.Err() == nil {
			im, err := DecodeImage(r.B, b.patOff)
			if err != nil {
				r.Fail(err)
			} else {
				b.Pattern = &im
			}
		}
	default:
		r.Fail(fmt.Errorf("spice: bad brush type %d", b.Type))
	}
	return b
}

type DrawFill struct {
	Base  DrawBase
	Brush Brush
	Rop   uint16
	Mask  Mask
}

func (m DrawFill) Encode() []byte {
	var w Writer
	m.Base.encode(&w)
	m.Brush.encode(&w)
	w.U16(m.Rop)
	m.Mask.encode(&w)
	return w.B
}
func DecodeDrawFill(b []byte) (DrawFill, error) {
	r := NewReader(b)
	m := DrawFill{Base: r.drawBase(), Brush: r.brush(), Rop: r.U16(), Mask: r.mask()}
	return m, r.Err()
}

// Rop descriptors (SPICE_ROPD_*).
const (
	RopInversSrc   uint16 = 1 << 0
	RopInversBrush uint16 = 1 << 1
	RopInversDest  uint16 = 1 << 2
	RopOpPut       uint16 = 1 << 3
	RopOpOr        uint16 = 1 << 4
	RopOpAnd       uint16 = 1 << 5
	RopOpXor       uint16 = 1 << 6
	RopOpBlackness uint16 = 1 << 7
	RopOpWhiteness uint16 = 1 << 8
	RopOpInvers    uint16 = 1 << 9
	RopInversRes   uint16 = 1 << 10
)

// DrawCopy (also DrawOpaque, DrawBlend share the copy prefix; Opaque has a
// brush between src_area and rop which is skipped on decode).
type DrawCopy struct {
	Base      DrawBase
	Image     *Image // decoded descriptor + payload, nil if offset 0
	SrcArea   Rect
	Rop       uint16
	ScaleMode uint8
	Mask      Mask
	Brush     Brush // DRAW_OPAQUE only
}

// Encode places the image directly after the fixed fields.
func (m DrawCopy) Encode() []byte {
	var w Writer
	m.Base.encode(&w)
	off := len(w.B)
	w.U32(0) // patched
	w.Rect(m.SrcArea)
	w.U16(m.Rop)
	w.U8(m.ScaleMode)
	m.Mask.encode(&w)
	if m.Image != nil {
		o := uint32(len(w.B))
		w.B[off], w.B[off+1], w.B[off+2], w.B[off+3] = byte(o), byte(o>>8), byte(o>>16), byte(o>>24)
		m.Image.encode(&w)
	}
	return w.B
}

func DecodeDrawCopy(b []byte) (DrawCopy, error) {
	r := NewReader(b)
	m := DrawCopy{Base: r.drawBase()}
	off := r.U32()
	m.SrcArea = r.Rect()
	m.Rop = r.U16()
	m.ScaleMode = r.U8()
	m.Mask = r.mask()
	if err := r.Err(); err != nil {
		return m, err
	}
	if off != 0 {
		img, err := DecodeImage(b, off)
		if err != nil {
			return m, err
		}
		m.Image = &img
	}
	return m, nil
}

// DecodeDrawOpaque decodes DRAW_OPAQUE: copy fields with a brush.
func DecodeDrawOpaque(b []byte) (DrawCopy, error) {
	r := NewReader(b)
	m := DrawCopy{Base: r.drawBase()}
	off := r.U32()
	m.SrcArea = r.Rect()
	m.Brush = r.brush()
	m.Rop = r.U16()
	m.ScaleMode = r.U8()
	m.Mask = r.mask()
	if err := r.Err(); err != nil {
		return m, err
	}
	if off != 0 {
		img, err := DecodeImage(b, off)
		if err != nil {
			return m, err
		}
		m.Image = &img
	}
	return m, nil
}

// DecodeDrawBase decodes only the prefix, for messages whose body the
// engine ignores.
func DecodeDrawBase(b []byte) (DrawBase, error) {
	r := NewReader(b)
	d := r.drawBase()
	return d, r.Err()
}

type CopyBits struct {
	Base DrawBase
	Src  Point
}

func (m CopyBits) Encode() []byte {
	var w Writer
	m.Base.encode(&w)
	w.Point(m.Src)
	return w.B
}
func DecodeCopyBits(b []byte) (CopyBits, error) {
	r := NewReader(b)
	m := CopyBits{Base: r.drawBase(), Src: r.Point()}
	return m, r.Err()
}

type Resource struct {
	Type uint8
	ID   uint64
}
type InvalList struct{ Resources []Resource }

func (m InvalList) Encode() []byte {
	var w Writer
	w.U16(uint16(len(m.Resources)))
	for _, x := range m.Resources {
		w.U8(x.Type)
		w.U64(x.ID)
	}
	return w.B
}
func DecodeInvalList(b []byte) (InvalList, error) {
	r := NewReader(b)
	n := r.Count(uint32(r.U16()), 9)
	var m InvalList
	for i := 0; i < n; i++ {
		m.Resources = append(m.Resources, Resource{r.U8(), r.U64()})
	}
	return m, r.Err()
}

// ---- streams (video). The client never advertises a codec, so a
// compliant server does not send these; they are decoded to be able to
// report and refuse them. ----

type StreamCreate struct {
	SurfaceID, ID                uint32
	Flags, Codec                 uint8
	Stamp                        uint64
	StreamW, StreamH, SrcW, SrcH uint32
	Dest                         Rect
	Clip                         Clip
}

func (m StreamCreate) Encode() []byte {
	var w Writer
	w.U32(m.SurfaceID)
	w.U32(m.ID)
	w.U8(m.Flags)
	w.U8(m.Codec)
	w.U64(m.Stamp)
	w.U32(m.StreamW)
	w.U32(m.StreamH)
	w.U32(m.SrcW)
	w.U32(m.SrcH)
	w.Rect(m.Dest)
	w.Clip(m.Clip)
	return w.B
}
func DecodeStreamCreate(b []byte) (StreamCreate, error) {
	r := NewReader(b)
	m := StreamCreate{SurfaceID: r.U32(), ID: r.U32(), Flags: r.U8(), Codec: r.U8(), Stamp: r.U64(),
		StreamW: r.U32(), StreamH: r.U32(), SrcW: r.U32(), SrcH: r.U32(), Dest: r.Rect(), Clip: r.Clip()}
	return m, r.Err()
}

// StreamData covers STREAM_DATA and STREAM_DATA_SIZED.
type StreamData struct {
	ID, MMTime uint32
	Sized      bool
	W, H       uint32
	Dest       Rect
	Data       []byte
}

func (m StreamData) Encode() []byte {
	var w Writer
	w.U32(m.ID)
	w.U32(m.MMTime)
	if m.Sized {
		w.U32(m.W)
		w.U32(m.H)
		w.Rect(m.Dest)
	}
	w.U32(uint32(len(m.Data)))
	w.Bytes(m.Data)
	return w.B
}
func DecodeStreamData(b []byte, sized bool) (StreamData, error) {
	r := NewReader(b)
	m := StreamData{ID: r.U32(), MMTime: r.U32(), Sized: sized}
	if sized {
		m.W, m.H, m.Dest = r.U32(), r.U32(), r.Rect()
	}
	n := r.U32()
	m.Data = r.Bytes(int(min(uint64(n), uint64(r.Remaining()+1))))
	return m, r.Err()
}

// DecodeDrawBlend decodes DRAW_BLEND, which has the layout of DRAW_COPY.
func DecodeDrawBlend(b []byte) (DrawCopy, error) { return DecodeDrawCopy(b) }

// DrawMask is DRAW_BLACKNESS, DRAW_WHITENESS and DRAW_INVERS: only a mask.
type DrawMask struct {
	Base DrawBase
	Mask Mask
}

func DecodeDrawMask(b []byte) (DrawMask, error) {
	r := NewReader(b)
	m := DrawMask{Base: r.drawBase(), Mask: r.mask()}
	return m, r.Err()
}

// DrawRop3 is DRAW_ROP3: a ternary raster operation of source, brush and
// destination.
type DrawRop3 struct {
	Base      DrawBase
	Image     *Image
	SrcArea   Rect
	Brush     Brush
	Rop3      uint8
	ScaleMode uint8
	Mask      Mask
}

func DecodeDrawRop3(b []byte) (DrawRop3, error) {
	r := NewReader(b)
	m := DrawRop3{Base: r.drawBase()}
	off := r.U32()
	m.SrcArea = r.Rect()
	m.Brush = r.brush()
	m.Rop3, m.ScaleMode = r.U8(), r.U8()
	m.Mask = r.mask()
	if err := r.Err(); err != nil {
		return m, err
	}
	if off != 0 {
		img, err := DecodeImage(b, off)
		if err != nil {
			return m, err
		}
		m.Image = &img
	}
	return m, nil
}

// DrawTransparent is DRAW_TRANSPARENT: source pixels equal to TrueColor are skipped.
type DrawTransparent struct {
	Base                DrawBase
	Image               *Image
	SrcArea             Rect
	SrcColor, TrueColor uint32
}

func DecodeDrawTransparent(b []byte) (DrawTransparent, error) {
	r := NewReader(b)
	m := DrawTransparent{Base: r.drawBase()}
	off := r.U32()
	m.SrcArea = r.Rect()
	m.SrcColor, m.TrueColor = r.U32(), r.U32()
	if err := r.Err(); err != nil {
		return m, err
	}
	if off != 0 {
		img, err := DecodeImage(b, off)
		if err != nil {
			return m, err
		}
		m.Image = &img
	}
	return m, nil
}

// DrawAlphaBlend is DRAW_ALPHA_BLEND.
type DrawAlphaBlend struct {
	Base       DrawBase
	AlphaFlags uint16
	Alpha      uint8
	Image      *Image
	SrcArea    Rect
}

func DecodeDrawAlphaBlend(b []byte) (DrawAlphaBlend, error) {
	r := NewReader(b)
	m := DrawAlphaBlend{Base: r.drawBase()}
	m.AlphaFlags, m.Alpha = r.U16(), r.U8()
	off := r.U32()
	m.SrcArea = r.Rect()
	if err := r.Err(); err != nil {
		return m, err
	}
	if off != 0 {
		img, err := DecodeImage(b, off)
		if err != nil {
			return m, err
		}
		m.Image = &img
	}
	return m, nil
}

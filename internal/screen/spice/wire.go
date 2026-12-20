package spice

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrShort is returned when a message is shorter than its structure says.
var ErrShort = errors.New("spice: truncated message")

// ErrTooLarge is returned when a length field exceeds a safety limit.
var ErrTooLarge = errors.New("spice: length exceeds limit")

// Reader is a bounds-checked little-endian reader. After the first error
// every read returns zero and Err reports the error.
type Reader struct {
	B   []byte
	Pos int
	err error
}

// NewReader returns a Reader over b.
func NewReader(b []byte) *Reader { return &Reader{B: b} }

// Err returns the first error.
func (r *Reader) Err() error { return r.err }

// Fail records err if there is none yet.
func (r *Reader) Fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

// Remaining returns the unread byte count.
func (r *Reader) Remaining() int { return len(r.B) - r.Pos }

func (r *Reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.B)-r.Pos {
		r.err = ErrShort
		return nil
	}
	b := r.B[r.Pos : r.Pos+n]
	r.Pos += n
	return b
}

func (r *Reader) U8() uint8 {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *Reader) U16() uint16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint16(b)
}

func (r *Reader) U32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

func (r *Reader) U64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

func (r *Reader) I16() int16 { return int16(r.U16()) }
func (r *Reader) I32() int32 { return int32(r.U32()) }

// Bytes returns the next n bytes (aliasing the input).
func (r *Reader) Bytes(n int) []byte { return r.take(n) }

// Rest returns all remaining bytes.
func (r *Reader) Rest() []byte {
	if r.err != nil {
		return nil
	}
	b := r.B[r.Pos:]
	r.Pos = len(r.B)
	return b
}

// Count reads a u32 or u16 element count and checks that count*elem bytes
// are available, so that callers can allocate safely.
func (r *Reader) Count(n uint32, elem int) int {
	if r.err != nil {
		return 0
	}
	if elem <= 0 {
		elem = 1
	}
	if uint64(n)*uint64(elem) > uint64(r.Remaining()) {
		r.err = ErrShort
		return 0
	}
	return int(n)
}

// Writer builds little-endian messages.
type Writer struct{ B []byte }

func (w *Writer) U8(v uint8)     { w.B = append(w.B, v) }
func (w *Writer) U16(v uint16)   { w.B = binary.LittleEndian.AppendUint16(w.B, v) }
func (w *Writer) U32(v uint32)   { w.B = binary.LittleEndian.AppendUint32(w.B, v) }
func (w *Writer) U64(v uint64)   { w.B = binary.LittleEndian.AppendUint64(w.B, v) }
func (w *Writer) I16(v int16)    { w.U16(uint16(v)) }
func (w *Writer) I32(v int32)    { w.U32(uint32(v)) }
func (w *Writer) Bytes(b []byte) { w.B = append(w.B, b...) }

// Point is a SPICE point.
type Point struct{ X, Y int32 }

// Point16 is a SPICE 16 bit point (cursor position).
type Point16 struct{ X, Y int16 }

// Rect is a SPICE rectangle: top, left, bottom, right (exclusive).
type Rect struct{ Top, Left, Bottom, Right int32 }

func (r Rect) Width() int  { return int(r.Right) - int(r.Left) }
func (r Rect) Height() int { return int(r.Bottom) - int(r.Top) }
func (r Rect) Empty() bool { return r.Right <= r.Left || r.Bottom <= r.Top }

func (r *Reader) Point() Point     { return Point{r.I32(), r.I32()} }
func (r *Reader) Point16() Point16 { return Point16{r.I16(), r.I16()} }
func (r *Reader) Rect() Rect {
	top, left, bottom, right := r.I32(), r.I32(), r.I32(), r.I32()
	return Rect{top, left, bottom, right}
}

func (w *Writer) Point(p Point)     { w.I32(p.X); w.I32(p.Y) }
func (w *Writer) Point16(p Point16) { w.I16(p.X); w.I16(p.Y) }
func (w *Writer) Rect(r Rect)       { w.I32(r.Top); w.I32(r.Left); w.I32(r.Bottom); w.I32(r.Right) }

// MaxClipRects bounds the rectangle list of a clip.
const MaxClipRects = 1 << 16

// Clip is a clip region.
type Clip struct {
	Type  uint8
	Rects []Rect
}

func (r *Reader) Clip() Clip {
	c := Clip{Type: r.U8()}
	switch c.Type {
	case ClipNone:
	case ClipRects:
		n := r.U32()
		if n > MaxClipRects {
			r.Fail(ErrTooLarge)
			return c
		}
		cnt := r.Count(n, 16)
		c.Rects = make([]Rect, 0, cnt)
		for i := 0; i < cnt; i++ {
			c.Rects = append(c.Rects, r.Rect())
		}
	default:
		r.Fail(fmt.Errorf("spice: bad clip type %d", c.Type))
	}
	return c
}

func (w *Writer) Clip(c Clip) {
	w.U8(c.Type)
	if c.Type == ClipRects {
		w.U32(uint32(len(c.Rects)))
		for _, rc := range c.Rects {
			w.Rect(rc)
		}
	}
}

// Header is a SPICE data header (mini or full).
type Header struct {
	Serial  uint64 // full header only
	Type    uint16
	Size    uint32 // body size
	SubList uint32 // full header only
}

const (
	MiniHeaderLen = 6
	FullHeaderLen = 18
)

func HeaderLen(mini bool) int {
	if mini {
		return MiniHeaderLen
	}
	return FullHeaderLen
}

// DecodeHeader decodes a header from b, which must hold HeaderLen(mini) bytes.
func DecodeHeader(b []byte, mini bool) (Header, error) {
	if len(b) < HeaderLen(mini) {
		return Header{}, ErrShort
	}
	var h Header
	if mini {
		h.Type = binary.LittleEndian.Uint16(b[0:])
		h.Size = binary.LittleEndian.Uint32(b[2:])
	} else {
		h.Serial = binary.LittleEndian.Uint64(b[0:])
		h.Type = binary.LittleEndian.Uint16(b[8:])
		h.Size = binary.LittleEndian.Uint32(b[10:])
		h.SubList = binary.LittleEndian.Uint32(b[14:])
	}
	if h.Size > MaxMessageSize {
		return h, ErrTooLarge
	}
	return h, nil
}

// AppendHeader appends an encoded header.
func AppendHeader(dst []byte, h Header, mini bool) []byte {
	if mini {
		dst = binary.LittleEndian.AppendUint16(dst, h.Type)
		return binary.LittleEndian.AppendUint32(dst, h.Size)
	}
	dst = binary.LittleEndian.AppendUint64(dst, h.Serial)
	dst = binary.LittleEndian.AppendUint16(dst, h.Type)
	dst = binary.LittleEndian.AppendUint32(dst, h.Size)
	return binary.LittleEndian.AppendUint32(dst, h.SubList)
}

// Marshal returns header+body for one message.
func Marshal(typ uint16, body []byte, serial uint64, mini bool) []byte {
	out := make([]byte, 0, HeaderLen(mini)+len(body))
	out = AppendHeader(out, Header{Serial: serial, Type: typ, Size: uint32(len(body))}, mini)
	return append(out, body...)
}

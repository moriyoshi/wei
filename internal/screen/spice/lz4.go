package spice

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// SPICE LZ4 image framing: [top_down u8][format u8] followed by one or more
// blocks, each [encoded size u32 big endian][LZ4 block]. Blocks continue the
// same output buffer. Framing and the checks were ported from
// spice-native/src/codecs/lz4.rs of github.com/hyecompany/ararat-web
// (Apache-2.0), Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.
// The LZ4 block decoder and encoder are written from the public LZ4 block
// format description.

var errLZ4 = errors.New("spice: corrupt LZ4 data")

// lz4Block decodes one block into out starting at pos, returns the new pos.
func lz4Block(src, out []byte, pos int) (int, error) {
	i := 0
	for i < len(src) {
		tok := src[i]
		i++
		lit := int(tok >> 4)
		if lit == 15 {
			for {
				if i >= len(src) {
					return pos, errLZ4
				}
				b := src[i]
				i++
				lit += int(b)
				if lit > len(out) {
					return pos, errLZ4
				}
				if b != 255 {
					break
				}
			}
		}
		if lit > len(src)-i || lit > len(out)-pos {
			return pos, errLZ4
		}
		copy(out[pos:], src[i:i+lit])
		i += lit
		pos += lit
		if i >= len(src) {
			break
		}
		if len(src)-i < 2 {
			return pos, errLZ4
		}
		off := int(src[i]) | int(src[i+1])<<8
		i += 2
		if off == 0 || off > pos {
			return pos, errLZ4
		}
		ml := int(tok & 15)
		if ml == 15 {
			for {
				if i >= len(src) {
					return pos, errLZ4
				}
				b := src[i]
				i++
				ml += int(b)
				if ml > len(out) {
					return pos, errLZ4
				}
				if b != 255 {
					break
				}
			}
		}
		ml += 4
		if ml > len(out)-pos {
			return pos, errLZ4
		}
		if off >= ml {
			copy(out[pos:pos+ml], out[pos-off:])
		} else { // overlapping: copy in doubling chunks
			for k := 0; k < ml; {
				k += copy(out[pos+k:pos+ml], out[pos-off:pos+k])
			}
		}
		pos += ml
	}
	return pos, nil
}

// DecodeLZ4Image decodes SPICE LZ4 image data of the given size to top-down
// RGBA. The allocation is bounded by the image size limits.
func DecodeLZ4Image(data []byte, w, h int) ([]byte, error) {
	rgba, _, err := DecodeLZ4ImageBuf(data, w, h, nil, nil)
	return rgba, err
}

// DecodeLZ4ImageBuf is DecodeLZ4Image with reusable buffers: raw and out are
// used if large enough, and returned (possibly reallocated) for reuse. The
// returned RGBA slice is out[:w*h*4].
func DecodeLZ4ImageBuf(data []byte, w, h int, raw, out []byte) (rgba, rawBuf []byte, err error) {
	if w <= 0 || h <= 0 || w > MaxImageDim || h > MaxImageDim || len(data) < 2 {
		return nil, raw, errLZ4
	}
	topDown := data[0] != 0
	format := data[1]
	bpp := 0
	switch format {
	case BitmapFmt16Bit:
		bpp = 2
	case BitmapFmt24Bit:
		bpp = 3
	case BitmapFmt32Bit, BitmapFmtRGBA:
		bpp = 4
	default:
		return nil, raw, fmt.Errorf("spice: unsupported LZ4 pixel format %d", format)
	}
	stride := w * bpp
	// LZ4 cannot expand more than about 255:1; refuse bombs before allocating.
	if w*h > MaxImagePixels || stride*h > 256*len(data) {
		return nil, raw, errLZ4
	}
	if cap(raw) < stride*h {
		raw = make([]byte, stride*h)
	}
	raw = raw[:stride*h]
	pos := 0
	i := 2
	for i < len(data) {
		if len(data)-i < 4 {
			return nil, raw, errLZ4
		}
		n := int(binary.BigEndian.Uint32(data[i:]))
		i += 4
		if n < 0 || n > len(data)-i {
			return nil, raw, errLZ4
		}
		pos, err = lz4Block(data[i:i+n], raw, pos)
		if err != nil {
			return nil, raw, err
		}
		i += n
	}
	if pos != len(raw) {
		return nil, raw, errLZ4
	}
	rgba, err = BitmapToRGBAInto(out, raw, w, h, stride, format, topDown, nil)
	return rgba, raw, err
}

// EncodeLZ4Image builds SPICE LZ4 image data from top-down pixels in the
// given bitmap format (stride = w*bpp, no padding).
func EncodeLZ4Image(pix []byte, format uint8) []byte {
	out := []byte{1, format, 0, 0, 0, 0}
	out = lz4Compress(out, pix)
	binary.BigEndian.PutUint32(out[2:], uint32(len(out)-6))
	return out
}

// lz4Compress appends an LZ4 block (greedy, single hash table).
func lz4Compress(dst, src []byte) []byte {
	const hashLog = 14
	var table [1 << hashLog]int32
	anchor := 0
	i := 0
	n := len(src)
	emit := func(lit []byte, matchLen, off int, last bool) {
		tok := byte(0)
		l := len(lit)
		if l >= 15 {
			tok = 15 << 4
		} else {
			tok = byte(l) << 4
		}
		ml := matchLen - 4
		if !last {
			if ml >= 15 {
				tok |= 15
			} else {
				tok |= byte(ml)
			}
		}
		dst = append(dst, tok)
		if l >= 15 {
			r := l - 15
			for r >= 255 {
				dst = append(dst, 255)
				r -= 255
			}
			dst = append(dst, byte(r))
		}
		dst = append(dst, lit...)
		if last {
			return
		}
		dst = append(dst, byte(off), byte(off>>8))
		if ml >= 15 {
			r := ml - 15
			for r >= 255 {
				dst = append(dst, 255)
				r -= 255
			}
			dst = append(dst, byte(r))
		}
	}
	for i+12 < n { // last 5 bytes must be literals, matches end 12 bytes before end
		v := binary.LittleEndian.Uint32(src[i:])
		hsh := (v * 2654435761) >> (32 - hashLog)
		ref := int(table[hsh]) - 1
		table[hsh] = int32(i + 1)
		if ref >= 0 && i-ref <= 65535 && binary.LittleEndian.Uint32(src[ref:]) == v {
			m := 4
			for i+m < n-5 && src[ref+m] == src[i+m] {
				m++
			}
			emit(src[anchor:i], m, i-ref, false)
			i += m
			anchor = i
			continue
		}
		i++
	}
	emit(src[anchor:], 0, 0, true)
	return dst
}

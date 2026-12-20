package spice

import (
	"encoding/binary"
	"errors"
)

// SPICE LZ (image type LZ_RGB). Ported from
// spice-native/src/codecs/lz.rs and util.rs (parse_lz_image_header) of
// github.com/hyecompany/ararat-web (Apache-2.0),
// Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.
//
// Only the RGB24, RGB32 and RGBA pixel types are supported.

const (
	lzMagic   = 0x20205a4c // "LZ  "
	lzVersion = 0x00010001
)

var errLZ = errors.New("spice: corrupt LZ data")

type lzHeader struct {
	body          int
	typ           uint8
	width, height int
	topDown       bool
}

func parseLZHeader(b []byte) (lzHeader, bool) {
	for _, off := range []int{0, 4} {
		if len(b) < off+28 {
			continue
		}
		if binary.BigEndian.Uint32(b[off:]) != lzMagic || binary.BigEndian.Uint32(b[off+4:]) != lzVersion {
			continue
		}
		return lzHeader{
			body:    off + 28,
			typ:     uint8(binary.BigEndian.Uint32(b[off+8:])),
			width:   int(binary.BigEndian.Uint32(b[off+12:])),
			height:  int(binary.BigEndian.Uint32(b[off+16:])),
			topDown: binary.BigEndian.Uint32(b[off+24:]) != 0,
		}, true
	}
	return lzHeader{}, false
}

// DecodeLZImage decodes a SPICE LZ_RGB image payload to top-down RGBA. The
// size from the image descriptor must match the header.
func DecodeLZImage(data []byte, w, h int) ([]byte, error) {
	hd, ok := parseLZHeader(data)
	if !ok {
		return nil, errLZ
	}
	if hd.width != w || hd.height != h || w <= 0 || h <= 0 || w > MaxImageDim || h > MaxImageDim {
		return nil, errLZ
	}
	n := w * h
	if n > MaxImagePixels || n*4 > 1100*len(data) { // expansion bound of the format
		return nil, errLZ
	}
	out := make([]byte, n*4)
	body := data[hd.body:]
	switch hd.typ {
	case BitmapFmt24Bit, BitmapFmt32Bit:
		if _, err := lzRGB32Pass(body, 0, out, n, false, true); err != nil {
			return nil, err
		}
	case BitmapFmtRGBA:
		next, err := lzRGB32Pass(body, 0, out, n, false, false)
		if err != nil {
			return nil, err
		}
		if _, err := lzRGB32Pass(body, next, out, n, true, false); err != nil {
			return nil, err
		}
	default:
		return nil, errLZ
	}
	if !hd.topDown && h > 1 {
		row := w * 4
		tmp := make([]byte, row)
		for y := 0; y < h/2; y++ {
			a, b := out[y*row:(y+1)*row], out[(h-1-y)*row:(h-y)*row]
			copy(tmp, a)
			copy(a, b)
			copy(b, tmp)
		}
	}
	return out, nil
}

func lzRGB32Pass(in []byte, start int, out []byte, n int, alphaOnly, defaultAlpha bool) (int, error) {
	enc, op := start, 0
	for op < n && enc < len(in) {
		ctrl := int(in[enc])
		enc++
		if ctrl >= 32 {
			length := ctrl>>5 - 1
			ofs := (ctrl & 31) << 8
			if length == 6 {
				for {
					if enc >= len(in) {
						return 0, errLZ
					}
					code := int(in[enc])
					enc++
					length += code
					if length > n {
						return 0, errLZ
					}
					if code != 255 {
						break
					}
				}
			}
			if enc >= len(in) {
				return 0, errLZ
			}
			code := int(in[enc])
			enc++
			ofs += code
			if code == 255 && ofs-code == 31<<8 {
				if enc+1 >= len(in) {
					return 0, errLZ
				}
				ofs = int(in[enc])<<8 + int(in[enc+1])
				enc += 2
				ofs += 8191
			}
			length++
			if alphaOnly {
				length += 2
			}
			ofs++
			if ofs > op {
				return 0, errLZ
			}
			ref := op - ofs
			for i := 0; i < length && op < n; i++ {
				if alphaOnly {
					out[op*4+3] = out[ref*4+3]
				} else {
					copy(out[op*4:op*4+4], out[ref*4:ref*4+4])
				}
				op++
				ref++
			}
		} else {
			count := ctrl + 1
			for i := 0; i < count && op < n; i++ {
				if alphaOnly {
					if enc >= len(in) {
						return 0, errLZ
					}
					out[op*4+3] = in[enc]
					enc++
				} else {
					if enc+3 > len(in) {
						return 0, errLZ
					}
					out[op*4], out[op*4+1], out[op*4+2] = in[enc+2], in[enc+1], in[enc]
					if defaultAlpha {
						out[op*4+3] = 255
					}
					enc += 3
				}
				op++
			}
		}
	}
	if op != n {
		return 0, errLZ
	}
	return enc, nil
}

// DecodeLZAlpha decodes the alpha plane of a JPEG_ALPHA image (an LZ stream whose header says XXXA, or RGBA) into
// the alpha bytes of rgba (w*h*4, top-down), leaving the colour bytes alone.
func DecodeLZAlpha(data []byte, w, h int, rgba []byte) error {
	hd, ok := parseLZHeader(data)
	if !ok || hd.width != w || hd.height != h || w <= 0 || h <= 0 || w > MaxImageDim || h > MaxImageDim {
		return errLZ
	}
	n := w * h
	if n > MaxImagePixels || len(rgba) < n*4 || n > 1100*len(data) {
		return errLZ
	}
	plane := make([]byte, n*4)
	if _, err := lzRGB32Pass(data[hd.body:], 0, plane, n, true, false); err != nil {
		return err
	}
	for y := 0; y < h; y++ {
		sy := y
		if !hd.topDown {
			sy = h - 1 - y
		}
		for x := 0; x < w; x++ {
			rgba[(y*w+x)*4+3] = plane[(sy*w+x)*4+3]
		}
	}
	return nil
}

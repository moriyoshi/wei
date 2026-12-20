package spice

import (
	"fmt"
)

// Image descriptors and bitmaps. The layout was checked against
// spice-native/src/display_draw.rs of github.com/hyecompany/ararat-web.
//
// Ported in part from github.com/hyecompany/ararat-web (Apache-2.0),
// Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.

// Image types.
const (
	ImageBitmap            uint8 = 0
	ImageQuic              uint8 = 1
	ImagePNG               uint8 = 2
	ImageLZPlt             uint8 = 100
	ImageLZRGB             uint8 = 101
	ImageGLZRGB            uint8 = 102
	ImageFromCache         uint8 = 103
	ImageSurface           uint8 = 104
	ImageJPEG              uint8 = 105
	ImageFromCacheLossless uint8 = 106
	ImageZlibGLZRGB        uint8 = 107
	ImageJPEGAlpha         uint8 = 108
	ImageLZ4               uint8 = 109
)

// Image flags.
const (
	ImageFlagCacheMe        uint8 = 1 << 0
	ImageFlagHighBitsSet    uint8 = 1 << 1
	ImageFlagCacheReplaceMe uint8 = 1 << 2
	// ImageFlagRefine is private to this product (a viewer with DisplayCapLossyPicture): the image makes an area
	// that was sent as JPEG exact. Other viewers ignore the bit; it only feeds the statistics.
	ImageFlagRefine uint8 = 1 << 7
)

// Bitmap formats.
const (
	BitmapFmt1BitLE uint8 = 1
	BitmapFmt1BitBE uint8 = 2
	BitmapFmt4BitLE uint8 = 3
	BitmapFmt4BitBE uint8 = 4
	BitmapFmt8Bit   uint8 = 5
	BitmapFmt16Bit  uint8 = 6
	BitmapFmt24Bit  uint8 = 7
	BitmapFmt32Bit  uint8 = 8
	BitmapFmtRGBA   uint8 = 9
)

// Bitmap flags.
const (
	BitmapPalCacheMe   uint8 = 1 << 0
	BitmapPalFromCache uint8 = 1 << 1
	BitmapTopDown      uint8 = 1 << 2
)

// Image is an image descriptor and its payload.
type Image struct {
	ID     uint64
	Type   uint8
	Flags  uint8
	Width  uint32
	Height uint32

	// Bitmap fields (Type == ImageBitmap).
	Format  uint8
	BFlags  uint8
	Stride  uint32
	Palette []uint32 // 0x00RRGGBB entries, for paletted bitmaps
	PalID   uint64

	// Data: bitmap pixel data, or the compressed payload for the other
	// types (without the leading u32 size field). Aliases the message.
	Data []byte

	// SurfaceID for ImageSurface.
	SurfaceID uint32

	// JPEG_ALPHA: Data is the JPEG stream followed by the alpha plane (an LZ stream); JPEGSize is the JPEG's
	// length, AlphaSize the alpha's, and BFlags bit 0 says the alpha rows are top-down.
	JPEGSize, AlphaSize uint32
}

// Limits.
const (
	MaxImageDim    = 16384
	MaxImagePixels = 1 << 25 // 7680x4320 fits
)

// DecodeImage decodes the image that starts at byte offset off of msg.
func DecodeImage(msg []byte, off uint32) (Image, error) {
	if uint64(off) >= uint64(len(msg)) {
		return Image{}, ErrShort
	}
	r := NewReader(msg[off:])
	im := Image{ID: r.U64(), Type: r.U8(), Flags: r.U8(), Width: r.U32(), Height: r.U32()}
	if r.Err() != nil {
		return im, r.Err()
	}
	if im.Width > MaxImageDim || im.Height > MaxImageDim {
		return im, fmt.Errorf("spice: image %dx%d too large", im.Width, im.Height)
	}
	switch im.Type {
	case ImageBitmap:
		im.Format, im.BFlags = r.U8(), r.U8()
		r.U32() // x
		r.U32() // y
		im.Stride = r.U32()
		var palOff uint32
		if im.BFlags&BitmapPalFromCache != 0 {
			im.PalID = r.U64()
		} else {
			palOff = r.U32()
		}
		if r.Err() != nil {
			return im, r.Err()
		}
		data := msg[int(off)+r.Pos:]
		if palOff != 0 {
			if uint64(palOff) >= uint64(len(msg)) {
				return im, ErrShort
			}
			pr := NewReader(msg[palOff:])
			im.PalID = pr.U64()
			n := pr.Count(uint32(pr.U16()), 4)
			if n > 256 {
				return im, ErrTooLarge
			}
			for i := 0; i < n; i++ {
				im.Palette = append(im.Palette, pr.U32())
			}
			if pr.Err() != nil {
				return im, pr.Err()
			}
			if int(palOff) > int(off)+r.Pos {
				data = msg[int(off)+r.Pos : palOff]
			}
		}
		im.Data = data
	case ImageQuic, ImageLZRGB, ImageGLZRGB, ImageJPEG, ImageLZ4, ImagePNG:
		n := r.U32()
		if r.Err() != nil {
			return im, r.Err()
		}
		if uint64(n) > uint64(r.Remaining()) {
			return im, ErrShort
		}
		im.Data = r.Bytes(int(n))
	case ImageLZPlt:
		im.BFlags = r.U8()
		n := r.U32()
		if r.Err() != nil {
			return im, r.Err()
		}
		if im.BFlags&BitmapPalFromCache != 0 {
			// palette id precedes the data in the data stream
			im.PalID = 0
		}
		if uint64(n) > uint64(r.Remaining()) {
			return im, ErrShort
		}
		im.Data = r.Bytes(int(n))
	case ImageZlibGLZRGB:
		r.U32() // glz data size
		n := r.U32()
		if r.Err() != nil {
			return im, r.Err()
		}
		if uint64(n) > uint64(r.Remaining()) {
			return im, ErrShort
		}
		im.Data = r.Bytes(int(n))
	case ImageSurface:
		im.SurfaceID = r.U32()
	case ImageFromCache, ImageFromCacheLossless:
	case ImageJPEGAlpha:
		im.BFlags = r.U8()
		im.JPEGSize = r.U32()
		im.AlphaSize = r.U32()
		if r.Err() != nil {
			return im, r.Err()
		}
		im.Data = r.Rest()
		if uint64(im.JPEGSize)+uint64(im.AlphaSize) > uint64(len(im.Data)) {
			return im, ErrShort
		}
		im.Data = im.Data[:int(im.JPEGSize)+int(im.AlphaSize)]
	default:
		return im, fmt.Errorf("spice: unknown image type %d", im.Type)
	}
	return im, r.Err()
}

func (im Image) encode(w *Writer) {
	w.U64(im.ID)
	w.U8(im.Type)
	w.U8(im.Flags)
	w.U32(im.Width)
	w.U32(im.Height)
	switch im.Type {
	case ImageBitmap:
		w.U8(im.Format)
		w.U8(im.BFlags)
		w.U32(im.Width)
		w.U32(im.Height)
		w.U32(im.Stride)
		w.U32(0) // no palette
		w.Bytes(im.Data)
	case ImageSurface:
		w.U32(im.SurfaceID)
	case ImageFromCache, ImageFromCacheLossless:
	case ImageJPEGAlpha:
		w.U8(im.BFlags)
		w.U32(im.JPEGSize)
		w.U32(im.AlphaSize)
		w.Bytes(im.Data)
	default:
		w.U32(uint32(len(im.Data)))
		w.Bytes(im.Data)
	}
}

// EncodeImage returns the image as it appears in a message.
func (im Image) Encode() []byte { var w Writer; im.encode(&w); return w.B }

// BytesPerPixel returns the pixel size for non-paletted bitmap formats.
func BytesPerPixel(format uint8) int {
	switch format {
	case BitmapFmt16Bit:
		return 2
	case BitmapFmt24Bit:
		return 3
	case BitmapFmt32Bit, BitmapFmtRGBA:
		return 4
	case BitmapFmt8Bit:
		return 1
	}
	return 0
}

// ToRGBA converts a bitmap image to RGBA bytes (Width*Height*4,
// top-down). It only handles ImageBitmap; for other types use the
// decoders (DecodeLZ4Image).
func (im Image) ToRGBA() ([]byte, error) {
	if im.Type != ImageBitmap {
		return nil, fmt.Errorf("spice: not a bitmap")
	}
	return BitmapToRGBA(im.Data, int(im.Width), int(im.Height), int(im.Stride), im.Format, im.BFlags&BitmapTopDown != 0, im.Palette)
}

// BitmapToRGBA converts raw bitmap rows to top-down RGBA.
func BitmapToRGBA(data []byte, w, h, stride int, format uint8, topDown bool, pal []uint32) ([]byte, error) {
	return BitmapToRGBAInto(nil, data, w, h, stride, format, topDown, pal)
}

// BitmapToRGBAInto is BitmapToRGBA writing into out if it is large enough.
func BitmapToRGBAInto(out, data []byte, w, h, stride int, format uint8, topDown bool, pal []uint32) ([]byte, error) {
	if w <= 0 || h <= 0 || w > MaxImageDim || h > MaxImageDim {
		return nil, fmt.Errorf("spice: bad bitmap size %dx%d", w, h)
	}
	var minStride int
	switch format {
	case BitmapFmt1BitLE, BitmapFmt1BitBE:
		minStride = (w + 7) / 8
	case BitmapFmt4BitLE, BitmapFmt4BitBE:
		minStride = (w + 1) / 2
	case BitmapFmt8Bit, BitmapFmt16Bit, BitmapFmt24Bit, BitmapFmt32Bit, BitmapFmtRGBA:
		minStride = w * BytesPerPixel(format)
	default:
		return nil, fmt.Errorf("spice: unsupported bitmap format %d", format)
	}
	if stride < minStride {
		return nil, fmt.Errorf("spice: stride %d too small for width %d", stride, w)
	}
	if uint64(stride)*uint64(h-1)+uint64(minStride) > uint64(len(data)) {
		return nil, ErrShort
	}
	if cap(out) < w*h*4 {
		out = make([]byte, w*h*4)
	}
	out = out[:w*h*4]
	for y := 0; y < h; y++ {
		sy := y
		if !topDown {
			sy = h - 1 - y
		}
		row := data[sy*stride:]
		o := out[y*w*4 : (y+1)*w*4]
		switch format {
		case BitmapFmt32Bit:
			swizzleXRGB(o[:w*4], row[:w*4])
		case BitmapFmtRGBA:
			for x := 0; x < w; x++ {
				o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = row[x*4+2], row[x*4+1], row[x*4], row[x*4+3]
			}
		case BitmapFmt24Bit:
			for x := 0; x < w; x++ {
				o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = row[x*3+2], row[x*3+1], row[x*3], 255
			}
		case BitmapFmt16Bit:
			for x := 0; x < w; x++ {
				p := uint16(row[x*2]) | uint16(row[x*2+1])<<8
				rr, g, b := uint8(p>>10&31), uint8(p>>5&31), uint8(p&31)
				o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = rr<<3|rr>>2, g<<3|g>>2, b<<3|b>>2, 255
			}
		default: // paletted
			for x := 0; x < w; x++ {
				var idx int
				switch format {
				case BitmapFmt8Bit:
					idx = int(row[x])
				case BitmapFmt4BitBE:
					idx = int(row[x/2] >> (4 * uint(1-x%2)) & 15)
				case BitmapFmt4BitLE:
					idx = int(row[x/2] >> (4 * uint(x%2)) & 15)
				case BitmapFmt1BitBE:
					idx = int(row[x/8] >> (7 - uint(x%8)) & 1)
				case BitmapFmt1BitLE:
					idx = int(row[x/8] >> uint(x%8) & 1)
				}
				if idx >= len(pal) {
					return nil, fmt.Errorf("spice: palette index %d out of range", idx)
				}
				c := pal[idx]
				o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = uint8(c>>16), uint8(c>>8), uint8(c), 255
			}
		}
	}
	return out, nil
}

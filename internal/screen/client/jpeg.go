package client

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Limits for JPEG images (SPICE JPEG and JPEG_ALPHA). A server is not trusted: the header is read before any
// pixel is decoded, the size must be what the descriptor says and fit the biggest surface, and the compressed
// data is bounded, so a hostile stream costs at most one surface's worth of memory.
const (
	maxJPEGBytes = 4 << 20
	// maxResyncEvery is the least time between two requests for a new picture after draws were dropped.
	maxResyncEvery = time.Second
)

// checkJPEG reads the header of data (a JFIF stream) and refuses it unless it is w by h, within maxW by maxH, and
// not too long: nothing is decoded, and no memory is allocated for the picture, before this passes.
func checkJPEG(data []byte, w, h, maxW, maxH int) error {
	if len(data) == 0 || len(data) > maxJPEGBytes {
		return fmt.Errorf("jpeg of %d bytes refused", len(data))
	}
	if w <= 0 || h <= 0 || w > maxW || h > maxH || w > spice.MaxImageDim || h > spice.MaxImageDim {
		return fmt.Errorf("jpeg %dx%d refused (surface %dx%d)", w, h, maxW, maxH)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("jpeg: %w", err)
	}
	if cfg.Width != w || cfg.Height != h {
		return fmt.Errorf("jpeg is %dx%d, the draw says %dx%d", cfg.Width, cfg.Height, w, h)
	}
	return nil
}

// jpegToRGBA decodes data (a JFIF stream) into out as RGBA with alpha 255, which must have room for w*h*4, and
// checks that the stream is w by h. maxW and maxH bound the size before anything is allocated.
func jpegToRGBA(out, data []byte, w, h, maxW, maxH int) error {
	if err := checkJPEG(data, w, h, maxW, maxH); err != nil {
		return err
	}
	if len(out) < w*h*4 {
		return fmt.Errorf("jpeg: no room for %dx%d", w, h)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("jpeg: %w", err)
	}
	if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
		return fmt.Errorf("jpeg decoded to %dx%d, expected %dx%d", b.Dx(), b.Dy(), w, h)
	}
	switch m := img.(type) {
	case *image.YCbCr:
		ycbcrToRGBA(out, m, w, h)
	case *image.Gray:
		for y := 0; y < h; y++ {
			row := m.Pix[y*m.Stride : y*m.Stride+w]
			o := out[y*w*4:]
			for x, v := range row {
				o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = v, v, v, 255
			}
		}
	default: // CMYK and anything else: the slow generic way
		b := img.Bounds()
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				o := out[(y*w+x)*4:]
				o[0], o[1], o[2], o[3] = byte(r>>8), byte(g>>8), byte(bl>>8), 255
			}
		}
	}
	return nil
}

// ycbcrToRGBA converts with the arithmetic of color.YCbCrToRGB (full range BT.601, as JFIF has it), inlined: the call
// per pixel made the conversion 40% of the decode.
func ycbcrToRGBA(out []byte, m *image.YCbCr, w, h int) {
	xs, ys := 0, 0 // chroma shifts
	switch m.SubsampleRatio {
	case image.YCbCrSubsampleRatio422:
		xs = 1
	case image.YCbCrSubsampleRatio420:
		xs, ys = 1, 1
	case image.YCbCrSubsampleRatio440:
		ys = 1
	case image.YCbCrSubsampleRatio411:
		xs = 2
	case image.YCbCrSubsampleRatio410:
		xs, ys = 2, 1
	}
	x0, y0 := m.Rect.Min.X, m.Rect.Min.Y
	for y := 0; y < h; y++ {
		o := out[y*w*4 : (y+1)*w*4]
		yr := m.Y[(y0+y-m.Rect.Min.Y)*m.YStride+(x0-m.Rect.Min.X):]
		cr := ((y0+y)>>ys - m.Rect.Min.Y>>ys) * m.CStride
		cbRow := m.Cb[cr:]
		crRow := m.Cr[cr:]
		for x := 0; x < w; x++ {
			cx := (x0+x)>>xs - x0>>xs
			yy := int32(yr[x]) * 0x10101
			cb := int32(cbRow[cx]) - 128
			cv := int32(crRow[cx]) - 128
			r := (yy + 91881*cv + 1<<15) >> 16
			g := (yy - 22554*cb - 46802*cv + 1<<15) >> 16
			b := (yy + 116130*cb + 1<<15) >> 16
			if uint32(r) > 255 {
				r = ^(r >> 31) & 255
			}
			if uint32(g) > 255 {
				g = ^(g >> 31) & 255
			}
			if uint32(b) > 255 {
				b = ^(b >> 31) & 255
			}
			o[x*4], o[x*4+1], o[x*4+2], o[x*4+3] = byte(r), byte(g), byte(b), 255
		}
	}
}

// decodeJPEG decodes a JPEG or JPEG_ALPHA image into the client's scratch buffer.
func (c *Client) decodeJPEG(im *spice.Image) ([]byte, error) {
	d := &c.display
	w, h := int(im.Width), int(im.Height)
	maxW, maxH := spice.MaxSurfaceDim, spice.MaxSurfaceDim
	if p := d.primary; p != nil {
		maxW, maxH = int(p.w), int(p.h)
	}
	n := w * h * 4
	if w <= 0 || h <= 0 || w > maxW || h > maxH {
		return nil, fmt.Errorf("jpeg %dx%d refused (surface %dx%d)", w, h, maxW, maxH)
	}
	if cap(d.rgbaBuf) < n {
		d.rgbaBuf = make([]byte, n)
	}
	out := d.rgbaBuf[:n]
	data := im.Data
	if im.Type == spice.ImageJPEGAlpha {
		if int(im.JPEGSize) > len(data) {
			return nil, fmt.Errorf("jpeg_alpha: sizes do not fit")
		}
		data = im.Data[:im.JPEGSize]
	}
	if err := c.decodeJPEGData(out, data, w, h, maxW, maxH); err != nil {
		return nil, err
	}
	if im.Type == spice.ImageJPEGAlpha {
		if err := spice.DecodeLZAlpha(im.Data[im.JPEGSize:], w, h, out); err != nil {
			return nil, fmt.Errorf("jpeg_alpha: %w", err)
		}
	}
	return out, nil
}

// jpegAsyncPixels is the size from which the browser's decoder is asked: below it the decode in this client costs
// less than the round trip (a 256x256 picture takes about 1.7 ms here, a 1280x720 one 22 ms).
const jpegAsyncPixels = 64 * 1024

// decodeJPEGData decodes data into out. The header is checked here first, so that whatever decodes the stream (this
// package, or Options.JPEGDecode) is given a picture of the size that was promised and no bigger than the surface.
// c.mu is held; it is let go while Options.JPEGDecode works, because a decoder that runs on the other side of
// an event loop needs the client's other calls (the painter's) to go on.
func (c *Client) decodeJPEGData(out, data []byte, w, h, maxW, maxH int) error {
	if err := checkJPEG(data, w, h, maxW, maxH); err != nil {
		return err
	}
	if dec := c.opt.JPEGDecode; dec != nil && w*h >= jpegAsyncPixels {
		c.mu.Unlock()
		err := dec(data, w, h, out[:w*h*4])
		c.mu.Lock()
		if err == nil {
			return nil
		}
		c.logf("jpeg: the browser could not decode it (%v); decoding it here", err)
	}
	return jpegToRGBA(out, data, w, h, maxW, maxH)
}

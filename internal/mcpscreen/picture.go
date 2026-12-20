package mcpscreen

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
)

// Pictures: what a model gets is a PNG of the screen, a region or a window,
// scaled down to a size that suits a model, with a record of how it was made
// so that coordinates read from it can be turned back into the screen's.

// Default and largest sizes of a picture's longer side, in pixels.
const (
	DefaultMaxSize = 1280
	MinMaxSize     = 160
	MaxMaxSize     = 4096
)

// Shot is a picture that was handed out, and where it came from.
type Shot struct {
	ID string
	// X and Y are where the picture's top left corner is on the screen, and
	// SrcW and SrcH its size there, in screen pixels.
	X, Y, SrcW, SrcH int
	// W and H are the size of the PNG that was handed out.
	W, H int
	// ScreenW and ScreenH are the screen's size at the time.
	ScreenW, ScreenH int
	// Window is the window's id for the picture of a window, else 0.
	Window uint32
	// Frame is the picture's frame (see Session.Frame).
	Frame uint64
}

// Scale is how much smaller the picture is than what it shows (1 for none).
func (s Shot) Scale() float64 { return float64(s.W) / float64(s.SrcW) }

// ToScreen maps a point of the picture to the screen.
func (s Shot) ToScreen(x, y int) (int, int) {
	// The centre of the picture's pixel x, scaled back, is the best guess for
	// the screen pixel it stands for.
	fx := (float64(x) + 0.5) * float64(s.SrcW) / float64(s.W)
	fy := (float64(y) + 0.5) * float64(s.SrcH) / float64(s.H)
	sx, sy := s.X+int(fx), s.Y+int(fy)
	return min(max(sx, s.X), s.X+s.SrcW-1), min(max(sy, s.Y), s.Y+s.SrcH-1)
}

// RegionToScreen maps a rectangle of the picture (its edges, not its pixels)
// to the screen, rounding outwards.
func (s Shot) RegionToScreen(r image.Rectangle) image.Rectangle {
	x0, y0 := s.X+r.Min.X*s.SrcW/s.W, s.Y+r.Min.Y*s.SrcH/s.H
	x1, y1 := s.X+(r.Max.X*s.SrcW+s.W-1)/s.W, s.Y+(r.Max.Y*s.SrcH+s.H-1)/s.H
	return image.Rect(x0, y0, min(x1, s.X+s.SrcW), min(y1, s.Y+s.SrcH)).Intersect(image.Rect(s.X, s.Y, s.X+s.SrcW, s.Y+s.SrcH))
}

// FromScreen maps a point of the screen to the picture, and says whether the
// point is in it.
func (s Shot) FromScreen(x, y int) (int, int, bool) {
	if x < s.X || y < s.Y || x >= s.X+s.SrcW || y >= s.Y+s.SrcH {
		return 0, 0, false
	}
	return (x - s.X) * s.W / s.SrcW, (y - s.Y) * s.H / s.SrcH, true
}

// FitSize is the size an image of w by h gets when its longer side may be
// at most max pixels: unchanged when it already fits.
func FitSize(w, h, max int) (int, int) {
	if max <= 0 {
		max = DefaultMaxSize
	}
	long := max2(w, h)
	if long <= max {
		return w, h
	}
	nw, nh := (w*max+long/2)/long, (h*max+long/2)/long
	return max2(nw, 1), max2(nh, 1)
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// Downscale makes img w by h pixels, averaging the pixels that fall into each
// new one (a box filter: text stays readable, and no pixel is skipped, which
// would lose a thin line such as a scrollbar's).
func Downscale(img *image.RGBA, w, h int) *image.RGBA {
	sw, sh := img.Bounds().Dx(), img.Bounds().Dy()
	if w == sw && h == sh {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0, y1 := y*sh/h, (y+1)*sh/h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < w; x++ {
			x0, x1 := x*sw/w, (x+1)*sw/w
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, n int
			for yy := y0; yy < y1; yy++ {
				row := img.Pix[yy*img.Stride:]
				for xx := x0; xx < x1; xx++ {
					p := row[xx*4:]
					r += int(p[0])
					g += int(p[1])
					b += int(p[2])
					n++
				}
			}
			o := out.Pix[y*out.Stride+x*4:]
			o[0], o[1], o[2], o[3] = byte(r/n), byte(g/n), byte(b/n), 255
		}
	}
	return out
}

// EncodePNG makes the PNG of img.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ToRGBA returns img as an RGBA image whose origin is 0,0.
func ToRGBA(img image.Image) *image.RGBA {
	b := img.Bounds()
	if r, ok := img.(*image.RGBA); ok && b.Min == (image.Point{}) {
		return r
	}
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			o := out.Pix[y*out.Stride+x*4:]
			o[0], o[1], o[2], o[3] = byte(r>>8), byte(g>>8), byte(bl>>8), 255
		}
	}
	return out
}

// Describe says in words how a picture was made.
func (s Shot) Describe() string {
	switch {
	case s.W == s.SrcW && s.H == s.SrcH:
		return fmt.Sprintf("%dx%d pixels, not scaled", s.W, s.H)
	default:
		return fmt.Sprintf("%dx%d pixels, scaled by %.3f from %dx%d on the screen", s.W, s.H, s.Scale(), s.SrcW, s.SrcH)
	}
}

package scriptspice

import (
	"image"
	"image/color"
	"testing"
)

// A configured picture replaces the coloured quarters, scaled to the surface; without one the quarters stay.
func TestPictureIsScaledToTheSurface(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	ss := &session{s: &Server{opt: Options{Picture: img}}}
	p := ss.picture(8, 6)
	if len(p) != 8*6*4 {
		t.Fatalf("length %d", len(p))
	}
	if p[0] != 30 || p[1] != 20 || p[2] != 10 { // BGRX
		t.Errorf("first pixel %v, want the picture's colour", p[:4])
	}
	plain := (&session{s: &Server{}}).picture(8, 6)
	if plain[2] != 255 {
		t.Errorf("no picture: first pixel %v, want the red quarter", plain[:4])
	}
}

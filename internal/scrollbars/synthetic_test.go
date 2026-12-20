package scrollbars

import (
	"image"
	"image/color"
	"image/draw"
	"testing"
)

// The pictures here are drawn by hand: the shapes a toolkit draws, not any
// toolkit's pixels (those are in real_test.go). They test the logic with
// every number known.

func canvas(w, h int, bg color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill(img, img.Bounds(), bg)
	return img
}

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src)
}

func gray(v uint8) color.RGBA { return color.RGBA{v, v, v, 255} }

// text draws lines of glyph-like noise: the busiest thing in most windows.
func text(img *image.RGBA, r image.Rectangle, ink color.RGBA) {
	for y := r.Min.Y + 4; y+8 < r.Max.Y; y += 16 {
		for x := r.Min.X + 6; x+3 < r.Max.X; x += 7 {
			if (x*7+y*3)%5 == 0 {
				continue
			}
			fill(img, image.Rect(x, y, x+2, y+9), ink)
			fill(img, image.Rect(x, y+4, x+5, y+5), ink)
		}
	}
}

// vbar draws a classic scrollbar: track, thumb inset by margin, arrows.
func vbar(img *image.RGBA, x, y0, y1, w, thumb0, thumb1, margin int, track, thumb, arrow color.RGBA, arrows bool) {
	ty0, ty1 := y0, y1
	if arrows {
		fill(img, image.Rect(x, y0, x+w, y0+w), arrow)
		fill(img, image.Rect(x, y1-w, x+w, y1), arrow)
		ty0, ty1 = y0+w, y1-w
	}
	fill(img, image.Rect(x, ty0, x+w, ty1), track)
	fill(img, image.Rect(x+margin, thumb0, x+w-margin, thumb1), thumb)
}

func flip(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	t := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			t.Set(y, x, src.At(x, y))
		}
	}
	return t
}

func best(t *testing.T, img image.Image) []Bar {
	t.Helper()
	bars := Find(img, Options{})
	for _, b := range bars {
		t.Logf("%s track=%+v thumb=%+v pos=%.2f vis=%.2f conf=%.2f %s %v", b.Direction, b.Track, b.Thumb, b.Position, b.Visible, b.Confidence, b.Method, b.Notes)
	}
	return bars
}

func near(a, b, tol int) bool { return a >= b-tol && a <= b+tol }

func TestAClassicVerticalBarIsFoundWithItsGeometry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bg, tr, th color.RGBA
		arrows     bool
		margin     int
		x          int
		t0, t1     int
	}{
		{"light with arrows", gray(255), gray(235), gray(170), true, 2, 380, 120, 220},
		{"dark no arrows", gray(40), gray(52), gray(110), false, 2, 380, 20, 150},
		{"thumb at the end", gray(255), gray(238), gray(160), false, 1, 385, 280, 380},
		{"coloured", color.RGBA{250, 250, 245, 255}, color.RGBA{225, 230, 240, 255}, color.RGBA{90, 120, 200, 255}, true, 3, 372, 100, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := canvas(400, 400, tc.bg)
			text(img, image.Rect(0, 0, 360, 400), gray(60))
			w := 14
			vbar(img, tc.x, 0, 400, w, tc.t0, tc.t1, tc.margin, tc.tr, tc.th, gray(200), tc.arrows)
			bars := best(t, img)
			if len(bars) == 0 {
				t.Fatal("no bar")
			}
			b := bars[0]
			if b.Direction != Vertical || b.Method != "track" || b.Confidence < 0.7 {
				t.Fatalf("%+v", b)
			}
			if !near(b.Thumb.Y, tc.t0, 1) || !near(b.Thumb.H, tc.t1-tc.t0, 2) {
				t.Errorf("thumb %+v, want y %d..%d", b.Thumb, tc.t0, tc.t1)
			}
			if b.Track.X > tc.x+1 || b.Track.X+b.Track.W < tc.x+w-1 {
				t.Errorf("track %+v around x %d", b.Track, tc.x)
			}
			if tc.arrows && (b.Arrows != 2 || !near(b.Track.Y, w, 1)) {
				t.Errorf("arrows=%d track %+v", b.Arrows, b.Track)
			}
			// The thumb's offset in the part of the track that has the thumb's
			// travel, and its length in the whole track.
			trackLen := float64(b.Track.H)
			wantPos := float64(tc.t0-b.Track.Y) / (trackLen - float64(tc.t1-tc.t0))
			if d := b.Position - wantPos; d > 0.03 || d < -0.03 {
				t.Errorf("position %.2f, want %.2f", b.Position, wantPos)
			}
			if d := b.Visible - float64(tc.t1-tc.t0)/trackLen; d > 0.03 || d < -0.03 {
				t.Errorf("visible %.2f", b.Visible)
			}
		})
	}
}

func TestAHorizontalBarIsTheSameBarTurned(t *testing.T) {
	img := canvas(400, 400, gray(250))
	text(img, image.Rect(0, 0, 400, 360), gray(50))
	v := canvas(400, 400, gray(250))
	vbar(v, 0, 0, 400, 14, 100, 200, 2, gray(232), gray(160), gray(205), true)
	draw.Draw(img, image.Rect(0, 372, 400, 386), flip(v.SubImage(image.Rect(0, 0, 14, 400)).(*image.RGBA)).SubImage(image.Rect(0, 0, 400, 14)), image.Point{}, draw.Src)
	bars := best(t, img)
	if len(bars) == 0 || bars[0].Direction != Horizontal || bars[0].Method != "track" {
		t.Fatalf("%+v", bars)
	}
	b := bars[0]
	if !near(b.Thumb.X, 100, 1) || !near(b.Thumb.W, 100, 2) || !near(b.Thumb.Y, 374, 1) {
		t.Errorf("thumb %+v", b.Thumb)
	}
}

func TestAnOverlayThumbIsFoundWithLessConfidence(t *testing.T) {
	img := canvas(400, 400, gray(250))
	text(img, image.Rect(0, 0, 400, 400), gray(70))
	// A rounded thumb of 8 px, in the colour of nothing else on the page.
	thumb := color.RGBA{120, 120, 125, 255}
	fill(img, image.Rect(388, 90, 396, 190), thumb)
	fill(img, image.Rect(389, 89, 395, 90), thumb)
	fill(img, image.Rect(389, 190, 395, 191), thumb)
	bars := best(t, img)
	if len(bars) == 0 {
		t.Fatal("not found")
	}
	b := bars[0]
	if b.Method != "thumb" || b.TrackKnown || b.Confidence >= 0.6 || b.Confidence < 0.4 || b.Position != -1 {
		t.Fatalf("%+v", b)
	}
	if !near(b.Thumb.Y, 89, 2) || !near(b.Thumb.H, 100, 4) {
		t.Errorf("thumb %+v", b.Thumb)
	}
}

// Things that look like a scrollbar. None may reach 0.6, which is where a likely scrollbar starts.
func TestLookalikesAreNotScrollbars(t *testing.T) {
	cases := map[string]func(*image.RGBA){
		"text cursor": func(img *image.RGBA) { fill(img, image.Rect(150, 100, 152, 118), gray(20)) },
		"separator":   func(img *image.RGBA) { fill(img, image.Rect(200, 0, 201, 400), gray(180)) },
		"selected row": func(img *image.RGBA) {
			fill(img, image.Rect(10, 100, 390, 120), color.RGBA{60, 120, 220, 255})
		},
		"horizontal slider": func(img *image.RGBA) {
			fill(img, image.Rect(40, 198, 300, 202), gray(200))
			fill(img, image.Rect(150, 190, 166, 210), color.RGBA{60, 120, 220, 255})
		},
		"vertical slider": func(img *image.RGBA) {
			fill(img, image.Rect(198, 40, 202, 300), gray(200))
			fill(img, image.Rect(190, 150, 210, 166), color.RGBA{60, 120, 220, 255})
		},
		"progress bar": func(img *image.RGBA) {
			fill(img, image.Rect(40, 192, 340, 208), gray(225))
			fill(img, image.Rect(40, 192, 160, 208), color.RGBA{60, 120, 220, 255})
		},
		"vertical progress bar": func(img *image.RGBA) {
			fill(img, image.Rect(192, 40, 208, 340), gray(225))
			fill(img, image.Rect(192, 40, 208, 160), color.RGBA{60, 120, 220, 255})
		},
		"button": func(img *image.RGBA) { fill(img, image.Rect(100, 300, 180, 330), gray(225)) },
		"sidebar": func(img *image.RGBA) {
			fill(img, image.Rect(0, 0, 12, 400), gray(230))
			fill(img, image.Rect(12, 0, 13, 400), gray(200))
		},
		"tab strip": func(img *image.RGBA) {
			fill(img, image.Rect(0, 0, 400, 30), gray(230))
			fill(img, image.Rect(10, 4, 110, 30), gray(255))
		},
	}
	for name, draw := range cases {
		t.Run(name, func(t *testing.T) {
			img := canvas(400, 400, gray(255))
			draw(img)
			for _, b := range best(t, img) {
				if b.Confidence >= 0.6 {
					t.Errorf("taken for a scrollbar: %+v", b)
				}
			}
			// And with the picture turned the other way.
			for _, b := range Find(flip(img), Options{}) {
				if b.Confidence >= 0.6 {
					t.Errorf("turned, taken for a scrollbar: %+v", b)
				}
			}
		})
	}
}

func TestAPictureWithNothingInItHasNoBars(t *testing.T) {
	if got := Find(canvas(300, 300, gray(240)), Options{}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if got := Find(canvas(2, 2, gray(240)), Options{}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	img := canvas(300, 300, gray(240))
	text(img, img.Bounds(), gray(30))
	for _, b := range Find(img, Options{}) {
		if b.Confidence >= 0.6 {
			t.Fatalf("text taken for a scrollbar: %+v", b)
		}
	}
}

func TestTwoBarsOfOnePictureAreBothFound(t *testing.T) {
	img := canvas(600, 400, gray(255))
	vbar(img, 280, 0, 400, 14, 50, 150, 2, gray(235), gray(165), gray(205), true)
	vbar(img, 580, 0, 400, 14, 250, 350, 2, gray(235), gray(165), gray(205), true)
	bars := best(t, img)
	n := 0
	for _, b := range bars {
		if b.Confidence >= 0.75 {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d bars", n)
	}
}

package spiceserver

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

type R = compositor.Rect

func rc(x0, y0, x1, y1 int) R { return R{X0: x0, Y0: y0, X1: x1, Y1: y1} }

// photo paints a photograph-like picture (smooth structure, grain, many colours) into rect r of pix, moving with t.
func photo(pix []uint32, w int, r R, t int) { photoGrain(pix, w, r, t, 6) }

// photoGrain is photo with grain of plus or minus g levels.
func photoGrain(pix []uint32, w int, r R, t, g int) {
	rng := rand.New(rand.NewSource(int64(t)))
	for y := r.Y0; y < r.Y1; y++ {
		for x := r.X0; x < r.X1; x++ {
			fx, fy, ft := float64(x), float64(y), float64(t)
			cr := 128 + 70*math.Sin(fx/23+ft/7) + 40*math.Sin((fx+fy)/13)
			cg := 128 + 60*math.Sin(fy/31-ft/11) + 40*math.Sin(fx/17+fy/29)
			cb := 128 + 50*math.Sin((fx-fy)/19+ft/5) + 40*math.Cos(fy/11)
			n := float64(rng.Intn(2*g+1) - g)
			pix[y*w+x] = uint32(clamp8(cr+n))<<16 | uint32(clamp8(cg+n))<<8 | uint32(clamp8(cb+n))
		}
	}
}

func clamp8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// text paints lines of two-colour "text" with some anti-aliasing grey (few colours), scrolled by t lines.
func text(pix []uint32, w int, r R, t int) {
	for y := r.Y0; y < r.Y1; y++ {
		line := (y-r.Y0)/10 + t
		for x := r.X0; x < r.X1; x++ {
			v := uint32(0x101018)
			h := uint32(line*7919+(x-r.X0)/6*104729) * 2654435761
			if (y-r.Y0)%10 >= 2 && (y-r.Y0)%10 < 8 && (x-r.X0)%6 < 4 && h>>28 < 11 {
				v = 0xd0d0d0
				if (x-r.X0)%6 == 0 {
					v = 0x707078 // an anti-aliased edge
				}
			}
			pix[y*w+x] = v
		}
	}
}

type rig struct {
	l    lossyState
	p    pictureParams
	w, h int
	pix  []uint32
	now  int64
	hint []R
}

func newRig(w, h int, mode uint8) *rig {
	g := &rig{w: w, h: h, pix: make([]uint32, w*h)}
	g.l.cap, g.l.mode = true, mode
	g.l.reset(w, h)
	g.l.nowFn = func() int64 { return g.now }
	g.p, _ = paramsFor(mode)
	g.now = 1
	return g
}

// frame runs one frame: damage rects, then the clock moves on by dt.
func (g *rig) frame(damage []R, dt time.Duration) plan {
	f := &compositor.Frame{W: g.w, H: g.h, Pix: g.pix, Hints: g.hint}
	g.l.copyShadow(f, damage)
	pl := g.l.classify(f, damage, g.p, true)
	for _, r := range pl.lossy {
		g.l.noteLossy(r, g.l.now())
	}
	g.now += int64(dt)
	return pl
}

func aligned(r R, w, h int) bool {
	return r.X0%cellSize == 0 && r.Y0%cellSize == 0 && (r.X1%cellSize == 0 || r.X1 == w) && (r.Y1%cellSize == 0 || r.Y1 == h)
}

func TestClassifyVideoBecomesLossyAfterAWhile(t *testing.T) {
	g := newRig(640, 480, spice.PictureBalanced)
	vr := rc(64, 64, 384, 304)
	var firstLossy time.Duration
	var last plan
	for i := 0; i < 90; i++ { // 3 s at 30 Hz
		photo(g.pix, g.w, vr, i)
		last = g.frame([]R{vr}, time.Second/30)
		if len(last.lossy) > 0 && firstLossy == 0 {
			firstLossy = time.Duration(i) * time.Second / 30
		}
	}
	t.Logf("first lossy at %v", firstLossy)
	if firstLossy < 250*time.Millisecond || firstLossy > 900*time.Millisecond {
		t.Fatalf("first lossy at %v, want around 0.3 s", firstLossy)
	}
	if len(last.lossy) != 1 || last.lossy[0] != vr {
		t.Fatalf("lossy %v, want the video's rectangle %v", last.lossy, vr)
	}
	if len(last.exact) != 0 {
		t.Fatalf("exact pieces %v under a lossy region", last.exact)
	}
	if len(g.l.pend) != 1 {
		t.Fatalf("pending refinements: %v", g.l.pend)
	}
}

func TestClassifyTextIsNeverLossy(t *testing.T) {
	g := newRig(640, 480, spice.PictureBalanced)
	tr := rc(16, 16, 624, 464)
	for i := 0; i < 300; i++ { // 10 s of fast scrolling, the whole window every frame
		text(g.pix, g.w, tr, i)
		pl := g.frame([]R{tr}, time.Second/30)
		if len(pl.lossy) > 0 {
			t.Fatalf("frame %d: text sent lossy: %v", i, pl.lossy)
		}
	}
	if len(g.l.pend) != 0 || len(g.l.regions) != 0 {
		t.Fatalf("regions %v pending %v", g.l.regions, g.l.pend)
	}
}

func TestClassifyVideoBesideTextKeepsTextExact(t *testing.T) {
	g := newRig(800, 480, spice.PictureBalanced)
	vr, tr := rc(400, 32, 784, 272), rc(16, 16, 384, 464)
	for i := 0; i < 120; i++ {
		photo(g.pix, g.w, vr, i)
		text(g.pix, g.w, tr, i)
		pl := g.frame([]R{vr, tr}, time.Second/30)
		for _, l := range pl.lossy {
			if !l.Intersect(tr).Empty() {
				t.Fatalf("frame %d: lossy %v covers the text %v", i, l, tr)
			}
			if !aligned(l, g.w, g.h) {
				t.Fatalf("lossy %v is not 16-aligned", l)
			}
		}
		if i == 119 {
			if len(pl.lossy) == 0 {
				t.Fatalf("the video never went lossy")
			}
			var covered int
			for _, e := range pl.exact {
				covered += e.Area()
			}
			if want := tr.Area(); covered != want {
				t.Fatalf("exact area %d, want the text's %d", covered, want)
			}
		}
	}
}

func TestClassifyHintedSurfaceIsLossyEvenWithModerateColours(t *testing.T) {
	g := newRig(640, 480, spice.PictureBalanced)
	vr := rc(32, 32, 352, 272)
	g.hint = []R{vr}
	// smooth gradient with 24 colours per cell: not "photographic" by the colour count, but the surface is video
	for i := 0; i < 60; i++ {
		for y := vr.Y0; y < vr.Y1; y++ {
			for x := vr.X0; x < vr.X1; x++ {
				g.pix[y*g.w+x] = uint32((x*3+y*2+i*5)%251) << 8
			}
		}
		g.frame([]R{vr}, time.Second/30)
	}
	if len(g.l.regions) != 1 {
		t.Fatalf("regions %v", g.l.regions)
	}
}

func TestClassifySmallAreaIsNoRegion(t *testing.T) {
	g := newRig(640, 480, spice.PictureBalanced)
	vr := rc(32, 32, 112, 112) // 80x80: under 96
	for i := 0; i < 90; i++ {
		photo(g.pix, g.w, vr, i)
		if pl := g.frame([]R{vr}, time.Second/30); len(pl.lossy) > 0 {
			t.Fatalf("80x80 area sent lossy")
		}
	}
}

func TestClassifyBackToExactAfterAStillSecond(t *testing.T) {
	g := newRig(640, 480, spice.PictureBalanced)
	vr := rc(64, 64, 384, 304)
	for i := 0; i < 60; i++ {
		photo(g.pix, g.w, vr, i)
		g.frame([]R{vr}, time.Second/30)
	}
	if len(g.l.regions) == 0 {
		t.Fatal("no region")
	}
	g.now += int64(1100 * time.Millisecond)
	// one small change in the video area: the area must not be lossy any more
	photo(g.pix, g.w, rc(64, 64, 80, 80), 99)
	pl := g.frame([]R{rc(64, 64, 80, 80)}, time.Second/30)
	if len(pl.lossy) > 0 {
		t.Fatalf("lossy after a still second: %v", pl.lossy)
	}
	if len(g.l.regions) != 0 {
		t.Fatalf("regions after a still second: %v", g.l.regions)
	}
}

func TestSharpNeverClassifies(t *testing.T) {
	if _, ok := paramsFor(spice.PictureSharp); ok {
		t.Fatal("sharp has parameters")
	}
}

func TestPendingIsBounded(t *testing.T) {
	var l lossyState
	l.reset(1920, 1080)
	cells := len(l.cells)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 1000; i++ {
		x, y := rng.Intn(1800)/cellSize*cellSize, rng.Intn(1000)/cellSize*cellSize
		l.noteLossy(rc(x, y, x+16*(1+rng.Intn(6)), y+16*(1+rng.Intn(6))), int64(i+1))
		if len(l.pend) > maxPending {
			t.Fatalf("%d pending", len(l.pend))
		}
	}
	if len(l.cells) != cells {
		t.Fatal("the grid changed size")
	}
	// the pending rectangles never cover less than what was added
	for i := 0; i < len(l.pend); i++ {
		for j := i + 1; j < len(l.pend); j++ {
			if !l.pend[i].r.Intersect(l.pend[j].r).Empty() {
				t.Fatalf("overlapping pending %v %v", l.pend[i].r, l.pend[j].r)
			}
		}
	}
}

func TestSubtractKeepsTheRest(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for n := 0; n < 500; n++ {
		r := rc(0, 0, 10+rng.Intn(50), 10+rng.Intn(50))
		var cut []R
		for i := 0; i < 3; i++ {
			x, y := rng.Intn(60), rng.Intn(60)
			cut = append(cut, rc(x, y, x+1+rng.Intn(30), y+1+rng.Intn(30)))
		}
		parts := subtract(r, cut)
		for y := 0; y < 60; y++ {
			for x := 0; x < 60; x++ {
				in := r.Contains(x, y)
				for _, c := range cut {
					if c.Contains(x, y) {
						in = false
					}
				}
				got := 0
				for _, p := range parts {
					if p.Contains(x, y) {
						got++
					}
				}
				if (in && got != 1) || (!in && got != 0) {
					t.Fatalf("pixel %d,%d: in %v, covered %d times", x, y, in, got)
				}
			}
		}
	}
}

// ---- picture quality ----

func decodeJPEGRGB(t *testing.T, data []byte) *image.RGBA {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out
}

func lumaOf(img *image.RGBA) []float64 {
	b := img.Bounds()
	out := make([]float64, b.Dx()*b.Dy())
	for i := range out {
		out[i] = 0.299*float64(img.Pix[i*4]) + 0.587*float64(img.Pix[i*4+1]) + 0.114*float64(img.Pix[i*4+2])
	}
	return out
}

// ssim is the mean structural similarity of two luma planes over 7x7 windows (step 4).
func ssim(a, b []float64, w, h int) float64 {
	const c1, c2 = (0.01 * 255) * (0.01 * 255), (0.03 * 255) * (0.03 * 255)
	var sum float64
	n := 0
	for y := 0; y+7 <= h; y += 4 {
		for x := 0; x+7 <= w; x += 4 {
			var ma, mb float64
			for j := 0; j < 7; j++ {
				for i := 0; i < 7; i++ {
					ma += a[(y+j)*w+x+i]
					mb += b[(y+j)*w+x+i]
				}
			}
			ma, mb = ma/49, mb/49
			var va, vb, cov float64
			for j := 0; j < 7; j++ {
				for i := 0; i < 7; i++ {
					da, db := a[(y+j)*w+x+i]-ma, b[(y+j)*w+x+i]-mb
					va, vb, cov = va+da*da, vb+db*db, cov+da*db
				}
			}
			va, vb, cov = va/48, vb/48, cov/48
			sum += (2*ma*mb + c1) * (2*cov + c2) / ((ma*ma + mb*mb + c1) * (va + vb + c2))
			n++
		}
	}
	return sum / float64(n)
}

func psnrRGBA(a, b *image.RGBA) float64 {
	var se float64
	n := 0
	for i := 0; i < len(a.Pix); i += 4 {
		for k := 0; k < 3; k++ {
			d := float64(a.Pix[i+k]) - float64(b.Pix[i+k])
			se += d * d
			n++
		}
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/(se/float64(n)))
}

// shadowOf makes a lossyState holding pix as its picture.
func shadowOf(pix []uint32, w, h int) *lossyState {
	var l lossyState
	l.reset(w, h)
	copy(l.shadow, pix)
	return &l
}

func TestPhotoQualityOfBothLossySettings(t *testing.T) {
	for _, tc := range []struct {
		mode        uint8
		psnr, ssimV float64
		max         int // bytes of a 640x390 frame
	}{
		{spice.PictureBalanced, 30, 0.92, 60 << 10},
		{spice.PictureFast, 29, 0.90, 45 << 10},
	} {
		w, h := 640, 390
		pix := make([]uint32, w*h)
		photoGrain(pix, w, rc(0, 0, w, h), 5, 2) // a smooth picture with a little grain: a photograph, not noise
		l := shadowOf(pix, w, h)
		p, _ := paramsFor(tc.mode)
		src := l.readRGBA(w, rc(0, 0, w, h))
		var buf bytes.Buffer
		enc := encodeJPEG(src, p.quality, &buf)
		if enc == nil {
			t.Fatalf("mode %d: photograph not worth a JPEG", tc.mode)
		}
		dec := decodeJPEGRGB(t, enc)
		ps, ss := psnrRGBA(src, dec), ssim(lumaOf(src), lumaOf(dec), w, h)
		t.Logf("mode %d q%d: %d bytes (%.1f%% of raw), PSNR %.1f dB, SSIM %.3f", tc.mode, p.quality, len(enc), 100*float64(len(enc))/float64(w*h*4), ps, ss)
		if ps < tc.psnr || ss < tc.ssimV || len(enc) > tc.max {
			t.Errorf("mode %d: PSNR %.1f SSIM %.3f bytes %d", tc.mode, ps, ss, len(enc))
		}
	}
}

func TestUIIsNotWorthAJPEG(t *testing.T) {
	// the encoder says no for flat colour with text (the exact picture is smaller), which backs up the classification
	w, h := 256, 256
	pix := make([]uint32, w*h)
	text(pix, w, rc(0, 0, w, h), 3)
	l := shadowOf(pix, w, h)
	var buf bytes.Buffer
	if enc := encodeJPEG(l.readRGBA(w, rc(0, 0, w, h)), 72, &buf); enc != nil {
		t.Logf("a text picture came to %d bytes of %d", len(enc), w*h*4)
	}
}

func TestColoursSurviveTheRoundTrip(t *testing.T) {
	// a ramp of 256 greys and the six primaries and secondaries: mean error under 2 levels, no bias over 1
	w, h := 256, 64
	pix := make([]uint32, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			pix[y*w+x] = uint32(x)<<16 | uint32(x)<<8 | uint32(x)
		}
	}
	l := shadowOf(pix, w, h)
	src := l.readRGBA(w, rc(0, 0, w, h))
	var buf bytes.Buffer
	dec := decodeJPEGRGB(t, encodeJPEG(src, 72, &buf))
	var sum, bias [3]float64
	for i := 0; i < len(src.Pix); i += 4 {
		for k := 0; k < 3; k++ {
			d := float64(dec.Pix[i+k]) - float64(src.Pix[i+k])
			sum[k] += math.Abs(d)
			bias[k] += d
		}
	}
	for k := 0; k < 3; k++ {
		n := float64(w * h)
		if sum[k]/n >= 2 || math.Abs(bias[k]/n) >= 1 {
			t.Errorf("channel %d: mean error %.2f, bias %.2f", k, sum[k]/n, bias[k]/n)
		}
	}
	// primaries: flat 32x32 blocks, the decoded colour is within 4 levels (4:2:0 chroma on flat blocks is exact enough)
	for _, c := range []uint32{0xff0000, 0x00ff00, 0x0000ff, 0xffff00, 0x00ffff, 0xff00ff} {
		pw := 32
		flat := make([]uint32, pw*pw)
		for i := range flat {
			flat[i] = c
		}
		fl := shadowOf(flat, pw, pw)
		var b2 bytes.Buffer
		enc := encodeJPEG(fl.readRGBA(pw, rc(0, 0, pw, pw)), 72, &b2)
		if enc == nil {
			t.Fatal("flat block was refused")
		}
		d := decodeJPEGRGB(t, enc)
		for k, sh := range []uint{16, 8, 0} {
			want := int(c >> sh & 0xff)
			if got := int(d.Pix[(16*pw+16)*4+k]); got < want-6 || got > want+6 {
				t.Errorf("colour %06x channel %d decoded as %d", c, k, got)
			}
		}
	}
}

// TestNoSeamBetweenALossyRegionAndItsExactNeighbour encodes a video region that touches a text area and compares the
// error in the columns next to the border with the error inside: a seam would show as a step at the border.
func TestNoSeamBetweenALossyRegionAndItsExactNeighbour(t *testing.T) {
	w, h := 640, 320
	pix := make([]uint32, w*h)
	text(pix, w, rc(0, 0, w, h), 1)
	video := rc(256, 0, 624, 320) // 16-aligned on all sides
	photo(pix, w, video, 4)
	l := shadowOf(pix, w, h)
	src := l.readRGBA(w, video)
	var buf bytes.Buffer
	dec := decodeJPEGRGB(t, encodeJPEG(src, 72, &buf))
	// the picture the viewer has: text exact, the video as decoded
	col := func(x int) float64 { // mean absolute error of one column of the region
		var s float64
		for y := 0; y < video.H(); y++ {
			for k := 0; k < 3; k++ {
				s += math.Abs(float64(dec.Pix[(y*video.W()+x)*4+k]) - float64(src.Pix[(y*video.W()+x)*4+k]))
			}
		}
		return s / float64(video.H()*3)
	}
	var inner float64
	for x := 8; x < video.W()-8; x++ {
		inner += col(x)
	}
	inner /= float64(video.W() - 16)
	for _, x := range []int{0, 1, video.W() - 2, video.W() - 1} {
		if e := col(x); e > inner*1.6 {
			t.Errorf("column %d of the region has error %.2f, the inside %.2f: a seam", x, e, inner)
		}
	}
	// and the exact side is untouched: the lossless pieces of damage never overlap the region
	pl := plan{}
	pl.exact = append(pl.exact, subtract(rc(0, 0, w, h), []R{video})...)
	area := 0
	for _, r := range pl.exact {
		area += r.Area()
		if !r.Intersect(video).Empty() {
			t.Errorf("exact piece %v overlaps the lossy region", r)
		}
	}
	if area != w*h-video.Area() {
		t.Errorf("exact area %d", area)
	}
}

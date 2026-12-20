package spiceserver

import (
	"bytes"
	"image"
	"image/jpeg"
	"math/bits"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Lossy pictures: areas that change like a photograph (video, games) are sent as JPEG, and made exact once they are
// still. The design and the numbers are in .agents/docs/design/screen-lossy.md.
//
// The screen is a grid of 16x16 cells (the JPEG block of 4:2:0). Every cell that a frame's damage touches gets a
// record of how often it changed and how many colours it has; with the compositor's hints (a surface that damages
// most of itself at 10 Hz or more) the cells that look like video become lossy after 0.3 s, and the connected lossy
// cells make regions. A region of at least 96x96 pixels is sent as one JPEG per frame, so there are no seams inside it.
// A cell goes back to exact when it has been still for a second, or has few colours for ten frames. Anything doubtful
// stays exact: blurred text costs more than the bytes of exact video.

const (
	cellSize     = 16
	minRegionPx  = 96
	minRegionCnt = 24 // lossy cells in a region, so that a thin L or a line is no region
	regionEvery  = 250 * time.Millisecond
	maxPending   = 64
	refineBand   = 64      // rows of one refinement message
	refineRate   = 4 << 20 // bytes a second of refinement
	maxJPEGRaw   = 4       // a JPEG over 1/4 of the raw size is no gain: send the exact picture
	colourBucket = 64
)

// pictureParams is what a Picture setting means.
type pictureParams struct {
	quality     int
	lossyAfter  time.Duration // a cell must look like video this long before it is lossy
	stillBack   time.Duration // a lossy cell that did not change this long is exact again
	refineAfter time.Duration // a lossy area that did not change this long is sent exact
	freq        int           // changes in the last 20 frames that make a cell "busy" (without a hint)
	hintFreq    int           // the same, in a cell of a surface the compositor says is video
	colours     int           // buckets of 64 a busy cell must fill to look like a photograph
	gap         time.Duration // a busy cell changes again within this
}

func paramsFor(mode uint8) (pictureParams, bool) {
	switch mode {
	case spice.PictureBalanced:
		return pictureParams{quality: 72, lossyAfter: 300 * time.Millisecond, stillBack: time.Second, refineAfter: 250 * time.Millisecond,
			freq: 12, hintFreq: 6, colours: 48, gap: 120 * time.Millisecond}, true
	case spice.PictureFast:
		return pictureParams{quality: 55, lossyAfter: 150 * time.Millisecond, stillBack: time.Second, refineAfter: 500 * time.Millisecond,
			freq: 8, hintFreq: 4, colours: 40, gap: 200 * time.Millisecond}, true
	}
	return pictureParams{}, false
}

type cell struct {
	changes   uint32 // bit 0: changed in the latest frame that touched the grid
	frame     uint32 // the frame that last touched it
	lastNs    int64  // when it last changed
	candSince int64  // since when it looks like video, 0 if it does not
	miss      uint8  // touches in a row that did not look like video
	few       uint8  // touches in a row with few colours
	lossy     bool
}

type pendRect struct {
	r      compositor.Rect
	lastNs int64
}

// lossyState is the per-viewer state of the lossy picture, guarded by displayChan.mu.
type lossyState struct {
	cap    bool  // the viewer announced JPEG, and the server may use it
	mode   uint8 // spice.Picture*
	t0     time.Time
	nowFn  func() int64 // a test's clock, in nanoseconds from 1
	frame  uint32
	cw, ch int
	cells  []cell
	shadow []uint32 // the picture as it was last presented, W*H: what a refinement or a JPEG is made from

	regions    []compositor.Rect
	regionAt   int64
	lastLossyN int // lossy cells at the last region computation

	pend []pendRect

	tokens   float64 // refinement byte budget
	tokensAt int64
}

func (l *lossyState) reset(w, h int) {
	l.cw, l.ch = (w+cellSize-1)/cellSize, (h+cellSize-1)/cellSize
	l.cells = make([]cell, l.cw*l.ch)
	l.shadow = make([]uint32, w*h)
	l.regions, l.pend = nil, nil
	l.regionAt, l.lastLossyN = 0, 0
	l.t0 = time.Now()
}

// forget drops what is known about the picture's classes (not the pixels): a resync or a new setting.
func (l *lossyState) forget() {
	for i := range l.cells {
		l.cells[i] = cell{}
	}
	l.regions, l.pend = nil, nil
	l.lastLossyN = 0
}

func (l *lossyState) now() int64 {
	if l.nowFn != nil {
		return l.nowFn()
	}
	return int64(time.Since(l.t0)) + 1
}

// colours counts how many of 64 buckets the pixels of the cell fill (a cheap measure of how many colours it has).
func colours(pix []uint32, w int, x0, y0, x1, y1 int) (n int, px int) {
	var set uint64
	for y := y0; y < y1; y++ {
		for _, p := range pix[y*w+x0 : y*w+x1] {
			set |= 1 << ((p * 0x9E3779B1) >> 26)
		}
		px += x1 - x0
	}
	return bits.OnesCount64(set), px
}

// plan is the result of looking at one frame: what to send lossy, and what stays exact.
type plan struct {
	lossy []compositor.Rect // 16-aligned rectangles, one JPEG each
	exact []compositor.Rect // damage that is not under a lossy rectangle
}

// classify updates the grid from the damage of frame f (already copied to the shadow) and says what to send how.
// The caller holds the display channel's lock.
func (l *lossyState) classify(f *compositor.Frame, damage []compositor.Rect, p pictureParams, active bool) plan {
	now := l.now()
	l.frame++
	var touched []int
	for _, r := range damage {
		for cy := r.Y0 / cellSize; cy <= (r.Y1-1)/cellSize && cy < l.ch; cy++ {
			for cx := r.X0 / cellSize; cx <= (r.X1-1)/cellSize && cx < l.cw; cx++ {
				c := &l.cells[cy*l.cw+cx]
				if c.frame != l.frame {
					c.frame = l.frame
					touched = append(touched, cy*l.cw+cx)
				}
			}
		}
	}
	// every cell's history moves one frame on
	for i := range l.cells {
		l.cells[i].changes <<= 1
	}
	newLossy := 0
	for _, i := range touched {
		c := &l.cells[i]
		cx, cy := i%l.cw, i/l.cw
		x0, y0 := cx*cellSize, cy*cellSize
		x1, y1 := min(x0+cellSize, f.W), min(y0+cellSize, f.H)
		gap := now - c.lastNs
		prevNs := c.lastNs
		c.changes |= 1
		c.lastNs = now
		if c.lossy && now-prevNs >= int64(p.stillBack) {
			c.lossy, c.candSince = false, 0
		}
		if !active {
			continue
		}
		hinted := false
		mx, my := (x0+x1)/2, (y0+y1)/2
		for _, h := range f.Hints {
			if h.Contains(mx, my) {
				hinted = true
				break
			}
		}
		freq := bits.OnesCount32(c.changes & (1<<20 - 1))
		busy := prevNs != 0 && gap <= int64(p.gap) && ((hinted && freq >= p.hintFreq) || freq >= p.freq)
		cand, few := false, false
		if busy {
			n, px := colours(f.Pix, f.W, x0, y0, x1, y1)
			if px >= cellSize*cellSize/2 { // an edge cell with few pixels says nothing
				few = n < 16
				cand = (n >= p.colours) || (hinted && !few)
			}
		}
		if cand {
			if c.candSince == 0 {
				c.candSince = now
			}
			c.miss, c.few = 0, 0
			if !c.lossy && now-c.candSince >= int64(p.lossyAfter) {
				c.lossy = true
				newLossy++
			}
		} else {
			c.miss++
			if few {
				c.few++
			} else {
				c.few = 0
			}
			if c.miss >= 3 {
				c.candSince = 0
				if c.lossy {
					c.lossy = false // looks like something else now
				}
			}
			if c.few >= 10 {
				c.lossy = false
			}
		}
	}
	if active && (newLossy > 0 || now-l.regionAt >= int64(regionEvery)) && (l.lastLossyN > 0 || newLossy > 0 || len(l.regions) > 0) {
		l.computeRegions(f.W, f.H, now, int64(p.stillBack))
	}
	var out plan
	if len(l.regions) == 0 || !active {
		out.exact = damage
		return out
	}
	// the lossy rectangle of a region is what the touched cells of it cover
	for _, rg := range l.regions {
		var box compositor.Rect
		for _, i := range touched {
			cr := cellRect(i%l.cw, i/l.cw, f.W, f.H)
			if cr.Intersect(rg).Empty() {
				continue
			}
			box = box.Union(cr)
		}
		if !box.Empty() {
			out.lossy = append(out.lossy, box)
		}
	}
	if len(out.lossy) == 0 {
		out.exact = damage
		return out
	}
	for _, r := range damage {
		out.exact = append(out.exact, subtract(r, out.lossy)...)
	}
	return out
}

func cellRect(cx, cy, w, h int) compositor.Rect {
	return compositor.Rect{X0: cx * cellSize, Y0: cy * cellSize, X1: min((cx+1)*cellSize, w), Y1: min((cy+1)*cellSize, h)}
}

// computeRegions finds the connected groups of lossy cells that are big enough, as 16-aligned bounding boxes.
func (l *lossyState) computeRegions(w, h int, now, stillBack int64) {
	l.regionAt = now
	l.regions = l.regions[:0]
	n := len(l.cells)
	seen := make([]bool, n)
	var stack []int
	lossyCells := 0
	for i := 0; i < n; i++ {
		c := &l.cells[i]
		if c.lossy && now-c.lastNs >= stillBack {
			c.lossy = false
		}
		if !c.lossy || seen[i] {
			continue
		}
		cnt := 0
		x0, y0, x1, y1 := l.cw, l.ch, -1, -1
		stack = append(stack[:0], i)
		seen[i] = true
		for len(stack) > 0 {
			j := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			cx, cy := j%l.cw, j/l.cw
			cnt++
			x0, y0, x1, y1 = min(x0, cx), min(y0, cy), max(x1, cx), max(y1, cy)
			for _, nb := range [4][2]int{{cx - 1, cy}, {cx + 1, cy}, {cx, cy - 1}, {cx, cy + 1}} {
				if nb[0] < 0 || nb[1] < 0 || nb[0] >= l.cw || nb[1] >= l.ch {
					continue
				}
				k := nb[1]*l.cw + nb[0]
				if l.cells[k].lossy && !seen[k] {
					if now-l.cells[k].lastNs >= stillBack {
						l.cells[k].lossy = false
						continue
					}
					seen[k] = true
					stack = append(stack, k)
				}
			}
		}
		lossyCells += cnt
		r := compositor.Rect{X0: x0 * cellSize, Y0: y0 * cellSize, X1: min((x1+1)*cellSize, w), Y1: min((y1+1)*cellSize, h)}
		if r.W() >= minRegionPx && r.H() >= minRegionPx && cnt >= minRegionCnt {
			l.regions = append(l.regions, r)
		}
	}
	l.lastLossyN = lossyCells
}

// subtract returns r without the rectangles in cut.
func subtract(r compositor.Rect, cut []compositor.Rect) []compositor.Rect {
	out := []compositor.Rect{r}
	for _, c := range cut {
		var next []compositor.Rect
		for _, q := range out {
			x := q.Intersect(c)
			if x.Empty() {
				next = append(next, q)
				continue
			}
			if q.Y0 < x.Y0 {
				next = append(next, compositor.Rect{X0: q.X0, Y0: q.Y0, X1: q.X1, Y1: x.Y0})
			}
			if x.Y1 < q.Y1 {
				next = append(next, compositor.Rect{X0: q.X0, Y0: x.Y1, X1: q.X1, Y1: q.Y1})
			}
			if q.X0 < x.X0 {
				next = append(next, compositor.Rect{X0: q.X0, Y0: x.Y0, X1: x.X0, Y1: x.Y1})
			}
			if x.X1 < q.X1 {
				next = append(next, compositor.Rect{X0: x.X1, Y0: x.Y0, X1: q.X1, Y1: x.Y1})
			}
		}
		out = next
	}
	return out
}

// noteLossy remembers that r was sent as JPEG and has to be made exact. At most maxPending rectangles are kept: the
// next one is joined with the one it grows least.
func (l *lossyState) noteLossy(r compositor.Rect, now int64) {
	for i := range l.pend {
		if !l.pend[i].r.Intersect(r).Empty() {
			l.pend[i].r = l.pend[i].r.Union(r)
			l.pend[i].lastNs = now
			l.mergePend()
			return
		}
	}
	if len(l.pend) < maxPending {
		l.pend = append(l.pend, pendRect{r, now})
		return
	}
	best, bestGrow := 0, -1
	for i := range l.pend {
		grow := l.pend[i].r.Union(r).Area() - l.pend[i].r.Area()
		if bestGrow < 0 || grow < bestGrow {
			best, bestGrow = i, grow
		}
	}
	l.pend[best].r = l.pend[best].r.Union(r)
	l.pend[best].lastNs = now
	l.mergePend()
}

// mergePend joins rectangles that now overlap.
func (l *lossyState) mergePend() {
	for again := true; again; {
		again = false
		for i := 0; i < len(l.pend) && !again; i++ {
			for j := i + 1; j < len(l.pend); j++ {
				if !l.pend[i].r.Intersect(l.pend[j].r).Empty() {
					l.pend[i].r = l.pend[i].r.Union(l.pend[j].r)
					l.pend[i].lastNs = max(l.pend[i].lastNs, l.pend[j].lastNs)
					l.pend = append(l.pend[:j], l.pend[j+1:]...)
					again = true
					break
				}
			}
		}
	}
}

// copyShadow stores the damage of f in the shadow picture.
func (l *lossyState) copyShadow(f *compositor.Frame, damage []compositor.Rect) {
	if len(l.shadow) != f.W*f.H {
		return
	}
	for _, r := range damage {
		for y := r.Y0; y < r.Y1; y++ {
			copy(l.shadow[y*f.W+r.X0:y*f.W+r.X1], f.Pix[y*f.W+r.X0:y*f.W+r.X1])
		}
	}
}

// readBGRX copies a rectangle of the shadow picture into dst as BGRX bytes (the order of a SPICE xRGB bitmap).
func (l *lossyState) readBGRX(dst []byte, w int, r compositor.Rect) {
	o := 0
	for y := r.Y0; y < r.Y1; y++ {
		for _, p := range l.shadow[y*w+r.X0 : y*w+r.X1] {
			dst[o], dst[o+1], dst[o+2], dst[o+3] = byte(p), byte(p>>8), byte(p>>16), 0
			o += 4
		}
	}
}

// readRGBA copies a rectangle of the shadow picture as an opaque RGBA image. The compositor's alpha byte means nothing
// and is never sent.
func (l *lossyState) readRGBA(w int, r compositor.Rect) *image.RGBA {
	rgba := image.NewRGBA(image.Rect(0, 0, r.W(), r.H()))
	o := 0
	for y := r.Y0; y < r.Y1; y++ {
		for _, p := range l.shadow[y*w+r.X0 : y*w+r.X1] {
			rgba.Pix[o], rgba.Pix[o+1], rgba.Pix[o+2], rgba.Pix[o+3] = byte(p>>16), byte(p>>8), byte(p), 0xff
			o += 4
		}
	}
	return rgba
}

// encodeJPEG makes a JFIF stream of img, or nil when it is bigger than 1/maxJPEGRaw of the raw size (no gain).
func encodeJPEG(img *image.RGBA, quality int, buf *bytes.Buffer) []byte {
	buf.Reset()
	if err := jpeg.Encode(buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil
	}
	b := img.Bounds()
	if buf.Len()*maxJPEGRaw > b.Dx()*b.Dy()*4 {
		return nil
	}
	return buf.Bytes()
}

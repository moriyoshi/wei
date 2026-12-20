package scrollbars

import (
	"fmt"
	"image"
	"image/draw"
)

// picture is the pixels as three bytes each, row by row.
type picture struct {
	w, h int
	pix  []uint8
}

func newPicture(img image.Image) *picture {
	b := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	p := &picture{w: b.Dx(), h: b.Dy(), pix: make([]uint8, 3*b.Dx()*b.Dy())}
	for i := 0; i < p.w*p.h; i++ {
		p.pix[3*i], p.pix[3*i+1], p.pix[3*i+2] = rgba.Pix[4*i], rgba.Pix[4*i+1], rgba.Pix[4*i+2]
	}
	return p
}

func (p *picture) at(x, y int) [3]int {
	i := 3 * (y*p.w + x)
	return [3]int{int(p.pix[i]), int(p.pix[i+1]), int(p.pix[i+2])}
}

func (p *picture) transpose() *picture {
	t := &picture{w: p.h, h: p.w, pix: make([]uint8, len(p.pix))}
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			copy(t.pix[3*(x*t.w+y):3*(x*t.w+y)+3], p.pix[3*(y*p.w+x):3*(y*p.w+x)+3])
		}
	}
	return t
}

func dist(a, b [3]int) int {
	d := 0
	for i := range a {
		v := a[i] - b[i]
		if v < 0 {
			v = -v
		}
		d = max(d, v)
	}
	return d
}

// Two colours this far apart are different things; closer than same is one
// colour with noise (a gradient, anti-aliasing, a compressed picture).
const (
	same  = 8
	apart = 14
	step  = 4 // the most a smooth gradient changes between neighbours
)

// run is a stretch of one colour in a column.
type run struct {
	y0, y1 int // [y0, y1)
	col    [3]int
}

func (r run) len() int { return r.y1 - r.y0 }

const minRun = 10

// columnRuns lists the runs of at least minRun pixels in column x.
func (p *picture) columnRuns(x int) []run {
	var out []run
	y := 0
	for y < p.h {
		start, first := y, p.at(x, y)
		prev := first
		y++
		for y < p.h {
			c := p.at(x, y)
			if dist(c, prev) > step || dist(c, first) > 3*same {
				break
			}
			prev = c
			y++
		}
		if y-start >= minRun {
			var sum [3]int
			for k := start; k < y; k++ {
				c := p.at(x, k)
				for i := range sum {
					sum[i] += c[i]
				}
			}
			n := y - start
			out = append(out, run{start, y, [3]int{sum[0] / n, sum[1] / n, sum[2] / n}})
		}
	}
	return out
}

// group is thumb-like: the same run in a few neighbouring columns.
type group struct {
	x0, x1 int // [x0, x1)
	run    run // the longest run of the group
	// edgeShort is true if the outer columns' runs are shorter than the
	// middle: a rounded end.
	rounded bool
}

func scan(p *picture, opt Options) []Bar {
	if p.w < 4 || p.h < 4 {
		return nil
	}
	cols := make([][]run, p.w)
	for x := range cols {
		cols[x] = p.columnRuns(x)
	}
	var groups []group
	// open groups are extended by a matching run of the next column.
	type open struct {
		g    group
		last run
		runs []run
	}
	var cur []open
	flush := func(o open) {
		w := o.g.x1 - o.g.x0
		if w >= 3 && w <= opt.MaxThickness {
			best := o.runs[0]
			for _, r := range o.runs {
				if r.len() > best.len() {
					best = r
				}
			}
			o.g.run = best
			o.g.rounded = o.runs[0].len() < best.len() && o.runs[len(o.runs)-1].len() < best.len()
			groups = append(groups, o.g)
		}
	}
	for x := 0; x < p.w; x++ {
		var next []open
		used := make([]bool, len(cols[x]))
		for _, o := range cur {
			matched := -1
			for i, r := range cols[x] {
				if used[i] {
					continue
				}
				if abs(r.y0-o.last.y0) <= 3 && abs(r.y1-o.last.y1) <= 3 && dist(r.col, o.last.col) <= same {
					matched = i
					break
				}
			}
			if matched < 0 {
				flush(o)
				continue
			}
			used[matched] = true
			r := cols[x][matched]
			o.g.x1 = x + 1
			o.last = r
			o.runs = append(o.runs, r)
			// A group wider than any thumb is a background: stop following it.
			if o.g.x1-o.g.x0 > opt.MaxThickness {
				continue
			}
			next = append(next, o)
		}
		for i, r := range cols[x] {
			if !used[i] {
				next = append(next, open{g: group{x0: x, x1: x + 1}, last: r, runs: []run{r}})
			}
		}
		cur = next
	}
	for _, o := range cur {
		flush(o)
	}

	var bars []Bar
	for _, g := range groups {
		if b, ok := judge(p, g, cols, opt); ok {
			bars = append(bars, b)
		}
	}
	return bars
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// share is the fraction of the rectangle's pixels that are near one of cols.
func (p *picture) share(r Rect, cols ...[3]int) float64 {
	n, hit := 0, 0
	for y := max(r.Y, 0); y < min(r.Y+r.H, p.h); y++ {
		for x := max(r.X, 0); x < min(r.X+r.W, p.w); x++ {
			n++
			c := p.at(x, y)
			for _, k := range cols {
				if dist(c, k) <= same*2 {
					hit++
					break
				}
			}
		}
	}
	if n == 0 {
		return 0
	}
	return float64(hit) / float64(n)
}

// bounded is the fraction of the rows y0..y1 in which the pixel at column x
// is not col: the edge of a strip, with the picture's own edge counting as
// one.
func (p *picture) bounded(x, y0, y1 int, col [3]int) float64 {
	if y1 <= y0 {
		return 0
	}
	if x < 0 || x >= p.w {
		return 1
	}
	n := 0
	for y := max(y0, 0); y < min(y1, p.h); y++ {
		if dist(p.at(x, y), col) > same {
			n++
		}
	}
	return float64(n) / float64(y1-y0)
}

// judge decides whether a thumb-like group is a scrollbar, and how sure.
func judge(p *picture, g group, cols [][]run, opt Options) (Bar, bool) {
	th := Rect{g.x0, g.run.y0, g.x1 - g.x0, g.run.len()}
	if th.H < 12 || th.H < 3*th.W/2 || th.H > p.h*9/10 {
		return Bar{}, false
	}
	// Both sides of the thumb are something else than the thumb.
	if p.bounded(g.x0-1, th.Y+2, th.Y+th.H-2, g.run.col) < 0.8 || p.bounded(g.x1, th.Y+2, th.Y+th.H-2, g.run.col) < 0.8 {
		return Bar{}, false
	}
	xm := (g.x0 + g.x1) / 2

	// The track: runs in the middle column that touch the thumb's ends, of one
	// colour that is not the thumb's.
	var above, below *run
	for i := range cols[xm] {
		r := cols[xm][i]
		if abs(r.y1-g.run.y0) <= 3 && dist(r.col, g.run.col) > apart {
			above = &cols[xm][i]
		}
		if abs(r.y0-g.run.y1) <= 3 && dist(r.col, g.run.col) > apart {
			below = &cols[xm][i]
		}
	}
	if above != nil && below != nil && dist(above.col, below.col) > same {
		// Two different neighbours: the longer is the track, if any.
		if above.len() >= below.len() {
			below = nil
		} else {
			above = nil
		}
	}
	if above != nil || below != nil {
		if b, ok := withTrack(p, g, th, above, below, opt); ok {
			return b, true
		}
	}
	return thumbOnly(p, g, th, opt)
}

func withTrack(p *picture, g group, th Rect, above, below *run, opt Options) (Bar, bool) {
	ty0, ty1 := th.Y, th.Y+th.H
	var tcol [3]int
	longest, row := 0, 0
	if above != nil {
		ty0 = above.y0
		tcol, longest, row = above.col, above.len(), above.y0+above.len()/2
	}
	if below != nil {
		ty1 = below.y1
		if below.len() > longest {
			tcol, row = below.col, below.y0+below.len()/2
		}
	}
	// The track's sides: where its colour ends, at the middle of its longest
	// piece.
	tx0, tx1 := g.x0, g.x1
	for tx0 > 0 && dist(p.at(tx0-1, row), tcol) <= same && g.x0-tx0 <= opt.MaxThickness {
		tx0--
	}
	for tx1 < p.w && dist(p.at(tx1, row), tcol) <= same && tx1-g.x1 <= opt.MaxThickness {
		tx1++
	}
	tw := tx1 - tx0
	if tw > opt.MaxThickness || tw < th.W {
		// The track is the colour of what is around it: the same as a bar that
		// shows only its thumb.
		return Bar{}, false
	}
	if ty1-ty0 < th.H+8 || ty1-ty0 < 3*tw/2 {
		return Bar{}, false
	}
	tr := Rect{tx0, ty0, tw, ty1 - ty0}
	// Only the track's and the thumb's colours are in it, and something else is
	// beside it.
	if p.share(tr, tcol, g.run.col) < 0.9 || p.bounded(tx0-1, ty0, ty1, tcol) < 0.8 || p.bounded(tx1, ty0, ty1, tcol) < 0.8 {
		return Bar{}, false
	}
	b := Bar{Direction: Vertical, Track: tr, TrackKnown: true, Thumb: th, Method: "track"}
	b.Visible = float64(th.H) / float64(tr.H)
	if tr.H > th.H {
		b.Position = float64(th.Y-ty0) / float64(tr.H-th.H)
	}
	b.Position = min(max(b.Position, 0), 1)
	b.Arrows = arrows(p, tr, tcol)
	c := 0.5
	b.Notes = append(b.Notes, "a thumb and a track of different colours")
	margin := tw - th.W
	if margin >= 2 {
		c += 0.15
		b.Notes = append(b.Notes, "the thumb sits inside the track with a margin")
	}
	if tr.H >= 4*tw {
		c += 0.1
	}
	if g.rounded {
		c += 0.05
	}
	// A bar that starts flush at the start of its track, with no margin, is
	// what a progress bar looks like too, unless it has arrow buttons.
	if margin < 2 && b.Arrows == 0 && (th.Y == ty0 || th.Y+th.H == ty1) {
		c -= 0.2
		b.Notes = append(b.Notes, "the thumb fills the track's width and starts at its end, as a progress bar does")
	}
	// A track thinner than any scrollbar is a slider's or a progress bar's.
	if tw < 6 {
		c -= 0.3
		b.Notes = append(b.Notes, "the track is very thin, as a slider's or a progress bar's is")
	}
	// A short, square thumb is a slider's.
	if th.H < 2*th.W {
		c -= 0.25
		b.Notes = append(b.Notes, "the thumb is nearly square, as a slider's is")
	}
	if b.Arrows > 0 {
		c += 0.1
		b.Notes = append(b.Notes, fmt.Sprintf("%d arrow button(s) at the ends", b.Arrows))
	}
	b.Confidence = min(max(c, 0), 0.95)
	return b, true
}

// arrows counts the ends of the track that have a button-sized block past
// them, of a colour that is neither the track's nor the one beside
// the track.
func arrows(p *picture, tr Rect, tcol [3]int) int {
	xm := tr.X + tr.W/2
	out := tr.X - 2
	if out < 0 {
		out = tr.X + tr.W + 1
	}
	if out >= p.w {
		return 0
	}
	n := 0
	for _, end := range []int{-1, 1} {
		y := tr.Y - 1
		if end > 0 {
			y = tr.Y + tr.H
		}
		diff := 0
		for k := 0; k < tr.W; k++ {
			yy := y + end*k
			if yy < 0 || yy >= p.h {
				break
			}
			c := p.at(xm, yy)
			if dist(c, tcol) > same && dist(c, p.at(out, yy)) > 4 {
				diff++
			}
		}
		if diff >= tr.W*2/3 {
			n++
		}
	}
	return n
}

func thumbOnly(p *picture, g group, th Rect, opt Options) (Bar, bool) {
	// A bare thumb has to be long against its width.
	if th.H < 3*th.W || th.H < 24 {
		return Bar{}, false
	}
	b := Bar{Direction: Vertical, Thumb: th, Method: "thumb", Position: -1, Visible: -1}
	// The track is not seen, and its length is not known.
	b.Track = th
	c := 0.2
	b.Notes = append(b.Notes, "only a thumb: no track of another colour, as with an overlay scrollbar")
	nearEdge := th.X+th.W >= p.w-24 || th.X <= 24
	if nearEdge {
		c += 0.15
		b.Notes = append(b.Notes, "next to the picture's edge")
	}
	if g.rounded {
		c += 0.2
		b.Notes = append(b.Notes, "rounded ends")
	}
	if th.H >= 8*th.W {
		c += 0.05
	}
	// A thin line that is neither rounded nor a long one at an edge is anything:
	// a text cursor, a divider, the edge of a frame.
	if th.W < 5 && !g.rounded && !(nearEdge && th.H >= 10*th.W) {
		return Bar{}, false
	}
	b.Confidence = min(c, 0.55)
	return b, true
}

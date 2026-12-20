// Package scrollbars finds scrollbars in a picture. It is a pure function
// from an image to a list of candidates, each with a confidence: it knows
// nothing about the toolkit that drew the picture, and it can be wrong, which
// is why it says how sure it is. A caller that has better information (the
// application's accessibility data) should use that and check it against this.
//
// What it looks for is what every scrollbar has in common: a long, narrow
// strip (the track) along the edge of the area it scrolls, with a thumb in it
// that differs from the track and whose length against the track's is the
// share of the content that is visible and whose offset is where in it the
// view is. Arrow buttons at the ends are recognised and left out of the
// track. Scrollbars that have no drawn track (overlay scrollbars, which are a
// thumb that floats over the content) are found from the thumb alone, and
// say so, with less confidence.
//
// Things that look like a scrollbar and are not (a slider, a progress bar, a
// separator, a text cursor, a selected row) are the reason that confidence is
// not always 1; the tests have pictures of them.
package scrollbars

import (
	"image"
	"sort"
)

// Direction is the way a scrollbar scrolls.
type Direction string

// The directions.
const (
	Vertical   Direction = "vertical"
	Horizontal Direction = "horizontal"
)

// Rect is a rectangle of the picture, in its pixels.
type Rect struct {
	X, Y, W, H int
}

// Empty says whether the rectangle has no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Bar is one scrollbar candidate.
type Bar struct {
	Direction Direction
	// Track is the strip the thumb moves in, without the arrow buttons at its
	// ends. When the picture shows no track (an overlay scrollbar), it is an
	// estimate: TrackKnown says which.
	Track      Rect
	TrackKnown bool
	// Thumb is the part that moves; empty when none could be told apart from
	// the track.
	Thumb Rect
	// Position is where the thumb is in the track: 0 at the start (top or
	// left), 1 at the end. Visible is the thumb's share of the track, which is
	// the share of the content that is shown. Both are -1 when unknown.
	Position, Visible float64
	// Method is "track" when a track and a thumb of different colours were
	// found, "thumb" when only a thumb was (an overlay scrollbar, or one drawn
	// in the colour of its surroundings).
	Method string
	// Arrows is the number of arrow buttons found at the ends of the track.
	Arrows int
	// Confidence is 0 to 1: how likely this is a scrollbar. Below 0.5 it is
	// more likely not.
	Confidence float64
	// Notes say what the guess rests on and what is missing.
	Notes []string
}

// Options tune the search. The zero value is what the tools use.
type Options struct {
	// MinConfidence drops candidates below it (default 0.4).
	MinConfidence float64
	// MaxThickness is the thickest strip taken for a bar (default 28 px).
	MaxThickness int
}

func (o *Options) defaults() {
	if o.MinConfidence == 0 {
		o.MinConfidence = 0.4
	}
	if o.MaxThickness == 0 {
		o.MaxThickness = 28
	}
}

// Find returns the scrollbars in img, the most certain first.
func Find(img image.Image, opt Options) []Bar {
	opt.defaults()
	p := newPicture(img)
	out := append([]Bar(nil), scan(p, opt)...)
	// The same bar in the transposed picture is a bar of the other direction.
	for _, b := range scan(p.transpose(), opt) {
		out = append(out, b.transposed())
	}
	out = dedupe(out)
	kept := out[:0]
	for _, b := range out {
		if b.Confidence >= opt.MinConfidence {
			kept = append(kept, b)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Confidence > kept[j].Confidence })
	return kept
}

func (b Bar) transposed() Bar {
	t := func(r Rect) Rect { return Rect{r.Y, r.X, r.H, r.W} }
	b.Track, b.Thumb = t(b.Track), t(b.Thumb)
	b.Direction = Horizontal
	return b
}

func overlap(a, b Rect) int {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.W, b.X+b.W), min(a.Y+a.H, b.Y+b.H)
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	return (x1 - x0) * (y1 - y0)
}

// dedupe keeps the more certain of two candidates that cover the same place.
func dedupe(bs []Bar) []Bar {
	sort.SliceStable(bs, func(i, j int) bool { return bs[i].Confidence > bs[j].Confidence })
	var out []Bar
next:
	for _, b := range bs {
		for _, k := range out {
			a := min(b.Track.W*b.Track.H, k.Track.W*k.Track.H)
			if a > 0 && overlap(b.Track, k.Track)*2 > a {
				continue next
			}
		}
		out = append(out, b)
	}
	return out
}

package compositor

import "time"

// Video hints. A surface that damages most of itself on most of its last commits, at 10 Hz or more, is a video or a
// game: the compositor knows this from the surface the damage came from, which the cell statistics of a sink cannot see
// (a terminal that scrolls changes as often, but its damage is a grid of lines). The hint is a rectangle on the
// screen, given to the sink in Frame.Hints; the sink only uses it as one signal among others.

const (
	hintFrames    = 20                   // commits looked at
	hintBig       = 15                   // of which this many damaged at least half of the surface
	hintSpan      = 2 * time.Second      // the 20 commits must fit in this (10 Hz)
	hintExpire    = time.Second          // a hint ends when its surface has been quiet this long
	hintMinSide   = 96                   // pixels
	hintMergeGap  = 4 * time.Millisecond // damage rectangles closer than this are one commit
	hintKeepAfter = 2 * hintExpire       // a quiet surface is forgotten
	hintMaxTrack  = 64                   // surfaces followed at once
)

// surfHist is the damage history of one surface.
type surfHist struct {
	bits  uint32 // bit 0 is the latest commit: set when it damaged half of the surface or more
	times [hintFrames]time.Time
	n     int // commits seen, capped
	last  time.Time
	rect  Rect // the screen rectangle of the latest big commit
}

// noteDamage records damage r (screen coordinates) of surface s, whose area on the screen is area.
func (c *Compositor) noteDamage(s *Surface, r Rect, now time.Time) {
	w, h := s.size()
	area := w * h
	if area < hintMinSide*hintMinSide {
		return
	}
	big := r.Area()*2 >= area
	h0 := c.hints[s]
	if h0 == nil {
		if !big || len(c.hints) >= hintMaxTrack {
			return
		}
		if c.hints == nil {
			c.hints = map[*Surface]*surfHist{}
		}
		h0 = &surfHist{}
		c.hints[s] = h0
	}
	if h0.n > 0 && now.Sub(h0.last) < hintMergeGap {
		if big {
			h0.bits |= 1
			h0.rect = h0.rect.Union(r)
		}
		h0.last = now
		return
	}
	h0.bits <<= 1
	copy(h0.times[1:], h0.times[:hintFrames-1])
	h0.times[0] = now
	if h0.n < hintFrames {
		h0.n++
	}
	if big {
		h0.bits |= 1
		h0.rect = r
	}
	h0.last = now
}

// videoHints returns the screen rectangles of the surfaces that look like video now, and forgets quiet surfaces.
func (c *Compositor) videoHints(now time.Time) []Rect {
	var out []Rect
	for s, h := range c.hints {
		age := now.Sub(h.last)
		if age > hintKeepAfter || s.res.Dead() {
			delete(c.hints, s)
			continue
		}
		if age > hintExpire || h.n < hintFrames || now.Sub(h.times[hintFrames-1]) > hintSpan+hintExpire {
			continue
		}
		if h.times[0].Sub(h.times[hintFrames-1]) > hintSpan || popcount(h.bits&(1<<hintFrames-1)) < hintBig {
			continue
		}
		out = append(out, h.rect.Intersect(Rect{0, 0, c.w, c.h}))
	}
	return out
}

func popcount(x uint32) int {
	n := 0
	for ; x != 0; x &= x - 1 {
		n++
	}
	return n
}

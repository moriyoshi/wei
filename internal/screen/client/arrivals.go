package client

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Arrivals times what comes in on the display channel, to tell where a picture that arrives in
// fits and starts is held up: before the daemon, in it, or after it. A WebSocket message is the
// unit (the daemon sends what it read from the machine, a chunk at a time, one message each),
// stamped when the browser delivered it and before anything was decoded.
//
// It is off until somebody asks (SetOn): then each message costs one clock reading and a few
// array writes under a mutex; off, it costs one atomic load. Everything kept is in fixed rings.
type Arrivals struct {
	on   atomic.Bool
	base time.Time

	mu       sync.Mutex
	since    int64 // when the numbers began (Now())
	last     int64 // the previous arrival; 0 for none
	burstAt  int64 // when the burst that is going on began
	burst    int   // draw messages counted in it
	pending  int64 // when the burst that carried the pixels not painted yet began; 0 for none
	gaps     ring
	bursts   ring
	toPaint  ring
	chunks   int64
	bytes    int64
	draws    int64
	others   int64
	over     [3]int64 // gaps over 33, 50 and 100 ms
	idle     int64    // pauses of IdleGap or more: a screen that has nothing to say, not a slow one
	maxGap   int64
	maxPaint int64
}

const (
	// arrivalKeep is how many of the latest values each ring holds.
	arrivalKeep = 1024
	// burstGap: messages closer than this belong to one burst.
	burstGap = 4 * time.Millisecond
	// IdleGap: a longer pause than this is the screen being still, and is counted apart from the gaps.
	IdleGap = 2 * time.Second
)

var gapEdges = [3]time.Duration{33 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond}

type ring struct {
	v [arrivalKeep]int64
	n int
}

func (r *ring) push(x int64) { r.v[r.n%arrivalKeep] = x; r.n++ }
func (r *ring) values() []int64 {
	k := min(r.n, arrivalKeep)
	out := make([]int64, k)
	for i := range out {
		out[i] = r.v[(r.n-k+i)%arrivalKeep]
	}
	return out
}

func pct(vals []int64, p float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]int64(nil), vals...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(p*float64(len(s))+0.999999) - 1
	return s[max(0, min(len(s)-1, i))]
}

// NewArrivals returns a recorder that is off.
func NewArrivals() *Arrivals { return &Arrivals{base: time.Now()} }

// SetOn turns recording on or off. Turning it on from off starts the numbers over.
func (a *Arrivals) SetOn(on bool) {
	if on && !a.on.Load() {
		a.Reset()
	}
	a.on.Store(on)
}

// On says whether it is recording.
func (a *Arrivals) On() bool { return a.on.Load() }

// Now is the time to give Arrive for a message that has just been delivered: 0 while off.
func (a *Arrivals) Now() int64 {
	if !a.on.Load() {
		return 0
	}
	return int64(time.Since(a.base)) + 1
}

// Reset starts the numbers over.
func (a *Arrivals) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.since = int64(time.Since(a.base)) + 1
	a.last, a.burstAt, a.burst, a.pending = 0, 0, 0, 0
	a.gaps, a.bursts, a.toPaint = ring{}, ring{}, ring{}
	a.chunks, a.bytes, a.draws, a.others, a.idle, a.maxGap, a.maxPaint = 0, 0, 0, 0, 0, 0, 0
	a.over = [3]int64{}
}

// Arrive notes a message of n bytes that was delivered at at (a value of Now; 0 is ignored).
func (a *Arrivals) Arrive(at int64, n int) {
	if at == 0 || !a.on.Load() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.chunks++
	a.bytes += int64(n)
	if a.last != 0 {
		g := at - a.last
		switch {
		case g >= int64(IdleGap):
			a.idle++
		default:
			a.gaps.push(g)
			a.maxGap = max(a.maxGap, g)
			for i, e := range gapEdges {
				if g > int64(e) {
					a.over[i]++
				}
			}
		}
		if g > int64(burstGap) {
			a.endBurst()
			a.burstAt = at
		}
	} else {
		a.burstAt = at
	}
	a.last = at
}

func (a *Arrivals) endBurst() {
	if a.burst > 0 {
		a.bursts.push(int64(a.burst))
	}
	a.burst = 0
}

// Message notes one SPICE message of the display channel that the viewer has read. Draw messages
// are the ones that change the picture; the rest are acknowledgements, pings, surface and
// monitor messages.
func (a *Arrivals) Message(typ uint16) {
	if !a.on.Load() {
		return
	}
	draw := IsDrawMessage(typ)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !draw {
		a.others++
		return
	}
	a.draws++
	a.burst++
	if a.pending == 0 {
		a.pending = a.burstAt
	}
}

// Painted notes that the changes read so far were taken to be painted.
func (a *Arrivals) Painted() {
	if !a.on.Load() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == 0 {
		return
	}
	d := int64(time.Since(a.base)) + 1 - a.pending
	a.pending = 0
	if d < 0 {
		return
	}
	a.toPaint.push(d)
	a.maxPaint = max(a.maxPaint, d)
}

// IsDrawMessage says whether a display message of this type changes the picture.
func IsDrawMessage(typ uint16) bool {
	switch typ {
	case spice.MsgDisplayDrawFill, spice.MsgDisplayDrawOpaque, spice.MsgDisplayDrawCopy, spice.MsgDisplayDrawBlend,
		spice.MsgDisplayDrawBlackness, spice.MsgDisplayDrawWhiteness, spice.MsgDisplayDrawInvers,
		spice.MsgDisplayDrawRop3, spice.MsgDisplayDrawTransparent, spice.MsgDisplayDrawAlphaBlend,
		spice.MsgDisplayDrawStroke, spice.MsgDisplayDrawText, spice.MsgDisplayDrawComposite,
		spice.MsgDisplayCopyBits, spice.MsgDisplayStreamData, spice.MsgDisplayStreamDataSized:
		return true
	}
	return false
}

// Report adds the numbers to a stats map, with the prefix "arr:". Times are in microseconds, and
// every key is present while it records ("arr:on" is 1), so a reader can tell "none" from "off".
func (a *Arrivals) Report(m map[string]int64) {
	if !a.on.Load() {
		m["arr:on"] = 0
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	us := func(ns int64) int64 { return ns / 1000 }
	gaps, paints, bursts := a.gaps.values(), a.toPaint.values(), a.bursts.values()
	m["arr:on"] = 1
	m["arr:windowMs"] = (int64(time.Since(a.base)) + 1 - a.since) / 1e6
	m["arr:chunks"], m["arr:bytes"] = a.chunks, a.bytes
	m["arr:draws"], m["arr:others"] = a.draws, a.others
	m["arr:gapP50us"], m["arr:gapP95us"], m["arr:gapMaxUs"] = us(pct(gaps, 0.5)), us(pct(gaps, 0.95)), us(a.maxGap)
	m["arr:over33"], m["arr:over50"], m["arr:over100"] = a.over[0], a.over[1], a.over[2]
	m["arr:idle"] = a.idle
	m["arr:burstP50"], m["arr:burstP95"] = pct(bursts, 0.5), pct(bursts, 0.95)
	m["arr:toPaintP50us"], m["arr:toPaintP95us"], m["arr:toPaintMaxUs"] = us(pct(paints, 0.5)), us(pct(paints, 0.95)), us(a.maxPaint)
	m["arr:toPaintN"] = int64(len(paints))
}

package screensession

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
)

// relayStats times the display channel's relay for the Performance panel: when each chunk came from
// the machine, how long the daemon waited for it, and how long writing it to the browser took.
// It records only while somebody asks (ask), from the first request, and stops 10 seconds after the
// last one. Off, the relay pays one atomic load a chunk. On, two clock readings and a few array
// writes under a mutex; the rings are fixed, nothing is logged.
type relayStats struct {
	on atomic.Bool

	hold    time.Duration // how long it stays on after a request (relayHold)
	mu      sync.Mutex
	timer   *time.Timer
	since   time.Time
	wait    ring
	relay   ring
	chunks  int64
	in      int64
	out     int64
	over    [3]int64
	idle    int64
	slow    int64
	maxWait time.Duration
	maxRel  time.Duration
	maxPend int
}

const (
	relayKeep    = 1024
	relayHold    = 10 * time.Second
	relayIdleGap = 2 * time.Second
	slowWrite    = 20 * time.Millisecond
)

var relayEdges = [3]time.Duration{33 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond}

type ring struct {
	v [relayKeep]int64
	n int
}

func (r *ring) push(x int64) { r.v[r.n%relayKeep] = x; r.n++ }

func (r *ring) pct(p float64) float64 {
	k := min(r.n, relayKeep)
	if k == 0 {
		return 0
	}
	s := make([]int64, k)
	for i := range s {
		s[i] = r.v[(r.n-k+i)%relayKeep]
	}
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(p*float64(k)+0.999999) - 1
	return ms(time.Duration(s[max(0, min(k-1, i))]))
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// ask turns recording on (starting the numbers over if it was off, or when reset) and keeps it on
// for relayHold more, and returns what has been recorded.
func (r *relayStats) ask(reset bool) api.ScreenRelayStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.on.Load() || reset {
		r.resetLocked()
	}
	r.on.Store(true)
	hold := r.hold
	if hold <= 0 {
		hold = relayHold
	}
	if r.timer == nil {
		r.timer = time.AfterFunc(hold, r.stop)
	} else {
		r.timer.Reset(hold)
	}
	win := time.Since(r.since).Seconds()
	st := api.ScreenRelayStats{
		Collecting: true, WindowSeconds: win,
		Chunks: r.chunks, BytesIn: r.in, BytesOut: r.out,
		WaitP50: r.wait.pct(0.5), WaitP95: r.wait.pct(0.95), WaitMax: ms(r.maxWait),
		WaitOver33: r.over[0], WaitOver50: r.over[1], WaitOver100: r.over[2], Idle: r.idle,
		RelayP50: r.relay.pct(0.5), RelayP95: r.relay.pct(0.95), RelayMax: ms(r.maxRel),
		SlowWrites: r.slow, MaxChunk: r.maxPend,
	}
	if win > 0 {
		st.BytesInPerSec, st.BytesOutPerSec = float64(r.in)/win, float64(r.out)/win
	}
	return st
}

func (r *relayStats) stop() { r.on.Store(false) }

func (r *relayStats) resetLocked() {
	r.since = time.Now()
	r.wait, r.relay = ring{}, ring{}
	r.chunks, r.in, r.out, r.idle, r.slow, r.maxPend = 0, 0, 0, 0, 0, 0
	r.maxWait, r.maxRel = 0, 0
	r.over = [3]int64{}
}

// chunk notes one chunk of n bytes: waited is how long the read for it took, wrote how long its
// write took, and sent says it was written. first is the channel's first chunk, whose wait is the
// link, not the screen.
func (r *relayStats) chunk(waited, wrote time.Duration, n int, sent, first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chunks++
	r.in += int64(n)
	if sent {
		r.out += int64(n)
	}
	r.maxPend = max(r.maxPend, n)
	switch {
	case first:
	case waited >= relayIdleGap:
		r.idle++
	default:
		r.wait.push(int64(waited))
		r.maxWait = max(r.maxWait, waited)
		for i, e := range relayEdges {
			if waited > e {
				r.over[i]++
			}
		}
	}
	r.relay.push(int64(wrote))
	r.maxRel = max(r.maxRel, wrote)
	if wrote >= slowWrite {
		r.slow++
	}
}

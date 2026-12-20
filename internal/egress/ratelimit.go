package egress

import (
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// The byte rate of a machine (limits.bytes_per_second, docs/egress.md): a token bucket for each direction, shared by every
// connection of the machine, in the relay's writers. It is the host that is slow, never the guest agent or the control session:
// a connection that is over its rate stops reading the other side, which is the ordinary back pressure of a stream, so the
// outer session's other streams (the terminal) are not held up.

// bucket is a token bucket. Its rate can change while it is in use (0 is no limit).
type bucket struct {
	rate atomic.Int64 // bytes a second; 0: unlimited

	mu     sync.Mutex
	tokens float64
	last   time.Time
	// now is the clock (tests replace it).
	now func() time.Time
}

// burstOf is how much a bucket holds when it is full: a quarter of a second at the rate, and at least one packet.
func burstOf(rate float64) float64 {
	return max(rate/4, 1500)
}

func (b *bucket) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// setRate changes the rate (0 lifts the limit). The bucket starts full at the new rate, so that a machine that was just limited
// is not held back for a time it did not use.
func (b *bucket) setRate(bps int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if old := b.rate.Swap(bps); old != bps {
		b.tokens = burstOf(float64(bps))
		b.last = b.clock()
	}
}

// reserve takes n bytes from the bucket and says how long the caller has to wait before it sends them: nothing while the
// bucket has them, and otherwise the time the shortfall takes to come in. A caller that sends more than the bucket holds is not
// refused; the later callers wait for what it overdrew.
func (b *bucket) reserve(n int) time.Duration {
	rate := float64(b.rate.Load())
	if rate <= 0 || n <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	if b.last.IsZero() {
		b.tokens, b.last = burstOf(rate), now
	}
	b.tokens = min(b.tokens+now.Sub(b.last).Seconds()*rate, burstOf(rate))
	b.last = now
	b.tokens -= float64(n)
	if b.tokens >= 0 {
		return 0
	}
	return time.Duration(-b.tokens / rate * float64(time.Second))
}

// pieceOf is the most that is sent in one write at a rate: a tenth of a second's worth, so that the pauses are short and the
// rate is even, and not more than a buffer of the copy loops.
func pieceOf(rate int64) int {
	return int(min(max(rate/10, 512), 32<<10))
}

// shaped is a writer that keeps to a bucket. With no rate it passes the bytes on as they are. The sleeps are those of one piece
// at the rate, so a closed connection is noticed (by the write that follows) within a tenth of a second at the machine's rate
// unless other connections of the machine have overdrawn the bucket.
type shaped struct {
	w io.Writer
	b *bucket
	n *atomic.Uint64
}

func (s *shaped) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		rate := s.b.rate.Load()
		piece := p
		if rate > 0 {
			if k := pieceOf(rate); len(piece) > k {
				piece = piece[:k]
			}
			if d := s.b.reserve(len(piece)); d > 0 {
				time.Sleep(d)
			}
		}
		n, err := s.w.Write(piece)
		total += n
		if s.n != nil {
			s.n.Add(uint64(n))
		}
		if err != nil {
			return total, err
		}
		p = p[len(piece):]
	}
	return total, nil
}

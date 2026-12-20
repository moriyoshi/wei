package egress

import (
	"bytes"
	"testing"
	"time"
)

func TestBucketHoldsAQuarterSecondAndThenMakesTheCallerWait(t *testing.T) {
	c := newClock()
	b := &bucket{now: c.now}
	if d := b.reserve(1 << 20); d != 0 {
		t.Fatalf("no rate set, so no wait: %v", d)
	}
	b.setRate(100_000) // burst: 25 000 bytes
	if d := b.reserve(25_000); d != 0 {
		t.Fatalf("a full bucket gives its burst at once: %v", d)
	}
	// 10 000 bytes more at 100 000 a second: a tenth of a second.
	if d := b.reserve(10_000); d < 99*time.Millisecond || d > 101*time.Millisecond {
		t.Fatalf("10 000 bytes over an empty bucket wait %v, want 100ms", d)
	}
	// The wait of the first caller is paid for; the next one waits for both.
	if d := b.reserve(10_000); d < 199*time.Millisecond || d > 201*time.Millisecond {
		t.Fatalf("the next caller waits for what was overdrawn too: %v", d)
	}
	c.add(time.Second) // pays 100 000: back to full, and no more than full
	if d := b.reserve(25_000); d != 0 {
		t.Fatalf("after a second the bucket is full again: %v", d)
	}
	if d := b.reserve(1); d == 0 {
		t.Fatal("a bucket never holds more than its burst")
	}
}

func TestBucketRateChangesAtOnceAndZeroLiftsTheLimit(t *testing.T) {
	c := newClock()
	b := &bucket{now: c.now}
	b.setRate(1000)
	b.reserve(100_000) // far over
	b.setRate(0)
	if d := b.reserve(100_000); d != 0 {
		t.Fatalf("a lifted limit waits for nothing: %v", d)
	}
	b.setRate(1000)
	if d := b.reserve(1500); d != 0 {
		t.Fatalf("a new rate starts with a full bucket, not with the old debt: %v", d)
	}
}

func TestLowestRateIsTheDaemonsOrTheSpecsWhicheverIsLower(t *testing.T) {
	for _, c := range []struct{ daemon, spec, want int64 }{
		{0, 0, 0}, {1000, 0, 1000}, {0, 500, 500}, {1000, 500, 500}, {500, 1000, 500}, {-1, 7, 7},
	} {
		if got := lowestRate(c.daemon, c.spec); got != c.want {
			t.Errorf("lowestRate(%d, %d) = %d, want %d", c.daemon, c.spec, got, c.want)
		}
	}
}

func TestShapedWriterKeepsEveryByteInOrderAndCountsThem(t *testing.T) {
	b := &bucket{}
	b.setRate(1 << 30) // so fast that the test does not wait; the pieces are what is checked
	var out bytes.Buffer
	var n counters
	w := &shaped{w: &out, b: b, n: &n.out}
	want := make([]byte, 100_000)
	for i := range want {
		want[i] = byte(i * 7)
	}
	if got, err := w.Write(want); err != nil || got != len(want) {
		t.Fatalf("%d %v", got, err)
	}
	if !bytes.Equal(out.Bytes(), want) || n.out.Load() != uint64(len(want)) {
		t.Fatalf("the bytes differ, or were counted as %d", n.out.Load())
	}
}

func TestPiecesAreShortAtALowRateAndBoundedAtAHighOne(t *testing.T) {
	for _, c := range []struct {
		rate int64
		want int
	}{{1024, 512}, {100_000, 10_000}, {1 << 30, 32 << 10}} {
		if got := pieceOf(c.rate); got != c.want {
			t.Errorf("pieceOf(%d) = %d, want %d", c.rate, got, c.want)
		}
	}
}

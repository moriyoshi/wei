package spiceserver

import "testing"

func TestPlaybackQueueDropsTheOldestPastItsBound(t *testing.T) {
	p := &playbackChan{sig: make(chan struct{}, 1), maxQ: 48000 * 2 * 2 * audioQueueMs / 1000}
	chunk := make([]byte, 3840)
	for i := 0; i < 5000; i++ { // 100 s of sound with nobody reading
		p.deliver(chunk)
	}
	if p.queued > p.maxQ+len(chunk) {
		t.Fatalf("queued %d bytes, bound %d", p.queued, p.maxQ)
	}
	if p.Dropped.Load() == 0 {
		t.Fatal("nothing was dropped")
	}
	if got := int(p.Dropped.Load()) + p.queued; got != 5000*len(chunk) {
		t.Fatalf("bytes do not add up: %d", got)
	}
}

func TestPlaybackChunkIsCapped(t *testing.T) {
	p := &playbackChan{sig: make(chan struct{}, 1), maxQ: 1 << 30}
	p.deliver(make([]byte, 10<<20))
	if p.queued != audioChunkBytes {
		t.Fatalf("queued %d", p.queued)
	}
}

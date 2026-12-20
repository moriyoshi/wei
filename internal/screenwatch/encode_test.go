package screenwatch

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

func TestTheEncodingIsSharedByContentAndOnlyByContent(t *testing.T) {
	c := newEncCache()
	a := bytes.Repeat([]byte{1, 2, 3, 0}, 5000)
	b := append([]byte(nil), a...)
	b[7777] ^= 0xff // one pixel differs
	var wg sync.WaitGroup
	got := make([][]byte, 8)
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = c.encode(append([]byte(nil), a...), spice.BitmapFmt32Bit) }()
	}
	wg.Wait()
	for i := range got {
		if &got[i][0] != &got[0][0] {
			t.Fatalf("watcher %d encoded for itself", i)
		}
	}
	if !bytes.Equal(got[0], spice.EncodeLZ4Image(a, spice.BitmapFmt32Bit)) {
		t.Fatal("the shared encoding is not the encoding")
	}
	other := c.encode(b, spice.BitmapFmt32Bit)
	if bytes.Equal(other, got[0]) {
		t.Fatal("a changed picture got the old encoding")
	}
	if !bytes.Equal(other, spice.EncodeLZ4Image(b, spice.BitmapFmt32Bit)) {
		t.Fatal("the encoding of the changed picture is wrong")
	}
	// Bounded: the oldest go first, and a reset drops everything.
	c.max = len(got[0]) + 1
	c.encode(b, spice.BitmapFmt32Bit)
	c.mu.Lock()
	n := len(c.m)
	c.mu.Unlock()
	if n > 2 {
		t.Fatalf("%d kept", n)
	}
	c.reset()
	if len(c.m) != 0 || c.size != 0 {
		t.Fatal("not reset")
	}
}

func TestSeveralWatchersAllSeeTheSamePicture(t *testing.T) {
	g := newSpyGuest(300, 200)
	ai := connectAI(t, g, Options{})
	var ws []*watcher
	for i := 0; i < 4; i++ {
		ws = append(ws, connectWatcher(t, ai.hub))
	}
	g.draw(rect(10, 10, 250, 150), 0x00a0b0c0)
	for i, w := range ws {
		waitFor(t, 5*time.Second, "watcher's picture", func() bool { return pixel(w.Client, 100, 100) == 0xa0b0c0 && pixel(w.Client, 5, 5) != 0xa0b0c0 })
		_ = i
	}
}

package screenwatch

import (
	"hash/maphash"
	"sync"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// encCache shares the LZ4 encoding of a picture between the watchers of one
// screen. Watchers that keep up are offered the same rectangles from the same
// picture, and each would compress the same pixels. The key is the content
// itself (a keyed 64-bit hash and the length, with a seed that a guest does not
// know), so a picture that changed in between is never taken for the old one;
// the first to ask encodes, the others wait for it. Only the last few results
// are kept, and nothing once the last watcher has gone.
type encCache struct {
	seed maphash.Seed
	max  int // bytes kept, at most

	mu    sync.Mutex
	m     map[encKey]*encEntry
	order []encKey // oldest first, finished entries only
	size  int
}

type encKey struct {
	h      uint64
	n      int
	format uint8
}

type encEntry struct {
	done chan struct{}
	data []byte
}

func newEncCache() *encCache {
	return &encCache{seed: maphash.MakeSeed(), max: 32 << 20, m: map[encKey]*encEntry{}}
}

// encode is spiceserver.Options.Encoder.
func (c *encCache) encode(pix []byte, format uint8) []byte {
	if len(pix) < 4096 { // not worth the lookup
		return spice.EncodeLZ4Image(pix, format)
	}
	k := encKey{h: maphash.Bytes(c.seed, pix), n: len(pix), format: format}
	c.mu.Lock()
	if e, ok := c.m[k]; ok {
		c.mu.Unlock()
		<-e.done
		return e.data
	}
	e := &encEntry{done: make(chan struct{})}
	c.m[k] = e
	c.mu.Unlock()

	e.data = spice.EncodeLZ4Image(pix, format)
	close(e.done)

	c.mu.Lock()
	if c.m[k] == e { // not reset meanwhile
		c.order = append(c.order, k)
		c.size += len(e.data)
		for c.size > c.max && len(c.order) > 0 {
			old := c.order[0]
			c.order = c.order[1:]
			if oe := c.m[old]; oe != nil {
				c.size -= len(oe.data)
				delete(c.m, old)
			}
		}
	}
	c.mu.Unlock()
	return e.data
}

// reset drops what is kept.
func (c *encCache) reset() {
	c.mu.Lock()
	c.m = map[encKey]*encEntry{}
	c.order, c.size = nil, 0
	c.mu.Unlock()
}

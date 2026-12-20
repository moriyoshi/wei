package compositor

import (
	"sync"
	"testing"
)

// Compositors of one process share the built-in cursors; asking for them from
// several goroutines must be safe and give one image per shape.
func TestBuiltinCursorConcurrent(t *testing.T) {
	const shapes = 40
	first := make([]*Cursor, shapes)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for s := uint32(0); s < shapes; s++ {
				c := builtinCursor(s)
				if c == nil || c.W == 0 || c.H == 0 {
					t.Errorf("shape %d: no cursor", s)
					continue
				}
				mu.Lock()
				if first[s] == nil {
					first[s] = c
				} else if first[s] != c {
					t.Errorf("shape %d: two different images", s)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

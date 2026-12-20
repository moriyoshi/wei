package introspect

import (
	"sync"

	"github.com/moriyoshi/wei/api"
)

// ring keeps the last n audit entries.
type ring struct {
	mu   sync.Mutex
	n    int
	buf  []api.IntrospectionLogEntry
	next int
	full bool
}

func newRing(n int) *ring {
	if n <= 0 {
		n = 2000
	}
	return &ring{n: n, buf: make([]api.IntrospectionLogEntry, 0, min(n, 256))}
}

func (r *ring) add(e api.IntrospectionLogEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) < r.n {
		r.buf = append(r.buf, e)
		return
	}
	r.buf[r.next] = e
	r.next = (r.next + 1) % r.n
	r.full = true
}

// entries returns the entries that match, oldest first, the last limit of them (limit <= 0: all).
func (r *ring) entries(match func(api.IntrospectionLogEntry) bool, limit int) []api.IntrospectionLogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []api.IntrospectionLogEntry
	if r.full {
		all = append(all, r.buf[r.next:]...)
		all = append(all, r.buf[:r.next]...)
	} else {
		all = append(all, r.buf...)
	}
	out := make([]api.IntrospectionLogEntry, 0, len(all))
	for _, e := range all {
		if match == nil || match(e) {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

package isolatetest

import (
	"context"
	"net/netip"
	"sync"

	"github.com/moriyoshi/wei/internal/isolate"
)

// Conntrack is the kernel's table of tracked connections (isolate.Conntrack) kept in memory: connections that tests add, which Cut deletes
// as the kernel's would be, and a record of what it was asked.
type Conntrack struct {
	mu    sync.Mutex
	flows []isolate.Flow
	cuts  []netip.Prefix
	// Err makes the next Cut fail with it (the kernel refused); Unavailable is what Available answers.
	Err         error
	Unavailable error
}

var _ isolate.Conntrack = (*Conntrack)(nil)

// Track adds a tracked connection.
func (c *Conntrack) Track(f ...isolate.Flow) {
	c.mu.Lock()
	c.flows = append(c.flows, f...)
	c.mu.Unlock()
}

// Flows lists the connections that are tracked now.
func (c *Conntrack) Flows() []isolate.Flow {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]isolate.Flow(nil), c.flows...)
}

// Cuts is how many times Cut was called, and for which prefixes.
func (c *Conntrack) Cuts() []netip.Prefix {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]netip.Prefix(nil), c.cuts...)
}

// Cut implements isolate.Conntrack.
func (c *Conntrack) Cut(ctx context.Context, prefix netip.Prefix, keep func(isolate.Flow) bool) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cuts = append(c.cuts, prefix)
	if c.Err != nil {
		err := c.Err
		c.Err = nil
		return 0, err
	}
	var kept []isolate.Flow
	n := 0
	for _, f := range c.flows {
		if !prefix.Contains(f.Src) || !prefix.Contains(f.Dst) || keep(f) {
			kept = append(kept, f)
			continue
		}
		n++
	}
	c.flows = kept
	return n, nil
}

// Available implements isolate.Conntrack.
func (c *Conntrack) Available() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Unavailable != nil {
		return c.Unavailable
	}
	return nil
}

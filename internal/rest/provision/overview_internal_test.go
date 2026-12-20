package provision

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The API promises that the first event of /events is the snapshot. A feature that signals a change between the moment the
// stream subscribes to it and the moment the snapshot is read (the egress reconciliation does, every moment) must not put its
// overview first; it comes after the snapshot. It failed in a full run: the second event was `egress`, not `snapshot`.
func TestAnOverviewEventNeverComesBeforeTheSnapshot(t *testing.T) {
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		snapshotAt := time.After(5 * time.Millisecond)
		sent := false
		next := func(c context.Context) (int64, string, []byte, error) {
			if !sent {
				select {
				case <-snapshotAt: // the engine takes a moment to read its state
				case <-c.Done():
					return 0, "", nil, c.Err()
				}
				sent = true
				return 0, string(api.StateKindSnapshot), []byte(`{}`), nil
			}
			<-c.Done()
			return 0, "", nil, c.Err()
		}
		changes := make(chan struct{}, 1)
		changes <- struct{}{} // already signalled when the stream subscribes
		subscribe := func() (<-chan struct{}, func()) { return changes, func() {} }
		build := func(context.Context) api.StateEvent { return api.StateEvent{Kind: api.StateKindEgress} }

		h := &Handler{}
		w := h.withOverviewEvents(ctx, next, subscribe, api.StateKindEgress, build)
		var kinds []string
		for range 2 {
			nctx, ncancel := context.WithTimeout(ctx, 2*time.Second)
			_, ev, _, err := w(nctx)
			ncancel()
			if err != nil {
				t.Fatalf("after %v: %v", kinds, err)
			}
			kinds = append(kinds, ev)
		}
		cancel()
		if kinds[0] != "snapshot" || kinds[1] != "egress" {
			t.Fatalf("the events were %v, want the snapshot first and the overview after it", kinds)
		}
	}
}

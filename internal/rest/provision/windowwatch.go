package provision

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"sync"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// windowHub shares one watch of a machine's window list between every viewer
// that waits for it. A browser tab that waits for a change would otherwise hold
// one call to the guest agent (one exec session) for as long as it is open;
// with the hub there is one per machine, and none while nobody waits.
type windowHub struct {
	// fetch is one call to the guest's watch (Engine.WatchDesktopWindows).
	fetch func(ctx context.Context, env, machine string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error)
	// poll is how often a guest that can't hold the call is asked.
	poll time.Duration
	// grace is how long a watch outlives its last viewer: a tab asks again
	// a moment after each answer, and should find the watch still there.
	grace time.Duration

	mu      sync.Mutex
	watches map[string]*machineWatch
}

func newWindowHub(fetch func(ctx context.Context, env, machine string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error)) *windowHub {
	return &windowHub{fetch: fetch, poll: time.Second, grace: 2 * time.Second, watches: map[string]*machineWatch{}}
}

type machineWatch struct {
	hub     *windowHub
	key     string
	cancel  context.CancelFunc
	waiters int // guarded by hub.mu
	mu      sync.Mutex
	cur     *agentapi.DesktopWindows
	err     error
	changed chan struct{} // closed and replaced whenever cur or err changes
}

// upstreamWait is how long one call to the guest is held.
const upstreamWait = 10 * time.Second

// wait returns the window list once its revision is no longer after, or the
// unchanged list when wait is over, or the guest's error.
func (h *windowHub) wait(ctx context.Context, env, machine string, after uint64, wait time.Duration) (*agentapi.DesktopWindows, error) {
	key := env + "/" + machine
	h.mu.Lock()
	w := h.watches[key]
	if w == nil {
		wctx, cancel := context.WithCancel(context.Background())
		w = &machineWatch{hub: h, key: key, cancel: cancel, changed: make(chan struct{})}
		h.watches[key] = w
		go w.run(wctx, env, machine)
	}
	w.waiters++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		w.waiters--
		if w.waiters == 0 {
			// Nobody looks: the watch ends after a moment (and a later viewer
			// starts a new one).
			time.AfterFunc(h.grace, func() {
				h.mu.Lock()
				defer h.mu.Unlock()
				if w.waiters == 0 {
					w.cancel()
					if h.watches[key] == w {
						delete(h.watches, key)
					}
				}
			})
		}
		h.mu.Unlock()
	}()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		w.mu.Lock()
		cur, err, ch := w.cur, w.err, w.changed
		w.mu.Unlock()
		switch {
		case err != nil:
			return nil, err
		case cur != nil && cur.Revision != after:
			return cur, nil
		}
		select {
		case <-ch:
		case <-timer.C:
			if cur == nil { // the guest has not answered yet: ask once, directly
				return h.fetch(ctx, env, machine, agentapi.WindowsWatch{})
			}
			return cur, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (w *machineWatch) publish(cur *agentapi.DesktopWindows, err error) {
	w.mu.Lock()
	w.cur, w.err = cur, err
	close(w.changed)
	w.changed = make(chan struct{})
	w.mu.Unlock()
}

// run keeps the latest list for the waiters until the last one leaves.
func (w *machineWatch) run(ctx context.Context, env, machine string) {
	var after uint64
	for ctx.Err() == nil {
		watch := agentapi.WindowsWatch{After: after}
		if after != 0 { // the first call has no revision to wait for: it asks for the list
			watch.WaitMS = int(upstreamWait / time.Millisecond)
		}
		res, err := w.hub.fetch(ctx, env, machine, watch)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// The watch ends with the error; the next viewer starts another.
			w.hub.mu.Lock()
			if w.hub.watches[w.key] == w {
				delete(w.hub.watches, w.key)
			}
			w.hub.mu.Unlock()
			w.publish(nil, err)
			return
		}
		out := *res
		if res.Revision == 0 {
			// A guest that can't hold the call answers at once: look again
			// after a pause. The lists are numbered by their content, so that
			// the same list has the same number in every watch.
			b, _ := json.Marshal(res.Windows)
			h := fnv.New64a()
			h.Write(b)
			out.Revision = h.Sum64() | 1
			w.mu.Lock()
			unchanged := w.cur != nil && w.cur.Revision == out.Revision
			w.mu.Unlock()
			if !unchanged {
				w.publish(&out, nil)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.hub.poll):
			}
			continue
		}
		w.mu.Lock()
		unchanged := w.cur != nil && w.cur.Revision == out.Revision
		w.mu.Unlock()
		if !unchanged {
			w.publish(&out, nil)
		}
		after = out.Revision
	}
}

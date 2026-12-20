package logintake

import (
	"context"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
)

// SubBuffer is how many events a reader may be behind before it is cut off.
const SubBuffer = 512

// Hub gives the records just kept to the readers that follow a machine (the
// stream of the API). A reader that is too slow is cut off and told so: records
// are never held back for it, and it resumes from the last one it had.
type Hub struct {
	store logstore.Store
	mu    sync.Mutex
	subs  map[logstore.Key]map[*Sub]struct{}
}

// NewHub makes a hub that replays from store.
func NewHub(store logstore.Store) *Hub {
	return &Hub{store: store, subs: map[logstore.Key]map[*Sub]struct{}{}}
}

// Sub is one reader. It implements engine.LogFollow.
type Sub struct {
	h      *Hub
	key    logstore.Key
	filter logstore.Filter
	live   chan engine.LogEvent
	out    chan engine.LogEvent
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	lagged bool
}

// Events implements engine.LogFollow.
func (s *Sub) Events() <-chan engine.LogEvent { return s.out }

// Lagged implements engine.LogFollow.
func (s *Sub) Lagged() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.lagged }

// Close implements engine.LogFollow.
func (s *Sub) Close() {
	s.once.Do(func() {
		s.h.mu.Lock()
		delete(s.h.subs[s.key], s)
		if len(s.h.subs[s.key]) == 0 {
			delete(s.h.subs, s.key)
		}
		s.h.mu.Unlock()
		close(s.done)
	})
}

func (s *Sub) lag() {
	s.mu.Lock()
	s.lagged = true
	s.mu.Unlock()
	s.Close()
}

func (s *Sub) closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (h *Hub) of(k logstore.Key) []*Sub {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*Sub, 0, len(h.subs[k]))
	for s := range h.subs[k] {
		out = append(out, s)
	}
	return out
}

// HasReaders says whether anybody follows the machine (so that a status need not
// be worked out for nobody).
func (h *Hub) HasReaders(k logstore.Key) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[k]) > 0
}

// Publish gives records just kept to the readers whose filter they pass.
func (h *Hub) Publish(k logstore.Key, recs []api.LogRecord) {
	for _, s := range h.of(k) {
		for i := range recs {
			if !s.filter.Matches(recs[i]) {
				continue
			}
			r := recs[i]
			select {
			case s.live <- engine.LogEvent{Name: api.LogEventRecord, Record: &r}:
			default:
				s.lag()
			}
			if s.closed() {
				break
			}
		}
	}
}

// PublishStatus tells the readers the status changed. One that misses it gets
// the next.
func (h *Hub) PublishStatus(k logstore.Key, st api.LogStatus) {
	for _, s := range h.of(k) {
		select {
		case s.live <- engine.LogEvent{Name: api.LogEventStatus, Status: &st}:
		default:
		}
	}
}

// Follow starts a reader: first the status, then (with f.After) the records kept
// since that one, then the records as they are kept; ctx ends it.
func (h *Hub) Follow(ctx context.Context, k logstore.Key, f logstore.Filter, first api.LogStatus) engine.LogFollow {
	after := f.After
	f.After = ""
	s := &Sub{h: h, key: k, filter: f, live: make(chan engine.LogEvent, SubBuffer), out: make(chan engine.LogEvent, 64), done: make(chan struct{})}
	h.mu.Lock()
	if h.subs[k] == nil {
		h.subs[k] = map[*Sub]struct{}{}
	}
	h.subs[k][s] = struct{}{}
	h.mu.Unlock()
	go s.run(ctx, engine.LogEvent{Name: api.LogEventStatus, Status: &first}, after)
	return s
}

func (s *Sub) run(ctx context.Context, first engine.LogEvent, after string) {
	defer close(s.out)
	defer s.Close()
	send := func(ev engine.LogEvent) bool {
		select {
		case s.out <- ev:
			return true
		case <-s.done:
			return false
		case <-ctx.Done():
			return false
		}
	}
	if !send(first) {
		return
	}
	last := after
	if after != "" {
		q := logstore.Query{Filter: s.filter, Limit: api.LogMaxPageSize}
		q.After = after
		for {
			pg, err := s.h.store.Query(ctx, s.key, q)
			if err != nil {
				return
			}
			for i := range pg.Records {
				r := pg.Records[i]
				last = r.ID
				if !send(engine.LogEvent{Name: api.LogEventRecord, Record: &r}) {
					return
				}
			}
			if pg.Next == "" {
				break
			}
			q.Page = pg.Next
		}
	}
	for {
		select {
		case ev := <-s.live:
			if ev.Name == api.LogEventRecord && last != "" && ev.Record.ID <= last {
				continue // the replay had it
			}
			if !send(ev) {
				return
			}
		case <-s.done:
			return
		case <-ctx.Done():
			return
		}
	}
}

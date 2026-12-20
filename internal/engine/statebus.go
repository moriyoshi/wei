package engine

import (
	"context"
	"errors"
	"sync"

	"github.com/moriyoshi/wei/api"
)

// ErrStreamClosed is returned by Next after Close.
var ErrStreamClosed = errors.New("state stream closed")

// maxQueuedStateEvents bounds one subscriber's backlog.
const maxQueuedStateEvents = 256

// StateBus fans state events out to subscribers.
//
// State events describe whole objects, so a subscriber that falls behind
// doesn't need its backlog: when the queue overflows it is dropped and the
// subscriber receives a fresh snapshot instead. Publishers therefore never
// block and subscribers never miss a change.
//
// No gap between the snapshot and later events: Subscribe registers the
// subscriber before any snapshot exists, and the snapshot is taken under the
// bus lock, so a Publish is either ordered after it (and queued) or finished
// before it (and visible in it). That holds only if publishers change their
// state *before* calling Publish and never call Publish while holding a lock
// the snapshot function needs.
type StateBus struct {
	mu   sync.Mutex
	subs map[*busSub]struct{}
}

// NewStateBus returns an empty bus.
func NewStateBus() *StateBus { return &StateBus{subs: map[*busSub]struct{}{}} }

type busSub struct {
	bus      *StateBus
	snapshot func() api.StateEvent
	queue    []api.StateEvent
	resync   bool
	closed   bool
	wake     chan struct{}
}

// Publish queues ev for every subscriber. It never blocks.
func (b *StateBus) Publish(ev api.StateEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		if s.resync {
			continue // the pending snapshot covers it
		}
		if len(s.queue) >= maxQueuedStateEvents {
			s.queue, s.resync = nil, true
		} else {
			s.queue = append(s.queue, ev)
		}
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Subscribe returns a stream whose first event is snapshot().
func (b *StateBus) Subscribe(snapshot func() api.StateEvent) StateStream {
	s := &busSub{bus: b, snapshot: snapshot, resync: true, wake: make(chan struct{}, 1)}
	s.wake <- struct{}{}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Subscribers returns how many streams are open.
func (b *StateBus) Subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

func (s *busSub) Next(ctx context.Context) (api.StateEvent, error) {
	for {
		s.bus.mu.Lock()
		switch {
		case s.closed:
			s.bus.mu.Unlock()
			return api.StateEvent{}, ErrStreamClosed
		case s.resync:
			ev := s.snapshot()
			s.resync, s.queue = false, nil
			s.bus.mu.Unlock()
			return ev, nil
		case len(s.queue) > 0:
			ev := s.queue[0]
			s.queue = s.queue[1:]
			if len(s.queue) > 0 {
				select {
				case s.wake <- struct{}{}:
				default:
				}
			}
			s.bus.mu.Unlock()
			return ev, nil
		}
		s.bus.mu.Unlock()
		select {
		case <-s.wake:
		case <-ctx.Done():
			return api.StateEvent{}, ctx.Err()
		}
	}
}

func (s *busSub) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	s.closed = true
	delete(s.bus.subs, s)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

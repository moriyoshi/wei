package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func TestSelectMachines(t *testing.T) {
	all := []Candidate{{"web", true}, {"db", true}, {"cache", false}}
	tests := []struct {
		name  string
		names []api.Name
		up    bool
		want  []string
		bad   string
	}{
		{"all", nil, false, []string{"web", "db", "cache"}, ""},
		{"up skips autostart false", nil, true, []string{"web", "db"}, ""},
		{"named, order kept", []api.Name{"db", "web"}, false, []string{"db", "web"}, ""},
		{"named autostart false is included for up", []api.Name{"cache"}, true, []string{"cache"}, ""},
		{"duplicates collapse", []api.Name{"web", "web"}, false, []string{"web"}, ""},
		{"unknown", []api.Name{"web", "nope"}, false, nil, "/machines/1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SelectMachines(all, tt.names, tt.up)
			if tt.bad != "" {
				e, ok := AsError(err)
				if !ok || e.Kind != KindNotFound || e.Fields[0].Pointer != tt.bad {
					t.Fatalf("got %v", err)
				}
				return
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestErrorConstructors(t *testing.T) {
	for _, c := range []struct {
		err  *Error
		kind ErrorKind
	}{
		{Invalid(nil, "x"), KindInvalid}, {NotFound("x"), KindNotFound}, {Conflict("x"), KindConflict}, {Unsupported("x"), KindUnsupported},
	} {
		if c.err.Kind != c.kind || c.err.Error() != "x" {
			t.Errorf("%+v", c.err)
		}
		if e, ok := AsError(fmt.Errorf("wrapped: %w", c.err)); !ok || e != c.err {
			t.Error("AsError through wrapping")
		}
	}
	if _, ok := AsError(errors.New("plain")); ok {
		t.Error("plain error is not an *Error")
	}
}

func snap(n int) func() api.StateEvent {
	return func() api.StateEvent {
		return api.StateEvent{Kind: api.StateKindSnapshot, Operations: []api.Operation{{ID: fmt.Sprint(n)}}}
	}
}

func envEvent(name string) api.StateEvent {
	return api.StateEvent{Kind: api.StateKindEnvironment, Environment: &api.Environment{Name: api.Name(name)}}
}

func next(t *testing.T, s StateStream) api.StateEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev, err := s.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestStateBusSnapshotFirstThenEvents(t *testing.T) {
	b := NewStateBus()
	// Published before anyone subscribes: only visible through the snapshot.
	b.Publish(envEvent("early"))
	s := b.Subscribe(snap(1))
	defer s.Close()
	// Published between Subscribe and the first Next: covered by the snapshot,
	// so it isn't delivered twice.
	b.Publish(envEvent("between"))
	if ev := next(t, s); ev.Kind != api.StateKindSnapshot {
		t.Fatalf("first event %q", ev.Kind)
	}
	b.Publish(envEvent("a"))
	b.Publish(envEvent("b"))
	if ev := next(t, s); ev.Environment.Name != "a" {
		t.Fatalf("%+v", ev)
	}
	if ev := next(t, s); ev.Environment.Name != "b" {
		t.Fatalf("%+v", ev)
	}
}

// The snapshot function reads the state; the test mutates the state and then
// publishes, as a real engine must. Whatever interleaving happens, folding
// snapshot plus events must end at the final state.
func TestStateBusNoGapBetweenSnapshotAndEvents(t *testing.T) {
	for range 50 {
		b := NewStateBus()
		var mu sync.Mutex
		counter := 0
		snapshot := func() api.StateEvent {
			mu.Lock()
			defer mu.Unlock()
			return api.StateEvent{Kind: api.StateKindSnapshot, Operations: []api.Operation{{ID: fmt.Sprint(counter)}}}
		}
		const total = 200
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 1; i <= total; i++ {
				mu.Lock()
				counter = i
				mu.Unlock()
				b.Publish(api.StateEvent{Kind: api.StateKindOperation, Operation: &api.Operation{ID: fmt.Sprint(i)}})
			}
		}()
		s := b.Subscribe(snapshot)
		last := ""
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		for last != fmt.Sprint(total) {
			ev, err := s.Next(ctx)
			if err != nil {
				cancel()
				t.Fatalf("never reached the final state; last seen %q: %v", last, err)
			}
			if ev.Kind == api.StateKindSnapshot {
				last = ev.Operations[0].ID
			} else {
				last = ev.Operation.ID
			}
		}
		cancel()
		s.Close()
		<-done
	}
}

func TestStateBusSlowSubscriberGetsFreshSnapshotNotBlocking(t *testing.T) {
	b := NewStateBus()
	var mu sync.Mutex
	latest := "0"
	snapshot := func() api.StateEvent {
		mu.Lock()
		defer mu.Unlock()
		return api.StateEvent{Kind: api.StateKindSnapshot, Operations: []api.Operation{{ID: latest}}}
	}
	slow := b.Subscribe(snapshot)
	defer slow.Close()
	fast := b.Subscribe(snapshot)
	defer fast.Close()
	next(t, slow)
	next(t, fast)

	start := time.Now()
	const n = 10 * maxQueuedStateEvents
	for i := 1; i <= n; i++ {
		mu.Lock()
		latest = fmt.Sprint(i)
		mu.Unlock()
		b.Publish(api.StateEvent{Kind: api.StateKindOperation, Operation: &api.Operation{ID: fmt.Sprint(i)}})
		if i%50 == 0 {
			for { // the fast one keeps up
				if ev := next(t, fast); ev.Kind == api.StateKindOperation && ev.Operation.ID == fmt.Sprint(i) {
					break
				} else if ev.Kind == api.StateKindSnapshot && ev.Operations[0].ID >= fmt.Sprint(i) {
					break
				}
			}
		}
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("publishing was slowed by a slow subscriber")
	}
	// The slow one now gets a snapshot of the latest state.
	ev := next(t, slow)
	if ev.Kind != api.StateKindSnapshot || ev.Operations[0].ID != fmt.Sprint(n) {
		t.Fatalf("got %+v", ev)
	}
}

func TestStateBusClose(t *testing.T) {
	b := NewStateBus()
	s := b.Subscribe(snap(1))
	next(t, s)
	errc := make(chan error, 1)
	go func() { _, err := s.Next(context.Background()); errc <- err }()
	time.Sleep(10 * time.Millisecond)
	s.Close()
	if err := <-errc; !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("got %v", err)
	}
	if b.Subscribers() != 0 {
		t.Fatal("subscriber not removed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s2 := b.Subscribe(snap(2))
	defer s2.Close()
	next(t, s2)
	cancel()
	if _, err := s2.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	b.Publish(envEvent("x")) // no subscribers left that care; must not block or panic
}

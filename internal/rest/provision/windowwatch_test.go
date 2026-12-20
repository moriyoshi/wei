package provision

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// guest is a fake watch of a guest: a list that changes when set, held calls
// that end when it does, and a count of the calls that are open.
type watchGuest struct {
	mu      sync.Mutex
	rev     uint64
	titles  []string
	open    atomic.Int32
	started atomic.Int32
	noRev   bool
	err     error
	changed chan struct{}
}

func newWatchGuest() *watchGuest { return &watchGuest{rev: 1, changed: make(chan struct{})} }

func (g *watchGuest) set(titles ...string) {
	g.mu.Lock()
	g.titles = titles
	g.rev++
	close(g.changed)
	g.changed = make(chan struct{})
	g.mu.Unlock()
}

func (g *watchGuest) list() *agentapi.DesktopWindows {
	out := &agentapi.DesktopWindows{Revision: g.rev, Windows: []agentapi.DesktopWindow{}}
	if g.noRev {
		out.Revision = 0
	}
	for i, t := range g.titles {
		out.Windows = append(out.Windows, agentapi.DesktopWindow{ID: uint32(i + 1), Title: t})
	}
	return out
}

func (g *watchGuest) fetch(ctx context.Context, env, machine string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error) {
	if err := w.Validate(); err != nil { // as the guest's client does
		return nil, err
	}
	g.started.Add(1)
	g.open.Add(1)
	defer g.open.Add(-1)
	g.mu.Lock()
	if g.err != nil {
		defer g.mu.Unlock()
		return nil, g.err
	}
	if g.noRev || w.After == 0 || w.After != g.rev {
		defer g.mu.Unlock()
		return g.list(), nil
	}
	ch := g.changed
	g.mu.Unlock()
	select {
	case <-ch:
	case <-ctx.Done():
	case <-time.After(time.Duration(w.WaitMS) * time.Millisecond):
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.list(), nil
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 500 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func TestManyViewersShareOneWatchAndItEndsWhenNobodyLooks(t *testing.T) {
	g := newWatchGuest()
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = 20 * time.Millisecond
	ctx := context.Background()
	first, err := hub.wait(ctx, "e", "m", 0, time.Second)
	if err != nil || len(first.Windows) != 1 {
		t.Fatalf("%+v %v", first, err)
	}
	const viewers = 20
	var wg sync.WaitGroup
	got := make(chan *agentapi.DesktopWindows, viewers)
	for range viewers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := hub.wait(ctx, "e", "m", first.Revision, 5*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			got <- res
		}()
	}
	eventually(t, "the viewers wait", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		w := hub.watches["e/m"]
		return w != nil && w.waiters == viewers
	})
	if n := g.open.Load(); n != 1 {
		t.Fatalf("%d calls to the guest for %d viewers", n, viewers)
	}
	g.set("a", "b")
	wg.Wait()
	close(got)
	for res := range got {
		if len(res.Windows) != 2 || res.Revision == first.Revision {
			t.Fatalf("%+v", res)
		}
	}
	// Nobody looks: nothing is held, and nothing is kept.
	eventually(t, "the call to the guest ends", func() bool { return g.open.Load() == 0 })
	hub.mu.Lock()
	n := len(hub.watches)
	hub.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d watches are left", n)
	}
}

func TestAWatchThatTimesOutReturnsTheUnchangedList(t *testing.T) {
	g := newWatchGuest()
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = 20 * time.Millisecond
	first, _ := hub.wait(context.Background(), "e", "m", 0, time.Second)
	start := time.Now()
	res, err := hub.wait(context.Background(), "e", "m", first.Revision, 200*time.Millisecond)
	if err != nil || res.Revision != first.Revision || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("%+v %v after %s", res, err, time.Since(start))
	}
}

func TestAViewerThatLeavesDoesNotKeepTheWatch(t *testing.T) {
	g := newWatchGuest()
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = 20 * time.Millisecond
	first, _ := hub.wait(context.Background(), "e", "m", 0, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := hub.wait(ctx, "e", "m", first.Revision, time.Minute); done <- err }()
	eventually(t, "the call is open", func() bool { return g.open.Load() == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	eventually(t, "the call to the guest is ended", func() bool { return g.open.Load() == 0 })
}

func TestTheGuestsErrorReachesEveryViewerAndTheNextOneStartsAgain(t *testing.T) {
	g := newWatchGuest()
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = 20 * time.Millisecond
	first, _ := hub.wait(context.Background(), "e", "m", 0, time.Second)
	errs := make(chan error, 3)
	for range 3 {
		go func() { _, err := hub.wait(context.Background(), "e", "m", first.Revision, 5*time.Second); errs <- err }()
	}
	eventually(t, "waiting", func() bool { return g.open.Load() == 1 })
	// All three must be in before the guest fails: a viewer that came later
	// would be given the list that the change made, not the error.
	eventually(t, "all three viewers wait", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		w := hub.watches["e/m"]
		return w != nil && w.waiters == 3
	})
	g.mu.Lock()
	g.err = errors.New("the machine stopped")
	g.mu.Unlock()
	g.set() // wakes the held call, which comes back and is asked again
	for range 3 {
		if err := <-errs; err == nil || err.Error() != "the machine stopped" {
			t.Fatalf("%v", err)
		}
	}
	g.mu.Lock()
	g.err = nil
	g.mu.Unlock()
	if res, err := hub.wait(context.Background(), "e", "m", 0, time.Second); err != nil || res == nil {
		t.Fatalf("the next viewer: %v", err)
	}
}

func TestTheNumberOfAListThatTheGuestDoesNotNumberIsTheSameInEveryWatch(t *testing.T) {
	g := newWatchGuest()
	g.noRev = true
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = time.Millisecond
	first, _ := hub.wait(context.Background(), "e", "m", 0, time.Second)
	eventually(t, "the watch ended", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.watches) == 0 })
	// A viewer that comes back with the number it has is held, not answered at
	// once with a new number (it would ask again, and again).
	start := time.Now()
	res, err := hub.wait(context.Background(), "e", "m", first.Revision, 150*time.Millisecond)
	if err != nil || res.Revision != first.Revision || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("%+v %v after %s", res, err, time.Since(start))
	}
}

func TestAGuestThatCannotHoldTheCallIsPolledOnceForAllViewers(t *testing.T) {
	g := newWatchGuest()
	g.noRev = true
	g.set("a")
	hub := newWindowHub(g.fetch)
	hub.grace = 20 * time.Millisecond
	hub.poll = 20 * time.Millisecond
	first, err := hub.wait(context.Background(), "e", "m", 0, time.Second)
	if err != nil || first.Revision == 0 {
		t.Fatalf("our own revision is given: %+v %v", first, err)
	}
	res := make(chan *agentapi.DesktopWindows, 5)
	for range 5 {
		go func() {
			r, err := hub.wait(context.Background(), "e", "m", first.Revision, 5*time.Second)
			if err != nil {
				t.Error(err)
			}
			res <- r
		}()
	}
	time.Sleep(100 * time.Millisecond)
	// Unchanged lists do not wake anybody.
	if len(res) != 0 {
		t.Fatal("a list that did not change woke a viewer")
	}
	g.set("a", "b")
	for range 5 {
		if r := <-res; r == nil || len(r.Windows) != 2 || r.Revision == first.Revision {
			t.Fatalf("%+v", r)
		}
	}
}

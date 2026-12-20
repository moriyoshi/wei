package operation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/state"
)

func newManager(t *testing.T, mut ...func(*Options)) (*Manager, *state.Store) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Store: st}
	for _, f := range mut {
		f(&opts)
	}
	m, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	drainOnCleanup(t, m)
	return m, st
}

// drainOnCleanup stops whatever a test left running and waits for it, so no
// operation goroutine writes into the state directory while t.TempDir is being
// removed. It runs before that removal because it is registered later.
func drainOnCleanup(t *testing.T, m *Manager) {
	t.Cleanup(func() {
		m.rootCancel(errShutdown)
		done := make(chan struct{})
		go func() { m.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("operations still running at the end of the test")
		}
	})
}

func reopen(t *testing.T, st *state.Store, mut ...func(*Options)) *Manager {
	t.Helper()
	opts := Options{Store: st}
	for _, f := range mut {
		f(&opts)
	}
	m, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	drainOnCleanup(t, m)
	return m
}

func wait(t *testing.T, m *Manager, id string) api.Operation {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		op, err := m.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if op.Status != api.OpRunning {
			return op
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operation did not finish")
	return api.Operation{}
}

func collect(t *testing.T, m *Manager, id string, after int64) []Event {
	t.Helper()
	s, err := m.Stream(id, after)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out []Event
	for {
		ev, err := s.Next(ctx)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("stream: %v (after %d events)", err, len(out))
		}
		out = append(out, ev)
	}
}

func ok(ctx context.Context, op *Op) error { return nil }

func TestLifecycle(t *testing.T) {
	m, _ := newManager(t)
	var observed []api.OpStatus
	var mu sync.Mutex
	m.Observe(func(o api.Operation) { mu.Lock(); observed = append(observed, o.Status); mu.Unlock() })

	tests := []struct {
		name   string
		fn     Func
		status api.OpStatus
		errMsg string
	}{
		{"success", ok, api.OpSucceeded, ""},
		{"failure", func(context.Context, *Op) error { return errors.New("boom") }, api.OpFailed, "boom"},
		{"panic", func(context.Context, *Op) error { panic("kaboom") }, api.OpFailed, "internal error: kaboom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			op, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web"}, Run: tt.fn})
			if err != nil {
				t.Fatal(err)
			}
			if op.Status != api.OpRunning || op.ID == "" || op.Environment != "shop" || len(op.Machines) != 1 {
				t.Fatalf("%+v", op)
			}
			got := wait(t, m, op.ID)
			if got.Status != tt.status || got.Error != tt.errMsg || got.FinishedAt == nil {
				t.Fatalf("%+v", got)
			}
			evs := collect(t, m, op.ID, 0)
			last := evs[len(evs)-1]
			if last.Kind != "done" {
				t.Fatalf("last event %q", last.Kind)
			}
			var done api.OperationEvent
			json.Unmarshal(last.Data, &done)
			if done.Operation == nil || done.Operation.Status != tt.status {
				t.Fatalf("done event: %+v", done)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(observed) != 6 || observed[0] != api.OpRunning || observed[1] != api.OpSucceeded {
		t.Fatalf("observed %v", observed)
	}
}

func TestStartValidation(t *testing.T) {
	m, _ := newManager(t)
	if _, err := m.Start(Spec{Action: api.ActionUp}); err == nil {
		t.Error("nil Run accepted")
	}
	if _, err := m.Start(Spec{Action: api.ActionUp, Params: make(chan int), Run: ok}); err == nil {
		t.Error("unencodable params accepted")
	}
	if _, err := m.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := m.Stream("nope", 0); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := m.Cancel("nope"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func blocker() (Func, chan struct{}) {
	release := make(chan struct{})
	return func(ctx context.Context, op *Op) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}, release
}

func TestLockContention(t *testing.T) {
	m, _ := newManager(t)
	fn, release := blocker()
	first, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web"}, Run: fn})
	if err != nil {
		t.Fatal(err)
	}
	if m.Holder("shop", "web") != first.ID || m.Holder("shop", "db") != "" {
		t.Fatal("Holder wrong")
	}

	// Same machine: refused, naming the holder.
	_, err = m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"web"}, Run: ok})
	var busy *BusyError
	if !errors.As(err, &busy) || busy.Holder != first.ID || busy.Machine != "web" || busy.Environment != "shop" {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(err.Error(), first.ID) {
		t.Errorf("message lacks holder: %v", err)
	}

	// All or nothing: db is free but web isn't, so neither is taken.
	if _, err = m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"db", "web"}, Run: ok}); !errors.As(err, &busy) {
		t.Fatalf("got %v", err)
	}
	if h := m.Holder("shop", "db"); h != "" {
		t.Fatalf("db was locked by a refused operation: %s", h)
	}
	if n := len(m.List("", 0)); n != 1 {
		t.Fatalf("a refused operation left a record: %d", n)
	}

	// Other machines and other environments are unaffected.
	for _, spec := range []Spec{
		{Environment: "shop", Machines: []string{"db"}},
		{Environment: "blog", Machines: []string{"web"}},
		{Environment: "shop"}, // no machines, such as a box operation
	} {
		spec.Action, spec.Run = api.ActionHalt, ok
		if _, err := m.Start(spec); err != nil {
			t.Errorf("%+v: %v", spec, err)
		}
	}

	close(release)
	wait(t, m, first.ID)
	// The lock is gone once the operation has finished.
	op, err := m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"db", "web", "web"}, Run: ok})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, m, op.ID)
}

func TestConcurrentStartsOnOneMachineAdmitExactlyOne(t *testing.T) {
	m, _ := newManager(t)
	fn, release := blocker()
	var started, busy atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"a", "b"}, Run: fn})
			var be *BusyError
			switch {
			case err == nil:
				started.Add(1)
			case errors.As(err, &be):
				busy.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(release)
	if started.Load() != 1 || busy.Load() != 31 {
		t.Fatalf("started %d, busy %d", started.Load(), busy.Load())
	}
}

func TestOverlappingLockSetsNeverDeadlock(t *testing.T) {
	m, _ := newManager(t)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sets := [][]string{{"a", "b"}, {"b", "a"}, {"b", "c"}, {"c", "a"}}
			for range 20 {
				op, err := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: sets[i%len(sets)], Run: ok})
				if err == nil {
					waitQuiet(m, op.ID)
				}
			}
		}()
	}
	wg.Wait()
}

func waitQuiet(m *Manager, id string) {
	for {
		if op, err := m.Get(id); err != nil || op.Status != api.OpRunning {
			return
		}
		time.Sleep(100 * time.Microsecond)
	}
}

func TestCancel(t *testing.T) {
	m, _ := newManager(t)
	fn, _ := blocker()
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"a"}, Run: fn})
	got, err := m.Cancel(op.ID)
	if err != nil || got.ID != op.ID {
		t.Fatal(got, err)
	}
	final := wait(t, m, op.ID)
	if final.Status != api.OpCancelled {
		t.Fatalf("%+v", final)
	}
	if m.Holder("e", "a") != "" {
		t.Error("lock held after cancel")
	}
	if _, err := m.Cancel(op.ID); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("second cancel: %v", err)
	}
	// An operation that ignores the cancel and succeeds is a success.
	release := make(chan struct{})
	op2, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		<-ctx.Done()
		<-release
		return nil
	}})
	m.Cancel(op2.ID)
	close(release)
	if got := wait(t, m, op2.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
}

func TestEventOrderAndReplay(t *testing.T) {
	m, _ := newManager(t)
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"web"}, Run: func(ctx context.Context, o *Op) error {
		o.Step("web", "one")
		o.Progress("web", "two", 50)
		o.Progress("", "no percent", -1)
		o.Output("web", "p", api.StreamStdout, []byte("hello\n"))
		o.Stepf("web", "n=%d", 5)
		return nil
	}})
	wait(t, m, op.ID)
	evs := collect(t, m, op.ID, 0)
	if len(evs) != 6 {
		t.Fatalf("got %d events", len(evs))
	}
	for i, ev := range evs {
		if ev.ID != int64(i+1) {
			t.Errorf("event %d has id %d", i, ev.ID)
		}
	}
	wantKinds := []string{"step", "progress", "progress", "output", "step", "done"}
	for i, k := range wantKinds {
		if evs[i].Kind != k {
			t.Errorf("event %d kind %q, want %q", i, evs[i].Kind, k)
		}
	}
	var out api.OperationEvent
	json.Unmarshal(evs[3].Data, &out)
	if string(out.Data) != "hello\n" || out.Machine != "web" || out.Provisioner != "p" || out.Stream != api.StreamStdout {
		t.Fatalf("%+v", out)
	}
	var noPct api.OperationEvent
	json.Unmarshal(evs[2].Data, &noPct)
	if noPct.Percent != nil {
		t.Error("negative percent should be omitted")
	}
	// Last-Event-ID resumes after the given event.
	for after := int64(0); after <= 7; after++ {
		got := collect(t, m, op.ID, after)
		want := max(0, 6-int(after))
		if len(got) != want {
			t.Errorf("after %d: %d events, want %d", after, len(got), want)
		}
		if len(got) > 0 && got[0].ID != after+1 {
			t.Errorf("after %d: first id %d", after, got[0].ID)
		}
	}
}

func TestLargeOutputIsChunked(t *testing.T) {
	m, _ := newManager(t)
	big := []byte(strings.Repeat("z", 100<<10))
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		o.Output("web", "p", api.StreamStderr, big)
		o.Output("web", "p", api.StreamStderr, nil)
		return nil
	}})
	wait(t, m, op.ID)
	var got []byte
	n := 0
	for _, ev := range collect(t, m, op.ID, 0) {
		if ev.Kind == "output" {
			var e api.OperationEvent
			json.Unmarshal(ev.Data, &e)
			if len(e.Data) > maxOutputChunk {
				t.Errorf("chunk of %d bytes", len(e.Data))
			}
			got = append(got, e.Data...)
			n++
		}
	}
	if string(got) != string(big) || n != 4 {
		t.Fatalf("%d bytes in %d chunks", len(got), n)
	}
}

func TestLogSizeCap(t *testing.T) {
	m, _ := newManager(t, func(o *Options) { o.MaxLogBytes = 10 << 10 })
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		for range 100 {
			o.Output("web", "p", api.StreamStdout, []byte(strings.Repeat("x", 1000)))
		}
		o.Step("web", "still recorded")
		return nil
	}})
	wait(t, m, op.ID)
	var outputs, notices int
	var kinds []string
	for _, ev := range collect(t, m, op.ID, 0) {
		kinds = append(kinds, ev.Kind)
		switch {
		case ev.Kind == "output":
			outputs++
		case strings.Contains(string(ev.Data), "limit reached"):
			notices++
		}
	}
	if outputs >= 100 || outputs == 0 || notices != 1 {
		t.Fatalf("outputs %d notices %d", outputs, notices)
	}
	if kinds[len(kinds)-1] != "done" || kinds[len(kinds)-2] != "step" {
		t.Fatalf("steps and done must survive the cap: %v", kinds[len(kinds)-3:])
	}
}

func TestFollowLiveWithManySubscribers(t *testing.T) {
	m, _ := newManager(t)
	gate := make(chan struct{})
	const total = 300
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		for i := range total {
			if i == total/2 {
				<-gate // subscribers join mid-stream
			}
			o.Stepf("", "event %d", i)
		}
		return nil
	}})
	const subs = 20
	var wg sync.WaitGroup
	results := make([][]Event, subs)
	for i := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := m.Stream(op.ID, 0)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			for {
				ev, err := s.Next(context.Background())
				if err != nil {
					if !errors.Is(err, io.EOF) {
						t.Error(err)
					}
					return
				}
				results[i] = append(results[i], ev)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	for i, evs := range results {
		if len(evs) != total+1 {
			t.Fatalf("subscriber %d got %d events", i, len(evs))
		}
		for j, ev := range evs {
			if ev.ID != int64(j+1) {
				t.Fatalf("subscriber %d: event %d has id %d", i, j, ev.ID)
			}
		}
	}
}

func TestSlowSubscriberNeverBlocksOrLosesEvents(t *testing.T) {
	m, _ := newManager(t)
	const total = 20000
	started := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		<-started
		for i := range total {
			o.Output("web", "p", api.StreamStdout, []byte(fmt.Sprintf("line %d\n", i)))
		}
		return nil
	}})
	s, err := m.Stream(op.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	close(started)

	// The subscriber reads nothing until the operation has finished; the
	// operation must complete anyway.
	begin := time.Now()
	final := wait(t, m, op.ID)
	if final.Status != api.OpSucceeded {
		t.Fatalf("%+v", final)
	}
	t.Logf("operation with %d events and an idle subscriber finished in %v", total, time.Since(begin))

	var n int
	var next int64 = 1
	for {
		ev, err := s.Next(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if ev.ID != next {
			t.Fatalf("event %d has id %d", next, ev.ID)
		}
		next++
		n++
	}
	if n != total+1 {
		t.Fatalf("slow subscriber got %d of %d events", n, total+1)
	}
}

func TestSubscriberDisconnect(t *testing.T) {
	m, _ := newManager(t)
	step := make(chan struct{})
	finish := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"a"}, Run: func(ctx context.Context, o *Op) error {
		o.Step("a", "first")
		<-step
		o.Step("a", "second")
		<-finish
		return nil
	}})
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	s, _ := m.Stream(op.ID, 0)
	if ev, err := s.Next(ctx); err != nil || ev.ID != 1 {
		t.Fatal(ev, err)
	}
	errc := make(chan error, 1)
	go func() { _, err := s.Next(ctx); errc <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel() // the client leaves while the stream is waiting
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	s.Close()

	// The operation carries on and other subscribers are unaffected.
	s2, _ := m.Stream(op.ID, 0)
	defer s2.Close()
	close(step)
	for want := int64(1); want <= 2; want++ {
		if ev, err := s2.Next(context.Background()); err != nil || ev.ID != want {
			t.Fatal(ev, err)
		}
	}
	if got, _ := m.Get(op.ID); got.Status != api.OpRunning {
		t.Fatalf("operation was affected by the disconnect: %+v", got)
	}
	close(finish)
	if wait(t, m, op.ID).Status != api.OpSucceeded {
		t.Fatal("not succeeded")
	}
	if g := runtime.NumGoroutine(); g > before+2 {
		t.Errorf("goroutines grew from %d to %d", before, g)
	}
}

func TestStreamOfFinishedOperationEnds(t *testing.T) {
	m, _ := newManager(t)
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: ok})
	wait(t, m, op.ID)
	s, _ := m.Stream(op.ID, 0)
	defer s.Close()
	for range 3 {
		s.Next(context.Background())
	}
	if _, err := s.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("got %v", err)
	}
}

func TestListAndRetention(t *testing.T) {
	m, st := newManager(t, func(o *Options) { o.KeepFinished = 3 })
	var ids []string
	for i := range 6 {
		env := "a"
		if i%2 == 1 {
			env = "b"
		}
		op, err := m.Start(Spec{Action: api.ActionUp, Environment: env, Run: ok})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, op.ID)
		wait(t, m, op.ID)
		time.Sleep(2 * time.Millisecond)
	}
	waitFor(t, func() bool { return len(m.List("", 0)) == 3 })
	list := m.List("", 0)
	if list[0].ID != ids[5] || list[2].ID != ids[3] {
		t.Fatalf("not newest first or wrong ones kept: %v", list)
	}
	if got := m.List("b", 0); len(got) != 2 {
		t.Fatalf("filter: %d", len(got))
	}
	if got := m.List("", 1); len(got) != 1 || got[0].ID != ids[5] {
		t.Fatalf("limit: %v", got)
	}
	if _, err := m.Get(ids[0]); !errors.Is(err, ErrNotFound) {
		t.Error("pruned operation still listed")
	}
	// Disk follows memory.
	recs, _ := st.LoadOperations()
	if len(recs) != 3 {
		t.Fatalf("%d records on disk", len(recs))
	}
	if _, err := os.Stat(filepath.Join(st.Root(), "operations", ids[0]+".events")); err == nil {
		t.Error("event log of pruned operation remains")
	}
}

// The machine filter comes before the limit: an old operation of a machine is listed under any number of newer ones of others.
func TestListMachineFiltersBeforeTheLimit(t *testing.T) {
	m, _ := newManager(t, func(o *Options) { o.KeepFinished = 100 })
	start := func(env string, machines ...string) string {
		op, err := m.Start(Spec{Action: api.ActionUp, Environment: env, Machines: machines, Run: ok})
		if err != nil {
			t.Fatal(err)
		}
		wait(t, m, op.ID)
		time.Sleep(2 * time.Millisecond)
		return op.ID
	}
	old := start("a", "web")
	otherEnv := start("b", "web")
	var newer []string
	for range 12 {
		newer = append(newer, start("a", "db"))
	}
	got := m.ListMachine("a", "web", 3)
	if len(got) != 1 || got[0].ID != old {
		t.Fatalf("web of a: %v", got)
	}
	if got := m.ListMachine("b", "web", 0); len(got) != 1 || got[0].ID != otherEnv {
		t.Fatalf("web of b: %v", got)
	}
	if got := m.ListMachine("a", "db", 5); len(got) != 5 || got[0].ID != newer[11] {
		t.Fatalf("db of a, limited: %v", got)
	}
	if got := m.ListMachine("a", "nobody", 0); len(got) != 0 {
		t.Fatalf("nobody: %v", got)
	}
	if got := m.ListMachine("a", "", 0); len(got) != 13 {
		t.Fatalf("no machine filter: %d", len(got))
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestRunningIsNeverPruned(t *testing.T) {
	m, _ := newManager(t, func(o *Options) { o.KeepFinished = 1 })
	fn, release := blocker()
	long, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"slow"}, Run: fn})
	for range 5 {
		op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: ok})
		wait(t, m, op.ID)
	}
	if got, err := m.Get(long.ID); err != nil || got.Status != api.OpRunning {
		t.Fatal(got, err)
	}
	if r := m.Running(); len(r) != 1 || r[0].ID != long.ID {
		t.Fatalf("%v", r)
	}
	close(release)
}

// --- Restart behaviour ----------------------------------------------------

func TestHistorySurvivesRestart(t *testing.T) {
	m, st := newManager(t)
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web"}, Run: func(ctx context.Context, o *Op) error {
		o.Step("web", "hi")
		return errors.New("late failure")
	}})
	wait(t, m, op.ID)
	want := collect(t, m, op.ID, 0)

	m2 := reopen(t, st)
	got, err := m2.Get(op.ID)
	if err != nil || got.Status != api.OpFailed || got.Error != "late failure" {
		t.Fatalf("%+v %v", got, err)
	}
	evs := collect(t, m2, op.ID, 0)
	if len(evs) != len(want) || string(evs[0].Data) != string(want[0].Data) {
		t.Fatalf("events differ after restart: %d vs %d", len(evs), len(want))
	}
	if r := collect(t, m2, op.ID, 1); len(r) != len(want)-1 {
		t.Fatalf("Last-Event-ID after restart: %d", len(r))
	}
	m2.Recover() // nothing to recover
}

// crash simulates a daemon that died mid-operation: the record says running
// and the log holds events but no done.
func crash(t *testing.T, mut ...func(*Options)) (*state.Store, string) {
	t.Helper()
	m, st := newManager(t, mut...)
	started := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web", "db"},
		Params: map[string]any{"provision": "auto"},
		Run: func(ctx context.Context, o *Op) error {
			o.Step("web", "before crash")
			close(started)
			<-ctx.Done()
			return context.Cause(ctx)
		}})
	<-started
	// Force-stop like a power cut would: nothing is finalised.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := m.Shutdown(ctx); err == nil {
		t.Fatal("Shutdown should report that it had to interrupt")
	}
	return st, op.ID
}

func TestShutdownLeavesInterruptedOperationRunningOnDisk(t *testing.T) {
	st, id := crash(t)
	recs, _ := st.LoadOperations()
	if len(recs) != 1 || recs[0].Operation.ID != id || recs[0].Operation.Status != api.OpRunning {
		t.Fatalf("%+v", recs)
	}
}

func TestRecoverResumes(t *testing.T) {
	st, id := crash(t)
	m := reopen(t, st)
	var got Interrupted
	resumed := make(chan struct{})
	m.SetResumeHook(func(in Interrupted) (Func, error) {
		got = in
		return func(ctx context.Context, o *Op) error {
			o.Step("web", "continuing")
			close(resumed)
			return nil
		}, nil
	})
	m.Recover()
	<-resumed
	if got.Operation.ID != id || got.Operation.Environment != "shop" || string(got.Params) != `{"provision":"auto"}` {
		t.Fatalf("%+v", got)
	}
	final := wait(t, m, id)
	if final.Status != api.OpSucceeded {
		t.Fatalf("%+v", final)
	}
	evs := collect(t, m, id, 0)
	var msgs []string
	for i, ev := range evs {
		if ev.ID != int64(i+1) {
			t.Errorf("ids are not continuous across the restart: %d at %d", ev.ID, i)
		}
		var e api.OperationEvent
		json.Unmarshal(ev.Data, &e)
		msgs = append(msgs, e.Message)
	}
	if len(evs) != 4 || msgs[0] != "before crash" || !strings.Contains(msgs[1], "Resuming") || msgs[2] != "continuing" || evs[3].Kind != "done" {
		t.Fatalf("%v", msgs)
	}
	if m.Holder("shop", "web") != "" {
		t.Error("locks leaked")
	}
}

func TestResumedOperationHoldsItsLocks(t *testing.T) {
	st, id := crash(t)
	m := reopen(t, st)
	fn, release := blocker()
	m.SetResumeHook(func(Interrupted) (Func, error) { return fn, nil })
	m.Recover()
	if h := m.Holder("shop", "db"); h != id {
		t.Fatalf("holder = %q", h)
	}
	if _, err := m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"db"}, Run: ok}); err == nil {
		t.Fatal("machine was not locked during resume")
	}
	close(release)
	wait(t, m, id)
}

func TestRecoverWithoutHookOrDeclined(t *testing.T) {
	tests := []struct {
		name string
		hook ResumeHook
		want string
	}{
		{"no hook", nil, "can't be resumed"},
		{"declines", func(Interrupted) (Func, error) { return nil, nil }, "can't be resumed"},
		{"errors", func(Interrupted) (Func, error) { return nil, errors.New("agent gone") }, "agent gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, id := crash(t)
			m := reopen(t, st)
			var observed []api.Operation
			m.Observe(func(o api.Operation) { observed = append(observed, o) })
			if tt.hook != nil {
				m.SetResumeHook(tt.hook)
			}
			if got, _ := m.Get(id); got.Status != api.OpRunning {
				t.Fatalf("before Recover: %+v", got)
			}
			m.Recover()
			got, _ := m.Get(id)
			if got.Status != api.OpFailed || !strings.Contains(got.Error, tt.want) || got.FinishedAt == nil {
				t.Fatalf("%+v", got)
			}
			if !strings.Contains(got.Error, "daemon stopped") {
				t.Errorf("message should say why: %q", got.Error)
			}
			evs := collect(t, m, id, 0)
			if evs[len(evs)-1].Kind != "done" {
				t.Fatal("no done event")
			}
			if len(observed) != 1 || observed[0].Status != api.OpFailed {
				t.Fatalf("observers: %+v", observed)
			}
			if m.Holder("shop", "web") != "" {
				t.Error("failed operation holds locks")
			}
			// The failure is durable.
			m2 := reopen(t, st)
			if again, _ := m2.Get(id); again.Status != api.OpFailed {
				t.Fatalf("after second restart: %+v", again)
			}
			m2.Recover()
		})
	}
}

func TestRecoverFailsOperationWhoseMachinesAreHeld(t *testing.T) {
	st, id := crash(t)
	m := reopen(t, st)
	fn, release := blocker()
	holder, _ := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"db"}, Run: fn})
	defer func() { close(release); wait(t, m, holder.ID) }()
	m.SetResumeHook(func(Interrupted) (Func, error) { return ok, nil })
	m.Recover()
	got, _ := m.Get(id)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "held by operation") {
		t.Fatalf("%+v", got)
	}
}

// A person's request that arrives while housekeeping holds the machine for a moment (the daemon recording what the guest said of its SSH server)
// waits for it; it is not refused as busy (desktop_programs: `halt` right after sshd came up failed with "operation housekeeping is running").
// An operation that holds the machine is still reported at once, with its name.
func TestStartWaitsForHousekeepingThatHoldsTheMachine(t *testing.T) {
	m, _ := newManager(t)
	release, err := m.Hold("shop", []string{"db"})
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(150 * time.Millisecond); release() }()
	op, err := m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"db"}, Run: ok})
	if err != nil {
		t.Fatalf("a start during housekeeping was refused: %v", err)
	}
	wait(t, m, op.ID)

	fn, stop := blocker()
	holder, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"db"}, Run: fn})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(stop); wait(t, m, holder.ID) }()
	t0 := time.Now()
	var busy *BusyError
	if _, err := m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"db"}, Run: ok}); !errors.As(err, &busy) || busy.Holder != holder.ID || time.Since(t0) > time.Second {
		t.Fatalf("a start on a machine an operation holds: %v after %v", err, time.Since(t0))
	}
}

// Housekeeping holds a machine for a moment, and starts with the daemon, at the same time as the recovery: the resumed operation
// waits for it instead of failing (a committed snapshot save failed this way under load).
func TestRecoverWaitsForHousekeepingThatHoldsTheMachines(t *testing.T) {
	st, id := crash(t)
	m := reopen(t, st)
	release, err := m.Hold("shop", []string{"db"})
	if err != nil {
		t.Fatal(err)
	}
	m.SetResumeHook(func(Interrupted) (Func, error) { return ok, nil })
	done := make(chan struct{})
	go func() { m.Recover(); close(done) }()
	select {
	case <-done:
		t.Fatal("the recovery did not wait for the housekeeping")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	<-done
	wait(t, m, id)
	if got, _ := m.Get(id); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
}

// --- Shutdown -------------------------------------------------------------

func TestGracefulShutdownWaits(t *testing.T) {
	m, _ := newManager(t)
	fn, release := blocker()
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: fn})
	go func() { time.Sleep(30 * time.Millisecond); close(release) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Get(op.ID); got.Status != api.OpSucceeded {
		t.Fatalf("%+v", got)
	}
	if _, err := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: ok}); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("got %v", err)
	}
}

func TestShutdownGivesUpOnStuckOperations(t *testing.T) {
	m, _ := newManager(t)
	m.forceGrace = 20 * time.Millisecond
	stuck := make(chan struct{})
	// Released, then awaited, so the operation's goroutine can't write into
	// the state directory after the test's cleanup removes it.
	defer func() { close(stuck); m.wg.Wait() }()
	m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error {
		<-stuck
		return nil
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := m.Shutdown(ctx)
	if err == nil || !strings.Contains(err.Error(), "did not stop") {
		t.Fatalf("got %v", err)
	}
}

func TestShutdownEndsStreamsOfInterruptedOperations(t *testing.T) {
	m, _ := newManager(t)
	fn, _ := blocker()
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: fn})
	s, _ := m.Stream(op.ID, 0)
	defer s.Close()
	errc := make(chan error, 1)
	go func() { _, err := s.Next(context.Background()); errc <- err }()
	time.Sleep(10 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	m.Shutdown(ctx)
	select {
	case err := <-errc:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream still waiting after shutdown")
	}
}

func TestEmitAfterFinishIsIgnored(t *testing.T) {
	m, _ := newManager(t)
	var saved *Op
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: func(ctx context.Context, o *Op) error { saved = o; return nil }})
	wait(t, m, op.ID)
	saved.Step("", "late") // must not panic or reopen the log
	if n := len(collect(t, m, op.ID, 0)); n != 1 {
		t.Fatalf("%d events", n)
	}
	if saved.ID() != op.ID {
		t.Fatal("ID")
	}
}

// A cancel that arrived just before the daemon died must not be forgotten:
// the next daemon must not resume the operation the user asked to stop.
func TestCancelRequestSurvivesACrash(t *testing.T) {
	m, st := newManager(t)
	release := make(chan struct{})
	started := make(chan struct{})
	op, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web"},
		Run: func(ctx context.Context, o *Op) error {
			close(started)
			<-release // winding down takes a while; the daemon dies meanwhile
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := m.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	// The record on disk, as a crash right now would leave it.
	recs, _ := st.LoadOperations()
	if len(recs) != 1 || recs[0].Operation.Status != api.OpRunning || !recs[0].CancelRequested {
		t.Fatalf("the cancel wasn't recorded: %+v", recs)
	}

	m2 := reopen(t, st)
	m2.SetResumeHook(func(Interrupted) (Func, error) {
		t.Error("an operation that was cancelled was offered for resuming")
		return ok, nil
	})
	m2.Recover()
	got, _ := m2.Get(op.ID)
	if got.Status != api.OpCancelled || got.FinishedAt == nil {
		t.Fatalf("after recovery: %+v", got)
	}
	if h := m2.Holder("shop", "web"); h != "" {
		t.Errorf("the machine is still held by %s", h)
	}
	evs := collect(t, m2, op.ID, 0)
	if len(evs) == 0 || evs[len(evs)-1].Kind != "done" {
		t.Errorf("no done event: %+v", evs)
	}
	close(release)
}

// logSink collects what the manager writes to the journal.
type logSink struct {
	mu   sync.Mutex
	recs []string
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.recs = append(l.recs, string(p))
	l.mu.Unlock()
	return len(p), nil
}

func (l *logSink) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.recs, "")
}

// The journal shows each operation's start and end with its machine,
// duration and error, and a resume; but never the parameters (a user can put
// a secret in them) or what the operation printed.
func TestOperationsAreLoggedWithoutSecrets(t *testing.T) {
	var sink logSink
	logger := func(o *Options) { o.Logger = slog.New(slog.NewTextHandler(&sink, nil)) }
	m, st := newManager(t, logger)
	good, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"web"},
		Params: map[string]string{"token": "hunter2-param"},
		Run: func(ctx context.Context, o *Op) error {
			o.Output("web", "p", api.StreamStdout, []byte("hunter2-output"))
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, m, good.ID)
	bad, err := m.Start(Spec{Action: api.ActionHalt, Environment: "shop", Machines: []string{"web"},
		Run: func(ctx context.Context, o *Op) error { return errors.New("the machine\nwouldn't stop") }})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, m, bad.ID)

	released := make(chan struct{})
	started := make(chan struct{})
	run, err := m.Start(Spec{Action: api.ActionUp, Environment: "shop", Machines: []string{"db"},
		Run: func(ctx context.Context, o *Op) error { close(started); <-released; return ctx.Err() }})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	m.rootCancel(errShutdown) // the daemon stops with it running
	close(released)
	m.wg.Wait()
	m2 := reopen(t, st, logger)
	m2.SetResumeHook(func(Interrupted) (Func, error) { return ok, nil })
	m2.Recover()
	wait(t, m2, run.ID)

	log := sink.text()
	for _, want := range []string{
		"operation started", "operation=" + good.ID, "action=up", "machines=[web]", "environment=shop",
		"operation finished", "status=succeeded", "duration=",
		"operation failed", "error=\"the machine wouldn't stop\"", "status=failed",
		"interrupted by the daemon stopping", "operation resumed after the daemon restarted",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the journal lacks %q:\n%s", want, log)
		}
	}
	for _, secret := range []string{"hunter2-param", "hunter2-output"} {
		if strings.Contains(log, secret) {
			t.Errorf("the journal has %q:\n%s", secret, log)
		}
	}
}

// An operation the next start can continue is interrupted at once; the daemon
// doesn't wait for it, and it stays "running" on disk with the Incus client told
// to leave what it was waiting for alone.
func TestShutdownInterruptsResumableOperationsAtOnce(t *testing.T) {
	m, st := newManager(t)
	var detach atomic.Bool
	started := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionUp, Environment: "e", Machines: []string{"web"}, Resumable: true,
		Run: func(ctx context.Context, o *Op) error {
			close(started)
			<-ctx.Done()
			d, ok := context.Cause(ctx).(interface{ Detach() bool })
			detach.Store(ok && d.Detach())
			return ctx.Err()
		}})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t0 := time.Now()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("the shutdown took %s", d)
	}
	if !detach.Load() {
		t.Error("the operation wasn't told to leave Incus operations running")
	}
	recs, _ := st.LoadOperations()
	if len(recs) != 1 || recs[0].Operation.ID != op.ID || recs[0].Operation.Status != api.OpRunning || recs[0].Committed {
		t.Fatalf("%+v", recs)
	}
	if _, err := m.Start(Spec{Action: api.ActionUp, Environment: "e", Run: ok}); !errors.Is(err, ErrShuttingDown) {
		t.Errorf("an operation was started during the shutdown: %v", err)
	}
}

// One that can't be continued gets the bound; if it ends in time its result
// is recorded, and if not it is cut off with a cause that cancels what it waits
// for in Incus.
func TestShutdownGivesOtherOperationsUntilTheBound(t *testing.T) {
	t.Run("finishes", func(t *testing.T) {
		m, _ := newManager(t)
		release := make(chan struct{})
		op, _ := m.Start(Spec{Action: api.ActionBoxAdd, Run: func(ctx context.Context, o *Op) error {
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
		time.AfterFunc(50*time.Millisecond, func() { close(release) })
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if got, _ := m.Get(op.ID); got.Status != api.OpSucceeded {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("runs out", func(t *testing.T) {
		m, st := newManager(t)
		var detach atomic.Bool
		op, _ := m.Start(Spec{Action: api.ActionBoxAdd, Run: func(ctx context.Context, o *Op) error {
			<-ctx.Done()
			d, ok := context.Cause(ctx).(interface{ Detach() bool })
			detach.Store(ok && d.Detach())
			return ctx.Err()
		}})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		if err := m.Shutdown(ctx); err == nil {
			t.Fatal("no error for a bound that ran out")
		}
		if detach.Load() {
			t.Error("an operation that can't be continued was told to leave Incus operations running")
		}
		recs, _ := st.LoadOperations()
		if len(recs) != 1 || recs[0].Operation.ID != op.ID || recs[0].Operation.Status != api.OpRunning {
			t.Fatalf("%+v", recs)
		}
	})
}

// An operation that reaches its commit point part way (a snapshot restore, once
// Incus has finished it) is recorded as such and, if the daemon is stopping by then,
// interrupted straight away. The next start learns of it from the hook.
func TestOperationBecomingResumableIsInterruptedDuringShutdown(t *testing.T) {
	m, st := newManager(t)
	release := make(chan struct{})
	reached := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionSnapshotRestore, Environment: "e", Machines: []string{"web"},
		Run: func(ctx context.Context, o *Op) error {
			<-release // the part that can't be cut short
			o.Commit()
			close(reached)
			<-ctx.Done()
			return ctx.Err()
		}})
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t0 := time.Now()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	<-reached
	if d := time.Since(t0); d > 3*time.Second {
		t.Fatalf("the shutdown took %s", d)
	}
	recs, _ := st.LoadOperations()
	if len(recs) != 1 || recs[0].Operation.Status != api.OpRunning || !recs[0].Committed {
		t.Fatalf("%+v", recs)
	}

	m2 := reopen(t, st)
	var got Interrupted
	m2.SetResumeHook(func(in Interrupted) (Func, error) { got = in; return ok, nil })
	m2.Recover()
	if wait(t, m2, op.ID).Status != api.OpSucceeded || !got.Committed {
		t.Fatalf("hook saw %+v", got)
	}
}

// Being resumable is not being committed: an operation the hook took up again
// is interrupted at shutdown like any other, and unless it commits itself, the
// next start is told it hadn't, however many times it was resumed and cut off.
func TestResumingDoesNotCommitAnOperation(t *testing.T) {
	m, st := newManager(t)
	started := make(chan struct{})
	op, _ := m.Start(Spec{Action: api.ActionSnapshotSave, Environment: "e", Machines: []string{"web"}, Resumable: true,
		Run: func(ctx context.Context, o *Op) error { close(started); <-ctx.Done(); return ctx.Err() }})
	<-started
	stop := func(m *Manager) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stop(m)

	for round := 0; round < 2; round++ {
		m = reopen(t, st)
		var got Interrupted
		resumed := make(chan struct{})
		m.SetResumeHook(func(in Interrupted) (Func, error) {
			got = in
			return func(ctx context.Context, o *Op) error { close(resumed); <-ctx.Done(); return ctx.Err() }, nil
		})
		m.Recover()
		<-resumed
		if got.Committed {
			t.Fatalf("round %d: the hook was told the operation was committed", round)
		}
		stop(m)
		recs, _ := st.LoadOperations()
		if len(recs) != 1 || recs[0].Operation.ID != op.ID || recs[0].Operation.Status != api.OpRunning || recs[0].Committed {
			t.Fatalf("round %d: %+v", round, recs)
		}
		if r := m.Records(""); len(r) != 1 || r[0].Committed {
			t.Fatalf("round %d: records %+v", round, r)
		}
	}
}

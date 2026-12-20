package otlprouter

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSinks serves the machines the test says, per plugin.
type fakeSinks struct {
	mu sync.Mutex
	by map[string]map[string]map[Signal]int64 // plugin -> machine ("" = all) -> signals
}

func (f *fakeSinks) set(plugin, machine string, sigs map[Signal]int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.by == nil {
		f.by = map[string]map[string]map[Signal]int64{}
	}
	if f.by[plugin] == nil {
		f.by[plugin] = map[string]map[Signal]int64{}
	}
	f.by[plugin][machine] = sigs
}

func (f *fakeSinks) OTLPSinks(env, machine string) []Target {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Target
	for p, ms := range f.by {
		if s, ok := ms[machine]; ok {
			out = append(out, Target{Plugin: p, Signals: s})
		} else if s, ok := ms[""]; ok {
			out = append(out, Target{Plugin: p, Signals: s})
		}
	}
	return out
}

// fakeSink is the plugin service's side, as the dispatcher would answer: a status per plugin, which a test changes while it runs.
type fakeSink struct {
	mu     sync.Mutex
	got    []Delivery
	answer func(d Delivery, n int) Result // n counts the deliveries of the plugin so far, from 1
	calls  map[string]int
	hold   chan struct{} // when set, a delivery waits for it
}

func (f *fakeSink) DeliverOTLP(ctx context.Context, d Delivery) Result {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[d.Plugin]++
	n := f.calls[d.Plugin]
	hold := f.hold
	ans := f.answer
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return Result{Down: true}
		}
	}
	res := Result{Status: 200}
	if ans != nil {
		res = ans(d, n)
	}
	if res.Status >= 200 && res.Status < 300 && !res.Down && !res.Gone {
		f.mu.Lock()
		f.got = append(f.got, d)
		f.mu.Unlock()
	}
	return res
}

func (f *fakeSink) delivered() []Delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Delivery(nil), f.got...)
}

func newRouter(t *testing.T, s Sinks, d Deliverer, mod func(*Options)) *Router {
	t.Helper()
	o := Options{Linger: -1, BackoffMin: 2 * time.Millisecond, BackoffMax: 10 * time.Millisecond, MaxAge: 5 * time.Second}
	if mod != nil {
		mod(&o)
	}
	r := New(o)
	r.Bind(s, d)
	t.Cleanup(r.Close)
	return r
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func all(sigs ...Signal) map[Signal]int64 {
	m := map[Signal]int64{}
	for _, s := range sigs {
		m[s] = 1 << 20
	}
	return m
}

func statOf(r *Router, env, machine, plugin, signal string) (sent, retries, failed, dropped, expired, queued int64) {
	for _, c := range r.MachineStats(env, machine) {
		if c.Plugin == plugin && c.Signal == signal {
			return c.Sent, c.Retries, c.Failed, c.Dropped, c.Expired, c.Queued
		}
	}
	return
}

// A request goes to every enabled sink whose scope has the machine, each signal only to the sinks that take it, and to none of the others.
func TestFanOutFollowsTheScopeAndTheSignals(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs, Traces, Metrics))
	ss.set("pitot", "web", all(Logs))
	ss.set("elsewhere", "db", all(Logs, Traces, Metrics))
	fs := &fakeSink{}
	r := newRouter(t, ss, fs, nil)

	if n := r.Submit("shop", "web", "otlp", Logs, false, []byte("L1")); n != 2 {
		t.Fatalf("a logs request of web goes to imbh and pitot, not to elsewhere: queued for %d", n)
	}
	if n := r.Submit("shop", "web", "otlp", Traces, false, []byte("T1")); n != 1 {
		t.Fatalf("pitot takes no traces: %d", n)
	}
	if n := r.Submit("shop", "db", "otlp", Metrics, true, []byte(`{"m":1}`)); n != 2 {
		t.Fatalf("db is served by imbh and elsewhere: %d", n)
	}
	if n := r.Submit("shop", "other", "otlp", Logs, false, []byte("L2")); n != 1 {
		t.Fatalf("a machine none names has the sink that serves all: %d", n)
	}
	eventually(t, "six deliveries", func() bool { return len(fs.delivered()) == 6 })
	by := map[string][]string{}
	for _, d := range fs.delivered() {
		if d.Env != "shop" || d.Source != "otlp" {
			t.Fatalf("%+v", d)
		}
		by[d.Plugin] = append(by[d.Plugin], fmt.Sprintf("%s/%s/%s/%v", d.Machine, d.Signal.Name(), d.Body, d.JSON))
	}
	if len(by["imbh"]) != 4 || len(by["pitot"]) != 1 || len(by["elsewhere"]) != 1 {
		t.Fatalf("%v", by)
	}
	if !r.HasSink("shop", "web") || !r.HasSink("shop", "none") {
		t.Fatal("HasSink: the sink that serves all machines serves a machine nobody named")
	}
}

func TestNoSinkMeansNothingIsQueuedAndNothingCounted(t *testing.T) {
	r := newRouter(t, &fakeSinks{}, &fakeSink{}, nil)
	if n := r.Submit("shop", "web", "otlp", Logs, false, []byte("x")); n != 0 {
		t.Fatal(n)
	}
	if r.HasSink("shop", "web") {
		t.Fatal("a sink where there is none")
	}
	if len(r.MachineStats("shop", "web")) != 0 || r.Limited("shop", "web") != 0 {
		t.Fatal("counters for nothing")
	}
	// Before the plugin service is bound the router has no sinks either.
	r2 := New(Options{})
	defer r2.Close()
	if r2.Submit("shop", "web", "otlp", Logs, false, []byte("x")) != 0 || r2.HasSink("shop", "web") {
		t.Fatal("an unbound router has sinks")
	}
}

// What the application sent is what the sink gets, byte for byte, whatever the bytes are: the daemon reads none. Protobuf requests of one machine and
// signal may be joined (their concatenation, in order); JSON requests never are; machines and signals are never mixed.
func TestHostileBytesAreForwardedUnread(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs, Traces, Metrics))
	fs := &fakeSink{}
	r := newRouter(t, ss, fs, func(o *Options) { o.Linger = 20 * time.Millisecond; o.QueueItems = 1000 })
	rng := rand.New(rand.NewSource(7))
	type stream struct {
		machine string
		sig     Signal
		json    bool
	}
	sent := map[stream][]byte{}
	var singles [][]byte
	machines := []string{"a", "b", "c"}
	sigs := []Signal{Logs, Traces, Metrics}
	for i := 0; i < 300; i++ {
		body := make([]byte, rng.Intn(600))
		rng.Read(body) // protobuf-looking or not, truncated, with every byte value: it is never decoded
		if i%7 == 0 {
			body = append([]byte(`{"resourceLogs":[`), body...) // JSON that is not
		}
		st := stream{machines[rng.Intn(3)], sigs[rng.Intn(3)], i%5 == 0}
		sent[st] = append(sent[st], body...)
		if st.json {
			singles = append(singles, body)
		}
		if n := r.Submit("shop", st.machine, "otlp", st.sig, st.json, body); n != 1 {
			t.Fatal(n)
		}
	}
	eventually(t, "everything delivered", func() bool {
		var n int64
		for _, m := range machines {
			for _, c := range r.MachineStats("shop", m) {
				n += c.Sent
			}
		}
		return n == 300
	})
	got := map[stream][]byte{}
	var jsonBodies [][]byte
	for _, d := range fs.delivered() {
		st := stream{d.Machine, d.Signal, d.JSON}
		got[st] = append(got[st], d.Body...)
		if d.JSON {
			if d.Requests != 1 {
				t.Fatalf("a JSON request was joined to others: %d", d.Requests)
			}
			jsonBodies = append(jsonBodies, d.Body)
		}
	}
	for st, want := range sent {
		if !bytes.Equal(got[st], want) {
			t.Errorf("%+v: the bytes that arrived are not the bytes that were sent (%d, want %d)", st, len(got[st]), len(want))
		}
	}
	if len(jsonBodies) != len(singles) {
		t.Fatalf("%d JSON deliveries for %d requests", len(jsonBodies), len(singles))
	}
	joined := 0
	for _, d := range fs.delivered() {
		if d.Requests > 1 {
			joined++
		}
	}
	if joined == 0 {
		t.Fatal("nothing was joined: the batching does not work")
	}
}

// The router has no decoder in it: neither a protobuf or JSON package, nor the intake that rebuilds requests.
func TestTheRouterImportsNoDecoder(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			for _, bad := range []string{"encoding/json", "encoding/xml", "google.golang.org/protobuf", "go.opentelemetry.io", "internal/otlpintake", "internal/logintake", "gopkg.in/yaml"} {
				if strings.Contains(p, bad) {
					t.Errorf("%s imports %s: the daemon parses no guest bytes", f, p)
				}
			}
		}
	}
}

// A request is joined only up to what the endpoint takes, and one over it can't be delivered at all.
func TestTheEndpointsLimitBoundsBatchesAndRequests(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", map[Signal]int64{Logs: 100})
	fs := &fakeSink{}
	r := newRouter(t, ss, fs, func(o *Options) { o.Linger = 30 * time.Millisecond })
	for i := 0; i < 6; i++ {
		r.Submit("shop", "web", "otlp", Logs, false, bytes.Repeat([]byte{byte('a' + i)}, 40))
	}
	if n := r.Submit("shop", "web", "otlp", Logs, false, make([]byte, 101)); n != 0 {
		t.Fatalf("a request over the endpoint's limit was queued: %d", n)
	}
	eventually(t, "six requests", func() bool { s, _, _, _, _, _ := statOf(r, "shop", "web", "imbh", "logs"); return s == 6 })
	for _, d := range fs.delivered() {
		if len(d.Body) > 100 {
			t.Fatalf("a delivery of %d bytes to an endpoint that takes 100", len(d.Body))
		}
	}
	_, _, failed, _, _, _ := statOf(r, "shop", "web", "imbh", "logs")
	if failed != 1 {
		t.Fatalf("the oversize request is counted as failed: %d", failed)
	}
	var last string
	for _, c := range r.MachineStats("shop", "web") {
		last = c.LastError
	}
	if !strings.Contains(last, "larger than the plugin's endpoint takes") {
		t.Fatal(last)
	}
}

// A request that is over the daemon's caps is not passed on (and counted); the machine's rate is the agent's with slack.
func TestRequestsOverTheCapsAreLimited(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", map[Signal]int64{Logs: 0})
	fs := &fakeSink{hold: make(chan struct{})}
	defer close(fs.hold)
	r := newRouter(t, ss, fs, func(o *Options) { o.QueueBytes, o.QueueItems = 1<<30, 100000 })
	if n := r.Submit("shop", "web", "otlp", Logs, false, make([]byte, MaxBody+1)); n != 0 || r.Limited("shop", "web") != 1 {
		t.Fatalf("a request over 4 MiB: %d, limited %d", n, r.Limited("shop", "web"))
	}
	ok := 0
	for i := 0; i < 400; i++ {
		ok += r.Submit("shop", "web", "otlp", Logs, false, []byte("x"))
	}
	if ok < 240 || ok > 270 {
		t.Fatalf("the burst is 250 requests: %d were taken", ok)
	}
	if r.Limited("shop", "web") != int64(1+400-ok) {
		t.Fatalf("limited %d, taken %d", r.Limited("shop", "web"), ok)
	}
	// Another machine has a rate of its own.
	if r.Submit("shop", "db", "otlp", Logs, false, []byte("x")) != 1 {
		t.Fatal("a machine's rate is its own")
	}
}

// When a sink is behind, its queue is bounded: the oldest request of the machine that has the most waiting is left out and counted, and another sink
// is not held back.
func TestAFullQueueDropsTheNoisiestMachinesOldestAndOtherSinksAreNotHeldBack(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("slow", "", all(Logs))
	ss.set("quick", "", all(Logs))
	hold := make(chan struct{})
	fs := &fakeSink{answer: func(d Delivery, n int) Result { return Result{Status: 200} }}
	slow := delivererFunc(func(ctx context.Context, d Delivery) Result {
		if d.Plugin == "slow" {
			select {
			case <-hold:
			case <-ctx.Done():
				return Result{Down: true}
			}
		}
		return fs.DeliverOTLP(ctx, d)
	})
	r := newRouter(t, ss, slow, func(o *Options) { o.QueueItems = 5 })
	// One request of web is taken by the slow sink's worker and held; then the queue fills.
	r.Submit("shop", "web", "otlp", Logs, false, []byte("w0"))
	eventually(t, "the first request in flight", func() bool {
		_, _, _, _, _, q := statOf(r, "shop", "web", "slow", "logs")
		r.mu.Lock()
		defer r.mu.Unlock()
		qq := r.qs[qkey{"shop", "slow"}]
		return q == 1 && qq != nil && qq.inflItem == 1 && len(qq.items) == 0
	})
	for i := 1; i <= 3; i++ {
		r.Submit("shop", "web", "otlp", Logs, false, []byte(fmt.Sprintf("w%d", i)))
	}
	r.Submit("shop", "db", "otlp", Logs, false, []byte("d1")) // 1 in flight + 4 waiting: full
	r.Submit("shop", "db", "otlp", Logs, false, []byte("d2")) // pushes one out: web has the most waiting (3 against 1)
	_, _, _, droppedWeb, _, _ := statOf(r, "shop", "web", "slow", "logs")
	_, _, _, droppedDB, _, _ := statOf(r, "shop", "db", "slow", "logs")
	if droppedWeb != 1 || droppedDB != 0 {
		t.Fatalf("dropped: web %d, db %d (the machine with the most waiting loses its oldest)", droppedWeb, droppedDB)
	}
	eventually(t, "the quick sink has everything", func() bool {
		s1, _, _, _, _, _ := statOf(r, "shop", "web", "quick", "logs")
		s2, _, _, _, _, _ := statOf(r, "shop", "db", "quick", "logs")
		return s1 == 4 && s2 == 2
	})
	_, _, _, dq, _, _ := statOf(r, "shop", "web", "quick", "logs")
	if dq != 0 {
		t.Fatal("the quick sink dropped something because the slow one is behind")
	}
	close(hold)
	eventually(t, "the slow sink catches up", func() bool {
		s1, _, _, _, _, q1 := statOf(r, "shop", "web", "slow", "logs")
		s2, _, _, _, _, q2 := statOf(r, "shop", "db", "slow", "logs")
		return s1 == 3 && s2 == 2 && q1 == 0 && q2 == 0
	})
	for _, c := range r.PluginStats("shop", "slow") {
		if c.Machine == "web" && (c.Dropped != 1 || c.Sent != 3) {
			t.Fatalf("%+v", c)
		}
	}
}

type delivererFunc func(ctx context.Context, d Delivery) Result

func (f delivererFunc) DeliverOTLP(ctx context.Context, d Delivery) Result { return f(ctx, d) }

// 429, 503 and a plugin that is down are tried again, with a backoff, and nothing is lost meanwhile.
func TestRetriesFor429And503AndPluginDown(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{answer: func(d Delivery, n int) Result {
		switch n {
		case 1:
			return Result{Status: 429, RetryAfter: time.Millisecond}
		case 2:
			return Result{Status: 503}
		case 3:
			return Result{Down: true, Err: "the plugin imbh is starting"}
		}
		return Result{Status: 200}
	}}
	r := newRouter(t, ss, fs, nil)
	r.Submit("shop", "web", "otlp", Logs, false, []byte("keep me"))
	eventually(t, "the request taken", func() bool { s, _, _, _, _, _ := statOf(r, "shop", "web", "imbh", "logs"); return s == 1 })
	_, retries, failed, _, _, queued := statOf(r, "shop", "web", "imbh", "logs")
	if retries != 3 || failed != 0 || queued != 0 {
		t.Fatalf("retries %d failed %d queued %d", retries, failed, queued)
	}
	d := fs.delivered()
	if len(d) != 1 || string(d[0].Body) != "keep me" {
		t.Fatalf("%+v", d)
	}
	for _, c := range r.MachineStats("shop", "web") {
		if !strings.Contains(c.LastError, "starting") || c.LastAt == nil || c.Bytes != 7 {
			t.Fatalf("%+v", c)
		}
	}
}

func TestAnAnswerThatRefusesForGoodIsFailedAndNotRetried(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{answer: func(d Delivery, n int) Result { return Result{Status: 401} }}
	r := newRouter(t, ss, fs, nil)
	r.Submit("shop", "web", "otlp", Logs, false, []byte("x"))
	eventually(t, "failed", func() bool { _, _, f, _, _, _ := statOf(r, "shop", "web", "imbh", "logs"); return f == 1 })
	time.Sleep(20 * time.Millisecond)
	fs.mu.Lock()
	n := fs.calls["imbh"]
	fs.mu.Unlock()
	if n != 1 {
		t.Fatalf("a 401 was tried %d times", n)
	}
	// A plugin that is not a sink for the machine any more drops its queue.
	fs.answer = func(d Delivery, n int) Result { return Result{Gone: true, Err: "the plugin is turned off"} }
	r.Submit("shop", "web", "otlp", Logs, false, []byte("y"))
	eventually(t, "gone", func() bool { _, _, f, _, _, q := statOf(r, "shop", "web", "imbh", "logs"); return f == 2 && q == 0 })
}

// A joined delivery that the sink calls malformed is sent again request by request, and only the bad one is lost.
func TestAMalformedJoinedDeliveryIsSplit(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{answer: func(d Delivery, n int) Result {
		if bytes.Contains(d.Body, []byte("BAD")) {
			return Result{Status: 400}
		}
		return Result{Status: 200}
	}}
	r := newRouter(t, ss, fs, func(o *Options) { o.Linger = 40 * time.Millisecond })
	for _, b := range []string{"good1", "BAD", "good2"} {
		r.Submit("shop", "web", "otlp", Logs, false, []byte(b))
	}
	eventually(t, "all settled", func() bool {
		s, _, f, _, _, q := statOf(r, "shop", "web", "imbh", "logs")
		return s == 2 && f == 1 && q == 0
	})
	var got []string
	for _, d := range fs.delivered() {
		got = append(got, string(d.Body))
	}
	if strings.Join(got, ",") != "good1,good2" {
		t.Fatalf("%v", got)
	}
}

// A request that waits longer than the limit for a sink that is away is dropped and counted as expired.
func TestRequestsAgeOut(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{answer: func(d Delivery, n int) Result { return Result{Down: true, Err: "the plugin imbh is stopped"} }}
	r := newRouter(t, ss, fs, func(o *Options) { o.MaxAge = 60 * time.Millisecond })
	r.Submit("shop", "web", "otlp", Logs, false, []byte("x"))
	eventually(t, "expired", func() bool { _, _, _, _, e, q := statOf(r, "shop", "web", "imbh", "logs"); return e == 1 && q == 0 })
	_, retries, _, _, _, _ := statOf(r, "shop", "web", "imbh", "logs")
	if retries == 0 {
		t.Fatal("it was not tried while it waited")
	}
	// The sink comes back: later requests are delivered.
	fs.mu.Lock()
	fs.answer = nil
	fs.mu.Unlock()
	r.Submit("shop", "web", "otlp", Logs, false, []byte("y"))
	eventually(t, "sent", func() bool { s, _, _, _, _, _ := statOf(r, "shop", "web", "imbh", "logs"); return s == 1 })
}

func TestForgetDropsAMachinesQueueAndCounters(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{hold: make(chan struct{})}
	r := newRouter(t, ss, fs, nil)
	for i := 0; i < 4; i++ {
		r.Submit("shop", "web", "otlp", Logs, false, []byte("x"))
	}
	r.Submit("shop", "db", "otlp", Logs, false, []byte("y"))
	r.Forget("shop", "web")
	if len(r.MachineStats("shop", "web")) != 0 {
		t.Fatal("counters of a destroyed machine")
	}
	close(fs.hold)
	eventually(t, "db delivered", func() bool { s, _, _, _, _, _ := statOf(r, "shop", "db", "imbh", "logs"); return s == 1 })
	if len(r.MachineStats("shop", "web")) != 0 {
		t.Fatalf("a request in flight resurrected the counters: %+v", r.MachineStats("shop", "web"))
	}
}

func TestCloseStopsTheWorkersWithRequestsStillQueued(t *testing.T) {
	ss := &fakeSinks{}
	ss.set("imbh", "", all(Logs))
	fs := &fakeSink{hold: make(chan struct{})}
	r := New(Options{Linger: -1})
	r.Bind(ss, fs)
	for i := 0; i < 10; i++ {
		r.Submit("shop", "web", "otlp", Logs, false, []byte("x"))
	}
	done := make(chan struct{})
	go func() { r.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a sink that never answers")
	}
	if r.Submit("shop", "web", "otlp", Logs, false, []byte("x")) != 0 {
		t.Fatal("a closed router takes requests")
	}
}

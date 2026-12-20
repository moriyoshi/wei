// Package otlprouter is the daemon's router of OpenTelemetry to the sinks of an environment (.agents/docs/design/observability-plugins.md, "O1 as
// built"). A guest agent hands the daemon the body of each OTLP/HTTP request an application made; the router queues it for every OTLP sink plugin
// that serves the machine and has the plugin service deliver it.
//
// The rule of this package is that the daemon parses no guest bytes: it never decodes a payload, neither protobuf nor JSON, and never reads a field
// of it (a test checks that the package imports no decoder). What it applies is what needs no reading: caps on a request's size and on a machine's
// rate in bytes and requests, a bounded queue for each sink, an age limit, and counters. Where the machine and the environment come from is the
// connection, and travels beside the payload in headers (Wei-Environment, Wei-Machine, Wei-Log-Source) that the plugin service sets; the sink
// is the parser, and it stamps them and drops what the guest wrote under `wei.`.
//
// Batching is done without decoding too. An OTLP/HTTP request in protobuf is one message whose only field is the repeated `resource_logs`,
// `resource_spans` or `resource_metrics`, and the protobuf wire format defines the concatenation of two serialized messages as their merge, in
// which repeated fields append: so the bodies of several protobuf requests of one machine and one signal are joined by plain concatenation and
// the sink reads one request. JSON requests are not joined (they are delivered one by one). A joined delivery that the sink refuses as malformed
// (400, 415, 422) is delivered again request by request, so that one hostile request of a machine does not take its honest neighbours with it.
package otlprouter

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Signal is the byte that names a signal on the agent's stream.
type Signal byte

// The signals, as the agent names them.
const (
	Logs    Signal = 'L'
	Traces  Signal = 'T'
	Metrics Signal = 'M'
)

// Name is the signal's name in the API.
func (s Signal) Name() string {
	switch s {
	case Logs:
		return api.TelemetrySignalLogs
	case Traces:
		return api.TelemetrySignalTraces
	case Metrics:
		return api.TelemetrySignalMetrics
	}
	return "unknown"
}

// Limits of the router, and the defaults of its options.
const (
	// MaxBody is the most a request may be (the agent's frame limit).
	MaxBody = 4 << 20
	// Rates per machine, with the slack that the agent's own limits (1 MiB and 100 requests a second) leave an honest agent: the daemon does not drop what the agent let through.
	bytesPerSecond = 1.25 * (1 << 20)
	bytesBurst     = 1.25 * (8 << 20)
	reqPerSecond   = 125
	reqBurst       = 250

	defaultQueueBytes = 8 << 20
	defaultQueueItems = 256
	defaultMaxAge     = 2 * time.Minute
	defaultBatchBytes = 1 << 20
	defaultLinger     = 250 * time.Millisecond
	defaultBackoffMin = 500 * time.Millisecond
	defaultBackoffMax = 30 * time.Second
	defaultIdleExit   = 5 * time.Minute
)

// Target is a sink plugin that serves a machine: the signals it takes, with the most bytes the endpoint of each takes in one request.
type Target struct {
	Plugin  string
	Signals map[Signal]int64
}

// Sinks says which sinks serve a machine now: the plugins of the environment that are on, that are sinks, whose OTLP permission a person accepted
// and whose machine scope has the machine. The plugin service is it.
type Sinks interface {
	OTLPSinks(env, machine string) []Target
}

// Delivery is one call to a sink: the body is protobuf, or JSON when JSON is set, and is bytes the guest wrote.
type Delivery struct {
	Env, Plugin, Machine string
	// Source is the value of Wei-Log-Source (`otlp`).
	Source string
	Signal Signal
	JSON   bool
	Body   []byte
	// Requests is how many of an application's requests the body joins.
	Requests int
}

// Result is how a delivery went, in what the router needs to decide.
type Result struct {
	// Status is the sink's answer (0 when it did not answer).
	Status int
	// Down: the plugin was not there to be asked (stopped, starting, the call given up). It is tried again.
	Down bool
	// Gone: the plugin is not a sink for the machine any more (turned off, its permission or scope changed): the request is dropped.
	Gone bool
	// RetryAfter is the sink's Retry-After, when it gave one in seconds.
	RetryAfter time.Duration
	// Err says in words what went wrong, for the counters.
	Err string
}

// Deliverer makes the call to the sink. The plugin service is it.
type Deliverer interface {
	DeliverOTLP(ctx context.Context, d Delivery) Result
}

// Options of a router. Zero values are the defaults.
type Options struct {
	Log *slog.Logger
	Now func() time.Time
	// QueueBytes and QueueItems bound each sink's queue (the requests waiting and the batch being delivered).
	QueueBytes int64
	QueueItems int
	// MaxAge is how long a request may wait for a sink before it is dropped and counted as expired.
	MaxAge time.Duration
	// BatchBytes is the most a joined delivery is (and the endpoint's own limit, if less).
	BatchBytes int
	// Linger is how long a queue waits for more requests to join before delivering; negative is none.
	Linger time.Duration
	// BackoffMin and BackoffMax bound the wait between tries of a delivery that was not taken.
	BackoffMin, BackoffMax time.Duration
	// IdleExit is how long a queue's worker waits with nothing to do before it ends.
	IdleExit time.Duration
}

func (o *Options) defaults() {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.QueueBytes <= 0 {
		o.QueueBytes = defaultQueueBytes
	}
	if o.QueueItems <= 0 {
		o.QueueItems = defaultQueueItems
	}
	if o.MaxAge <= 0 {
		o.MaxAge = defaultMaxAge
	}
	if o.BatchBytes <= 0 {
		o.BatchBytes = defaultBatchBytes
	}
	if o.Linger == 0 {
		o.Linger = defaultLinger
	}
	if o.BackoffMin <= 0 {
		o.BackoffMin = defaultBackoffMin
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = defaultBackoffMax
	}
	if o.BackoffMax < o.BackoffMin {
		o.BackoffMax = o.BackoffMin
	}
	if o.IdleExit <= 0 {
		o.IdleExit = defaultIdleExit
	}
}

type mkey struct{ env, machine string }
type qkey struct{ env, plugin string }
type skey struct {
	env, machine, plugin string
	sig                  Signal
}

type counters struct {
	sent, retries, failed, dropped, expired, bytes, queued int64
	lastErr                                                string
	lastAt                                                 time.Time
}

type item struct {
	machine, source string
	sig             Signal
	json            bool
	// solo: deliver alone (a joined delivery that was refused as malformed is split).
	solo bool
	body []byte
	at   time.Time
	max  int64 // the most bytes the endpoint takes
}

func (it *item) joinable(o *item) bool {
	return !it.json && !o.json && !it.solo && !o.solo && it.machine == o.machine && it.source == o.source && it.sig == o.sig
}

type queue struct {
	key      qkey
	items    []*item
	bytes    int64 // of items
	inflight int64 // bytes of the delivery being made (or retried)
	inflItem int   // requests of it
	perMach  map[string]int64
	wake     chan struct{}
	running  bool
}

type limiter struct {
	bytes, reqs float64
	at          time.Time
}

// Router is the router. It is safe for concurrent use.
type Router struct {
	o   Options
	ctx context.Context
	end context.CancelFunc
	wg  sync.WaitGroup

	mu      sync.Mutex
	sinks   Sinks
	del     Deliverer
	qs      map[qkey]*queue
	lims    map[mkey]*limiter
	limited map[mkey]int64
	stats   map[skey]*counters
	closed  bool
}

// New makes a router with no sinks: Bind gives it the plugin service, which is made after it.
func New(o Options) *Router {
	o.defaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &Router{o: o, ctx: ctx, end: cancel, qs: map[qkey]*queue{}, lims: map[mkey]*limiter{}, limited: map[mkey]int64{}, stats: map[skey]*counters{}}
}

// Bind says who knows the sinks and who delivers. Before it there are no sinks.
func (r *Router) Bind(s Sinks, d Deliverer) {
	r.mu.Lock()
	r.sinks, r.del = s, d
	r.mu.Unlock()
}

// Close stops the workers; what is queued is lost (it is a memory queue, as the agent's is).
func (r *Router) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.mu.Unlock()
	r.end()
	r.wg.Wait()
}

func (r *Router) targets(env, machine string) []Target {
	r.mu.Lock()
	s := r.sinks
	r.mu.Unlock()
	if s == nil {
		return nil
	}
	return s.OTLPSinks(env, machine)
}

// HasSink says whether any sink serves the machine now, for any signal: whether what the machine sends has somewhere to go.
func (r *Router) HasSink(env, machine string) bool {
	for _, t := range r.targets(env, machine) {
		if len(t.Signals) > 0 {
			return true
		}
	}
	return false
}

func (r *Router) stat(env, machine, plugin string, sig Signal) *counters {
	k := skey{env, machine, plugin, sig}
	c := r.stats[k]
	if c == nil {
		c = &counters{}
		r.stats[k] = c
	}
	return c
}

// statOf is the counters of a request that was queued: when the machine was forgotten meanwhile there are none to keep, and what is counted
// goes nowhere. r.mu is held.
func (r *Router) statOf(env, machine, plugin string, sig Signal) *counters {
	if c := r.stats[skey{env, machine, plugin, sig}]; c != nil {
		return c
	}
	return &counters{}
}

// admit applies the machine's rate to one request of n bytes (the agent's limits with some slack; the same for every sink, so that a request is
// counted once).
func (r *Router) admit(env, machine string, n int) bool {
	now := r.o.Now()
	k := mkey{env, machine}
	l := r.lims[k]
	if l == nil {
		l = &limiter{bytes: bytesBurst, reqs: reqBurst, at: now}
		r.lims[k] = l
	}
	if dt := now.Sub(l.at).Seconds(); dt > 0 {
		l.bytes = math.Min(bytesBurst, l.bytes+dt*bytesPerSecond)
		l.reqs = math.Min(reqBurst, l.reqs+dt*reqPerSecond)
		l.at = now
	}
	if l.reqs < 1 || l.bytes < float64(n) {
		return false
	}
	l.reqs--
	l.bytes -= float64(n)
	return true
}

// Submit queues one request of a machine for every sink that serves it and takes the signal, and returns how many it queued it for. body is the
// bytes of the application's request and is not read: it must not be changed afterwards. source is the value of Wei-Log-Source.
func (r *Router) Submit(env, machine, source string, sig Signal, isJSON bool, body []byte) int {
	var ts []Target
	for _, t := range r.targets(env, machine) {
		if _, ok := t.Signals[sig]; ok {
			ts = append(ts, t)
		}
	}
	if len(ts) == 0 {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.del == nil {
		return 0
	}
	if len(body) > MaxBody || !r.admit(env, machine, len(body)) {
		r.limited[mkey{env, machine}]++
		return 0
	}
	now := r.o.Now()
	n := 0
	for _, t := range ts {
		max := t.Signals[sig]
		c := r.stat(env, machine, t.Plugin, sig)
		if max > 0 && int64(len(body)) > max {
			c.failed++
			c.lastErr = "a request of " + sizeText(len(body)) + " is larger than the plugin's endpoint takes (" + sizeText(int(max)) + ")"
			continue
		}
		q := r.qs[qkey{env, t.Plugin}]
		if q == nil {
			q = &queue{key: qkey{env, t.Plugin}, perMach: map[string]int64{}, wake: make(chan struct{}, 1)}
			r.qs[q.key] = q
		}
		it := &item{machine: machine, source: source, sig: sig, json: isJSON, body: body, at: now, max: max}
		if !r.enqueue(q, it, c) {
			continue
		}
		n++
		if !q.running {
			q.running = true
			r.wg.Add(1)
			go r.work(q)
		}
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
	return n
}

func sizeText(n int) string {
	switch {
	case n >= 1<<20:
		return itoa(n>>20) + " MiB"
	case n >= 1<<10:
		return itoa(n>>10) + " KiB"
	}
	return itoa(n) + " bytes"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// enqueue puts the item in the queue within its bounds: when the queue is full the oldest request of the machine that has the most waiting is
// dropped (a noisy machine does not push out a quiet one's), and counted for that machine. It returns false when the item itself did not fit.
// r.mu is held.
func (r *Router) enqueue(q *queue, it *item, c *counters) bool {
	size := int64(len(it.body))
	for q.bytes+q.inflight+size > r.o.QueueBytes || len(q.items)+q.inflItem+1 > r.o.QueueItems {
		if len(q.items) == 0 {
			c.dropped++
			c.lastErr = "the queue is full: a request was left out"
			return false
		}
		r.dropFor(q, r.heaviest(q))
	}
	q.items = append(q.items, it)
	q.bytes += size
	q.perMach[it.machine] += size
	r.stat(q.key.env, it.machine, q.key.plugin, it.sig).queued++
	return true
}

// heaviest is the machine with the most bytes waiting in the queue.
func (r *Router) heaviest(q *queue) string {
	var best string
	var most int64 = -1
	for m, n := range q.perMach {
		if n > most || n == most && m < best {
			best, most = m, n
		}
	}
	return best
}

// dropFor drops the oldest waiting request of a machine, counted as dropped. r.mu is held.
func (r *Router) dropFor(q *queue, machine string) {
	i := slices.IndexFunc(q.items, func(it *item) bool { return it.machine == machine })
	if i < 0 {
		i = 0
	}
	it := q.items[i]
	q.items = slices.Delete(q.items, i, i+1)
	r.release(q, it)
	c := r.statOf(q.key.env, it.machine, q.key.plugin, it.sig)
	c.queued--
	c.dropped++
	c.lastErr = "the queue was full: the oldest request of the machine was left out"
}

// release takes the item's bytes out of the queue's figures. r.mu is held.
func (r *Router) release(q *queue, it *item) {
	n := int64(len(it.body))
	q.bytes -= n
	if q.perMach[it.machine] -= n; q.perMach[it.machine] <= 0 {
		delete(q.perMach, it.machine)
	}
}

// Forget drops what is queued for a machine that was destroyed, and its counters.
func (r *Router) Forget(env, machine string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.qs {
		if q.key.env != env {
			continue
		}
		q.items = slices.DeleteFunc(q.items, func(it *item) bool {
			if it.machine != machine {
				return false
			}
			r.release(q, it)
			return true
		})
	}
	for k := range r.stats {
		if k.env == env && k.machine == machine {
			delete(r.stats, k)
		}
	}
	delete(r.lims, mkey{env, machine})
	delete(r.limited, mkey{env, machine})
}

// Limited is how many requests of the machine the router left out for its caps (size, rate) since the daemon started.
func (r *Router) Limited(env, machine string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limited[mkey{env, machine}]
}

// MachineStats are the counters of a machine, for each sink and signal, sorted.
func (r *Router) MachineStats(env, machine string) []api.TelemetrySinkCounters {
	return r.collect(func(k skey) bool { return k.env == env && k.machine == machine })
}

// PluginStats are the counters of a sink plugin, for each machine and signal, sorted.
func (r *Router) PluginStats(env, plugin string) []api.TelemetrySinkCounters {
	return r.collect(func(k skey) bool { return k.env == env && k.plugin == plugin })
}

func (r *Router) collect(keep func(skey) bool) []api.TelemetrySinkCounters {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []api.TelemetrySinkCounters
	for k, c := range r.stats {
		if !keep(k) {
			continue
		}
		v := api.TelemetrySinkCounters{Plugin: k.plugin, Machine: k.machine, Signal: k.sig.Name(), Sent: c.sent, Retries: c.retries, Failed: c.failed,
			Dropped: c.dropped, Expired: c.expired, Bytes: c.bytes, Queued: c.queued, LastError: c.lastErr}
		if !c.lastAt.IsZero() {
			t := c.lastAt
			v.LastAt = &t
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Plugin != b.Plugin {
			return a.Plugin < b.Plugin
		}
		if a.Machine != b.Machine {
			return a.Machine < b.Machine
		}
		return a.Signal < b.Signal
	})
	return out
}

// Package otlp is the guest agent's OTLP/HTTP receiver: applications in the machine send
// OpenTelemetry logs, traces and metrics to 127.0.0.1:4318, and the agent hands the bytes to the host.
//
// The agent does not decode protobuf: that keeps it small, and the host has to decode anyway, since a
// guest is not trusted. What it does is only what protects the machine and the connection: the
// method, the path and the content type, the size of a body (also after gzip), a rate, and a
// bounded queue that drops and counts when the host is slower than the application.
package otlp

import (
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Addr is where applications send telemetry: the port of OTLP/HTTP, on the machine's loopback.
const Addr = "127.0.0.1:4318"

// Signals, as the byte that names them on the stream to the host.
const (
	Logs    byte = 'L'
	Traces  byte = 'T'
	Metrics byte = 'M'
)

// Paths of OTLP/HTTP.
var paths = map[string]byte{"/v1/logs": Logs, "/v1/traces": Traces, "/v1/metrics": Metrics}

// Limits bound what the receiver takes. Zero values mean the defaults.
type Limits struct {
	MaxBody    int     // bytes of a request after decompression
	QueueBytes int     // bytes waiting for the host
	QueueItems int     // requests waiting for the host
	BytesRate  float64 // bytes a second
	BytesBurst float64
	ReqRate    float64 // requests a second
	ReqBurst   float64
	InFlight   int // requests being read at once
}

// Defaults of the limits.
const (
	DefaultMaxBody    = 2 << 20
	DefaultQueueBytes = 8 << 20
	DefaultQueueItems = 256
	DefaultBytesRate  = 1 << 20
	DefaultBytesBurst = 8 << 20
	DefaultReqRate    = 100
	DefaultReqBurst   = 200
	DefaultInFlight   = 8
)

func (l Limits) withDefaults() Limits {
	d := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	f := func(v *float64, def float64) {
		if *v <= 0 {
			*v = def
		}
	}
	d(&l.MaxBody, DefaultMaxBody)
	d(&l.QueueBytes, DefaultQueueBytes)
	d(&l.QueueItems, DefaultQueueItems)
	d(&l.InFlight, DefaultInFlight)
	f(&l.BytesRate, DefaultBytesRate)
	f(&l.BytesBurst, DefaultBytesBurst)
	f(&l.ReqRate, DefaultReqRate)
	f(&l.ReqBurst, DefaultReqBurst)
	return l
}

// Item is one request taken: what the host gets.
type Item struct {
	Signal byte
	JSON   bool // the body is OTLP/JSON; else protobuf
	Body   []byte
}

// Drops counts what the receiver refused, by reason.
type Drops struct {
	Rate   int64 `json:"rate,omitempty"`   // over the rate: 429
	Queue  int64 `json:"queue,omitempty"`  // the host is behind: 503
	Size   int64 `json:"size,omitempty"`   // a body over the limit: 413
	Format int64 `json:"format,omitempty"` // an unsupported content type or encoding, a bad body: 4xx
	Busy   int64 `json:"busy,omitempty"`   // too many requests at once: 503
}

// IsZero says nothing was dropped.
func (d Drops) IsZero() bool { return d == Drops{} }

// Receiver is the HTTP side and the queue.
type Receiver struct {
	lim Limits
	now func() time.Time

	mu       sync.Mutex
	cond     *sync.Cond
	q        []Item
	qBytes   int
	closed   bool
	bytes    bucket
	reqs     bucket
	inflight chan struct{}

	rate, queue, size, format, busy atomic.Int64
	accepted                        atomic.Int64
	acceptedBytes                   atomic.Int64
}

// New makes a receiver with the limits.
func New(l Limits) *Receiver {
	l = l.withDefaults()
	r := &Receiver{lim: l, now: time.Now, inflight: make(chan struct{}, l.InFlight)}
	r.cond = sync.NewCond(&r.mu)
	t := r.now()
	r.bytes = bucket{tokens: l.BytesBurst, rate: l.BytesRate, burst: l.BytesBurst, last: t}
	r.reqs = bucket{tokens: l.ReqBurst, rate: l.ReqRate, burst: l.ReqBurst, last: t}
	return r
}

type bucket struct {
	tokens, rate, burst float64
	last                time.Time
}

func (b *bucket) take(n float64, now time.Time) bool {
	if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.tokens = min(b.burst, b.tokens+dt*b.rate)
		b.last = now
	}
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

// Drops is what was refused so far. Reset says to start counting again (the stream sends the difference).
func (r *Receiver) Drops() Drops {
	return Drops{Rate: r.rate.Load(), Queue: r.queue.Load(), Size: r.size.Load(), Format: r.format.Load(), Busy: r.busy.Load()}
}

// Accepted is the requests and bytes taken so far.
func (r *Receiver) Accepted() (requests, bytes int64) {
	return r.accepted.Load(), r.acceptedBytes.Load()
}

// Next waits for the next item; false when the receiver is closed and the queue is empty.
func (r *Receiver) Next() (Item, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.q) == 0 {
		if r.closed {
			return Item{}, false
		}
		r.cond.Wait()
	}
	it := r.q[0]
	r.q[0] = Item{}
	r.q = r.q[1:]
	r.qBytes -= len(it.Body)
	return it, true
}

// Close ends Next once the queue is empty, and makes the handler refuse.
func (r *Receiver) Close() {
	r.mu.Lock()
	r.closed = true
	r.cond.Broadcast()
	r.mu.Unlock()
}

// Server is the HTTP server of the receiver. Serve it on loopback listeners only.
func (r *Receiver) Server() *http.Server {
	return &http.Server{
		Handler:           http.HandlerFunc(r.handle),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// Listen opens the loopback listeners: IPv4 is required, IPv6 is tried (a client that says "localhost" may
// ask ::1 first). addr is Addr, or another for a test.
func Listen(addr string) ([]net.Listener, error) {
	l4, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, err
	}
	out := []net.Listener{l4}
	_, port, _ := net.SplitHostPort(l4.Addr().String())
	if host, _, _ := net.SplitHostPort(addr); host == "127.0.0.1" {
		if l6, err := net.Listen("tcp6", net.JoinHostPort("::1", port)); err == nil {
			out = append(out, l6)
		}
	}
	return out, nil
}

func (r *Receiver) reply(w http.ResponseWriter, code int, ct string, text string) {
	if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	if ct == "application/json" {
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(code)
		if code == http.StatusOK {
			_, _ = io.WriteString(w, "{}")
		} else {
			_, _ = io.WriteString(w, `{"code":`+strconv.Itoa(code)+`,"message":`+strconv.Quote(text)+`}`)
		}
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if code == http.StatusOK {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(code)
	if code != http.StatusOK {
		_, _ = io.WriteString(w, text+"\n")
	}
}

func (r *Receiver) handle(w http.ResponseWriter, req *http.Request) {
	sig, ok := paths[req.URL.Path]
	if !ok {
		http.NotFound(w, req)
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "OTLP/HTTP is POST", http.StatusMethodNotAllowed)
		return
	}
	mt, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	var isJSON bool
	switch mt {
	case "application/x-protobuf", "application/protobuf":
	case "application/json":
		isJSON = true
	default:
		r.format.Add(1)
		http.Error(w, "the content type must be application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
		return
	}
	ct := "application/x-protobuf"
	if isJSON {
		ct = "application/json"
	}
	gz := false
	switch req.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip":
		gz = true
	default:
		r.format.Add(1)
		r.reply(w, http.StatusUnsupportedMediaType, ct, "the content encoding must be gzip or none")
		return
	}
	if req.ContentLength > int64(r.lim.MaxBody) {
		r.size.Add(1)
		r.reply(w, http.StatusRequestEntityTooLarge, ct, "the request is over the limit of "+strconv.Itoa(r.lim.MaxBody)+" bytes")
		return
	}
	select {
	case r.inflight <- struct{}{}:
		defer func() { <-r.inflight }()
	default:
		r.busy.Add(1)
		r.reply(w, http.StatusServiceUnavailable, ct, "too many requests at once")
		return
	}
	now := r.now()
	r.mu.Lock()
	okReq := r.reqs.take(1, now)
	r.mu.Unlock()
	if !okReq {
		r.rate.Add(1)
		r.reply(w, http.StatusTooManyRequests, ct, "too many requests")
		return
	}
	var src io.Reader = http.MaxBytesReader(w, req.Body, int64(r.lim.MaxBody))
	if gz {
		zr, err := gzip.NewReader(src)
		if err != nil {
			r.format.Add(1)
			r.reply(w, http.StatusBadRequest, ct, "the body is not gzip")
			return
		}
		defer func() { _ = zr.Close() }()
		src = zr
	}
	body, err := io.ReadAll(io.LimitReader(src, int64(r.lim.MaxBody)+1))
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe) || len(body) > r.lim.MaxBody:
		r.size.Add(1)
		r.reply(w, http.StatusRequestEntityTooLarge, ct, "the request is over the limit of "+strconv.Itoa(r.lim.MaxBody)+" bytes")
		return
	case err != nil:
		r.format.Add(1)
		r.reply(w, http.StatusBadRequest, ct, "the body could not be read")
		return
	}
	r.mu.Lock()
	switch {
	case r.closed || len(r.q) >= r.lim.QueueItems || r.qBytes+len(body) > r.lim.QueueBytes:
		r.mu.Unlock()
		r.queue.Add(1)
		r.reply(w, http.StatusServiceUnavailable, ct, "the machine's telemetry queue is full")
		return
	case !r.bytes.take(float64(len(body)), r.now()):
		r.mu.Unlock()
		r.rate.Add(1)
		r.reply(w, http.StatusTooManyRequests, ct, "too much data")
		return
	}
	r.q = append(r.q, Item{Signal: sig, JSON: isJSON, Body: body})
	r.qBytes += len(body)
	r.cond.Signal()
	r.mu.Unlock()
	r.accepted.Add(1)
	r.acceptedBytes.Add(int64(len(body)))
	r.reply(w, http.StatusOK, ct, "")
}

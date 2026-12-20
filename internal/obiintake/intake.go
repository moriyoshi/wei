// Package obiintake is the daemon's loopback listener for the OTLP that OBI exports for containers (.agents/docs/design/obi.md). One OBI runs for each
// traced container, on the host, so what arrives here is the only thing that says which machine it is about, and it says it by the token OBI was started
// with: the daemon made the token, gave it to the helper for one container, and maps it back to (environment, machine). Nothing in the body is read.
//
// The body is what OBI sent after parsing a guest's traffic, so it is untrusted like any guest bytes: this package checks the method, the path, the token, the
// content type, that nothing is compressed, and the size, and hands the bytes to the router unread. The sinks are the parsers.
package obiintake

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/otlprouter"
)

// MaxBody bounds a request (the router's own cap is the same).
const MaxBody = 4 << 20

// Source is the Wei-Log-Source of what comes in here: it is OpenTelemetry like an application's (the data itself says it came from OBI, in its resource's
// telemetry.sdk).
const Source = "otlp"

// Submitter is the router.
type Submitter interface {
	Submit(env, machine, source string, sig otlprouter.Signal, isJSON bool, body []byte) int
}

// Key is the machine a token belongs to.
type Key struct{ Env, Machine string }

// Intake is the listener and the table of tokens.
type Intake struct {
	sub Submitter
	now func() time.Time

	mu     sync.Mutex
	ln     net.Listener
	srv    *http.Server
	tokens map[Key]string
	stats  map[Key]*Stats
}

// Stats is what came in for one machine.
type Stats struct {
	Requests, Bytes, Refused int64
	Last                     time.Time
}

// New makes an intake that hands requests to sub.
func New(sub Submitter) *Intake {
	return &Intake{sub: sub, now: time.Now, tokens: map[Key]string{}, stats: map[Key]*Stats{}}
}

// Port starts the listener when it is not started (127.0.0.1, a port the system picks) and returns its port.
func (i *Intake) Port() (int, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.ln != nil {
		return i.ln.Addr().(*net.TCPAddr).Port, nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	i.ln = ln
	srv := &http.Server{Handler: http.HandlerFunc(i.serve), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	i.srv = srv
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// Token is the token of a machine's OBI, made when it is first asked for and the same until Forget (and for as long as the daemon runs).
func (i *Intake) Token(k Key) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if t, ok := i.tokens[k]; ok {
		return t
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	t := hex.EncodeToString(b[:])
	i.tokens[k] = t
	return t
}

// Forget takes a machine's token away: what OBI sends with it is refused from now on.
func (i *Intake) Forget(k Key) {
	i.mu.Lock()
	delete(i.tokens, k)
	delete(i.stats, k)
	i.mu.Unlock()
}

// StatsOf is what came in for a machine since its token was made.
func (i *Intake) StatsOf(k Key) Stats {
	i.mu.Lock()
	defer i.mu.Unlock()
	if s := i.stats[k]; s != nil {
		return *s
	}
	return Stats{}
}

// Close stops the listener.
func (i *Intake) Close() error {
	i.mu.Lock()
	srv := i.srv
	i.srv, i.ln = nil, nil
	i.mu.Unlock()
	if srv != nil {
		return srv.Close()
	}
	return nil
}

func (i *Intake) lookup(auth string) (Key, bool) {
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok || len(tok) != 32 {
		return Key{}, false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	var found Key
	ok = false
	for k, t := range i.tokens {
		// every token is compared, so that how long it takes says nothing of which one was close
		if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
			found, ok = k, true
		}
	}
	return found, ok
}

func (i *Intake) refuse(k Key, known bool) {
	if !known {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.stats[k]
	if s == nil {
		s = &Stats{}
		i.stats[k] = s
	}
	s.Refused++
}

func (i *Intake) serve(w http.ResponseWriter, r *http.Request) {
	var sig otlprouter.Signal
	switch r.URL.Path {
	case "/v1/traces":
		sig = otlprouter.Traces
	case "/v1/metrics":
		sig = otlprouter.Metrics
	default:
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	k, known := i.lookup(r.Header.Get("Authorization"))
	if !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
	isJSON := false
	switch ct {
	case "application/x-protobuf":
	case "application/json":
		isJSON = true
	default:
		i.refuse(k, true)
		http.Error(w, "content type must be application/x-protobuf or application/json", http.StatusUnsupportedMediaType)
		return
	}
	if enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc != "" && enc != "identity" {
		i.refuse(k, true)
		http.Error(w, "the body must not be compressed", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		i.refuse(k, true)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	i.mu.Lock()
	s := i.stats[k]
	if s == nil {
		s = &Stats{}
		i.stats[k] = s
	}
	s.Requests++
	s.Bytes += int64(len(body))
	s.Last = i.now()
	i.mu.Unlock()
	if i.sub != nil {
		i.sub.Submit(k.Env, k.Machine, Source, sig, isJSON, body)
	}
	w.Header().Set("Content-Type", ct)
	if isJSON {
		_, _ = w.Write([]byte("{}"))
	}
}

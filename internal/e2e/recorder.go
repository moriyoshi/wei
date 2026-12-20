package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Exchange is one HTTP request the scenario's API client made, kept so that a
// failure can show the request and the response that caused it.
type Exchange struct {
	At       time.Time
	Method   string
	URL      string
	ReqBody  string
	Status   int
	RespBody string
	Err      string
}

func (x Exchange) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", x.Method, x.URL)
	if x.ReqBody != "" {
		fmt.Fprintf(&b, "\n    request body:  %s", x.ReqBody)
	}
	switch {
	case x.Err != "":
		fmt.Fprintf(&b, "\n    no response:   %s", x.Err)
	default:
		fmt.Fprintf(&b, "\n    response:      %d", x.Status)
		if x.RespBody != "" {
			fmt.Fprintf(&b, " %s", x.RespBody)
		}
	}
	return b.String()
}

const maxCaptured = 2048

// recorder is an http.RoundTripper that remembers the most recent exchanges.
type recorder struct {
	base http.RoundTripper
	mu   sync.Mutex
	last []*Exchange // newest last
}

const keepExchanges = 25

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	x := &Exchange{At: time.Now(), Method: req.Method, URL: req.URL.RequestURI()}
	if req.Body != nil && req.GetBody != nil {
		if rc, err := req.GetBody(); err == nil {
			data, _ := io.ReadAll(io.LimitReader(rc, maxCaptured+1))
			rc.Close()
			x.ReqBody = clip(string(data))
		}
	}
	r.add(x)
	resp, err := r.base.RoundTrip(req)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		x.Err = err.Error()
		return resp, err
	}
	x.Status = resp.StatusCode
	// Upgrades hand the connection over, and event streams are read for a
	// long time: neither body may be wrapped in something that buffers it.
	if resp.StatusCode == http.StatusSwitchingProtocols || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		x.RespBody = "(" + resp.Header.Get("Content-Type") + " stream)"
		if resp.StatusCode == http.StatusSwitchingProtocols {
			x.RespBody = "(upgraded)"
		}
		return resp, nil
	}
	resp.Body = &capture{ReadCloser: resp.Body, r: r, x: x}
	return resp, nil
}

func (r *recorder) add(x *Exchange) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = append(r.last, x)
	if len(r.last) > keepExchanges {
		r.last = r.last[len(r.last)-keepExchanges:]
	}
}

// Last returns the most recent exchange, preferring the latest one that did
// not succeed (the request that explains a failure is rarely the last one
// made, because clients poll after it).
func (r *recorder) Last() *Exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.last) - 1; i >= 0; i-- {
		if x := r.last[i]; x.Err != "" || x.Status >= 400 {
			return x
		}
	}
	if n := len(r.last); n > 0 {
		return r.last[n-1]
	}
	return nil
}

// Reset forgets what was recorded, so that the next failure only shows
// requests made since.
func (r *recorder) Reset() {
	r.mu.Lock()
	r.last = nil
	r.mu.Unlock()
}

// All returns every kept exchange, oldest first.
func (r *recorder) All() []Exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Exchange, len(r.last))
	for i, x := range r.last {
		out[i] = *x
	}
	return out
}

type capture struct {
	io.ReadCloser
	r   *recorder
	x   *Exchange
	buf bytes.Buffer
}

func (c *capture) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if n > 0 && c.buf.Len() <= maxCaptured {
		c.buf.Write(p[:n])
		c.r.mu.Lock()
		c.x.RespBody = clip(c.buf.String())
		c.r.mu.Unlock()
	}
	return n, err
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxCaptured {
		return s[:maxCaptured] + "...(clipped)"
	}
	return s
}

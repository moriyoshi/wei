package mcpserver

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/mcpauth"
)

// The daemon's own way into the tools, for the machine's introspection endpoint (internal/introspect): a JSON-RPC request is served by
// the same handler that serves HTTP clients, as the caller that the daemon names, with nothing in between that a machine controls. The
// tools check that caller as they check any other (its allowed kinds and its environments), so the introspection layer's own checks are a
// second line, not the only one.

// localProtocol is the version the in-process requests say they speak. The shapes of tools/list and tools/call results are the same in
// every version the SDK serves.
const localProtocol = "2025-06-18"

// Local serves requests of the daemon itself.
type Local struct {
	h http.Handler
}

type localAuthKey struct{}

// Local returns the in-process way into the server.
func (s *Server) Local() *Local {
	h := s.Handler(func(r *http.Request) (mcpauth.Caller, error) {
		c, ok := r.Context().Value(localAuthKey{}).(mcpauth.Caller)
		if !ok {
			return mcpauth.Caller{}, &HTTPError{Status: http.StatusUnauthorized, Message: "not authorised"}
		}
		return c, nil
	})
	return &Local{h: h}
}

// Do serves one JSON-RPC message as caller c and returns the answer's JSON (nil for a notification, which has none). The context's end
// abandons the call as a client's closing its connection does.
func (l *Local) Do(ctx context.Context, c mcpauth.Caller, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(context.WithValue(ctx, localAuthKey{}, c), http.MethodPost, "http://local/mcp", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", localProtocol)
	req.Header.Set("User-Agent", "wei-introspection")
	rec := &recorder{h: http.Header{}, status: http.StatusOK}
	l.h.ServeHTTP(rec, req)
	out := bytes.TrimSpace(rec.b.Bytes())
	if ct := rec.h.Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
		// A server that answered with a stream (the options say JSON, so this is not expected): take the one data line.
		for _, line := range bytes.Split(out, []byte("\n")) {
			if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok && len(bytes.TrimSpace(rest)) > 0 {
				out = bytes.TrimSpace(rest)
				break
			}
		}
	}
	return out, rec.status, nil
}

// recorder is the smallest ResponseWriter that keeps what it is given.
type recorder struct {
	mu     sync.Mutex
	h      http.Header
	b      bytes.Buffer
	status int
	wrote  bool
}

func (r *recorder) Header() http.Header { return r.h }
func (r *recorder) WriteHeader(s int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.wrote {
		r.status, r.wrote = s, true
	}
}
func (r *recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wrote = true
	return r.b.Write(p)
}
func (r *recorder) Flush() {}

// HandleMachine says which machine a terminal or screen handle of owner is on; ok is false for a handle that owner does not have.
func (s *Server) HandleMachine(owner, handle string) (env, machine string, ok bool) {
	switch {
	case strings.HasPrefix(handle, "term_") && s.o.Terminals != nil:
		if t, err := s.o.Terminals.Get(owner, handle); err == nil {
			env, machine = t.Machine()
			return env, machine, true
		}
	case strings.HasPrefix(handle, "scr_") && s.o.Screens != nil:
		if sc, err := s.o.Screens.Get(owner, handle); err == nil {
			env, machine = sc.Machine()
			return env, machine, true
		}
	}
	return "", "", false
}

// CloseOwner ends every terminal and screen that owner holds, for the reason given: what a caller opened under a grant goes away with it.
func (s *Server) CloseOwner(owner, reason string) {
	if s.o.Terminals != nil {
		s.o.Terminals.CloseOwner(owner, reason)
	}
	if s.o.Screens != nil {
		s.o.Screens.CloseOwner(owner, reason)
	}
}

// CloseOwnersWithPrefix ends what every owner whose name starts with prefix holds.
func (s *Server) CloseOwnersWithPrefix(prefix, reason string) {
	seen := map[string]bool{}
	if s.o.Terminals != nil {
		for _, i := range s.o.Terminals.ListAll() {
			if strings.HasPrefix(i.Owner, prefix) && !seen[i.Owner] {
				seen[i.Owner] = true
				s.o.Terminals.CloseOwner(i.Owner, reason)
			}
		}
	}
	if s.o.Screens != nil {
		for _, i := range s.o.Screens.ListAll() {
			if strings.HasPrefix(i.Owner, prefix) && !seen[i.Owner] {
				seen[i.Owner] = true
				s.o.Screens.CloseOwner(i.Owner, reason)
			}
		}
	}
}

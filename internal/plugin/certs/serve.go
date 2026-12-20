package certs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/plugin"
)

// Serve runs the plugin: the HTTP API on ln, the data in env.DataDir. It returns when ctx ends, or with the error that stopped it.
func Serve(ctx context.Context, ln net.Listener, env plugin.ServeEnv) error {
	dir := env.DataDir
	if dir == "" {
		dir = DataPath
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	h, err := newHandler(dir, time.Now)
	if err != nil {
		return err
	}
	if env.CallbackSocket != "" {
		h.coverage = CallbackCoverage(env.CallbackSocket)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 32 << 10}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		_ = srv.Close()
		return nil
	case err := <-h.crash:
		_ = srv.Close()
		return err
	case err := <-errc:
		return err
	}
}

type handler struct {
	dir    string
	auth   *certauth.Authority
	trust  *certauth.Trust
	crash  chan error
	starts int
	// coverage is how the plugin asks the daemon what the machines' agents reported of their trust (nil: it can't).
	coverage CoverageSource
}

func newHandler(dir string, now func() time.Time) (*handler, error) {
	a, err := certauth.Open(dir, now)
	if err != nil {
		return nil, err
	}
	t, err := certauth.OpenTrust(dir, a.Log(), now)
	if err != nil {
		return nil, err
	}
	h := &handler{dir: dir, auth: a, trust: t, crash: make(chan error, 1)}
	// The count of starts is in the volume: it is how a scenario sees that the data outlives the container.
	p := filepath.Join(dir, "starts")
	b, _ := os.ReadFile(p)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	h.starts = n + 1
	_ = os.WriteFile(p, []byte(strconv.Itoa(h.starts)+"\n"), 0o600)
	return h, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	var ref *certauth.Refusal
	if errors.As(err, &ref) {
		if ref.Code != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": ref.Why, "field": ref.Field, "code": ref.Code})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": ref.Why, "field": ref.Field})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

// readJSON reads a request's body strictly: no unknown field, no second value.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body is not what the endpoint takes: " + err.Error()})
		return false
	}
	if dec.More() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body has more than one value"})
		return false
	}
	return true
}

// by says who asked, from what the daemon said (the headers are the daemon's: nothing else reaches the plugin).
func by(r *http.Request) string {
	if r.Header.Get("Wei-Caller") == api.PluginCallerPerson {
		if p := r.Header.Get("Wei-Person"); p != "" {
			return "person (" + p + ")"
		}
		return "person"
	}
	return r.Header.Get("Wei-Caller")
}

func authorityView(i certauth.Info) api.CertAuthority { return certauth.View(i) }

// EnsureAnswer is what POST /v1/ca says: the authority, and whether a root is another than before (the machines must be given it): which one is in
// Environment and Inspection.
type EnsureAnswer struct {
	Authority   api.CertAuthority `json:"authority"`
	Changed     bool              `json:"changed"`
	Environment bool              `json:"environment,omitempty"`
	Inspection  bool              `json:"inspection,omitempty"`
}

// RotateRequest is what POST /v1/ca/rotate takes: which of the two CAs a person wants made again.
type RotateRequest struct {
	Kind string `json:"kind"`
}

// ServeHTTP answers. The Wei-* headers are what the daemon says of the caller: the plugin trusts them, because only the daemon can reach it.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	env := r.Header.Get("Wei-Environment")
	switch {
	case r.URL.Path == "/v1/status" && r.Method == "GET":
		info, err := h.auth.Info(env, false)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"plugin": Name, "phase": "two-cas", "environment": env, "starts": h.starts, "authority": authorityView(info),
			"caller": r.Header.Get("Wei-Caller"), "machine": r.Header.Get("Wei-Machine"), "person": r.Header.Get("Wei-Person")})
	case r.URL.Path == "/v1/health" && r.Method == "GET":
		writeJSON(w, 200, h.report(env, time.Now()))
	case r.URL.Path == "/v1/ca" && r.Method == "GET":
		info, err := h.auth.Info(env, false)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, authorityView(info))
	case r.URL.Path == "/v1/ca" && r.Method == "POST":
		changed, err := h.auth.Ensure(env)
		if err != nil {
			fail(w, err)
			return
		}
		info, err := h.auth.Info(env, false)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, EnsureAnswer{Authority: authorityView(info), Changed: changed.Any(), Environment: changed.Environment, Inspection: changed.Inspection})
	case r.URL.Path == "/v1/ca/rotate" && r.Method == "POST":
		var req RotateRequest
		if !readJSON(w, r, &req) {
			return
		}
		if err := h.auth.Rotate(env, req.Kind, by(r)); err != nil {
			fail(w, err)
			return
		}
		info, err := h.auth.Info(env, false)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, EnsureAnswer{Authority: authorityView(info), Changed: true, Environment: req.Kind == certauth.CAEnvironment, Inspection: req.Kind == certauth.CAInspection})
	case r.URL.Path == "/v1/leaf" && r.Method == "POST":
		var req certauth.LeafRequest
		if !readJSON(w, r, &req) {
			return
		}
		l, err := h.auth.Leaf(env, req)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, l)
	case r.URL.Path == "/v1/issued" && r.Method == "GET":
		q := r.URL.Query()
		f := certauth.Filter{Kind: q.Get("kind"), Name: q.Get("name")}
		f.Limit, _ = strconv.Atoi(q.Get("limit"))
		if s := q.Get("since"); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": "since is not a time (RFC 3339)", "field": "since"})
				return
			}
			f.Since = t
		}
		out := api.CertIssuedList{Entries: []api.CertIssued{}}
		for _, e := range h.auth.Log().Read(f) {
			out.Entries = append(out.Entries, certauth.IssuedOf(e))
		}
		writeJSON(w, 200, out)
	case r.URL.Path == "/v1/trust" && r.Method == "GET":
		writeJSON(w, 200, h.trust.List())
	case r.URL.Path == "/v1/trust/anchors" && r.Method == "POST":
		var req api.CertAnchorRequest
		if !readJSON(w, r, &req) {
			return
		}
		a, err := h.trust.AddAnchor(req, by(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, a)
	case r.URL.Path == "/v1/trust/pins" && r.Method == "POST":
		var req api.CertPinRequest
		if !readJSON(w, r, &req) {
			return
		}
		p, err := h.trust.AddPin(req, by(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, p)
	case strings.HasPrefix(r.URL.Path, "/v1/trust/") && r.Method == "DELETE":
		id := strings.TrimPrefix(r.URL.Path, "/v1/trust/")
		if id == "" || strings.Contains(id, "/") || len(id) > 32 {
			writeJSON(w, 400, map[string]string{"error": "not the id of an anchor or a pin", "field": "id"})
			return
		}
		ok, err := h.trust.Remove(id, by(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"removed": ok})
	case h.agent(w, r, env):
	case h.internal(w, r, env):
	default:
		if h.diag(w, r) {
			return
		}
		writeJSON(w, 404, map[string]string{"error": "no such path"})
	}
}

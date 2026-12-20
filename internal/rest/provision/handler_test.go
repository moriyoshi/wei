package provision_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/state"
	"github.com/moriyoshi/wei/internal/termsession"
)

type env struct {
	t     *testing.T
	srv   *httptest.Server
	fake  *enginetest.Fake
	mgr   *operation.Manager
	store *state.Store
	auth  *fakeAuth
	// screens is the handler's screen sessions.
	screens *screensession.Manager
	// terms is the handler's terminal sessions.
	terms *termsession.Manager
	// webTerms is the handler's terminals kept for the web UI.
	webTerms *termsession.Manager
	// mscreens is the handler's screens that MCP clients hold.
	mscreens *mcpscreen.Manager
}

type fakeAuth struct {
	logins  atomic.Int32
	tickets atomic.Int32
	// exportTokens counts the export tokens made.
	exportTokens atomic.Int32
	loggedOut    atomic.Value
	gone         sync.Map
}

func (a *fakeAuth) CreateLoginLink(string) (api.LoginLink, error) {
	return api.LoginLink{URL: "http://127.0.0.1:8460/#login=abc", ExpiresAt: time.Now().Add(time.Minute)}, nil
}
func (a *fakeAuth) Login(tok, _ string) (api.Secret, error) {
	if tok != "good" {
		return api.Secret{}, provision.ErrInvalidToken
	}
	a.logins.Add(1)
	return api.Secret{Token: "session-1", ExpiresAt: time.Now().Add(time.Hour)}, nil
}
func (a *fakeAuth) Logout(tok string) {
	a.loggedOut.Store(tok)
	a.gone.Store(tok, true)
}

// ValidSession is true until the token has been logged out.
func (a *fakeAuth) ValidSession(tok, _ string) bool { _, gone := a.gone.Load(tok); return !gone }
func (a *fakeAuth) IssueTicket(env, machine, _ string) (api.Secret, error) {
	a.tickets.Add(1)
	return api.Secret{Token: "ticket-" + env + "-" + machine, ExpiresAt: time.Now().Add(30 * time.Second)}, nil
}

func (a *fakeAuth) IssueExportToken(env, volume, origin string) (api.Secret, error) {
	a.exportTokens.Add(1)
	return api.Secret{Token: "export-" + env + "-" + volume + "-" + origin, ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func newEnv(t *testing.T, kind provision.ListenerKind, mut ...func(*provision.Deps)) *env {
	t.Helper()
	return newEnvAt(t, kind, "", mut...)
}

// newEnvAt is newEnv for requests that came in at origin, as the web listener says (provision.WithOrigin); "" says nothing.
func newEnvAt(t *testing.T, kind provision.ListenerKind, origin string, mut ...func(*provision.Deps)) *env {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := operation.Open(operation.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	// An operation a test leaves running writes into the store's folder; it ends before the folder is removed (the daemon stops its
	// operations before it exits). Cleanups run last in, first out, and this one is registered after the folder's.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.Shutdown(ctx)
	})
	fake := enginetest.New(enginetest.Options{Operations: mgr})
	auth := &fakeAuth{}
	d := provision.Deps{Engine: fake, Operations: mgr, Store: st, Auth: auth, Kind: kind,
		ForwardAddress: "127.0.0.1", ReservedPorts: []api.HostPort{{IP: "127.0.0.1", Port: 8460}, {Port: 8443}},
		Heartbeat: 50 * time.Millisecond}
	for _, m := range mut {
		m(&d)
	}
	if d.Screens == nil {
		d.Screens = screensession.New(screensession.Options{Log: d.Log})
	}
	t.Cleanup(d.Screens.Close)
	if d.Terminals == nil {
		d.Terminals = termsession.New(termsession.Options{Engine: fake, Log: d.Log})
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		d.Terminals.Shutdown(ctx)
	})
	if d.WebTerminals == nil {
		d.WebTerminals = termsession.New(termsession.Options{Engine: fake, Log: d.Log, Shared: true, IDPrefix: "wterm", Detach: time.Minute})
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		d.WebTerminals.Shutdown(ctx)
	})
	if d.MCPScreens == nil {
		d.MCPScreens = mcpscreen.New(mcpscreen.Options{Engine: fake, People: d.Screens, Log: d.Log})
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		d.MCPScreens.Shutdown(ctx)
	})
	var h http.Handler = provision.New(d)
	if origin != "" {
		inner := h
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inner.ServeHTTP(w, r.WithContext(provision.WithOrigin(r.Context(), origin)))
		})
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, fake: fake, mgr: mgr, store: st, auth: auth, screens: d.Screens, terms: d.Terminals, webTerms: d.WebTerminals, mscreens: d.MCPScreens}
}

type reply struct {
	status int
	header http.Header
	body   map[string]any
	raw    []byte
}

func (e *env) do(method, path string, body any, hdr ...string) reply {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		data, _ := json.Marshal(b)
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, e.srv.URL+"/wei/1.0"+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	r := reply{status: resp.StatusCode, header: resp.Header, raw: raw}
	_ = json.Unmarshal(raw, &r.body)
	return r
}

func (r reply) meta() map[string]any {
	m, _ := r.body["metadata"].(map[string]any)
	return m
}

func (r reply) fields() []map[string]any {
	var out []map[string]any
	if m := r.meta(); m != nil {
		for _, f := range m["fields"].([]any) {
			out = append(out, f.(map[string]any))
		}
	}
	return out
}

func specBody() map[string]any {
	return map[string]any{
		"project_path": "/home/u/shop",
		"owner":        map[string]any{"uid": 1000, "gid": 1000},
		"machines": []any{
			map[string]any{"name": "web", "box": "images:debian/13/cloud",
				"networks": []any{map[string]any{"type": "forwarded_port", "guest": 80, "host": 8080}},
				"provisioners": []any{map[string]any{"type": "shell", "name": "s", "script": "echo hi\n",
					"env": map[string]any{"TOKEN": "hunter2"}, "sensitive_env": []any{"TOKEN"}}}},
			map[string]any{"name": "db", "box": "images:debian/13/cloud"},
		},
	}
}

func (e *env) put(name string) {
	e.t.Helper()
	if r := e.do("PUT", "/environments/"+name, specBody()); r.status != 200 {
		e.t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
}

func (e *env) waitOp(r reply) map[string]any {
	e.t.Helper()
	if r.status != 202 {
		e.t.Fatalf("expected 202, got %d: %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	for range 5000 {
		got, err := e.mgr.Get(id)
		if err != nil {
			e.t.Fatal(err)
		}
		if got.Status != api.OpRunning {
			return e.do("GET", "/operations/"+id, nil).meta()
		}
		time.Sleep(time.Millisecond)
	}
	e.t.Fatal("operation did not finish")
	return nil
}

func TestRouting(t *testing.T) {
	e := newEnv(t, provision.Socket)
	tests := []struct {
		method, path string
		status       int
		allow        string
	}{
		{"GET", "/", 200, ""},
		{"GET", "/environments", 200, ""},
		{"GET", "/nope", 404, ""},
		{"GET", "/environments/", 404, ""},
		{"GET", "//environments", 404, ""},
		{"GET", "/environments/shop/machines", 404, ""},
		{"POST", "/environments/shop/:bogus", 404, ""},
		{"POST", "/environments/shop/up", 404, ""},
		{"GET", "/environments/shop/:up", 405, "POST"},
		{"PATCH", "/environments/shop", 405, "DELETE, GET, PUT"},
		{"DELETE", "/", 405, "GET"},
		{"POST", "/environments", 405, "GET"},
		{"OPTIONS", "/environments", 405, "GET"},
		{"PUT", "/operations/x", 405, "DELETE, GET"},
		{"GET", "/environments/shop%2Fx", 400, ""},
		{"GET", "/environments/-bad", 400, ""},
		{"GET", "/environments/" + strings.Repeat("a", 64), 400, ""},
		{"GET", "/environments/:up", 400, ""},
		{"GET", "/environments/missing", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			r := e.do(tt.method, tt.path, nil)
			if r.status != tt.status {
				t.Fatalf("status %d, want %d: %s", r.status, tt.status, r.raw)
			}
			if tt.status >= 400 && (r.body["type"] != "error" || r.body["error_code"] != float64(tt.status)) {
				t.Fatalf("not an error envelope: %s", r.raw)
			}
			if tt.allow != "" && r.header.Get("Allow") != tt.allow {
				t.Fatalf("Allow = %q, want %q", r.header.Get("Allow"), tt.allow)
			}
			if r.header.Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("CORS header emitted")
			}
		})
	}
	// The prefix is part of the contract.
	resp, err := http.Get(e.srv.URL + "/1.0/environments")
	if err != nil || resp.StatusCode != 404 {
		t.Fatalf("outside the prefix: %v %v", resp, err)
	}
	resp.Body.Close()
	resp, _ = http.Get(e.srv.URL + "/wei/1.0")
	if resp.StatusCode != 200 {
		t.Errorf("the API root without a slash: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestServerAndEmptyLists(t *testing.T) {
	e := newEnv(t, provision.Socket)
	r := e.do("GET", "/", nil)
	if r.status != 200 || r.meta()["api_version"] != "1.0" || r.body["type"] != "sync" {
		t.Fatalf("%s", r.raw)
	}
	for _, p := range []string{"/environments", "/boxes", "/operations"} {
		r := e.do("GET", p, nil)
		if r.status != 200 || string(mustField(t, r.raw, "metadata")) != "[]" {
			t.Errorf("%s: %s", p, r.raw)
		}
	}
}

func mustField(t *testing.T, raw []byte, key string) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m[key]
}

func TestPutEnvironment(t *testing.T) {
	e := newEnv(t, provision.Socket)
	r := e.do("PUT", "/environments/shop", specBody())
	if r.status != 200 || r.meta()["name"] != "shop" || len(r.meta()["machines"].([]any)) != 2 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Safe to repeat.
	if r := e.do("PUT", "/environments/shop", specBody()); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	if r := e.do("GET", "/environments/shop", nil); r.status != 200 || r.meta()["host_steps"] != false {
		t.Fatalf("%s", r.raw)
	}
	if r := e.do("GET", "/environments", nil); len(r.body["metadata"].([]any)) != 1 {
		t.Fatalf("%s", r.raw)
	}
}

func TestPutEnvironmentReportsAllProblems(t *testing.T) {
	e := newEnv(t, provision.Socket)
	bad := specBody()
	bad["extra"] = true
	ms := bad["machines"].([]any)
	ms[0].(map[string]any)["cpus"] = 0
	ms[1].(map[string]any)["name"] = "web"
	ms[1].(map[string]any)["type"] = "vm"
	ms[1].(map[string]any)["networks"] = []any{map[string]any{"type": "forwarded_port", "guest": 53, "host": 53, "protocol": "udp"}}
	r := e.do("PUT", "/environments/shop", bad)
	if r.status != 400 || r.body["type"] != "error" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	got := map[string]bool{}
	for _, f := range r.fields() {
		got[f["pointer"].(string)] = true
		if f["reason"] == "" {
			t.Error("empty reason")
		}
	}
	for _, p := range []string{"/extra", "/machines/0/cpus", "/machines/1/name", "/machines/1/networks/0/protocol"} {
		if !got[p] {
			t.Errorf("missing %s in %s", p, r.raw)
		}
	}
	if r := e.do("GET", "/environments/shop", nil); r.status != 404 {
		t.Fatalf("an invalid spec was stored: %d", r.status)
	}
}

func TestPutEnvironmentServerSideChecks(t *testing.T) {
	e := newEnv(t, provision.Socket)
	body := specBody()
	m0 := body["machines"].([]any)[0].(map[string]any)
	m0["networks"] = []any{map[string]any{"type": "forwarded_port", "guest": 80, "host": 8460}}
	m0["provisioners"] = []any{map[string]any{"type": "file", "name": "f", "upload": strings.Repeat("a", 64), "destination": "/x"}}
	r := e.do("PUT", "/environments/shop", body)
	got := map[string]string{}
	for _, f := range r.fields() {
		got[f["pointer"].(string)] = f["reason"].(string)
	}
	if !strings.Contains(got["/machines/0/networks/0/host"], "web UI") || !strings.Contains(got["/machines/0/provisioners/0/upload"], "no such upload") {
		t.Fatalf("%s", r.raw)
	}
	// Once uploaded, the reference is accepted.
	up := e.upload(bytes.Repeat([]byte("x"), 100))
	m0["provisioners"].([]any)[0].(map[string]any)["upload"] = up
	m0["networks"] = nil
	delete(m0, "networks")
	if r := e.do("PUT", "/environments/shop", body); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestBodyHandling(t *testing.T) {
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.MaxJSONBytes = 1 << 10 })
	e.put("shop")
	tests := []struct {
		name   string
		method string
		path   string
		body   any
		hdr    []string
		status int
		want   string
	}{
		{"empty body", "POST", "/environments/shop/:up", "", nil, 400, "request body is required"},
		{"not json", "POST", "/environments/shop/:up", "{", nil, 400, "invalid JSON"},
		{"unknown field", "POST", "/environments/shop/:up", `{"nope":1}`, nil, 400, "unknown field"},
		{"wrong content type", "POST", "/environments/shop/:up", "{}", []string{"Content-Type", "text/plain"}, 415, "Content-Type"},
		{"form content type", "POST", "/environments/shop/:up", "{}", []string{"Content-Type", "application/x-www-form-urlencoded"}, 415, ""},
		{"charset is fine", "POST", "/environments/shop/:halt", "{}", []string{"Content-Type", "application/json; charset=utf-8"}, 202, ""},
		{"too large", "PUT", "/environments/big", strings.Repeat(" ", 2<<10) + "{}", nil, 413, "too large"},
		{"unknown machine", "POST", "/environments/shop/:up", `{"machines":["nope"]}`, nil, 404, "nope"},
		{"bad machine name", "POST", "/environments/shop/:up", `{"machines":["a/b"]}`, nil, 400, ""},
		{"unknown environment", "POST", "/environments/other/:up", `{}`, nil, 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := e.do(tt.method, tt.path, tt.body, tt.hdr...)
			if r.status != tt.status {
				t.Fatalf("%d, want %d: %s", r.status, tt.status, r.raw)
			}
			if tt.want != "" && !strings.Contains(string(r.raw), tt.want) {
				t.Fatalf("%s lacks %q", r.raw, tt.want)
			}
			if r.status == 202 {
				e.waitOp(r)
			}
		})
	}
}

func TestOperationsEndToEnd(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("POST", "/environments/shop/:up", `{}`)
	if r.status != 202 || r.body["type"] != "sync" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	op := e.waitOp(r)
	if op["status"] != "succeeded" || op["action"] != "up" || op["environment"] != "shop" {
		t.Fatalf("%v", op)
	}
	// Machine details include ports; ssh-config works once running.
	m := e.do("GET", "/environments/shop/machines/web", nil).meta()
	if m["state"] != "running" || len(m["ports"].([]any)) != 1 {
		t.Fatalf("%v", m)
	}
	cfg := e.do("GET", "/environments/shop/machines/web/ssh-config", nil)
	if cfg.status != 200 || cfg.meta()["user"] != "vagrant" || cfg.meta()["host_keys"] == nil {
		t.Fatalf("%s", cfg.raw)
	}
	// The key is in the ssh-key answer and nowhere else: not in ssh-config, the machine, or the environment's machines.
	key := e.do("GET", "/environments/shop/machines/web/ssh-key", nil)
	if key.status != 200 || !strings.Contains(fmt.Sprint(key.meta()["private_key"]), "PRIVATE KEY") {
		t.Fatalf("ssh-key: %d %s", key.status, key.raw)
	}
	if key.header.Get("Cache-Control") != "no-store" {
		t.Errorf("ssh-key may be cached: %q", key.header.Get("Cache-Control"))
	}
	secret := fmt.Sprint(key.meta()["private_key"])
	for _, path := range []string{
		"/environments/shop/machines/web/ssh-config", "/environments/shop/machines/web", "/environments/shop", "/environments",
		"/environments/shop/machines",
	} {
		if r := e.do("GET", path, nil); strings.Contains(string(r.raw), "private_key") || strings.Contains(string(r.raw), secret[:40]) {
			t.Errorf("%s carries the private key: %s", path, r.raw)
		}
	}
	for _, verb := range []string{":provision", ":suspend", ":resume", ":reload", ":halt", ":destroy"} {
		body := `{}`
		if verb == ":provision" || verb == ":reload" {
			body = `{"machines":["web"]}`
		}
		if got := e.waitOp(e.do("POST", "/environments/shop/"+verb, body)); got["status"] != "succeeded" {
			t.Errorf("%s: %v", verb, got)
		}
	}
	if m := e.do("GET", "/environments/shop/machines/web", nil).meta(); m["state"] != "not_created" {
		t.Fatalf("%v", m)
	}
	for _, leaf := range []string{"ssh-config", "ssh-key"} {
		if r := e.do("GET", "/environments/shop/machines/web/"+leaf, nil); r.status != 409 {
			t.Fatalf("%s of a destroyed machine: %d", leaf, r.status)
		}
	}
	// History.
	list := e.do("GET", "/operations?environment=shop&limit=3", nil)
	if n := len(list.body["metadata"].([]any)); list.status != 200 || n != 3 {
		t.Fatalf("%d %s", n, list.raw)
	}
	for _, q := range []string{"limit=0", "limit=501", "limit=x", "environment=a/b"} {
		if r := e.do("GET", "/operations?"+q, nil); r.status != 400 {
			t.Errorf("%s: %d", q, r.status)
		}
	}
	// Deleting works once nothing exists.
	if r := e.do("DELETE", "/environments/shop", nil); r.status != 200 {
		t.Fatalf("%s", r.raw)
	}
	if r := e.do("DELETE", "/environments/shop", nil); r.status != 404 {
		t.Fatal(r.status)
	}
}

func TestBusyMachineIs409WithHolder(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.fake.SetStepDelay(5 * time.Second)
	first := e.do("POST", "/environments/shop/:up", `{}`)
	id := first.meta()["id"].(string)
	r := e.do("POST", "/environments/shop/:halt", `{"machines":["web"]}`)
	if r.status != 409 || r.meta()["operation"] != id {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// And cancel it: 202 at once, then it ends as cancelled.
	c := e.do("DELETE", "/operations/"+id, nil)
	if c.status != 202 {
		t.Fatalf("%d %s", c.status, c.raw)
	}
	got := e.waitOp(reply{status: 202, body: first.body})
	if got["status"] != "cancelled" {
		t.Fatalf("%v", got)
	}
	if r := e.do("DELETE", "/operations/"+id, nil); r.status != 409 {
		t.Fatalf("cancelling a finished operation: %d", r.status)
	}
	if r := e.do("DELETE", "/operations/"+"00000000-0000-0000-0000-000000000000", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
}

func TestSpecRedaction(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("GET", "/environments/shop/spec", nil)
	if r.status != 200 || strings.Contains(string(r.raw), "hunter2") || !strings.Contains(string(r.raw), `"TOKEN":"***"`) {
		t.Fatalf("%s", r.raw)
	}
	spec, _ := e.fake.GetEnvironmentSpec(context.Background(), "shop")
	if spec.Machines[0].Provisioners[0].Shell.Env["TOKEN"] != "hunter2" {
		t.Fatal("redaction modified the stored spec")
	}
	if e.do("GET", "/environments/missing/spec", nil).status != 404 {
		t.Fatal()
	}
}

func TestSnapshotsAndBoxesEndpoints(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	base := "/environments/shop/machines/web/snapshots"
	if r := e.do("PUT", base+"/s1", `{}`); r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	} else {
		e.waitOp(r)
	}
	if r := e.do("PUT", base+"/s1", `{}`); r.status != 409 {
		t.Fatalf("duplicate snapshot: %d", r.status)
	}
	e.waitOp(e.do("PUT", base+"/s1", `{"force":true}`))
	list := e.do("GET", base, nil)
	if len(list.body["metadata"].([]any)) != 1 {
		t.Fatalf("%s", list.raw)
	}
	if r := e.do("POST", base+"/s1/:restore", `{"start":false}`); r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	} else {
		e.waitOp(r)
	}
	if m := e.do("GET", "/environments/shop/machines/web", nil).meta(); m["state"] != "poweroff" {
		t.Fatalf("%v", m)
	}
	if e.do("POST", base+"/nope/:restore", `{}`).status != 404 {
		t.Fatal("restore of an unknown snapshot")
	}
	if e.do("POST", base+"/s1/:restore", `{"provision":"x"}`).status != 400 {
		t.Fatal("bad restore body")
	}
	e.waitOp(e.do("DELETE", base+"/s1", nil))
	if e.do("DELETE", base+"/s1", nil).status != 404 {
		t.Fatal("second delete")
	}

	// Boxes.
	r := e.do("POST", "/boxes", map[string]any{"name": "team/web", "type": "vm"})
	e.waitOp(r)
	boxes := e.do("GET", "/boxes", nil).body["metadata"].([]any)
	if len(boxes) != 2 { // team/web, plus the image `up` pulled
		t.Fatalf("%v", boxes)
	}
	var id string
	for _, b := range boxes {
		if b.(map[string]any)["name"] == "team/web" {
			id = b.(map[string]any)["id"].(string)
		}
	}
	if e.do("POST", "/boxes", map[string]any{"name": "team/web", "type": "vm"}).status != 409 {
		t.Fatal("duplicate box")
	}
	if e.do("POST", "/boxes", map[string]any{"name": "x", "url": "http://x/y"}).status != 400 {
		t.Fatal("http url")
	}
	if r := e.do("POST", "/boxes", map[string]any{"name": "x", "upload": strings.Repeat("b", 64)}); r.status != 400 || !strings.Contains(string(r.raw), "no such upload") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if e.do("DELETE", "/boxes/not-an-id", nil).status != 400 {
		t.Fatal("bad box id")
	}
	if e.do("DELETE", "/boxes/abcdef012345", nil).status != 404 {
		t.Fatal("unknown box")
	}
	e.waitOp(e.do("DELETE", "/boxes/"+id, nil))

	// Upload to a machine, then package a halted one.
	up := e.upload([]byte("tar"))
	if r := e.do("POST", "/environments/shop/machines/web/:upload", map[string]any{"upload": up, "destination": "/tmp/x"}); r.status != 409 {
		t.Fatalf("upload to a halted machine: %d", r.status)
	}
	if r := e.do("POST", "/environments/shop/machines/web/:upload", map[string]any{"upload": strings.Repeat("c", 64), "destination": "/tmp/x"}); r.status != 400 {
		t.Fatalf("upload that doesn't exist: %d", r.status)
	}
	if r := e.do("POST", "/environments/shop/machines/web/:package", map[string]any{"box": "mine"}); r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	} else {
		e.waitOp(r)
	}
}

// Environment snapshots: the contract's statuses and bodies.
func TestEnvironmentSnapshotEndpoints(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	base := "/environments/shop/snapshots"
	if r := e.do("PUT", base+"/s1", `{}`); r.status != 409 {
		t.Fatalf("with no machine created: %d %s", r.status, r.raw)
	}
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"provision":"never"}`))

	if got := e.do("GET", base, nil); got.status != 200 || len(got.body["metadata"].([]any)) != 0 {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	for _, bad := range []string{`{"pause":"yes"}`, `{"nope":1}`, `{"machines":["bad name"]}`} {
		if r := e.do("PUT", base+"/s1", bad); r.status != 400 {
			t.Errorf("%s: %d", bad, r.status)
		}
	}
	if r := e.do("PUT", base+"/provision-tmp-x", `{}`); r.status != 400 {
		t.Errorf("a reserved name: %d", r.status)
	}
	if r := e.do("PUT", base+"/s1", `{"machines":["web","ghost"]}`); r.status != 409 {
		t.Errorf("a machine that doesn't exist: %d", r.status)
	}
	op := e.waitOp(e.do("PUT", base+"/s1", `{"pause":false}`))
	if op["status"] != "succeeded" || op["action"] != "snapshot_save" || len(op["machines"].([]any)) != 2 {
		t.Fatalf("%v", op)
	}
	if r := e.do("PUT", base+"/s1", `{}`); r.status != 409 {
		t.Fatalf("duplicate: %d", r.status)
	}
	e.waitOp(e.do("PUT", base+"/s1", `{"force":true}`))

	got := e.do("GET", base, nil)
	list := got.body["metadata"].([]any)
	if len(list) != 1 {
		t.Fatalf("%s", got.raw)
	}
	one := list[0].(map[string]any)
	if one["name"] != "s1" || one["complete"] != true || len(one["machines"].([]any)) != 2 || one["created_at"] == nil {
		t.Fatalf("%v", one)
	}

	if r := e.do("POST", base+"/nope/:restore", `{}`); r.status != 409 {
		t.Errorf("restore of a snapshot no machine has: %d", r.status)
	}
	if r := e.do("POST", base+"/s1/:restore", `{"provision":"x"}`); r.status != 400 {
		t.Errorf("bad restore body: %d", r.status)
	}
	if op := e.waitOp(e.do("POST", base+"/s1/:restore", `{"start":false}`)); op["status"] != "succeeded" || op["action"] != "snapshot_restore" {
		t.Fatalf("%v", op)
	}
	if m := e.do("GET", "/environments/shop/machines/db", nil).meta(); m["state"] != "poweroff" {
		t.Fatalf("%v", m)
	}
	if op := e.waitOp(e.do("DELETE", base+"/s1", nil)); op["status"] != "succeeded" || op["action"] != "snapshot_delete" {
		t.Fatalf("%v", op)
	}
	if r := e.do("DELETE", base+"/s1", nil); r.status != 404 {
		t.Errorf("second delete: %d", r.status)
	}
}

func (e *env) upload(data []byte) string {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+"/wei/1.0/uploads", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct{ Metadata api.UploadResult }
	if resp.StatusCode != 200 || json.Unmarshal(raw, &out) != nil {
		e.t.Fatalf("upload: %d %s", resp.StatusCode, raw)
	}
	return string(out.Metadata.ID)
}

func TestUploads(t *testing.T) {
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.MaxUploadBytes = 1000 })
	a := e.upload(bytes.Repeat([]byte("a"), 500))
	if b := e.upload(bytes.Repeat([]byte("a"), 500)); a != b {
		t.Fatal("identical content must give the same ID")
	}
	post := func(ct string, body []byte) int {
		req, _ := http.NewRequest("POST", e.srv.URL+"/wei/1.0/uploads", bytes.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := post("application/octet-stream", bytes.Repeat([]byte("z"), 1000)); got != 200 {
		t.Errorf("exactly at the limit: %d", got)
	}
	if got := post("application/octet-stream", bytes.Repeat([]byte("z"), 1001)); got != 413 {
		t.Errorf("over the limit: %d", got)
	}
	if got := post("application/json", []byte("{}")); got != 415 {
		t.Errorf("wrong type: %d", got)
	}
	if got := post("", []byte("x")); got != 415 {
		t.Errorf("no type: %d", got)
	}
	if got := post("application/x-tar", nil); got != 400 {
		t.Errorf("empty: %d", got)
	}
	if e.do("GET", "/uploads", nil).status != 405 {
		t.Error("GET /uploads")
	}
}

// --- Event streams ----------------------------------------------------------

type sseEvent struct{ id, event, data string }

type sseReader struct {
	resp *http.Response
	sc   *bufio.Scanner
	t    *testing.T
}

func (e *env) stream(path string, hdr ...string) *sseReader {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/wei/1.0"+path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return &sseReader{resp: resp, sc: bufio.NewScanner(resp.Body), t: e.t}
}

// next returns the next event or comment ("" event, text in data).
func (s *sseReader) next() (ev sseEvent, ok bool) {
	var cur sseEvent
	have := false
	for s.sc.Scan() {
		line := s.sc.Text()
		switch {
		case line == "":
			if have {
				return cur, true
			}
		case strings.HasPrefix(line, ": "):
			return sseEvent{data: line[2:]}, true
		case strings.HasPrefix(line, "id: "):
			cur.id, have = line[4:], true
		case strings.HasPrefix(line, "event: "):
			cur.event, have = line[7:], true
		case strings.HasPrefix(line, "data: "):
			cur.data, have = line[6:], true
		}
	}
	return sseEvent{}, false
}

// events reads until the stream ends, dropping comments.
func (s *sseReader) events() []sseEvent {
	var out []sseEvent
	for {
		ev, ok := s.next()
		if !ok {
			return out
		}
		if ev.event != "" {
			out = append(out, ev)
		}
	}
}

func TestOperationEventStream(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("POST", "/environments/shop/:up", `{"machines":["web"]}`)
	id := r.meta()["id"].(string)
	e.waitOp(r)

	s := e.stream("/operations/" + id + "/events")
	if ct := s.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	evs := s.events()
	if len(evs) < 5 {
		t.Fatalf("%d events", len(evs))
	}
	var sawOutput bool
	for i, ev := range evs {
		if ev.id != strconv.Itoa(i+1) {
			t.Errorf("event %d has id %s", i, ev.id)
		}
		var body api.OperationEvent
		if err := json.Unmarshal([]byte(ev.data), &body); err != nil || string(body.Kind) != ev.event {
			t.Fatalf("event %q does not match its data: %s", ev.event, ev.data)
		}
		sawOutput = sawOutput || (ev.event == "output" && len(body.Data) > 0)
	}
	if evs[len(evs)-1].event != "done" || !sawOutput {
		t.Fatalf("last %q, sawOutput %v", evs[len(evs)-1].event, sawOutput)
	}

	// Resume with Last-Event-ID.
	resumed := e.stream("/operations/"+id+"/events", "Last-Event-ID", "3").events()
	if len(resumed) != len(evs)-3 || resumed[0].id != "4" {
		t.Fatalf("%d events, first %q", len(resumed), resumed[0].id)
	}
	if got := e.stream("/operations/"+id+"/events", "Last-Event-ID", strconv.Itoa(len(evs))).events(); len(got) != 0 {
		t.Fatalf("%d events after the last", len(got))
	}
	for _, bad := range []string{"x", "-1", "1.5"} {
		if r := e.do("GET", "/operations/"+id+"/events", nil, "Last-Event-ID", bad); r.status != 400 {
			t.Errorf("Last-Event-ID %q: %d", bad, r.status)
		}
	}
	if r := e.do("GET", "/operations/00000000-0000-0000-0000-000000000000/events", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
}

func TestOperationStreamFollowsLiveAndHeartbeats(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.fake.SetStepDelay(300 * time.Millisecond)
	r := e.do("POST", "/environments/shop/:up", `{"machines":["db"],"provision":"never"}`)
	id := r.meta()["id"].(string)
	s := e.stream("/operations/" + id + "/events")
	var comments, events int
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ev, ok := s.next()
		if !ok {
			break
		}
		if ev.event == "" {
			comments++
		} else {
			events++
		}
	}
	if events < 4 {
		t.Fatalf("%d events", events)
	}
	// One comment opens the stream; steps 300 ms apart with a 50 ms heartbeat
	// add several more.
	if comments < 4 {
		t.Fatalf("only %d comments: no heartbeat", comments)
	}
}

func TestStreamFlushesImmediately(t *testing.T) {
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.Heartbeat = time.Hour })
	e.put("shop")
	e.fake.SetStepDelay(time.Hour)
	r := e.do("POST", "/environments/shop/:up", `{"machines":["db"]}`)
	s := e.stream("/operations/" + r.meta()["id"].(string) + "/events")
	got := make(chan sseEvent, 1)
	go func() { ev, _ := s.next(); got <- ev }()
	select {
	case ev := <-got:
		if ev.data != "stream open" {
			t.Fatalf("%+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("headers were not flushed while the operation was idle")
	}
	// The first real event arrives as soon as it exists, without waiting for
	// the heartbeat.
	go func() { ev, _ := s.next(); got <- ev }()
	select {
	case ev := <-got:
		if ev.event == "" || ev.id != "1" {
			t.Fatalf("%+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event was not flushed")
	}
	e.mgr.Cancel(r.meta()["id"].(string))
}

func TestClientLeavingStopsTheHandlers(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.fake.SetStepDelay(time.Hour)
	r := e.do("POST", "/environments/shop/:up", `{"machines":["db"]}`)
	id := r.meta()["id"].(string)
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()
	for range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		for _, p := range []string{"/operations/" + id + "/events", "/events"} {
			req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/wei/1.0"+p, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 10)
			resp.Body.Read(buf)
		}
		cancel()
	}
	waitUntil(t, func() bool { return e.fake.Bus().Subscribers() == 0 })
	waitUntil(t, func() bool { return runtime.NumGoroutine() <= before+3 })
	// The operation is unaffected.
	if got, _ := e.mgr.Get(id); got.Status != api.OpRunning {
		t.Fatalf("%+v", got)
	}
	e.mgr.Cancel(id)
	// The operation writes its result to the state directory as it ends, which
	// must be over before the test's directory is removed.
	waitUntil(t, func() bool { got, _ := e.mgr.Get(id); return got.Status != api.OpRunning })
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	for range 3000 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not reached; goroutines: %d", runtime.NumGoroutine())
}

func TestStateEventsSnapshotFirst(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	s := e.stream("/events")
	first, ok := s.next() // the opening comment
	if !ok || first.event != "" {
		t.Fatalf("%+v", first)
	}
	snap, ok := s.next()
	if !ok || snap.event != "snapshot" {
		t.Fatalf("%+v", snap)
	}
	var se api.StateEvent
	if err := json.Unmarshal([]byte(snap.data), &se); err != nil || len(se.Environments) != 1 || se.Environments[0].Name != "shop" {
		t.Fatalf("%s %v", snap.data, err)
	}
	r := e.do("POST", "/environments/shop/:up", `{"machines":["db"],"provision":"never"}`)
	var sawOp, sawEnv bool
	for !(sawOp && sawEnv) {
		ev, ok := s.next()
		if !ok {
			t.Fatal("stream ended")
		}
		switch ev.event {
		case "operation":
			sawOp = true
		case "environment":
			var se api.StateEvent
			json.Unmarshal([]byte(ev.data), &se)
			if se.Environment.Machines[1].State == api.StateRunning {
				sawEnv = true
			}
		}
	}
	e.waitOp(r)
}

func TestManyEventSubscribersAllGetTheSameStory(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	const n = 10
	results := make(chan []string, n)
	var ready atomic.Int32
	for range n {
		go func() {
			s := e.stream("/events")
			ready.Add(1)
			var seq []string
			for {
				ev, ok := s.next()
				if !ok {
					break
				}
				if ev.event == "operation" {
					var se api.StateEvent
					json.Unmarshal([]byte(ev.data), &se)
					seq = append(seq, string(se.Operation.Status))
					if se.Operation.Status != api.OpRunning {
						break
					}
				}
			}
			results <- seq
		}()
	}
	waitUntil(t, func() bool { return ready.Load() == n && e.fake.Bus().Subscribers() == n })
	time.Sleep(50 * time.Millisecond)
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["db"],"provision":"never"}`))
	for range n {
		seq := <-results
		if fmt.Sprint(seq) != "[running succeeded]" {
			t.Fatalf("%v", seq)
		}
	}
}

// --- Auth endpoints ---------------------------------------------------------

func TestLoginLinkOnlyOnSocket(t *testing.T) {
	sock := newEnv(t, provision.Socket)
	r := sock.do("POST", "/login-links", nil)
	if r.status != 200 || !strings.HasPrefix(r.meta()["url"].(string), "http://127.0.0.1:8460/#login=") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	web := newEnv(t, provision.Web)
	if r := web.do("POST", "/login-links", nil); r.status != 403 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := sock.do("POST", "/sessions", map[string]any{"login_token": "good"}); r.status != 403 {
		t.Fatalf("sessions on the socket: %d", r.status)
	}
	none := newEnv(t, provision.Socket, func(d *provision.Deps) { d.Auth = nil })
	if r := none.do("POST", "/login-links", nil); r.status != 501 {
		t.Fatalf("%d", r.status)
	}
}

func TestSessionEndpoints(t *testing.T) {
	web := newEnv(t, provision.Web)
	r := web.do("POST", "/sessions", map[string]any{"login_token": "good"})
	if r.status != 200 || r.meta()["token"] != "session-1" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s %v", r.status, r.raw, r.header)
	}
	if r := web.do("POST", "/sessions", map[string]any{"login_token": "bad"}); r.status != 401 {
		t.Fatalf("%d", r.status)
	}
	if r := web.do("POST", "/sessions", map[string]any{}); r.status != 400 {
		t.Fatalf("%d", r.status)
	}
	if r := web.do("DELETE", "/sessions/current", nil, "Authorization", "Bearer session-1"); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	if got := web.auth.loggedOut.Load(); got != "session-1" {
		t.Fatalf("logged out %v", got)
	}
}

func TestTerminalTicket(t *testing.T) {
	e := newEnv(t, provision.Web)
	e.put("shop")
	r := e.do("POST", "/environments/shop/machines/web/:terminal-ticket", nil)
	if r.status != 200 || r.meta()["token"] != "ticket-shop-web" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/machines/nope/:terminal-ticket", nil); r.status != 404 {
		t.Fatalf("ticket for a machine that doesn't exist: %d", r.status)
	}
}

// --- Terminal -----------------------------------------------------------------

func wsURL(e *env, path string) string {
	return "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/wei/1.0" + path
}

func TestTerminalWebSocket(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	base := "/environments/shop/machines/web/terminal"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Not running: a plain HTTP 409 before any upgrade.
	if _, resp, err := websocket.Dial(ctx, wsURL(e, base), nil); err == nil || resp == nil || resp.StatusCode != 409 {
		t.Fatalf("dial to a machine that isn't running: %v %v", resp, err)
	}
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	for _, q := range []string{"?cols=0", "?rows=1001", "?cols=x"} {
		if _, resp, err := websocket.Dial(ctx, wsURL(e, base+q), nil); err == nil || resp == nil || resp.StatusCode != 400 {
			t.Errorf("%s: %v %v", q, resp, err)
		}
	}
	if _, resp, err := websocket.Dial(ctx, wsURL(e, "/environments/shop/machines/zz/terminal"), nil); err == nil || resp.StatusCode != 404 {
		t.Errorf("unknown machine: %v %v", resp, err)
	}

	c, _, err := websocket.Dial(ctx, wsURL(e, base+"?cols=100&rows=30"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	readUntil := func(want string) {
		t.Helper()
		var got strings.Builder
		for !strings.Contains(got.String(), want) {
			typ, data, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("read: %v (got %q, want %q)", err, got.String(), want)
			}
			if typ != websocket.MessageBinary {
				t.Fatalf("terminal output must be binary, got text %q", data)
			}
			got.Write(data)
		}
	}
	readUntil("fake terminal for shop/web (100x30)")
	if err := c.Write(ctx, websocket.MessageBinary, []byte("hi\r")); err != nil {
		t.Fatal(err)
	}
	readUntil("hi\r\n$ ")
	// Text messages are control messages; malformed ones are ignored.
	c.Write(ctx, websocket.MessageText, []byte(`not json`))
	c.Write(ctx, websocket.MessageText, []byte(`{"resize":{"cols":0,"rows":5}}`))
	c.Write(ctx, websocket.MessageText, []byte(`{"resize":{"cols":120,"rows":40}}`))
	readUntil("[resized to 120x40]")
	c.Write(ctx, websocket.MessageBinary, []byte("exit\r"))
	var exit *int
	for exit == nil {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("closed before the exit message: %v", err)
		}
		if typ == websocket.MessageText {
			var ctl api.TerminalControl
			if err := json.Unmarshal(data, &ctl); err != nil || ctl.Exit == nil {
				t.Fatalf("%s", data)
			}
			exit = ctl.Exit
		}
	}
	if *exit != 0 {
		t.Fatalf("exit %d", *exit)
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("close: %v", err)
	}
	sizes := e.fake.Resizes("shop", "web")
	if len(sizes) != 2 || sizes[0].Cols != 100 || sizes[1].Rows != 40 {
		t.Fatalf("%+v", sizes)
	}
}

func TestTerminalClientDisconnect(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	before := runtime.NumGoroutine()
	for range 10 {
		c, _, err := websocket.Dial(ctx, wsURL(e, "/environments/shop/machines/web/terminal"), nil)
		if err != nil {
			t.Fatal(err)
		}
		c.Read(ctx)
		c.CloseNow()
	}
	waitUntil(t, func() bool { return runtime.NumGoroutine() <= before+3 })
}

func TestTerminalRejectsCrossOrigin(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, wsURL(e, "/environments/shop/machines/web/terminal"),
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}})
	if err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatalf("%v %v", resp, err)
	}
}

// --- Panics and engine errors ---------------------------------------------------

type panicEngine struct{ engine.Engine }

func (panicEngine) Server(context.Context) (api.Server, error) { panic("boom") }

type errEngine struct {
	engine.Engine
	err error
}

func (e errEngine) ListBoxes(context.Context) ([]api.Box, error) { return nil, e.err }

func TestEngineErrorMapping(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
	}{
		{"invalid", engine.Invalid(api.FieldErrors{{Pointer: "/x", Reason: "bad"}}, "bad input"), 400},
		{"not found", engine.NotFound("gone"), 404},
		{"conflict", engine.Conflict("state"), 409},
		{"unsupported", engine.Unsupported("later"), 501},
		{"busy", &operation.BusyError{Environment: "e", Machine: "m", Holder: "op"}, 409},
		{"shutting down", operation.ErrShuttingDown, 503},
		{"unexpected", errors.New("secret internal detail"), 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.Engine = errEngine{d.Engine, tt.err} })
			r := e.do("GET", "/boxes", nil)
			if r.status != tt.status {
				t.Fatalf("%d: %s", r.status, r.raw)
			}
			if strings.Contains(string(r.raw), "secret internal detail") {
				t.Fatal("internal error details leaked")
			}
		})
	}
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.Engine = panicEngine{d.Engine} })
	if r := e.do("GET", "/", nil); r.status != 500 || r.body["type"] != "error" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

// With the daemon's configuration forcing isolation, a spec that says nothing is taken (the engine raises it), a spec that
// explicitly asks for less is refused naming the field and the setting, and one that asks for the same or more is taken.
func TestPutEnvironmentWithForcedIsolation(t *testing.T) {
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.ForceIsolation = api.IsolationPeers })
	with := func(egress map[string]any) reply {
		body := specBody()
		if egress != nil {
			body["machines"].([]any)[1].(map[string]any)["egress"] = egress
		}
		return e.do("PUT", "/environments/shop", body)
	}
	if r := with(nil); r.status != 200 {
		t.Fatalf("nothing said: %d %s", r.status, r.raw)
	}
	for _, level := range []string{"peers", "alone"} {
		if r := with(map[string]any{"isolation": level}); r.status != 200 {
			t.Fatalf("%s: %d %s", level, r.status, r.raw)
		}
	}
	r := with(map[string]any{"isolation": "none"})
	if r.status != 400 {
		t.Fatalf("none: %d %s", r.status, r.raw)
	}
	f := r.fields()
	if len(f) != 1 || f[0]["pointer"] != "/machines/1/egress/isolation" || !strings.Contains(f[0]["reason"].(string), "egress.force_isolation") {
		t.Errorf("%s", r.raw)
	}
	// Without the setting, none is fine.
	e2 := newEnv(t, provision.Socket)
	body := specBody()
	body["machines"].([]any)[1].(map[string]any)["egress"] = map[string]any{"isolation": "none"}
	if r := e2.do("PUT", "/environments/shop", body); r.status != 200 {
		t.Fatalf("without the setting: %d %s", r.status, r.raw)
	}
}

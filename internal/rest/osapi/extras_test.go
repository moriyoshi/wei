package osapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestDebugLog(t *testing.T) {
	e := startEnv(t, nil)

	// What `incus admin os info` sends.
	status, m := e.call("GET", "/os/1.0/debug/log?unit=incus-osd.service&boot=0&entries=100", "")
	if status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	entries := md(t, m).([]any)
	if len(entries) != 2 || entries[0].(map[string]any)["MESSAGE"] != "hello" {
		t.Fatalf("entries = %v", entries)
	}
	raw, _ := json.Marshal(entries)
	if strings.Contains(string(raw), "SECRETVALUE") {
		t.Fatalf("a credential left the host: %s", raw)
	}
	want := []string{"journalctl", "--output=json", "--no-pager", "--boot=0", "--lines=100", "--unit=incus-osd.service"}
	if got := e.runner.last("journalctl"); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q", got)
	}

	bad := []string{
		"unit=--vacuum-size%3D1", "unit=a%20b", "unit=a%3Bid", "boot=all", "entries=0", "entries=100000", "entries=-3",
		"since=--flush", "until=now%0A--rotate", "unit=" + strings.Repeat("a", 300),
	}
	for _, q := range bad {
		before := len(e.runner.calls)
		status, m := e.call("GET", "/os/1.0/debug/log?"+q, "")
		if status != 400 || m["type"] != "error" {
			t.Errorf("%s: %d %v", q, status, m)
		}
		if len(e.runner.calls) != before {
			t.Errorf("%s: journalctl was run for an invalid request", q)
		}
	}
	if status, _ := e.call("POST", "/os/1.0/debug/log", ""); status != 501 {
		t.Fatalf("POST = %d", status)
	}
}

func TestDebugFailures(t *testing.T) {
	e := startEnv(t, nil)
	e.runner.err["journalctl"] = fmt.Errorf("journalctl: exit status 1")
	e.runner.err["ps"] = fmt.Errorf("ps: not found")
	for _, p := range []string{"/os/1.0/debug/log", "/os/1.0/debug/processes"} {
		if status, m := e.call("GET", p, ""); status != 500 || m["type"] != "error" {
			t.Errorf("%s = %d %v", p, status, m)
		}
	}
}

func TestDebugProcessesAndIndex(t *testing.T) {
	e := startEnv(t, nil)
	e.runner.out["ps"] = "root 1 init\nroot 2 daemon --password=hunter2\n"
	_, m := e.call("GET", "/os/1.0/debug/processes", "")
	out := md(t, m).(string)
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "init") {
		t.Fatalf("out = %q", out)
	}
	if got := e.runner.last("ps"); !reflect.DeepEqual(got, []string{"ps", "fauxww"}) {
		t.Fatalf("argv = %q", got)
	}
	_, m = e.call("GET", "/os/1.0/debug", "")
	if !equalJSON(md(t, m), []string{"/os/1.0/debug/log", "/os/1.0/debug/processes"}) {
		t.Fatalf("debug = %v", md(t, m))
	}
}

func TestLicenses(t *testing.T) {
	e := startEnv(t, nil)
	_, m := e.call("GET", "/os/1.0/licenses", "")
	if !equalJSON(md(t, m), []string{"/os/1.0/licenses/debian:incus", "/os/1.0/licenses/local:wei"}) {
		t.Fatalf("licenses = %v", md(t, m))
	}
	_, m = e.call("GET", "/os/1.0/licenses/debian:incus", "")
	lic := md(t, m).(map[string]any)
	if lic["name"] != "incus" || lic["type"] != "debian" || lic["content"] != "Incus is Apache-2.0\n" {
		t.Fatalf("license = %v", lic)
	}
	if status, _ := e.call("GET", "/os/1.0/licenses/debian:nope", ""); status != 404 {
		t.Fatalf("unknown license: %d", status)
	}
	e = startEnv(t, func(o *Options) { o.Licenses = nil })
	if _, m := e.call("GET", "/os/1.0/licenses", ""); !equalJSON(md(t, m), []string{}) {
		t.Fatalf("empty list = %v", md(t, m))
	}
	if status, _ := e.call("GET", "/os/1.0/licenses/debian:incus", ""); status != 404 {
		t.Fatalf("status %d", status)
	}
}

func TestPoweroff(t *testing.T) {
	e := startEnv(t, func(o *Options) { o.Power = nil })
	if status, _ := e.call("POST", "/os/1.0/system/:poweroff", ""); status != 501 {
		t.Fatalf("without a Power: %d", status)
	}
	e = startEnv(t, nil)
	for _, body := range []string{`{"next_boot_version":"oldest"}`, `{"next_boot_version":"current"}`, `{"next_boot_version":`} {
		if status, _ := e.call("POST", "/os/1.0/system/:poweroff", body); status != 400 {
			t.Errorf("%s = %d", body, status)
		}
	}
	none(t, e.power.events)
	select {
	case <-e.clock.seen:
		t.Fatal("a refused request scheduled a poweroff")
	case <-time.After(20 * time.Millisecond):
	}
	if status, _ := e.call("POST", "/os/1.0/system/:poweroff", `{"next_boot_version":"newest"}`); status != 200 {
		t.Fatalf("status %d", status)
	}
}

func TestShutdownRunsAcknowledgedActions(t *testing.T) {
	e := startEnv(t, nil)
	if status, _ := e.call("POST", "/os/1.0/applications/incus/:restart", ""); status != 200 {
		t.Fatalf("status %d", status)
	}
	<-e.clock.seen
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// The clock never fired: Shutdown cut the delay short and still ran it.
	if got := recv(t, e.app.events); got != "restart" {
		t.Fatalf("event = %q", got)
	}
}

func TestShutdownBeforeServe(t *testing.T) {
	e := startEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.srv.Shutdown(ctx)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	if err := e.srv.Serve(ln); err != nil {
		t.Fatalf("serve after shutdown: %v", err)
	}
	if _, err := ln.Accept(); err == nil {
		t.Fatal("listener left open")
	}
}

func TestNewRequiresHostAndApp(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := New(Options{Host: brokenHost{}}); err == nil {
		t.Fatal("want an error without App")
	}
}

// ---- the mounted provisioning handler ----

func TestProvisionMountIsOptional(t *testing.T) {
	e := startEnv(t, nil)
	if status, m := e.call("GET", "/os/wei/1.0", ""); status != 404 || m["type"] != "error" {
		t.Fatalf("%d %v", status, m)
	}
}

// recordingHandler stands in for the provisioning API.
type recordingHandler struct {
	mu   sync.Mutex
	last *http.Request
	h    http.HandlerFunc
}

func (r *recordingHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.last = req
	r.mu.Unlock()
	r.h(w, req)
}

func TestProvisionReceivesRequestsUntouched(t *testing.T) {
	var gotPath, gotRaw, gotQuery, gotProxy, gotMethod, gotBody string
	rec := &recordingHandler{h: func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotRaw, gotQuery, gotMethod, gotBody = r.URL.Path, r.URL.EscapedPath(), r.URL.RawQuery, r.Method, string(b)
		gotProxy = r.Header.Get(ProxyHeader)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}}
	e := startEnv(t, func(o *Options) { o.Provision = rec })
	tests := []struct{ method, path, wantPath, wantRaw string }{
		{"GET", "/os/wei/1.0", "/wei/1.0", "/wei/1.0"},
		{"GET", "/os/wei/1.0/", "/wei/1.0/", "/wei/1.0/"},
		{"POST", "/os/wei/1.0/environments/shop/:up?x=1", "/wei/1.0/environments/shop/:up", "/wei/1.0/environments/shop/:up"},
		{"PUT", "/os/wei/1.0/environments/a%2Fb", "/wei/1.0/environments/a/b", "/wei/1.0/environments/a%2Fb"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			status, _ := e.callRaw(tt.method, tt.path, "payload")
			if status != 200 || gotPath != tt.wantPath || gotRaw != tt.wantRaw || gotMethod != tt.method || gotBody != "payload" {
				t.Fatalf("status %d, handler saw %s %s (%s) body %q", status, gotMethod, gotPath, gotRaw, gotBody)
			}
			if gotProxy != "/os" {
				t.Fatalf("header = %q", gotProxy)
			}
		})
	}
	if gotQuery != "" { // the last one has none
		t.Fatalf("query = %q", gotQuery)
	}
	// Look-alike prefixes are the IncusOS API's, not the provisioner's.
	for _, p := range []string{"/os/wei/1.0x", "/os/provision/1.1", "/os/provisioning/1.0"} {
		if status, _ := e.callRaw("GET", p, ""); status != 404 {
			t.Errorf("%s = %d, want 404 from the IncusOS API", p, status)
		}
	}
	// A bad proxy header doesn't stop provisioning requests, which don't use it.
	status, _ := e.callRaw("GET", "/os/wei/1.0/environments", "", ProxyHeader, "//evil")
	if status != 200 {
		t.Fatalf("status %d", status)
	}
}

// Server-sent events must reach the client as they happen, not when the
// handler returns: the CLI prints provisioner output live.
func TestProvisionStreaming(t *testing.T) {
	release := make(chan struct{})
	rec := &recordingHandler{h: func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: log\ndata: one\n\n")
		fl.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "event: log\ndata: two\n\n")
		fl.Flush()
	}}
	e := startEnv(t, func(o *Options) { o.Provision = rec })
	resp, err := http.Get(e.incusd.URL + "/os/wei/1.0/operations/x/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	br := bufio.NewReader(resp.Body)
	readEvent := func() string {
		var sb strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("read: %v (have %q)", err, sb.String())
			}
			if line == "\n" {
				return sb.String()
			}
			sb.WriteString(line)
		}
	}
	got := make(chan string, 1)
	go func() { got <- readEvent() }()
	select {
	case ev := <-got:
		if !strings.Contains(ev, "data: one") {
			t.Fatalf("first event = %q", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first event didn't arrive while the handler was still running: the response is buffered")
	}
	close(release)
	if ev := readEvent(); !strings.Contains(ev, "data: two") {
		t.Fatalf("second event = %q", ev)
	}
}

func TestProvisionWebSocket(t *testing.T) {
	rec := &recordingHandler{h: func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(1 << 20)
		ctx := r.Context()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if err := c.Write(ctx, typ, append([]byte("echo:"), data...)); err != nil {
				return
			}
		}
	}}
	e := startEnv(t, func(o *Options) { o.Provision = rec })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(e.incusd.URL, "http") + "/os/wei/1.0/environments/e/machines/m/terminal"
	c, resp, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial: %v (resp %v)", err, resp)
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	for _, msg := range []string{"ls", strings.Repeat("x", 100000)} {
		if err := c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		_, got, err := c.Read(ctx)
		if err != nil || string(got) != "echo:"+msg {
			t.Fatalf("got %d bytes, err %v", len(got), err)
		}
	}
	if err := c.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// Large request bodies stream through (the daemon's upload endpoint takes
// images), so the socket server must not impose a body timeout or buffer.
func TestProvisionLargeUploadStreams(t *testing.T) {
	var n int64
	rec := &recordingHandler{h: func(w http.ResponseWriter, r *http.Request) {
		n, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte("{}"))
	}}
	e := startEnv(t, func(o *Options) { o.Provision = rec })
	const size = 64 << 20
	pr, pw := io.Pipe()
	go func() {
		chunk := make([]byte, 1<<20)
		for i := 0; i < size>>20; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", e.incusd.URL+"/os/wei/1.0/uploads", pr)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if n != size {
		t.Fatalf("handler read %d of %d bytes", n, size)
	}
}

// ---- the real socket ----

func TestListenPermissionsAndStaleSockets(t *testing.T) {
	// Unix socket paths are limited to ~108 bytes and test directories can be
	// longer, so work from inside the directory with a relative name.
	t.Chdir(t.TempDir())

	ln, err := Listen("sub/u.sock")
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat("sub/u.sock")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || st.Mode()&os.ModeSocket == 0 {
		t.Fatalf("mode = %v: only root (incusd) may connect", st.Mode())
	}
	// A live listener is never displaced.
	if _, err := Listen("sub/u.sock"); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("second listener: %v", err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	// Now it's stale; it's replaced.
	ln2, err := Listen("sub/u.sock")
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	ln2.Close()

	// Anything that isn't a socket is left alone.
	if err := os.WriteFile("file", []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen("file"); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("regular file: %v", err)
	}
	if b, _ := os.ReadFile("file"); string(b) != "precious" {
		t.Fatal("file was removed or changed")
	}
}

func TestServeOnUnixSocket(t *testing.T) {
	t.Chdir(t.TempDir())
	e := startEnv(t, nil)
	ln, err := Listen("os.sock")
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := New(Options{Host: e.host, App: e.app})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", "os.sock")
	}}}
	// incusd's own client does exactly this (internal/incusos/client.go).
	resp, err := client.Get("http://incus-os/1.0/system/network")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	resp.Body.Close()
	if m["type"] != "sync" || resp.StatusCode != 200 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("os.sock"); !os.IsNotExist(err) {
		t.Fatalf("socket file left behind: %v", err)
	}
}

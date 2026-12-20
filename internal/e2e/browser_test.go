package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go.starlark.net/starlark"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fakeDriver speaks the driver's protocol (JSON lines, a hello first) and
// answers by a function, so that the client is tested without a browser.
type fakeDriver struct {
	t      *testing.T
	ln     net.Listener
	secret string
	// handle answers one command; it may write to conn itself, or close it.
	handle func(conn net.Conn, cmd map[string]any) (reply any, send bool)
}

func newFakeDriver(t *testing.T, handle func(net.Conn, map[string]any) (any, bool)) *fakeDriver {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDriver{t: t, ln: ln, secret: "s3cret-" + strings.Repeat("x", 20), handle: handle}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go d.serve(c)
		}
	}()
	return d
}

func (d *fakeDriver) ep() BrowserEndpoint {
	return BrowserEndpoint{Addr: d.ln.Addr().String(), Secret: d.secret}
}

func (d *fakeDriver) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReaderSize(c, 1<<20)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var hello map[string]string
	if json.Unmarshal(line, &hello) != nil || hello["hello"] != d.secret {
		return // no answer at all, as the real driver does
	}
	fmt.Fprintln(c, `{"ok":true}`)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var cmd map[string]any
		if json.Unmarshal(line, &cmd) != nil {
			return
		}
		reply, send := d.handle(c, cmd)
		if !send {
			continue
		}
		b, _ := json.Marshal(reply)
		c.Write(append(b, '\n'))
	}
}

func echo(_ net.Conn, cmd map[string]any) (any, bool) {
	return map[string]any{"id": cmd["id"], "ok": true, "result": map[string]any{"cmd": cmd["cmd"]},
		"problems": []map[string]any{{"page": "p1", "kind": "http", "text": "GET /x 409", "status": 409, "method": "GET", "path": "/x"}}}, true
}

func TestBrowserClientTalks(t *testing.T) {
	d := newFakeDriver(t, echo)
	c, err := DialBrowser(context.Background(), d.ep())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	res, probs, err := c.Call(context.Background(), "version", nil, time.Second)
	if err != nil || !strings.Contains(string(res), "version") {
		t.Fatalf("res %s err %v", res, err)
	}
	if len(probs) != 1 || probs[0].Status != 409 || probs[0].Kind != "http" {
		t.Fatalf("problems %+v", probs)
	}
	// the driver's own timeout and error replies come back as errors, and the connection stays usable
	d.handle = func(_ net.Conn, cmd map[string]any) (any, bool) {
		return map[string]any{"id": cmd["id"], "ok": false, "error": "no element matches button \"Go\""}, true
	}
	if _, _, err := c.Call(context.Background(), "click", nil, time.Second); err == nil || !strings.Contains(err.Error(), "no element matches") {
		t.Fatalf("error %v", err)
	}
	d.handle = echo
	if _, _, err := c.Call(context.Background(), "url", nil, time.Second); err != nil {
		t.Fatalf("the connection is usable after an error reply: %v", err)
	}
}

func TestBrowserClientWrongSecretIsRefusedWithoutHanging(t *testing.T) {
	d := newFakeDriver(t, echo)
	ep := d.ep()
	ep.Secret = "wrong"
	start := time.Now()
	_, err := DialBrowser(context.Background(), ep)
	if err == nil || !strings.Contains(err.Error(), "secret was refused") {
		t.Fatalf("error %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("refusal took too long")
	}
	if strings.Contains(err.Error(), ep.Secret) || strings.Contains(err.Error(), d.secret) {
		t.Fatal("an error message holds a secret")
	}
}

func TestBrowserClientNothingListening(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	_, err := DialBrowser(context.Background(), BrowserEndpoint{Addr: addr, Secret: "x"})
	if err == nil || !strings.Contains(err.Error(), "cannot reach the browser driver") {
		t.Fatalf("error %v", err)
	}
}

func TestBrowserClientLostDriverIsAClearErrorForEverCall(t *testing.T) {
	d := newFakeDriver(t, func(c net.Conn, cmd map[string]any) (any, bool) {
		c.Close() // the container is gone mid-command
		return nil, false
	})
	c, err := DialBrowser(context.Background(), d.ep())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, _, err = c.Call(context.Background(), "click", nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "browser driver was lost during click") {
		t.Fatalf("error %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("a lost driver is noticed at once, not at the time limit")
	}
	_, _, err = c.Call(context.Background(), "url", nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "lost earlier") {
		t.Fatalf("later calls say so: %v", err)
	}
}

func TestBrowserClientHungDriverEndsAtTheLimit(t *testing.T) {
	old := browserSlack
	browserSlack = 100 * time.Millisecond
	defer func() { browserSlack = old }()
	d := newFakeDriver(t, func(net.Conn, map[string]any) (any, bool) { return nil, false })
	c, _ := DialBrowser(context.Background(), d.ep())
	start := time.Now()
	_, _, err := c.Call(context.Background(), "click", nil, 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "hung") {
		t.Fatalf("error %v", err)
	}
	if el := time.Since(start); el < 250*time.Millisecond || el > 3*time.Second {
		t.Fatalf("ended after %s", el)
	}
}

func TestBrowserClientCancelEndsTheWait(t *testing.T) {
	d := newFakeDriver(t, func(net.Conn, map[string]any) (any, bool) { return nil, false })
	c, _ := DialBrowser(context.Background(), d.ep())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	_, _, err := c.Call(ctx, "click", nil, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("error %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("cancel did not end the wait")
	}
}

func TestBrowserClientRefusesATooLargeReplyAndCommand(t *testing.T) {
	d := newFakeDriver(t, func(c net.Conn, cmd map[string]any) (any, bool) {
		// more than the limit in one line, written in pieces
		chunk := []byte(strings.Repeat("a", 1<<20))
		for i := 0; i < 66; i++ {
			if _, err := c.Write(chunk); err != nil {
				break
			}
		}
		return nil, false
	})
	c, _ := DialBrowser(context.Background(), d.ep())
	if _, _, err := c.Call(context.Background(), "picture", nil, 20*time.Second); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("error %v", err)
	}
	c2, _ := DialBrowser(context.Background(), newFakeDriver(t, echo).ep())
	big := strings.Repeat("a", 300<<10)
	if _, _, err := c2.Call(context.Background(), "fill", map[string]any{"text": big}, time.Second); err == nil || !strings.Contains(err.Error(), "too large to send") {
		t.Fatalf("error %v", err)
	}
	// that was refused before sending: the connection is fine
	if _, _, err := c2.Call(context.Background(), "url", nil, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserClientAnswerToAnotherCommandIsAnError(t *testing.T) {
	d := newFakeDriver(t, func(_ net.Conn, cmd map[string]any) (any, bool) {
		return map[string]any{"id": 99, "ok": true}, true
	})
	c, _ := DialBrowser(context.Background(), d.ep())
	if _, _, err := c.Call(context.Background(), "url", nil, time.Second); err == nil || !strings.Contains(err.Error(), "answer to command 99") {
		t.Fatalf("error %v", err)
	}
}

func TestPageAllowanceMatching(t *testing.T) {
	re := regexp.MustCompile("ended at once")
	a := &pageAllowance{Kind: "http", Status: 409, Method: "post", Path: "/screens", Text: re, Why: "a command that exits at once"}
	yes := BrowserProblem{Kind: "http", Status: 409, Method: "POST", Path: "/wei/1.0/environments/x/machines/m/screens/desktop/commands", Text: "POST ... 409 ended at once"}
	if !a.matches(yes) {
		t.Fatal("should match")
	}
	for name, p := range map[string]BrowserProblem{
		"kind":   {Kind: "script", Status: 409, Method: "POST", Path: "/screens", Text: "ended at once"},
		"status": {Kind: "http", Status: 500, Method: "POST", Path: "/screens", Text: "ended at once"},
		"method": {Kind: "http", Status: 409, Method: "GET", Path: "/screens", Text: "ended at once"},
		"path":   {Kind: "http", Status: 409, Method: "POST", Path: "/other", Text: "ended at once"},
		"text":   {Kind: "http", Status: 409, Method: "POST", Path: "/screens", Text: "other"},
	} {
		if a.matches(p) {
			t.Errorf("a different %s must not match", name)
		}
	}
	if s := a.String(); !strings.Contains(s, "409") || !strings.Contains(s, "exits at once") {
		t.Errorf("describes itself: %s", s)
	}
}

func TestBrowserEndpointHandOver(t *testing.T) {
	ep := BrowserEndpoint{Addr: "127.0.0.1:23456", Secret: "thesecret-0123456789", Trace: true}
	args, env := ep.EnvForInner()
	if strings.Contains(strings.Join(args, " "), ep.Secret) {
		t.Fatal("the secret is on a command line")
	}
	t.Setenv(browserSecretEnv, "")
	t.Setenv(browserAddrEnv, "")
	t.Setenv(browserTraceEnv, "")
	t.Setenv(browserMissingEnv, "")
	if got, why := BrowserFromEnv(); got != nil || why != "" {
		t.Fatalf("nothing handed over: %v %q", got, why)
	}
	t.Setenv(browserAddrEnv, ep.Addr)
	t.Setenv(browserSecretEnv, ep.Secret)
	t.Setenv(browserTraceEnv, "1")
	_ = env
	got, _ := BrowserFromEnv()
	if got == nil || got.Addr != ep.Addr || got.Secret != ep.Secret || !got.Trace {
		t.Fatalf("got %+v", got)
	}
	if os.Getenv(browserSecretEnv) != "" {
		t.Fatal("the secret stays in the environment, for every program a scenario starts")
	}
	t.Setenv(browserMissingEnv, "no podman")
	if got, why := BrowserFromEnv(); got != nil || why != "no podman" {
		t.Fatalf("missing: %v %q", got, why)
	}
}

func TestConfigCapsSaysWhatTheBrowserIs(t *testing.T) {
	cfg := &Config{Target: &fakeTarget{}}
	if c := cfg.Caps()[CapBrowser]; c.OK || c.Reason == "" {
		t.Fatalf("no browser: %+v", c)
	}
	cfg.BrowserMissing = "podman is not installed"
	if c := cfg.Caps()[CapBrowser]; c.OK || c.Reason != "podman is not installed" {
		t.Fatalf("missing: %+v", c)
	}
	cfg.Browser = &BrowserEndpoint{Addr: "127.0.0.1:1", Secret: "x"}
	if c := cfg.Caps()[CapBrowser]; !c.OK {
		t.Fatalf("browser: %+v", c)
	}
}

func TestNeedsBrowser(t *testing.T) {
	mk := func(targets []string, req ...string) *Scenario {
		return &Scenario{Meta: Meta{Targets: targets, Requires: req}}
	}
	list := []*Scenario{mk([]string{"fake"}), mk([]string{"podman", "host"}, "incus", "browser")}
	if NeedsBrowser(list, "fake") {
		t.Error("the fake target has no scenario with a browser")
	}
	if !NeedsBrowser(list, "podman") || !NeedsBrowser(list, "host") {
		t.Error("podman and host have one")
	}
}

// --- The container host, with a stub podman -------------------------------------------------------------------------

// TestHelperDriver is not a test: the stub podman runs it as the "container".
func TestHelperDriver(t *testing.T) {
	if os.Getenv("E2E_HELPER_DRIVER") != "1" {
		t.Skip("a helper process")
	}
	port := os.Getenv("E2E_DRIVER_PORT")
	secret := os.Getenv("E2E_DRIVER_SECRET")
	if _, err := os.Stat(os.Getenv("E2E_HELPER_TAKEN")); err == nil {
		os.Remove(os.Getenv("E2E_HELPER_TAKEN"))
		fmt.Printf("driver: cannot listen on 127.0.0.1:%s: address in use\n", port)
		os.Exit(3)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Printf("driver: cannot listen on 127.0.0.1:%s: %v\n", port, err)
		os.Exit(3)
	}
	d := &fakeDriver{t: t, ln: ln, secret: secret, handle: echo}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go d.serve(c)
		}
	}()
	fmt.Printf("driver ready %s\n", port)
	// until podman rm
	for {
		if _, err := os.Stat(os.Getenv("E2E_HELPER_STOP")); err == nil {
			os.Exit(0)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stubPodman writes a podman that records its arguments, says images exist
// (unless told otherwise), and runs the helper driver for `run`.
func stubPodman(t *testing.T, dir string, imageExists bool) (bin, calls string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	calls = filepath.Join(dir, "calls")
	exists := "0"
	if !imageExists {
		exists = "1"
	}
	bin = filepath.Join(dir, "podman")
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %[1]s
for a in "$@"; do case $a in E2E_DRIVER_PORT=*) export "$a";; esac; done
case "$1" in
  image) exit %[2]s ;;
  build|pull) exit 0 ;;
  rm) touch %[3]s; exit 0 ;;
  run) rm -f %[3]s; E2E_HELPER_DRIVER=1 E2E_HELPER_STOP=%[3]s E2E_HELPER_TAKEN=%[4]s exec %[5]s -test.run=TestHelperDriver -test.v=false ;;
esac
exit 1
`, calls, exists, filepath.Join(dir, "stop"), filepath.Join(dir, "taken"), exe)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func browserRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestBrowserHostStartsAndStops(t *testing.T) {
	dir := t.TempDir()
	bin, calls := stubPodman(t, dir, true)
	var errOut strings.Builder
	h := NewBrowserHost(BrowserHostOptions{Root: browserRoot(t), Network: "container:wei-test-env", RunID: "AbC_123", Podman: bin, Err: &errOut})
	if h.Name() != "wei-test-browser-abc-123" {
		t.Fatalf("name %s", h.Name())
	}
	ctx := context.Background()
	if why := h.Available(ctx); why != "" {
		t.Fatal(why)
	}
	ep, err := h.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := DialBrowser(ctx, *ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Call(ctx, "version", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := h.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Stop(ctx); err != nil {
		t.Fatalf("Stop twice: %v", err)
	}
	b, _ := os.ReadFile(calls)
	log := string(b)
	if strings.Contains(log, ep.Secret) {
		t.Fatal("the secret is on a podman command line")
	}
	var sawRun bool
	for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
		f := strings.Fields(l)
		switch f[0] {
		case "run":
			sawRun = true
			for _, want := range []string{"--rm", "--name wei-test-browser-abc-123", "--init", "--ipc=host", "--network container:wei-test-env", "-e E2E_DRIVER_SECRET "} {
				if !strings.Contains(l+" ", want) {
					t.Errorf("run lacks %q: %s", want, l)
				}
			}
		case "rm":
			if f[len(f)-1] != h.Name() {
				t.Errorf("rm names something other than our container: %s", l)
			}
		case "image", "build", "pull":
		default:
			t.Errorf("podman verb not expected: %s", l)
		}
	}
	if !sawRun {
		t.Fatal("no run")
	}
}

func TestBrowserHostRetriesATakenPort(t *testing.T) {
	dir := t.TempDir()
	bin, calls := stubPodman(t, dir, true)
	os.WriteFile(filepath.Join(dir, "taken"), nil, 0o644)
	h := NewBrowserHost(BrowserHostOptions{Root: browserRoot(t), Network: "host", RunID: "retry", Podman: bin})
	defer h.Stop(context.Background())
	if _, err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(calls)
	if n := strings.Count(string(b), "run --rm"); n != 2 {
		t.Fatalf("expected a second try on another port, got %d runs:\n%s", n, b)
	}
}

func TestBrowserHostWithoutImageOrPodmanSaysWhy(t *testing.T) {
	dir := t.TempDir()
	bin, calls := stubPodman(t, dir, false)
	h := NewBrowserHost(BrowserHostOptions{Root: browserRoot(t), Network: "host", RunID: "noimg", Podman: bin})
	why := h.Available(context.Background())
	if !strings.Contains(why, "2.9 GB") || !strings.Contains(why, "--pull-browser-image") {
		t.Fatalf("reason: %q", why)
	}
	if _, err := h.Start(context.Background()); err == nil {
		t.Fatal("Start without the image and without Pull must fail")
	}
	if b, _ := os.ReadFile(calls); strings.Contains(string(b), "pull") {
		t.Fatalf("nothing is downloaded unless asked: %s", b)
	}
	if pf := h.Preflight(context.Background()); len(pf) != 1 || pf[0].OK {
		t.Fatalf("preflight: %+v", pf)
	}
	h2 := NewBrowserHost(BrowserHostOptions{Root: browserRoot(t), Network: "host", RunID: "nopodman", Podman: filepath.Join(dir, "no-such-podman")})
	if why := h2.Available(context.Background()); !strings.Contains(why, "podman is not installed") {
		t.Fatalf("reason: %q", why)
	}
	// With Pull, the download is done (and was announced with its size).
	var errOut strings.Builder
	h3 := NewBrowserHost(BrowserHostOptions{Root: browserRoot(t), Network: "host", RunID: "pull", Podman: bin, Pull: true, Err: &errOut})
	defer h3.Stop(context.Background())
	if _, err := h3.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "2.9 GB") {
		t.Fatalf("the size is said before the download: %q", errOut.String())
	}
}

func TestBrowserImageTagFollowsTheDriversFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "test", "browser")
	os.MkdirAll(dir, 0o755)
	for _, n := range []string{"Containerfile", "package.json", "package-lock.json", "protocol.mjs", "backend.mjs", "driver.mjs"} {
		os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644)
	}
	h := NewBrowserHost(BrowserHostOptions{Root: root, Network: "host", RunID: "t"})
	before := h.ImageTag()
	os.WriteFile(filepath.Join(dir, "backend.mjs"), []byte("changed"), 0o644)
	if h.ImageTag() == before {
		t.Fatal("the image tag does not follow the driver")
	}
}

// --- The real driver's protocol tests -------------------------------------------------------------------------------

func TestBrowserDriverProtocolTests(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the driver's protocol tests (test/browser) are not run")
	}
	dir := filepath.Join(browserRoot(t), "test", "browser")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--test")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node --test in test/browser: %v\n%s", err, out)
	}
}

// --- The web UI check ---------------------------------------------------------------------------------------------

type uiTarget struct {
	Target
	sock string
}

func (u uiTarget) Socket() string { return u.sock }

// uiDaemon serves a login link at a Unix socket, and the pages at an HTTP port.
func uiDaemon(t *testing.T, pages map[string]string, types map[string]string) Target {
	t.Helper()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if ct := types[r.URL.Path]; ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(web.Close)
	dir, err := os.MkdirTemp("", "ui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"type":"sync","status":"Success","status_code":200,"metadata":{"url":%q}}`, web.URL+"/#login=zzz")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return uiTarget{sock: sock}
}

func TestCheckWebUI(t *testing.T) {
	ctx := context.Background()
	t.Run("a daemon built without the UI", func(t *testing.T) {
		tg := uiDaemon(t, map[string]string{"/": "<html><body>The web UI is not built into this daemon.</body></html>"}, nil)
		why := CheckWebUI(ctx, tg)
		if !strings.Contains(why, "no web UI built in") || !strings.Contains(why, "make screen ui") {
			t.Fatalf("reason: %q", why)
		}
	})
	t.Run("a UI without the viewer", func(t *testing.T) {
		tg := uiDaemon(t, map[string]string{"/": `<script type="module" src="/assets/index-1.js"></script>`, "/assets/index-1.js": "console.log(1)"}, nil)
		if why := CheckWebUI(ctx, tg); !strings.Contains(why, "no screen viewer") {
			t.Fatalf("reason: %q", why)
		}
	})
	t.Run("a UI with the viewer", func(t *testing.T) {
		tg := uiDaemon(t, map[string]string{
			"/": `<script type="module" src="/assets/index-1.js"></script>`, "/assets/index-1.js": `import("./screen-ab.wasm")`, "/assets/screen-ab.wasm": "\x00asm",
		}, map[string]string{"/assets/screen-ab.wasm": "application/wasm"})
		if why := CheckWebUI(ctx, tg); why != "" {
			t.Fatalf("reason: %q", why)
		}
	})
}

// TestPageTroubleSaysEachThingOnce: a CSP violation for every element is one line with a count, and an allowance
// that never happened is reported.
func TestPageTroubleSaysEachThingOnce(t *testing.T) {
	s := &Session{}
	csp := "Applying inline style violates the following Content Security Policy directive 'style-src 'self''. Either a hash ('sha256-%s') is required."
	var probs []BrowserProblem
	for i := 0; i < 30; i++ {
		probs = append(probs, BrowserProblem{Page: "p1", Kind: "csp", Text: fmt.Sprintf(csp, []string{"AAA", "BBB", "CCC"}[i%3])})
	}
	probs = append(probs, BrowserProblem{Page: "p1", Kind: "script", Text: "boom is not defined"})
	s.notePageProblems(probs)
	err := s.pageTrouble("while checking", false)
	if err == nil {
		t.Fatal("trouble expected")
	}
	msg := err.Error()
	if n := strings.Count(msg, "\n  p1:"); n != 2 {
		t.Fatalf("two kinds, said once each, got %d:\n%s", n, msg)
	}
	if !strings.Contains(msg, "(x30)") || !strings.Contains(msg, "boom is not defined") {
		t.Fatalf("message:\n%s", msg)
	}
	if strings.Contains(msg, "AAA") {
		t.Fatalf("the hash is not part of the message:\n%s", msg)
	}
	// an allowance that was never used
	st := s.browserState()
	st.pages["p1"] = &pageRec{id: "p1", allow: []*pageAllowance{{Kind: "http", Status: 409, Why: "a takeover"}}}
	err = s.pageTrouble("at the end", true)
	if err == nil || !strings.Contains(err.Error(), "which never happened") || !strings.Contains(err.Error(), "409") {
		t.Fatalf("unused allowance: %v", err)
	}
}

// TestTraceIsFetchedInPieces: a trace larger than a reply is read in several.
func TestTraceIsFetchedInPieces(t *testing.T) {
	data := make([]byte, 20<<20+123)
	for i := range data {
		data[i] = byte(i * 7)
	}
	calls := 0
	d := newFakeDriver(t, func(_ net.Conn, cmd map[string]any) (any, bool) {
		calls++
		off, n := int(cmd["offset"].(float64)), int(cmd["length"].(float64))
		end := min(off+n, len(data))
		return map[string]any{"id": cmd["id"], "ok": true, "result": map[string]any{"data": base64.StdEncoding.EncodeToString(data[off:end])}}, true
	})
	c, err := DialBrowser(context.Background(), d.ep())
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&Session{}).fetchTrace(context.Background(), c, "p1", int64(len(data)))
	if err != nil || !bytes.Equal(got, data) || calls != 3 {
		t.Fatalf("err %v, equal %v, calls %d", err, bytes.Equal(got, data), calls)
	}
}

func TestAnInputSentBeforeTheInputsChannelIsUpWaitsForIt(t *testing.T) {
	s := &Session{ctx: context.Background()}
	polls := 0
	s.waitInputsUp(func() bool { polls++; return polls >= 4 })
	if polls != 4 {
		t.Errorf("asked %d times, want it to stop at the 4th", polls)
	}
	// A channel that never comes: the wait ends at the limit, and the input then says why it cannot be sent.
	defer func(w time.Duration) { inputsWait = w }(inputsWait)
	inputsWait = 200 * time.Millisecond
	start := time.Now()
	s.waitInputsUp(func() bool { return false })
	if d := time.Since(start); d < 150*time.Millisecond || d > 2*time.Second {
		t.Errorf("waited %v for a channel that never comes, want about 200ms", d)
	}
}

// An allowance with required=False is for what may or may not happen (it depends on timing the scenario cannot
// decide): not happening is no failure, happening is no trouble, and the reason is mandatory.
func TestAnOptionalAllowanceNeedsNoOccurrence(t *testing.T) {
	var def *builtinDef
	for i, b := range builtinDefs() {
		if b.Name == "page_allow" {
			def = &builtinDefs()[i]
		}
	}
	if def == nil {
		t.Fatal("no page_allow")
	}
	s := &Session{log: &lockedBuffer{}, start: time.Now()}
	st := s.browserState()
	st.pages["p1"] = &pageRec{id: "p1"}
	page := dictOf("id", "p1")
	call := func(kw ...starlark.Tuple) error {
		_, err := def.Fn(s, &starlark.Thread{}, starlark.Tuple{page, starlark.String("http")}, kw)
		return err
	}
	kw := func(k string, v starlark.Value) starlark.Tuple { return starlark.Tuple{starlark.String(k), v} }
	if err := call(kw("status", starlark.MakeInt(409)), kw("required", starlark.False)); err == nil || !strings.Contains(err.Error(), "needs why") {
		t.Fatalf("required=False without a reason was accepted: %v", err)
	}
	if err := call(kw("status", starlark.MakeInt(409)), kw("required", starlark.False), kw("why", starlark.String("only when the poll lands in the seconds of the halt"))); err != nil {
		t.Fatal(err)
	}
	if err := s.pageTrouble("at the end", true); err != nil {
		t.Fatalf("an optional allowance that never happened is a failure: %v", err)
	}
	// What is allowed is not trouble when it happens, and a required one still fails when it does not.
	s.notePageProblems([]BrowserProblem{{Page: "p1", Kind: "http", Status: 409, Method: "GET", Path: "/x"}})
	if err := s.pageTrouble("at the end", true); err != nil {
		t.Fatalf("an allowed 409 is trouble: %v", err)
	}
	if err := call(kw("status", starlark.MakeInt(500)), kw("why", starlark.String("a required one"))); err != nil {
		t.Fatal(err)
	}
	if err := s.pageTrouble("at the end", true); err == nil || !strings.Contains(err.Error(), "which never happened") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("a required allowance that never happened: %v", err)
	}
}

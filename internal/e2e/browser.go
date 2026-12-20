package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/client"
)

// The browser of the whole-chain scenarios (.agents/docs/design/e2e-browser.md).
//
// A real Chromium runs in a container made from Playwright's pinned image plus
// the driver in test/browser. The driver is a small TCP server that takes one
// JSON command per line after a secret, and this file is both halves of the
// other side: BrowserHost starts and removes the container, BrowserClient talks
// to the driver.
//
// The driver listens on the loopback of the network it shares with the
// runner, which every process there can reach: so it refuses everything that
// does not begin with its secret, which goes by the environment (never by a
// command line) and is never written to a log or a report.

// CapBrowser: a real browser can be driven. Scenarios that call page_*
// builtins require it.
const CapBrowser = "browser"

const (
	// BrowserBaseImage is Playwright's pinned image; the driver's image is built
	// FROM it, locally, and carries a hash of test/browser in its tag.
	BrowserBaseImage = "mcr.microsoft.com/playwright:v1.66.0-noble"
	// BrowserBaseImageSize is said before anything is downloaded.
	BrowserBaseImageSize = "about 2.9 GB"
	// BrowserImageRepo is the driver's image; only objects named like this and
	// like BrowserContainerPrefix are ever started, built or removed.
	BrowserImageRepo       = "localhost/wei-test-browser"
	BrowserContainerPrefix = "wei-test-browser-"

	browserSecretEnv  = "INCUS_E2E_BROWSER_SECRET"
	browserAddrEnv    = "INCUS_E2E_BROWSER_ADDR"
	browserMissingEnv = "INCUS_E2E_BROWSER_MISSING"
	browserTraceEnv   = "INCUS_E2E_BROWSER_TRACE"
)

// BrowserEndpoint is where a driver listens and what opens it.
type BrowserEndpoint struct {
	Addr   string // 127.0.0.1:port, on the runner's own loopback
	Secret string
	// Trace says that Playwright's traces may be taken (and kept with the
	// report of a failure): they hold tokens and tickets, so only where the
	// environment is thrown away (the podman target).
	Trace bool
}

// EnvForInner is how the outer runner hands the endpoint to the inner one: the
// address and flags as arguments of `podman exec`, the secret by name only, so
// that it is in the environment of the podman process and not on a command line.
func (e BrowserEndpoint) EnvForInner() (args []string, env []string) {
	args = []string{"-e", browserAddrEnv + "=" + e.Addr, "-e", browserSecretEnv}
	if e.Trace {
		args = append(args, "-e", browserTraceEnv+"=1")
	}
	return args, []string{browserSecretEnv + "=" + e.Secret}
}

// BrowserFromEnv reads what the outer runner handed over: an endpoint, or the
// reason there is none ("" for neither: nothing was asked for).
func BrowserFromEnv() (*BrowserEndpoint, string) {
	if why := os.Getenv(browserMissingEnv); why != "" {
		return nil, why
	}
	addr, secret := os.Getenv(browserAddrEnv), os.Getenv(browserSecretEnv)
	if addr == "" || secret == "" {
		return nil, ""
	}
	// Not for the processes the scenarios start.
	_ = os.Unsetenv(browserSecretEnv)
	return &BrowserEndpoint{Addr: addr, Secret: secret, Trace: os.Getenv(browserTraceEnv) == "1"}, ""
}

// Caps is what the target can do, and the browser if there is one.
func (c *Config) Caps() Caps {
	caps := Caps{}
	for k, v := range c.Target.Caps() {
		caps[k] = v
	}
	switch {
	case c.Browser != nil:
		caps[CapBrowser] = Cap{OK: true}
	case c.BrowserMissing != "":
		caps[CapBrowser] = Cap{Reason: c.BrowserMissing}
	default:
		caps[CapBrowser] = Cap{Reason: "no browser was set up for this run"}
	}
	return caps
}

// NeedsBrowser says whether any of the scenarios needs the browser on a target
// of these kinds.
func NeedsBrowser(scs []*Scenario, kinds ...string) bool {
	for _, sc := range scs {
		if !contains(sc.Meta.Requires, CapBrowser) {
			continue
		}
		for _, k := range kinds {
			if contains(sc.Meta.Targets, k) {
				return true
			}
		}
	}
	return false
}

// --- The container ------------------------------------------------------------------------------------------------

// BrowserHostOptions says how to start the browser container.
type BrowserHostOptions struct {
	Root string // the repository: test/browser is built from it
	// Network is podman's --network: "host" for a runner on the machine, or
	// "container:<name>" to share another container's loopback.
	Network string
	RunID   string
	// Pull lets the runner download the base image (several GB); without it a
	// missing image makes the browser unavailable, with the size in the reason.
	Pull  bool
	Trace bool
	// Podman is the command to run (default "podman"); the tests point it at a stub.
	Podman string
	Err    io.Writer
}

// BrowserHost is the browser container.
type BrowserHost struct {
	o    BrowserHostOptions
	name string
	mu   sync.Mutex
	proc *exec.Cmd
	done chan struct{}
}

// NewBrowserHost returns a host that has not started anything.
func NewBrowserHost(o BrowserHostOptions) *BrowserHost {
	if o.Podman == "" {
		o.Podman = "podman"
	}
	if o.Err == nil {
		o.Err = io.Discard
	}
	id := regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(o.RunID), "-")
	return &BrowserHost{o: o, name: BrowserContainerPrefix + id}
}

// Name is the container's name.
func (h *BrowserHost) Name() string { return h.name }

// ImageTag names the driver's image after what is in it.
func (h *BrowserHost) ImageTag() string {
	sum := sha256.New()
	dir := filepath.Join(h.o.Root, "test", "browser")
	names := []string{"Containerfile", "package.json", "package-lock.json", "protocol.mjs", "backend.mjs", "driver.mjs"}
	sort.Strings(names)
	for _, n := range names {
		b, _ := os.ReadFile(filepath.Join(dir, n))
		fmt.Fprintf(sum, "%s\x00%d\x00", n, len(b))
		sum.Write(b)
	}
	return BrowserImageRepo + ":" + hex.EncodeToString(sum.Sum(nil))[:12]
}

// quiet runs podman and returns its exit code and output.
func (h *BrowserHost) quiet(ctx context.Context, env []string, args ...string) (int, string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, h.o.Podman, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), buf.String(), nil
	}
	return 0, buf.String(), err
}

// Available says why the browser cannot be had here, or "" if it can: a
// missing podman, or a missing base image (which is not downloaded unless
// asked for, and whose size is said first).
func (h *BrowserHost) Available(ctx context.Context) string {
	if _, err := os.Stat(filepath.Join(h.o.Root, "test", "browser", "driver.mjs")); err != nil {
		return "test/browser (the driver) is not in " + h.o.Root
	}
	code, _, err := h.quiet(ctx, nil, "image", "exists", BrowserBaseImage)
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return "the browser runs in a podman container and podman is not installed"
	}
	if err != nil {
		return "the browser runs in a podman container and podman did not run: " + err.Error()
	}
	if code != 0 && !h.o.Pull {
		return fmt.Sprintf("the browser's base image %s is not here and is %s to download: `podman pull %s`, or run with --pull-browser-image", BrowserBaseImage, BrowserBaseImageSize, BrowserBaseImage)
	}
	return ""
}

// Preflight lists what the browser needs.
func (h *BrowserHost) Preflight(ctx context.Context) []Check {
	why := h.Available(ctx)
	detail := BrowserBaseImage + " (" + BrowserBaseImageSize + ")"
	if why != "" {
		detail = why
	}
	return []Check{{Name: "browser image", OK: why == "", Detail: detail}}
}

// Start makes the image if it is missing and starts the container. It returns
// the endpoint to connect to.
func (h *BrowserHost) Start(ctx context.Context) (*BrowserEndpoint, error) {
	if why := h.Available(ctx); why != "" {
		return nil, errors.New(why)
	}
	if code, _, _ := h.quiet(ctx, nil, "image", "exists", BrowserBaseImage); code != 0 {
		fmt.Fprintf(h.o.Err, "downloading %s (%s)...\n", BrowserBaseImage, BrowserBaseImageSize)
		if code, out, err := h.quiet(ctx, nil, "pull", BrowserBaseImage); err != nil || code != 0 {
			return nil, fmt.Errorf("podman pull %s: exit %d: %v %s", BrowserBaseImage, code, err, lastLines(out, 3))
		}
	}
	tag := h.ImageTag()
	if code, _, _ := h.quiet(ctx, nil, "image", "exists", tag); code != 0 {
		fmt.Fprintf(h.o.Err, "building the browser driver image %s (npm ci of one package; needs the network)...\n", tag)
		dir := filepath.Join(h.o.Root, "test", "browser")
		if code, out, err := h.quiet(ctx, nil, "build", "-t", tag, "-f", filepath.Join(dir, "Containerfile"), dir); err != nil || code != 0 {
			return nil, fmt.Errorf("building the browser driver image failed (exit %d): %v\n%s", code, err, lastLines(out, 15))
		}
	}
	secret, err := randomHex(24)
	if err != nil {
		return nil, err
	}
	// A leftover of the same run id (a runner that was killed) is removed first, by its exact name.
	_, _, _ = h.quiet(ctx, nil, "rm", "-f", "-t", "0", h.name)
	var lastErr error
	for try := 0; try < 4; try++ {
		n, err := rand.Int(rand.Reader, big.NewInt(30000))
		if err != nil {
			return nil, err
		}
		port := 20000 + int(n.Int64())
		ep, err := h.spawn(ctx, tag, secret, port)
		if err == nil {
			return ep, nil
		}
		lastErr = err
		if !errors.Is(err, errBrowserPortTaken) {
			return nil, err
		}
	}
	return nil, lastErr
}

var errBrowserPortTaken = errors.New("the driver's port was taken")

// spawn runs `podman run` attached, so that what the driver says reaches us
// and --rm removes the container when it ends. The secret is in this
// process's environment and in the container's, never on a command line.
func (h *BrowserHost) spawn(ctx context.Context, tag, secret string, port int) (*BrowserEndpoint, error) {
	args := []string{"run", "--rm", "-i", "--name", h.name, "--init", "--ipc=host", "--network", h.o.Network,
		"-e", "E2E_DRIVER_SECRET", "-e", fmt.Sprintf("E2E_DRIVER_PORT=%d", port), "-e", "E2E_DRIVER_STDIN=1", "-e", "E2E_DRIVER_IDLE_MINUTES=720", tag}
	// Not CommandContext: stopping is Stop's business (podman rm), so that Ctrl-C reaches the container too.
	cmd := exec.Command(h.o.Podman, args...)
	cmd.Env = append(os.Environ(), "E2E_DRIVER_SECRET="+secret)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	// The driver lives as long as this pipe, so as long as this process: it used to end after 15 minutes without
	// a connection, which is less than some runs spend between two browser scenarios.
	if _, err := cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("starting the browser container: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting the browser container: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = pw.Close()
		close(done)
	}()
	h.mu.Lock()
	h.proc, h.done = cmd, done
	h.mu.Unlock()

	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			default:
			}
		}
		close(lines)
	}()
	var seen []string
	timeout := time.NewTimer(90 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				all := strings.Join(seen, "\n")
				_ = h.Stop(context.WithoutCancel(ctx))
				if strings.Contains(all, "cannot listen") {
					return nil, errBrowserPortTaken
				}
				return nil, fmt.Errorf("the browser container ended before it was ready:\n%s", lastLines(all, 8))
			}
			seen = append(seen, l)
			if l == fmt.Sprintf("driver ready %d", port) {
				return &BrowserEndpoint{Addr: fmt.Sprintf("127.0.0.1:%d", port), Secret: secret, Trace: h.o.Trace}, nil
			}
		case <-timeout.C:
			_ = h.Stop(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("the browser driver was not ready in 90 s:\n%s", lastLines(strings.Join(seen, "\n"), 8))
		case <-ctx.Done():
			_ = h.Stop(context.WithoutCancel(ctx))
			return nil, ctx.Err()
		}
	}
}

// Stop removes the container. It is safe to call more than once and without a
// Start, and only ever names its own container.
func (h *BrowserHost) Stop(ctx context.Context) error {
	code, out, err := h.quiet(ctx, nil, "rm", "-f", "-t", "2", h.name)
	h.mu.Lock()
	done := h.done
	h.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
	}
	if err != nil {
		return err
	}
	if code != 0 && !strings.Contains(out, "no such container") && !strings.Contains(out, "no container with") && !strings.Contains(out, "does not exist") {
		return fmt.Errorf("podman rm %s: exit %d: %s", h.name, code, strings.TrimSpace(out))
	}
	return nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// --- The client ---------------------------------------------------------------------------------------------------

// BrowserProblem is something a page did on its own that fails a scenario
// unless it was expected: a script error, a Content Security Policy
// violation, a failed request, a response of 400 or more.
type BrowserProblem struct {
	Page   string `json:"page"`
	Kind   string `json:"kind"` // script, csp, console, request, http, websocket, crash
	Text   string `json:"text"`
	Status int    `json:"status,omitempty"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
}

func (p BrowserProblem) String() string {
	switch p.Kind {
	case "http":
		return fmt.Sprintf("http: %s", p.Text)
	default:
		return p.Kind + ": " + p.Text
	}
}

// browserMaxReply bounds what is read from the driver in one line.
const browserMaxReply = 64 << 20

// browserSlack is how long past a command's own limit the client waits for the driver's answer (a variable for the tests).
var browserSlack = 10 * time.Second

// BrowserClient is one connection to the driver. Commands go one at a time.
type BrowserClient struct {
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
	next int
	dead error
}

// DialBrowser connects and says the secret.
func DialBrowser(ctx context.Context, ep BrowserEndpoint) (*BrowserClient, error) {
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := d.DialContext(dctx, "tcp", ep.Addr)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the browser driver at %s: %w (is the browser container running?)", ep.Addr, err)
	}
	c := &BrowserClient{conn: conn, r: bufio.NewReaderSize(conn, 1<<16)}
	hello, _ := json.Marshal(map[string]string{"hello": ep.Secret})
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(append(hello, '\n')); err != nil {
		conn.Close()
		return nil, fmt.Errorf("the browser driver did not take the hello: %w", err)
	}
	line, err := c.readLine()
	if err != nil {
		conn.Close()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the browser driver closed the connection without an answer: the secret was refused, or this is not the driver")
		}
		return nil, fmt.Errorf("the browser driver did not answer the hello: %w", err)
	}
	var ok struct{ Ok bool }
	if json.Unmarshal(line, &ok) != nil || !ok.Ok {
		conn.Close()
		return nil, errors.New("the browser driver refused the hello")
	}
	return c, nil
}

func (c *BrowserClient) readLine() ([]byte, error) {
	var out []byte
	for {
		chunk, err := c.r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > browserMaxReply {
			return nil, fmt.Errorf("the driver sent more than %d bytes in one reply", browserMaxReply)
		}
		switch {
		case err == nil:
			return out, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return nil, err
		}
	}
}

// Call sends a command and waits for its answer, at most `limit` (plus a
// little for the answer to travel). Any failure to talk to the driver ends the
// connection for good: the error says so, and so does every later call.
func (c *BrowserClient) Call(ctx context.Context, cmd string, args map[string]any, limit time.Duration) (json.RawMessage, []BrowserProblem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead != nil {
		return nil, nil, fmt.Errorf("the browser driver was lost earlier (%v); the scenario cannot go on with the browser", c.dead)
	}
	if limit <= 0 {
		limit = 30 * time.Second
	}
	c.next++
	msg := map[string]any{}
	for k, v := range args {
		msg[k] = v
	}
	msg["id"], msg["cmd"], msg["timeout_ms"] = c.next, cmd, limit.Milliseconds()
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, nil, err
	}
	if len(b) > 200<<10 {
		return nil, nil, fmt.Errorf("the command %s is too large to send (%d bytes)", cmd, len(b))
	}
	lose := func(why error) error {
		c.dead = why
		c.conn.Close()
		return fmt.Errorf("the browser driver was lost during %s: %v", cmd, why)
	}
	// A cancelled context unblocks the read by ending the connection.
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	_ = c.conn.SetDeadline(time.Now().Add(limit + browserSlack))
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		return nil, nil, lose(err)
	}
	line, err := c.readLine()
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, nil, lose(fmt.Errorf("cancelled: %w", ctx.Err()))
		case errors.Is(err, io.EOF):
			return nil, nil, lose(errors.New("the driver closed the connection: the browser container stopped, or the driver gave up on a command that took too long"))
		case isTimeout(err):
			return nil, nil, lose(fmt.Errorf("no answer in %s: the driver or the browser is hung", limit+browserSlack))
		}
		return nil, nil, lose(err)
	}
	var rep struct {
		ID       int             `json:"id"`
		Ok       bool            `json:"ok"`
		Result   json.RawMessage `json:"result"`
		Error    string          `json:"error"`
		Problems []BrowserProblem
	}
	if err := json.Unmarshal(line, &rep); err != nil {
		return nil, nil, lose(fmt.Errorf("an answer that is not JSON: %v", err))
	}
	if rep.ID != c.next && rep.ID != 0 {
		return nil, nil, lose(fmt.Errorf("an answer to command %d while waiting for %d", rep.ID, c.next))
	}
	if !rep.Ok {
		return nil, rep.Problems, errors.New(rep.Error)
	}
	return rep.Result, rep.Problems, nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Close ends the connection; the driver then closes every browser context it made.
func (c *BrowserClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead == nil {
		c.dead = errors.New("closed")
	}
	return c.conn.Close()
}

// --- What a page may do on its own ---------------------------------------------------------------------------------

// pageAllowance is an expectation, named by the scenario, of something that
// would otherwise fail it. One that never happens fails the scenario too: a
// 409 that the scenario says it provokes must be seen.
type pageAllowance struct {
	Kind   string
	Status int
	Method string
	Path   string // substring of the path
	Text   *regexp.Regexp
	Why    string
	// Optional: it is not a failure if this never happens (with a reason in Why). Without it, an expectation that
	// never comes true fails the scenario.
	Optional bool
	used     int
}

// never is true when the scenario expected this and it did not happen.
func (a *pageAllowance) never() bool { return a.used == 0 && !a.Optional }

func (a *pageAllowance) matches(p BrowserProblem) bool {
	if a.Kind != p.Kind {
		return false
	}
	if a.Status != 0 && a.Status != p.Status {
		return false
	}
	if a.Method != "" && !strings.EqualFold(a.Method, p.Method) {
		return false
	}
	if a.Path != "" && !strings.Contains(p.Path, a.Path) {
		return false
	}
	if a.Text != nil && !a.Text.MatchString(p.Text) {
		return false
	}
	return true
}

func (a *pageAllowance) String() string {
	var parts []string
	parts = append(parts, a.Kind)
	if a.Status != 0 {
		parts = append(parts, fmt.Sprint(a.Status))
	}
	if a.Method != "" {
		parts = append(parts, a.Method)
	}
	if a.Path != "" {
		parts = append(parts, "path "+a.Path)
	}
	if a.Text != nil {
		parts = append(parts, "text /"+a.Text.String()+"/")
	}
	s := strings.Join(parts, " ")
	if a.Why != "" {
		s += " (" + a.Why + ")"
	}
	return s
}

// --- The web UI the browser will open ---------------------------------------------------------------------------------

var (
	uiScriptRef = regexp.MustCompile(`["'(=]((?:\.{0,2}/)?(?:assets/)?[A-Za-z0-9_.-]+\.(?:js|wasm))["')>\s]`)
	uiMissing   = "The web UI is not built into this daemon"
)

// CheckWebUI says why the browser has nothing to open on this daemon, or "":
// the daemon has no web UI listener, or was built without the UI (the test
// package may be: `make e2e-pkg` warns), or without the screen viewer.
// It asks for a login link, which is never used, and reads the pages as a
// browser would, without one.
func CheckWebUI(ctx context.Context, target Target) string {
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", target.Socket())
	}, DisableCompression: true}, Timeout: 20 * time.Second}
	c := client.NewUnix(target.Socket(), client.WithHTTPClient(hc))
	link, err := c.CreateLoginLink(ctx)
	if err != nil {
		return "the daemon would not make a login link, so its web UI is off or unreachable: " + err.Error()
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Host == "" {
		return "the daemon's login link is not an address"
	}
	base := u.Scheme + "://" + u.Host
	web := &http.Client{Timeout: 20 * time.Second}
	get := func(path string) (string, string, int) {
		req, _ := http.NewRequestWithContext(ctx, "GET", base+path, nil)
		resp, err := web.Do(req)
		if err != nil {
			return "", "", 0
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return string(b), resp.Header.Get("Content-Type"), resp.StatusCode
	}
	index, _, code := get("/")
	const build = "build it with `make screen ui` (needs og: `make tools`), then `make e2e-pkg` (or `make daemon-fake`)"
	switch {
	case code == 0:
		return "the web UI at " + base + " did not answer"
	case strings.Contains(index, uiMissing) || !strings.Contains(index, "<script"):
		return "this daemon has no web UI built in: " + build
	}
	// The viewer is a WebAssembly file reached through the page's scripts.
	seen := map[string]bool{}
	queue := []string{"/"}
	text := map[string]string{"/": index}
	for depth := 0; depth < 5 && len(queue) > 0; depth++ {
		var next []string
		for _, p := range queue {
			body := text[p]
			for _, m := range uiScriptRef.FindAllStringSubmatch(body, -1) {
				ref := m[1]
				path := ref
				switch {
				case strings.HasPrefix(ref, "/"):
				case strings.HasPrefix(ref, "./"):
					path = "/assets/" + strings.TrimPrefix(ref, "./")
				case strings.HasPrefix(ref, "assets/"):
					path = "/" + ref
				default:
					path = "/assets/" + ref
				}
				if seen[path] {
					continue
				}
				seen[path] = true
				if strings.HasSuffix(path, ".wasm") {
					if _, ct, code := get(path); code == 200 && strings.Contains(ct, "wasm") {
						return ""
					}
					continue
				}
				if b, _, code := get(path); code == 200 {
					text[path] = b
					next = append(next, path)
				}
			}
		}
		queue = next
	}
	return "this daemon's web UI has no screen viewer (no .wasm file is reachable from the page): " + build
}

package vagrantcli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	_ "github.com/moriyoshi/wei/internal/daemon/fakeengine" // the fake engine is not in the shipped daemon
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestMain(m *testing.M) {
	// Hundreds of daemons and parsers are made and dropped by tests that run side by side; under the race detector the collector took a tenth
	// of all the processor time at the default setting.
	debug.SetGCPercent(400)
	plugin.PackageServe = func(plugin.Manifest) func(context.Context, net.Listener, plugin.ServeEnv) error { return probe.Serve }
	os.Exit(m.Run())
}

// syncBuffer is a bytes.Buffer that parallel machines may write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// watcher is a writer that tells when the output has a text, so that a test acts on what the command has done and not after a time.
type watcher struct {
	w  io.Writer
	mu sync.Mutex
	b  strings.Builder
	ch chan struct{} // closed and replaced at each write
}

func newWatcher(w io.Writer) *watcher { return &watcher{w: w, ch: make(chan struct{})} }

func (x *watcher) Write(p []byte) (int, error) {
	n, err := x.w.Write(p)
	x.mu.Lock()
	x.b.Write(p[:n])
	close(x.ch)
	x.ch = make(chan struct{})
	x.mu.Unlock()
	return n, err
}

// wait returns when the output has text, and fails the test when it has not within a generous limit (the limit is never the thing that makes
// a test pass: it only ends one that cannot).
func (x *watcher) wait(t *testing.T, text string) {
	t.Helper()
	deadline := time.After(60 * time.Second)
	for {
		x.mu.Lock()
		ok, ch := strings.Contains(x.b.String(), text), x.ch
		x.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-ch:
		case <-deadline:
			x.mu.Lock()
			defer x.mu.Unlock()
			t.Fatalf("the output never had %q:\n%s", text, x.b.String())
		}
	}
}

// watchOut makes the command's next runs write their standard output through a watcher.
func (u *run) watchOut() *watcher {
	var x *watcher
	prev := u.tweak
	u.tweak = func(a *App) {
		if prev != nil {
			prev(a)
		}
		x.w = a.Stdout
		a.Stdout = x
	}
	x = newWatcher(nil)
	return x
}

// rig is a real daemon with the fake engine, and a way to run the CLI against it.
type rig struct {
	t      *testing.T
	d      *daemon.Daemon
	socket string
	cl     *client.Client
	home   string
}

func startRig(t *testing.T, delay ...time.Duration) *rig {
	t.Helper()
	return startRigWith(t, nil, delay...)
}

// startRigWith is startRig with a change to the daemon's options.
func startRigWith(t *testing.T, mut func(*daemon.Options), delay ...time.Duration) *rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "ipcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := config.Default()
	cfg.UI.Listen = "127.0.0.1:0"
	o := daemon.Options{
		SocketPath: filepath.Join(dir, "api.socket"), StateDir: filepath.Join(dir, "state"), Config: cfg,
		FakeEngine: true, UIFiles: fstest.MapFS{"index.html": {Data: []byte("<title>ui</title>")}},
	}
	if len(delay) > 0 {
		o.FakeStepDelay = delay[0]
	}
	if mut != nil {
		mut(&o)
	}
	d, err := daemon.Start(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.Shutdown(ctx)
	})
	return &rig{t: t, d: d, socket: o.SocketPath, cl: client.NewUnix(o.SocketPath), home: dir}
}

// result is what one run of the CLI did.
type result struct {
	code        int
	out, errOut string
}

// run is a command: the working folder, the Vagrantfile's evaluated form, and
// extra settings of the App.
type run struct {
	rig    *rig
	dir    string
	cfg    *vagrantfile.Config
	loadFn vagrantcliLoader
	stdin  string
	tty    bool
	env    map[string]string
	tweak  func(*App)
}

type vagrantcliLoader = Loader

// project makes a folder with a Vagrantfile (its text doesn't matter to a fake
// loader) and returns a runner for it.
func (r *rig) project(cfg *vagrantfile.Config) *run {
	r.t.Helper()
	dir, err := filepath.EvalSymlinks(r.t.TempDir())
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Vagrantfile"), []byte("# fake\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return &run{rig: r, dir: dir, cfg: cfg}
}

func (u *run) do(args ...string) result {
	u.rig.t.Helper()
	var out, errOut syncBuffer
	a := New("vagrant")
	a.Version = "test"
	a.Stdout, a.Stderr = &out, &errOut
	a.Stdin = strings.NewReader(u.stdin)
	env := map[string]string{"WEI_SOCKET": u.rig.socket, "NO_COLOR": "1"}
	for k, v := range u.env {
		env[k] = v
	}
	a.Getenv = func(k string) string { return env[k] }
	a.Getwd = func() (string, error) { return u.dir, nil }
	a.IsTerminal = func(any) bool { return u.tty }
	a.Signals = make(chan os.Signal, 4)
	a.Geteuid = func() int { return 1000 }
	a.Getegid = func() int { return 1000 }
	a.Loader = func(ctx context.Context, o vagrantfile.Options) (*vagrantfile.Config, error) {
		if u.loadFn != nil {
			return u.loadFn(ctx, o)
		}
		return u.cfg, nil
	}
	if u.tweak != nil {
		u.tweak(a)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	code := a.Run(ctx, args)
	return result{code, out.String(), errOut.String()}
}

// must runs a command that should succeed.
func (u *run) must(args ...string) result {
	u.rig.t.Helper()
	r := u.do(args...)
	if r.code != 0 {
		u.rig.t.Fatalf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), r.code, r.out, r.errOut)
	}
	return r
}

func contains(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s doesn't contain %q:\n%s", what, w, text)
		}
	}
}

func lacks(t *testing.T, what, text string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(text, w) {
			t.Errorf("%s contains %q:\n%s", what, w, text)
		}
	}
}

var _ = exec.Command

// machine is a Machine as the loader gives it, with the defaults of a plain machine.
func machine(name string) vagrantfile.Machine {
	return vagrantfile.Machine{Name: name, Autostart: true, Box: "images:debian/13/cloud",
		Folders: []vagrantfile.Folder{{Host: ".", Guest: "/vagrant", Disabled: true}}}
}

func shell(name, inline string) vagrantfile.Provisioner {
	return vagrantfile.Provisioner{Type: "shell", Name: name, Options: map[string]any{"inline": inline}, Line: 3}
}

// proxy puts a reverse proxy in front of the daemon's socket. intercept may
// answer a request itself (and returns true), to make the daemon "behave" in
// ways the fake engine doesn't. It returns the proxy's socket.
func (r *rig) proxy(intercept func(w http.ResponseWriter, req *http.Request) bool) string {
	r.t.Helper()
	sock := filepath.Join(r.home, "proxy.socket")
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) { pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "daemon" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", r.socket)
		}},
		FlushInterval: -1,
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		r.t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if intercept != nil && intercept(w, req) {
			return
		}
		rp.ServeHTTP(w, req)
	})}
	go srv.Serve(ln)
	r.t.Cleanup(func() { srv.Close() })
	return sock
}

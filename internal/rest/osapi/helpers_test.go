package osapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	iosapi "github.com/lxc/incus-os/incus-osd/api"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/system"
)

// recRunner is a system.Runner that records argument lists and answers by
// command name.
type recRunner struct {
	mu    sync.Mutex
	calls [][]string
	out   map[string]string
	err   map[string]error
}

func (r *recRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string{name}, args...))
	return []byte(r.out[name]), r.err[name]
}

func (r *recRunner) last(name string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.calls) - 1; i >= 0; i-- {
		if r.calls[i][0] == name {
			return r.calls[i]
		}
	}
	return nil
}

// fakeApp is an IncusApp that records what was asked and can block.
type fakeApp struct {
	installed bool
	app       iosapi.ApplicationIncus
	getErr    error
	startErr  error
	events    chan string
	gate      chan struct{} // if set, deferred actions wait on it
	checked   time.Time
	note      string
}

func newFakeApp() *fakeApp {
	return &fakeApp{installed: true, events: make(chan string, 64), note: "up to date",
		app: iosapi.ApplicationIncus{
			State: iosapi.ApplicationIncusState{ApplicationState: iosapi.ApplicationState{
				IsPrimary: true, Initialized: true, Version: "1:7.7-1", FriendlyVersion: "7.7", AvailableVersions: []string{"1:7.7-1"}}},
		}}
}

func (f *fakeApp) record(s string) { f.events <- s }

func (f *fakeApp) wait() {
	if f.gate != nil {
		<-f.gate
	}
}

func (f *fakeApp) Installed(context.Context) bool { return f.installed }
func (f *fakeApp) Get(context.Context) (iosapi.ApplicationIncus, error) {
	return f.app, f.getErr
}
func (f *fakeApp) UpdateConfig(_ context.Context, c iosapi.ApplicationIncusConfig) error {
	f.wait()
	if c.PinCurrentVersions {
		f.record("update-config:pin")
	} else {
		f.record("update-config:unpin")
	}
	return nil
}
func (f *fakeApp) Start(context.Context) error { f.record("start"); return f.startErr }
func (f *fakeApp) Restart(context.Context) error {
	f.wait()
	f.record("restart")
	return nil
}
func (f *fakeApp) CheckUpdate(context.Context) error {
	f.wait()
	f.record("check-update")
	return nil
}
func (f *fakeApp) UpdateStatus() (time.Time, string) { return f.checked, f.note }

type fakePower struct{ events chan string }

func (p fakePower) Poweroff(context.Context) error { p.events <- "poweroff"; return nil }

// manualClock replaces Options.After so that tests decide when the delay of a
// deferred action is over.
type manualClock struct {
	mu   sync.Mutex
	chs  []chan time.Time
	seen chan struct{}
}

func newClock() *manualClock { return &manualClock{seen: make(chan struct{}, 64)} }

func (c *manualClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.chs = append(c.chs, ch)
	c.mu.Unlock()
	c.seen <- struct{}{}
	return ch
}

func (c *manualClock) fire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range c.chs {
		select {
		case ch <- time.Now():
		default:
		}
	}
}

// testEnv is a Server behind a fake incusd.
type testEnv struct {
	t      *testing.T
	srv    *Server
	host   *system.Host
	runner *recRunner
	app    *fakeApp
	power  fakePower
	clock  *manualClock
	root   string
	// incusd is the fake proxy: /os/* with the prefix stripped and the header added.
	incusd *httptest.Server
	ln     net.Listener
}

// startEnv builds a host rooted in a temp tree and serves the API on loopback TCP
// (any net.Listener works for Serve; the unix socket is tested separately).
func startEnv(t *testing.T, mod func(*Options)) *testEnv {
	t.Helper()
	root := t.TempDir()
	put := func(rel, content string) {
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("etc/os-release", "NAME=\"Debian GNU/Linux\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nVERSION_ID=\"13\"\nID=debian\n")
	put("etc/machine-id", "0123456789abcdef0123456789abcdef\n")
	put("proc/sys/kernel/hostname", "wsl-box\n")
	put("proc/sys/kernel/osrelease", "6.6.87.2-microsoft-standard-WSL2\n")
	put("proc/uptime", "5000.25 100.0\n")
	put("proc/net/route", "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\neth0\t00000000\t0100A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n")
	put("sys/block/sda/size", "2097152\n")
	put("usr/share/doc/incus/copyright", "Incus is Apache-2.0\n")

	runner := &recRunner{out: map[string]string{
		"systemctl": "running\n",
		"journalctl": `{"MESSAGE":"hello","SYSLOG_IDENTIFIER":"weid","_SYSTEMD_UNIT":"weid.service"}` + "\n" +
			`{"MESSAGE":"login token=SECRETVALUE","SYSLOG_IDENTIFIER":"weid"}` + "\n",
		"ps": "USER PID COMMAND\nroot 1 /sbin/init\n",
	}, err: map[string]error{}}
	nsrc := hostNet{}
	host := system.New(system.Options{Root: root, Runner: runner, Net: nsrc, Version: "test",
		Resources: func() (*incusapi.Resources, error) {
			r := &incusapi.Resources{}
			r.CPU.Total = 4
			r.CPU.Architecture = "x86_64"
			r.CPU.Sockets = []incusapi.ResourcesCPUSocket{{Name: "Test CPU", Cores: []incusapi.ResourcesCPUCore{{}, {}}}}
			r.Memory.Total = 8 << 30
			return r, nil
		}})
	app := newFakeApp()
	clock := newClock()
	power := fakePower{events: make(chan string, 4)}
	opts := Options{
		Host: host, App: app, Power: power, After: clock.After, ActDelay: time.Second,
		Licenses: system.NewLicenses(root, []string{"incus"}, iosapi.License{Name: "wei", Type: iosapi.LicenseTypeLocal, Content: "ours"}),
	}
	if mod != nil {
		mod(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	e := &testEnv{t: t, srv: srv, host: host, runner: runner, app: app, power: power, clock: clock, root: root, ln: ln}

	e.incusd = httptest.NewServer(fakeIncusd(ln.Addr().String()))
	t.Cleanup(func() {
		e.incusd.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return e
}

// hostNet is a tiny fake interface set: loopback, a default-route NIC with an
// address, and the incus bridge.
type hostNet struct{}

func (hostNet) Interfaces() ([]net.Interface, error) {
	return []net.Interface{
		{Name: "lo", MTU: 65536, Flags: net.FlagUp | net.FlagLoopback},
		{Name: "eth0", MTU: 1500, HardwareAddr: net.HardwareAddr{0, 0x15, 0x5d, 1, 2, 3}, Flags: net.FlagUp},
		{Name: "incusbr0", MTU: 1500, Flags: net.FlagUp},
	}, nil
}
func (hostNet) Addrs(i net.Interface) ([]net.Addr, error) {
	switch i.Name {
	case "eth0":
		return []net.Addr{&net.IPNet{IP: net.IPv4(192, 168, 0, 5), Mask: net.CIDRMask(24, 32)}}, nil
	case "incusbr0":
		return []net.Addr{&net.IPNet{IP: net.IPv4(10, 4, 5, 1), Mask: net.CIDRMask(24, 32)}}, nil
	}
	return nil, nil
}

// fakeIncusd reproduces cmd/incusd/api_os.go: /os/* is proxied to the socket
// with "/os" stripped and X-IncusOS-Proxy appended (Add, not Set).
func fakeIncusd(backend string) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", backend)
		}},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = "incus-os"
		},
		FlushInterval: -1, // httputil flushes immediately for text/event-stream anyway; be explicit
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/os/{name...}", func(w http.ResponseWriter, r *http.Request) {
		r.Header.Add("X-IncusOS-Proxy", "/os")
		http.StripPrefix("/os", proxy).ServeHTTP(w, r)
	})
	return mux
}

// call sends a request through the fake incusd (a client of the Incus API).
func (e *testEnv) call(method, path string, body string, hdr ...string) (int, map[string]any) {
	e.t.Helper()
	status, raw := e.callRaw(method, path, body, hdr...)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		e.t.Fatalf("%s %s: status %d, body %q is not JSON", method, path, status, raw)
	}
	return status, m
}

func (e *testEnv) callRaw(method, path string, body string, hdr ...string) (int, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.incusd.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// direct serves a request to the Server without the proxy, with the header a
// proxy would add.
func direct(s *Server, method, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func md(t *testing.T, m map[string]any) any {
	t.Helper()
	return m["metadata"]
}

func recv(t *testing.T, ch chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event")
		return ""
	}
}

func none(t *testing.T, ch chan string) {
	t.Helper()
	select {
	case s := <-ch:
		t.Fatalf("unexpected event %q", s)
	case <-time.After(30 * time.Millisecond):
	}
}

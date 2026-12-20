package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/bootstrap"
	"github.com/moriyoshi/wei/internal/engine/incusengine"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/product"
)

// realOpts is a daemon with the real engine over a fake Incus, with every path
// the IncusOS support touches under a temporary directory so it runs unprivileged.
func realOpts(t *testing.T) (Options, *incustest.Fake) {
	o, inc, _ := realOptsWorld(t)
	return o, inc
}

func realOptsWorld(t *testing.T) (Options, *incustest.Fake, *incustest.World) {
	o := opts(t)
	o.FakeEngine = false
	inc := incustest.New()
	inc.AddRemoteImage("https://images.linuxcontainers.org", "debian/13/cloud", "container")
	world := incustest.NewWorld(inc)
	root := t.TempDir()
	o.IncusAPI, o.Agents = inc, world.Provider()
	o.MarkerRoot, o.HostRoot = root, root
	o.OSAPISocket = filepath.Join(root, "os.sock")
	o.EngineOptions = func(e *incusengine.Options) {
		e.PollInterval, e.RetryInterval = 5*time.Millisecond, 20*time.Millisecond
		e.HostRoutes = nil
	}
	return o, inc, world
}

func TestRealEngineServesAnUpOverTheSocket(t *testing.T) {
	o, inc := realOpts(t)
	d := start(t, o)
	if d.Fake() != nil {
		t.Fatal("the fake engine is running")
	}
	ctx := context.Background()
	c := client.NewUnix(o.SocketPath)
	until(t, "Incus to be seen", func() bool {
		s, err := c.Server(ctx)
		return err == nil && s.Host.IncusReady
	})
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Provision: api.ProvisionAuto, Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	done, err := op.Wait(ctx)
	if err != nil || done.Status != api.OpSucceeded {
		t.Fatalf("%+v %v", done, err)
	}
	if len(inc.Names()) != 1 {
		t.Errorf("instances: %v", inc.Names())
	}
}

func TestRealEngineStartsWithoutIncus(t *testing.T) {
	o := opts(t)
	o.FakeEngine = false
	o.IncusSocket = filepath.Join(t.TempDir(), "no-such.socket")
	d := start(t, o)
	_ = d
	c := client.NewUnix(o.SocketPath)
	var s api.Server
	until(t, "the server to report that Incus is missing", func() bool {
		var err error
		s, err = c.Server(context.Background())
		return err == nil && !s.Host.IncusReady && s.Host.IncusError != ""
	})
	if !strings.Contains(s.Host.IncusError, "no-such.socket") {
		t.Errorf("the reason should name the socket: %q", s.Host.IncusError)
	}
	// Actions that need Incus answer 503 rather than failing obscurely.
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1, GID: 1},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := c.PutEnvironment(context.Background(), "shop", spec); err != nil {
		t.Fatal(err)
	}
	_, err := c.Up(context.Background(), "shop", &api.ProvisioningRequest{})
	var ae *client.Error
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("Up without Incus: %v", err)
	}
}

func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestIncusOSMarkerAndAPI(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.IncusOSAPI = true
	d := start(t, o)
	_ = d
	marker := filepath.Join(o.MarkerRoot, "var/lib/incus-os")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the marker directory wasn't made before the daemon reported ready: %v", err)
	}

	// The OS API socket answers, and the provisioning API is reachable
	// through it without a session, but cannot mint credentials.
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", o.OSAPISocket)
	}}}
	do := func(method, path string) int {
		req, _ := http.NewRequest(method, "http://os"+path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := do("GET", "/1.0"); got != 200 {
		t.Errorf("GET /1.0 = %d", got)
	}
	p := product.APIPrefix
	if got := do("GET", p+""); got != 200 {
		t.Errorf("GET %s through the mount = %d", p, got)
	}
	for _, path := range []string{"/login-links", "/sessions"} {
		if got := do("POST", p+path); got != http.StatusForbidden {
			t.Errorf("POST %s%s through the mount = %d, want 403", p, path, got)
		}
	}
	if got := do("DELETE", p+"/sessions/current"); got != http.StatusForbidden {
		t.Errorf("DELETE sessions = %d", got)
	}
	// The main socket still issues login links.
	if _, err := client.NewUnix(o.SocketPath).CreateLoginLink(context.Background()); err != nil {
		t.Errorf("login link on the main socket: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	if _, err := os.Stat(o.OSAPISocket); err == nil {
		t.Error("the OS API socket remains after shutdown")
	}
	// Switched off, the next start withdraws the marker.
	o.Config.IncusOSAPI = false
	o.SocketPath = filepath.Join(t.TempDir(), "again.socket")
	o.StateDir = t.TempDir()
	o.Config.UI.Listen = "127.0.0.1:0"
	start(t, o)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the marker was not withdrawn when the API is off")
	}
}

func TestIncusOSAPIRefusesARealIncusOSHost(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.IncusOSAPI = true
	dir := filepath.Join(o.MarkerRoot, "var/lib/incus-os")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "real IncusOS") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(o.SocketPath); err == nil {
		t.Error("a socket was created on a refused start")
	}
	if _, err := os.Stat(filepath.Join(dir, "state.txt")); err != nil {
		t.Error("the real host's file was touched")
	}
}

func TestBootstrapFailureIsReportedAndDoesNotStopTheDaemon(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.Bootstrap = true
	o.Config.Storage.Path = filepath.Join(t.TempDir(), "pool")
	o.BootstrapOptions = func(b *bootstrap.Options) {
		b.Connect = func(context.Context) (bootstrap.Incus, error) { return nil, errors.New("incus is not there") }
		b.WaitTimeout, b.PollInterval, b.RetryDelay = 150*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
		b.MaxAttempts = 1
	}
	start(t, o)
	c := client.NewUnix(o.SocketPath)
	until(t, "the failure to be reported", func() bool {
		s, err := c.Server(context.Background())
		return err == nil && !s.Host.IncusReady && strings.Contains(s.Host.IncusError, "first-start setup failed")
	})
	if _, err := c.Server(context.Background()); err != nil {
		t.Errorf("the daemon stopped answering: %v", err)
	}
}

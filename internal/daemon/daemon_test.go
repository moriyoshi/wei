package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/config"
)

func opts(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.Listen = "127.0.0.1:0"
	return Options{
		SocketPath: filepath.Join(dir, "run", "api.socket"),
		StateDir:   filepath.Join(dir, "state"),
		Config:     cfg,
		FakeEngine: true,
		UIFiles:    fstest.MapFS{"index.html": {Data: []byte("<title>ui</title>")}},
	}
}

func start(t *testing.T, o Options) *Daemon {
	t.Helper()
	d, err := Start(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.Shutdown(ctx)
	})
	return d
}

func TestStartValidatesOptions(t *testing.T) {
	o := opts(t)
	o.Config.UI.Listen = "0.0.0.0:80"
	if _, err := Start(context.Background(), o); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback UI: %v", err)
	}
	o = opts(t)
	o.SocketPath = ""
	if _, err := Start(context.Background(), o); err == nil {
		t.Fatal("empty socket path accepted")
	}
}

func TestSocketPermissionsAndShutdown(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	st, err := os.Stat(o.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Type() != fs.ModeSocket || st.Mode().Perm() != 0o660 {
		t.Fatalf("mode %v", st.Mode())
	}
	c := client.NewUnix(o.SocketPath)
	if _, err := c.Server(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.SocketPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("socket remains after shutdown: %v", err)
	}
	if _, err := c.Server(context.Background()); err == nil || !client.IsUnavailable(err) {
		t.Fatalf("daemon still answering: %v", err)
	}
	select {
	case <-d.Done():
	default:
		t.Fatal("Done not closed")
	}
	if err := d.Wait(); err != nil {
		t.Fatal(err)
	}
	// Shutting down twice is harmless.
	if err := d.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCustomSocketMode(t *testing.T) {
	o := opts(t)
	o.SocketMode = 0o600
	start(t, o)
	if st, _ := os.Stat(o.SocketPath); st.Mode().Perm() != 0o600 {
		t.Fatalf("%v", st.Mode())
	}
}

func TestGroupHandling(t *testing.T) {
	// The default group usually doesn't exist on a developer machine: warn
	// and carry on.
	o := opts(t)
	o.SocketGroup = "no-such-group-wei"
	start(t, o)

	// An explicitly requested group that can't be applied is fatal.
	o = opts(t)
	o.SocketGroup, o.SocketGroupExplicit = "no-such-group-wei", true
	if _, err := Start(context.Background(), o); err == nil || !strings.Contains(err.Error(), "no-such-group") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(o.SocketPath); err == nil {
		t.Fatal("socket left behind after a failed start")
	}

	// The caller's own numeric group works without privileges.
	o = opts(t)
	o.SocketGroup, o.SocketGroupExplicit = itoa(os.Getgid()), true
	start(t, o)
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestStaleSocketIsReplaced(t *testing.T) {
	o := opts(t)
	if err := os.MkdirAll(filepath.Dir(o.SocketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// A socket left by a crashed daemon: bound, nobody listening.
	ln, err := net.Listen("unix", o.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if st, err := os.Lstat(o.SocketPath); err != nil || st.Mode()&fs.ModeSocket == 0 {
		t.Fatalf("setup: %v %v", st, err)
	}
	start(t, o)
	if _, err := client.NewUnix(o.SocketPath).Server(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLiveSocketIsNotStolen(t *testing.T) {
	o := opts(t)
	start(t, o)
	o2 := opts(t)
	o2.SocketPath = o.SocketPath
	if _, err := Start(context.Background(), o2); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("got %v", err)
	}
	// The first daemon still works.
	if _, err := client.NewUnix(o.SocketPath).Server(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNonSocketIsNotRemoved(t *testing.T) {
	o := opts(t)
	if err := os.MkdirAll(filepath.Dir(o.SocketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(string) error{
		"regular file": func(p string) error { return os.WriteFile(p, []byte("precious"), 0o600) },
		"directory":    func(p string) error { return os.Mkdir(p, 0o700) },
		"symlink": func(p string) error {
			target := filepath.Join(filepath.Dir(p), "target")
			os.WriteFile(target, []byte("precious"), 0o600)
			return os.Symlink(target, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			os.RemoveAll(o.SocketPath)
			if err := setup(o.SocketPath); err != nil {
				t.Fatal(err)
			}
			if _, err := Start(context.Background(), o); err == nil || !strings.Contains(err.Error(), "not a socket") {
				t.Fatalf("got %v", err)
			}
			if _, err := os.Lstat(o.SocketPath); err != nil {
				t.Fatalf("the path was removed: %v", err)
			}
		})
	}
}

func TestUIDisabled(t *testing.T) {
	o := opts(t)
	o.Config.UI.Listen = ""
	d := start(t, o)
	if d.UIBaseURL() != "" {
		t.Fatal(d.UIBaseURL())
	}
	_, err := client.NewUnix(o.SocketPath).CreateLoginLink(context.Background())
	var e *client.Error
	if !errors.As(err, &e) || e.StatusCode != http.StatusNotImplemented {
		t.Fatalf("got %v", err)
	}
}

func TestContextCancelStopsTheDaemon(t *testing.T) {
	o := opts(t)
	ctx, cancel := context.WithCancel(context.Background())
	d, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-d.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("daemon didn't stop")
	}
	if _, err := os.Lstat(o.SocketPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("socket remains: %v", err)
	}
}

func TestPortCollisionFailsStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	o := opts(t)
	o.Config.UI.Listen = ln.Addr().String()
	if _, err := Start(context.Background(), o); err == nil || !strings.Contains(err.Error(), "web UI") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(o.SocketPath); err == nil {
		t.Fatal("socket created although the UI listener failed")
	}
}

// The caller (on SIGTERM) and the context watcher both shut down.
func TestConcurrentShutdown(t *testing.T) {
	o := opts(t)
	ctx, cancel := context.WithCancel(context.Background())
	d, err := Start(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	d.Shutdown(sctx)
	<-d.Done()
}

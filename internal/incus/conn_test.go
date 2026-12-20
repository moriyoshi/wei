package incus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s didn't finish within %v", what, d)
	}
}

// Operation waits must keep working once an event stream is open. Asking a
// client for events switches its operation waits to that socket, which only
// carries lifecycle events, so they hung forever.
func TestOperationWaitsWithEventStreamOpen(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()

	es, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	f.waitSubscribers(1)

	within(t, 5*time.Second, "SetState start", func() {
		if err := c.SetState(ctx, "web", api.InstanceStatePut{Action: "start"}); err != nil {
			t.Error(err)
		}
	})
	within(t, 5*time.Second, "SetState stop", func() {
		if err := c.SetState(ctx, "web", api.InstanceStatePut{Action: "stop"}); err != nil {
			t.Error(err)
		}
	})
	within(t, 5*time.Second, "UpdateInstance", func() {
		_, etag, err := c.GetInstance(ctx, "web")
		if err != nil {
			t.Error(err)
			return
		}
		if err := c.UpdateInstance(ctx, "web", api.InstancePut{Config: map[string]string{"user.a": "b"}}, etag); err != nil {
			t.Error(err)
		}
	})

	// The stream still delivers what it subscribed to.
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ev, err := es.Next(nctx)
	if err != nil || ev.Instance != "web" || ev.Action != "instance-started" {
		t.Fatalf("event = %+v, %v", ev, err)
	}
	// Only the stream subscribes; operations were never waited on over events.
	if got := f.subscriptionTypes(); len(got) != 1 || got[0] != "lifecycle" {
		t.Fatalf("subscriptions = %q, want one lifecycle", got)
	}
}

// Operations started before the stream opens must not be affected either.
func TestOperationWaitsBeforeAndAfterStream(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	within(t, 5*time.Second, "first wait", func() {
		if err := c.SetState(ctx, "web", api.InstanceStatePut{Action: "start"}); err != nil {
			t.Error(err)
		}
	})
	es, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	es.Close()
	es2, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	within(t, 5*time.Second, "wait after reopening the stream", func() {
		if err := c.SetState(ctx, "web", api.InstanceStatePut{Action: "stop"}); err != nil {
			t.Error(err)
		}
	})
}

func TestEventStreamReconnect(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	es, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.waitSubscribers(1)
	f.dropEvents()
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := es.Next(nctx); err == nil || nctx.Err() != nil {
		t.Fatalf("Next after the server dropped the stream = %v (ctx %v), want a connection error", err, nctx.Err())
	}
	es.Close()

	es2, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	f.waitSubscribers(1)
	f.lifecycle("instance-started", "/1.0/instances/web")
	ev, err := es2.Next(nctx)
	if err != nil || ev.Instance != "web" {
		t.Fatalf("event after reconnect = %+v, %v", ev, err)
	}
}

func TestServerRestartRecovers(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	f.stop()
	if _, err := c.Info(ctx); !IsUnavailable(err) {
		t.Fatalf("Info with Incus down = %v, want unavailable", err)
	}
	if _, err := c.Events(ctx); !IsUnavailable(err) {
		t.Fatalf("Events with Incus down = %v, want unavailable", err)
	}
	f.start()
	info, err := c.Info(ctx)
	if err != nil || info.Version != "7.7.0" {
		t.Fatalf("Info after restart = %+v, %v", info, err)
	}
	within(t, 5*time.Second, "SetState after restart", func() {
		if err := c.SetState(ctx, "web", api.InstanceStatePut{Action: "start"}); err != nil {
			t.Error(err)
		}
	})
}

func TestUpdateETagConflict(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	_, etag, err := c.GetInstance(ctx, "web")
	if err != nil || etag == "" {
		t.Fatalf("GetInstance etag = %q, %v", etag, err)
	}
	put := api.InstancePut{Config: map[string]string{"user.k": "1"}}
	if err := c.UpdateInstance(ctx, "web", put, etag); err != nil {
		t.Fatal(err)
	}
	err = c.UpdateInstance(ctx, "web", put, etag)
	if !IsConflict(err) {
		t.Fatalf("UpdateInstance with a stale ETag = %v, want a conflict", err)
	}
	got, etag2, err := c.GetInstance(ctx, "web")
	if err != nil || etag2 == etag || got.Config["user.k"] != "1" {
		t.Fatalf("after update: etag %q (was %q), config %v, %v", etag2, etag, got.Config, err)
	}
}

// --- exec ------------------------------------------------------------------------------------

func TestExecExitCodeAndHalfClose(t *testing.T) {
	f := newFakeIncus(t)
	f.exec = func(s *execSession) int {
		// Reads until the client half-closes stdin.
		in, _ := io.ReadAll(s.Stdin)
		_, _ = s.Stdout.Write([]byte(strings.ToUpper(string(in))))
		_, _ = s.Stderr.Write([]byte("warn"))
		return 7
	}
	c := NewConn(f.sock)
	var out, errb bytes.Buffer
	var code int
	var err error
	within(t, 10*time.Second, "Exec", func() {
		code, err = c.Exec(context.Background(), "web", ExecSpec{Argv: []string{"x"}}, ExecIO{
			Stdin: strings.NewReader("hello"), Stdout: &out, Stderr: &errb,
		})
	})
	if err != nil || code != 7 {
		t.Fatalf("Exec = %d, %v", code, err)
	}
	if out.String() != "HELLO" || errb.String() != "warn" {
		t.Fatalf("stdout %q stderr %q", out.String(), errb.String())
	}
}

func TestExecReturnsWhenStdinNeverEnds(t *testing.T) {
	f := newFakeIncus(t)
	f.exec = func(s *execSession) int { _, _ = s.Stdout.Write([]byte("hi")); return 0 }
	c := NewConn(f.sock)
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	var code int
	var err error
	within(t, 10*time.Second, "Exec", func() {
		code, err = c.Exec(context.Background(), "web", ExecSpec{Argv: []string{"x"}}, ExecIO{Stdin: pr, Stdout: &out})
	})
	if err != nil || code != 0 || out.String() != "hi" {
		t.Fatalf("Exec = %d, %v, out %q", code, err, out.String())
	}
}

func TestExecCancelKillsProcess(t *testing.T) {
	f := newFakeIncus(t)
	killed := make(chan string, 2)
	f.exec = func(s *execSession) int {
		select {
		case m := <-s.Control:
			killed <- m.Command
		case <-s.Cancelled:
			killed <- "cancelled"
		case <-time.After(10 * time.Second):
			killed <- "timeout"
		}
		return 137
	}
	c := NewConn(f.sock)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	var err error
	within(t, 10*time.Second, "cancelled Exec", func() {
		_, err = c.Exec(ctx, "web", ExecSpec{Argv: []string{"sleep"}}, ExecIO{Stdout: io.Discard})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exec = %v, want context.Canceled", err)
	}
	select {
	case got := <-killed:
		if got == "timeout" {
			t.Fatal("the process was never told to stop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fake process never ended")
	}
}

// The terminal's resize loop and the kill signal write to the same control
// socket; unsynchronised, gorilla panics with "concurrent write".
func TestExecResizeAndCancelShareControlSocket(t *testing.T) {
	f := newFakeIncus(t)
	var mu sync.Mutex
	var sizes int
	f.exec = func(s *execSession) int {
		for {
			select {
			case m, ok := <-s.Control:
				if !ok {
					return 1
				}
				mu.Lock()
				if m.Command == "window-resize" && m.Args["width"] != "" {
					sizes++
				}
				mu.Unlock()
				if m.Command == "signal" {
					return 137
				}
			case <-s.Cancelled:
				return 137
			}
		}
	}
	c := NewConn(f.sock)
	resize := make(chan [2]int)
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	var fed sync.WaitGroup
	fed.Add(1)
	go func() {
		defer fed.Done()
		for i := 1; ; i++ {
			select {
			case resize <- [2]int{80 + i%40, 24}:
			case <-stop:
				return
			}
		}
	}()
	go func() {
		for {
			mu.Lock()
			n := sizes
			mu.Unlock()
			if n >= 200 {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var err error
	within(t, 20*time.Second, "interactive Exec", func() {
		_, err = c.Exec(ctx, "web", ExecSpec{Argv: []string{"sh"}, Interactive: true, Width: 80, Height: 24},
			ExecIO{Stdin: strings.NewReader(""), Stdout: io.Discard, Resize: resize})
	})
	close(stop)
	fed.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exec = %v, want context.Canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sizes < 200 {
		t.Fatalf("saw %d resizes", sizes)
	}
}

func TestCtlWriterSerialisesWrites(t *testing.T) {
	f := newFakeIncus(t)
	got := make(chan api.InstanceExecControl, 4096)
	f.exec = func(s *execSession) int {
		for m := range s.Control {
			got <- m
		}
		return 0
	}
	// Reach the control socket through a real exec so the writer wraps a live
	// WebSocket.
	c := NewConn(f.sock)
	srv, err := c.server()
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan *ctlWriter, 1)
	op, err := srv.ExecInstance("web", api.InstanceExecPost{Command: []string{"x"}, WaitForWS: true}, &client.InstanceExecArgs{
		Stdout: io.Discard, Stderr: io.Discard, DataDone: make(chan bool),
		Control: func(conn *websocket.Conn) { ready <- &ctlWriter{conn: conn} },
	})
	if err != nil {
		t.Fatal(err)
	}
	w := <-ready
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if err := w.send(api.InstanceExecControl{Command: "window-resize", Args: map[string]string{"width": "1"}}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 1600; i++ {
		select {
		case <-got:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of 1600 messages arrived", i)
		}
	}
	_ = w.conn.Close()
	_ = op.Cancel()
}

// --- files -----------------------------------------------------------------------------------

func TestFiles(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()

	// The parent directories don't exist; WriteFile creates them.
	if err := c.WriteFile(ctx, "web", "/etc/app/conf.d/a.conf", strings.NewReader("key=1\n"), FileMeta{Mode: 0o640, UID: 1000, GID: 1001}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	h := f.fileHdr["/etc/app/conf.d/a.conf"]
	f.mu.Unlock()
	if h.Get("X-Incus-uid") != "1000" || h.Get("X-Incus-gid") != "1001" || h.Get("X-Incus-mode") != "0640" {
		t.Fatalf("headers = %v", h)
	}
	got, err := c.ReadFile(ctx, "web", "/etc/app/conf.d/a.conf", 1<<20)
	if err != nil || string(got) != "key=1\n" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	got, err = c.ReadFile(ctx, "web", "/etc/app/conf.d/a.conf", 3)
	if err != nil || string(got) != "key" {
		t.Fatalf("ReadFile with a limit = %q, %v", got, err)
	}
	if _, err := c.ReadFile(ctx, "web", "/nope", 10); !IsNotFound(err) {
		t.Fatalf("ReadFile of a missing file = %v, want not found", err)
	}
}

// --- progress --------------------------------------------------------------------------------

type targetOp struct {
	client.RemoteOperation
	id string
}

func (o targetOp) GetTarget() (*api.Operation, error) { return &api.Operation{ID: o.id}, nil }

func TestRemoteProgressPolls(t *testing.T) {
	f := newFakeIncus(t)
	id := "11111111-1111-4111-8111-111111111111"
	f.mu.Lock()
	f.ops[id] = &fakeOp{Operation: api.Operation{ID: id, Metadata: map[string]any{}}, done: make(chan struct{}), cancelled: make(chan struct{})}
	f.progress[id] = "rootfs: 42% (5.1MB/s)"
	f.mu.Unlock()

	// Open a stream first: progress must work next to it, not through it.
	c := NewConn(f.sock)
	es, err := c.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	srv, err := c.server()
	if err != nil {
		t.Fatal(err)
	}
	type report struct {
		msg string
		pct int
	}
	got := make(chan report, 4)
	stop := remoteProgress(srv, targetOp{id: id}, func(m string, p int) { got <- report{m, p} })
	defer stop()
	select {
	case r := <-got:
		if r.pct != 42 {
			t.Fatalf("progress = %+v, want 42%%", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no progress reported")
	}
}

func TestPercent(t *testing.T) {
	for in, want := range map[string]int{"42%": 42, "rootfs: 7% (1MB/s)": 7, "metadata: 100%": 100, "": -1, "starting": -1} {
		if got := percent(in); got != want {
			t.Errorf("percent(%q) = %d, want %d", in, got, want)
		}
	}
}

// Incus reports a command it can't find as a failed operation whose error is
// "Command not found", with the shell's 127 in the metadata. The agent
// installer depends on seeing that as status 127: the agent is not installed
// yet, which is not a failure.
func TestExecMissingCommandIsStatus127(t *testing.T) {
	for _, tc := range []struct {
		code int
		want int
	}{{127, 127}, {126, 126}} {
		f := newFakeIncus(t)
		f.exec = func(s *execSession) int { return tc.code }
		c := NewConn(f.sock)
		var code int
		var err error
		within(t, 10*time.Second, "Exec", func() {
			code, err = c.Exec(context.Background(), "web", ExecSpec{Argv: []string{"/usr/local/bin/none"}}, ExecIO{})
		})
		if err != nil || code != tc.want {
			t.Errorf("status %d: Exec = %d, %v; want %d and no error", tc.code, code, err, tc.want)
		}
	}
}

// Errors that say "not yet" stay errors the caller may retry, and the ones
// that will never succeed are marked, so a wait for the agent doesn't spend
// the whole boot timeout on them.
func TestExecErrorsAreSortedIntoRetryableAndPermanent(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	try := func() error {
		var err error
		within(t, 10*time.Second, "Exec", func() {
			_, err = c.Exec(context.Background(), "web", ExecSpec{Argv: []string{"x"}}, ExecIO{})
		})
		return err
	}

	f.exec = func(s *execSession) int { return execAgentOffline }
	if err := try(); err == nil || IsPermanent(err) || !strings.Contains(err.Error(), "VM agent") {
		t.Errorf("an agent that isn't up: %v", err)
	}
	for _, msg := range []string{"Instance is not running", "Instance is frozen"} {
		f.refuseExec.code, f.refuseExec.msg = 400, msg
		if err := try(); err == nil || IsPermanent(err) {
			t.Errorf("%q: %v", msg, err)
		}
	}
	for _, r := range []struct {
		code int
		msg  string
	}{{400, "Invalid user"}, {403, "not allowed"}, {404, "Instance not found"}} {
		f.refuseExec.code, f.refuseExec.msg = r.code, r.msg
		if err := try(); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), r.msg) {
			t.Errorf("%d %q: %v", r.code, r.msg, err)
		}
	}
}

// Incus answers a file upload to a directory that doesn't exist with a 404
// before it has read the body, and closes the connection. A large upload then
// fails on the client as a broken pipe, which is no sign that Incus is away:
// the client must make the directory and send the file again. (This is what
// the agent's 7 MB upload to a fresh guest looks like.)
func TestWriteFileToAMissingDirectoryWithALargeBody(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	body := bytes.Repeat([]byte("0123456789abcdef"), 1<<19) // 8 MiB
	var err error
	within(t, 20*time.Second, "WriteFile", func() {
		err = c.WriteFile(context.Background(), "web", "/usr/local/lib/app/bin.new", bytes.NewReader(body), FileMeta{Mode: 0o755})
	})
	if err != nil {
		t.Fatalf("WriteFile: %v (unavailable: %v)", err, IsUnavailable(err))
	}
	f.mu.Lock()
	got := len(f.files["/usr/local/lib/app/bin.new"])
	f.mu.Unlock()
	if got != len(body) {
		t.Errorf("the file has %d bytes, want %d", got, len(body))
	}
}

// A volume's backup is streamed from Incus to the writer and an archive is streamed to it. Incus refuses a direct backup that names one
// ("No backup name can be set when requesting a direct backup with Accept: application/octet-stream"), so the request must carry no name.
func TestVolumeBackupIsStreamedBothWays(t *testing.T) {
	f := newFakeIncus(t)
	f.volBackup = []byte("\x1f\x8bTHE-BACKUP")
	c := NewConn(f.sock)
	ctx := context.Background()
	var out bytes.Buffer
	if err := c.ExportStorageVolume(ctx, "default", "vol", &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(f.volBackup) {
		t.Fatalf("export = %q", out.String())
	}
	f.mu.Lock()
	ask := f.volBackupAsk
	f.mu.Unlock()
	if len(ask) != 1 || ask[0].Name != "" || ask[0].CompressionAlgorithm != "gzip" || ask[0].VolumeOnly {
		t.Fatalf("the request = %+v", ask)
	}
	if err := c.ImportStorageVolume(ctx, "default", "copy", strings.NewReader("ARCHIVE")); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := string(f.volImports["copy"])
	f.mu.Unlock()
	if got != "ARCHIVE" {
		t.Fatalf("the import = %q", got)
	}
	if err := c.ImportStorageVolume(ctx, "default", "copy", strings.NewReader("AGAIN")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("an import over a name in use: %v", err)
	}
}

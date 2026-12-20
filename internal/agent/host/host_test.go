package host

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run-job":
			if err := guest.RunJob(os.Args[2]); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "unpack-files":
			os.Exit(guest.UnpackMain(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		}
	}
	os.Exit(m.Run())
}

// rwConn adapts an exec session's streams to a net.Conn for http.Server.
type rwConn struct {
	r    io.Reader
	w    io.Writer
	once sync.Once
	done chan struct{}
}

func newRWConn(r io.Reader, w io.Writer) *rwConn {
	return &rwConn{r: r, w: w, done: make(chan struct{})}
}
func (c *rwConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *rwConn) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *rwConn) Close() error                { c.once.Do(func() { close(c.done) }); return nil }
func (c *rwConn) LocalAddr() net.Addr         { return &net.UnixAddr{Name: "guest", Net: "unix"} }
func (c *rwConn) RemoteAddr() net.Addr        { return &net.UnixAddr{Name: "host", Net: "unix"} }
func (c *rwConn) SetDeadline(time.Time) error { return nil }
func (c *rwConn) SetReadDeadline(time.Time) error {
	return nil
}
func (c *rwConn) SetWriteDeadline(time.Time) error { return nil }

type oneConnListener struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.c })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return &net.UnixAddr{Name: "guest", Net: "unix"} }

// handlerExec serves an http.Handler as if it were the agent behind `connect`.
type handlerExec struct {
	h        http.Handler
	sessions atomic.Int32
	// cut, if set, is consulted with the session number; the returned count of
	// bytes of agent output is delivered before the session is severed.
	cut func(session int) int
}

func (e *handlerExec) Exec(ctx context.Context, _ string, cmd Command, io IO) (int, error) {
	n := int(e.sessions.Add(1))
	var w = io.Stdout
	var cutAfter = -1
	if e.cut != nil {
		cutAfter = e.cut(n)
	}
	var cw *cuttingWriter
	if cutAfter >= 0 {
		cw = &cuttingWriter{w: io.Stdout, left: cutAfter, cut: make(chan struct{})}
		w = cw
	}
	c := newRWConn(io.Stdin, w)
	l := &oneConnListener{c: c, done: make(chan struct{})}
	srv := &http.Server{Handler: e.h}
	go srv.Serve(l)
	select {
	case <-ctx.Done():
	case <-c.done:
	case <-func() chan struct{} {
		if cw == nil {
			return nil
		}
		return cw.cut
	}():
	}
	close(l.done)
	srv.Close()
	return 0, nil
}
func (e *handlerExec) WriteFile(context.Context, string, string, io.Reader, FileMeta) error {
	return errors.New("not supported")
}
func (e *handlerExec) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

type cuttingWriter struct {
	w    io.Writer
	left int
	cut  chan struct{}
	once sync.Once
}

func (c *cuttingWriter) Write(p []byte) (int, error) {
	if c.left <= 0 {
		c.once.Do(func() { close(c.cut) })
		return 0, io.ErrClosedPipe
	}
	n := min(len(p), c.left)
	c.left -= n
	if _, err := c.w.Write(p[:n]); err != nil {
		return 0, err
	}
	if n < len(p) {
		c.once.Do(func() { close(c.cut) })
		return n, io.ErrClosedPipe
	}
	return n, nil
}

// realGuest runs an in-process guest server and exposes it through Exec.
type realGuest struct {
	srv  *guest.Server
	sock string
	stop context.CancelFunc
	// execs counts the commands run; muxExecs those of them that were `mux`.
	execs, muxExecs atomic.Int64
	// muxTimers shortens the timers of the session in tests.
	muxTimers mux.Config
	// terminal is what the session's "shell" target starts (none: no terminal).
	terminal guest.TerminalStarter
	// journal is what the session's "logs" target follows (none: the system's).
	journal journal.Runner
	// obi is where the session's "obi" target keeps its program and how it sees the machine (none: this machine's).
	obi guest.OBIOptions
}

func newRealGuest(t *testing.T) *realGuest { return newRealGuestAt(t, "") }

// newRealGuestAt is a guest whose agent looks for its installed file at path.
func newRealGuestAt(t *testing.T, installPath string) *realGuest {
	t.Helper()
	dir := t.TempDir()
	sock := dir + "/run/agent.sock"
	s, err := guest.NewServer(guest.Options{StateDir: dir + "/state", SocketPath: sock, InstallPath: installPath,
		SelfCmd: func(a ...string) *exec.Cmd { return exec.Command("/proc/self/exe", a...) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &realGuest{srv: s, sock: sock, stop: cancel}
}

func (g *realGuest) Exec(ctx context.Context, _ string, cmd Command, io_ IO) (int, error) {
	g.execs.Add(1)
	if len(cmd.Argv) > 0 && cmd.Argv[len(cmd.Argv)-1] == "mux" {
		g.muxExecs.Add(1)
		return guest.RunMux(ctx, io_.Stdin, nopCloser{io_.Stdout}, guest.MuxOptions{
			Version: "test", Session: g.muxTimers, Terminal: g.terminal, Logs: g.journal, OBI: g.obi,
			Dial: func() (net.Conn, error) { return net.Dial("unix", g.sock) },
		}), nil
	}
	conn, err := net.Dial("unix", g.sock)
	if err != nil {
		return 1, err
	}
	defer conn.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(io_.Stdout, conn)
	}()
	go func() {
		io.Copy(conn, io_.Stdin)
		conn.(*net.UnixConn).CloseWrite()
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return 0, nil
}
func (g *realGuest) WriteFile(context.Context, string, string, io.Reader, FileMeta) error {
	return errors.New("not supported")
}
func (g *realGuest) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func TestClientAgainstRealServer(t *testing.T) {
	for _, m := range []struct {
		name string
		mode MuxMode
	}{{"exec per connection", MuxOff}, {"one session", MuxOn}} {
		t.Run(m.name, func(t *testing.T) { clientAgainstRealServer(t, m.mode) })
	}
}

func clientAgainstRealServer(t *testing.T, mode MuxMode) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{Mux: mode})
	defer c.Close()
	defer func() {
		if mode == MuxOn {
			if n := g.execs.Load(); n != 1 {
				t.Errorf("%d execs for the whole run over a session, want 1", n)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	info, err := c.Info(ctx)
	if err != nil || info.APIVersion != api.APIVersion || len(info.ExeSHA256) != 64 {
		t.Fatalf("%v %+v", err, info)
	}

	r, err := c.Ready(ctx, api.ReadyQuery{Mounts: []string{"/proc", "/nonexistent-mount"}, Timeout: 600 * time.Millisecond})
	if err != nil || r.Ready || len(r.Mounts) != 2 || !r.Mounts[0].Mounted || r.Mounts[1].Mounted {
		t.Fatalf("%v %+v", err, r)
	}

	// stream and unary calls at once
	spec := api.JobSpec{Script: "for i in 1 2 3 4 5; do echo line$i; sleep 0.1; done"}
	if _, err := c.StartJob(ctx, "follow", spec); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartJob(ctx, "follow", spec); err != nil { // idempotent
		t.Fatal(err)
	}
	var got strings.Builder
	var ids []uint64
	callsDone := make(chan error, 1)
	go func() {
		for i := 0; i < 5; i++ {
			if _, err := c.Info(ctx); err != nil {
				callsDone <- err
				return
			}
		}
		callsDone <- nil
	}()
	job, err := c.FollowJob(ctx, "follow", FollowOptions{}, func(ev api.JobEvent) error {
		got.Write(ev.Data)
		ids = append(ids, ev.ID)
		return nil
	})
	if err != nil || job.State != api.JobSucceeded {
		t.Fatalf("%v %+v", err, job)
	}
	if err := <-callsDone; err != nil {
		t.Fatal(err)
	}
	if got.String() != "line1\nline2\nline3\nline4\nline5\n" {
		t.Fatalf("got %q", got.String())
	}

	// conflict, not found, invalid IDs
	if _, err := c.StartJob(ctx, "follow", api.JobSpec{Argv: []string{"true"}}); err == nil {
		t.Fatal("conflict not reported")
	} else if re := new(RemoteError); !errors.As(err, &re) || re.Status != 409 {
		t.Fatalf("%v", err)
	}
	if _, err := c.Job(ctx, "nope"); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Job(ctx, "../etc"); err == nil {
		t.Fatal("bad id accepted client-side")
	}

	// resume from the middle replays only what follows
	var tail []uint64
	_, err = c.FollowJob(ctx, "follow", FollowOptions{From: ids[2]}, func(ev api.JobEvent) error { tail = append(tail, ev.ID); return nil })
	if err != nil || len(tail) != len(ids)-3 || tail[0] != ids[3] {
		t.Fatalf("%v %v vs %v", err, tail, ids)
	}

	jobs, err := c.Jobs(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("%v %+v", err, jobs)
	}
	if err := c.RemoveJob(ctx, "follow"); err != nil {
		t.Fatal(err)
	}
}

func TestFollowSurvivesDroppedConnections(t *testing.T) {
	g := newRealGuest(t)
	// Sever the first sessions after a little output each; later ones are whole.
	var n atomic.Int32
	cutting := &cutExec{realGuest: g, cut: func() int {
		if n.Add(1) <= 3 {
			return 700 // headers plus a few events
		}
		return -1
	}}
	c := NewClient(cutting, "i", Options{})
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Start through the healthy path first so cuts only hit the follow.
	cutting.disabled = true
	if _, err := c.StartJob(ctx, "j", api.JobSpec{Script: "for i in $(seq 1 40); do echo line$i; sleep 0.05; done"}); err != nil {
		t.Fatal(err)
	}
	cutting.disabled = false
	c.CloseIdle()
	var lines []string
	var last uint64
	job, err := c.FollowJob(ctx, "j", FollowOptions{}, func(ev api.JobEvent) error {
		if ev.ID <= last {
			t.Errorf("duplicate or reordered event %d after %d", ev.ID, last)
		}
		last = ev.ID
		lines = append(lines, strings.Fields(string(ev.Data))...)
		return nil
	})
	if err != nil || job.State != api.JobSucceeded {
		t.Fatalf("%v %+v", err, job)
	}
	if len(lines) != 40 || lines[0] != "line1" || lines[39] != "line40" {
		t.Fatalf("got %d lines: %v", len(lines), lines)
	}
	if n.Load() < 4 {
		t.Fatalf("connections were not actually cut (%d sessions)", n.Load())
	}
}

type cutExec struct {
	*realGuest
	cut      func() int
	disabled bool
}

func (e *cutExec) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	if e.disabled {
		return e.realGuest.Exec(ctx, inst, cmd, io_)
	}
	limit := e.cut()
	if limit < 0 {
		return e.realGuest.Exec(ctx, inst, cmd, io_)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cw := &cuttingWriter{w: io_.Stdout, left: limit, cut: make(chan struct{})}
	go func() { <-cw.cut; cancel() }()
	return e.realGuest.Exec(ctx, inst, cmd, IO{Stdin: io_.Stdin, Stdout: cw, Stderr: io_.Stderr})
}

func TestFollowCallbackErrorStops(t *testing.T) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{})
	defer c.Close()
	ctx := context.Background()
	if _, err := c.StartJob(ctx, "cb", api.JobSpec{Script: "echo a; sleep 5"}); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	_, err := c.FollowJob(ctx, "cb", FollowOptions{}, func(api.JobEvent) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	c.CancelJob(ctx, "cb", 100*time.Millisecond, 5*time.Second)
}

func TestFilesRoundTrip(t *testing.T) {
	g := newRealGuest(t)
	c := NewClient(g, "i", Options{})
	defer c.Close()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o640, Size: 5, Typeflag: tar.TypeReg})
	tw.Write([]byte("hello"))
	tw.Close()
	dest := t.TempDir() + "/out/hello.txt"
	res, err := c.PutFiles(context.Background(), api.FilesQuery{Dest: dest, Kind: api.KindFile}, &b)
	if err != nil || res.Files != 1 || res.Bytes != 5 {
		t.Fatalf("%v %+v", err, res)
	}
	if got, _ := os.ReadFile(dest); string(got) != "hello" {
		t.Fatalf("%q", got)
	}
	// refusal comes back as a 400 RemoteError
	b.Reset()
	tw = tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.Close()
	_, err = c.PutFiles(context.Background(), api.FilesQuery{Dest: t.TempDir() + "/d", Kind: api.KindDir, Contents: true}, &b)
	var re *RemoteError
	if !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("%v", err)
	}
}

// ---- an untrusted guest ----

func evil(h http.HandlerFunc) *Client {
	return NewClient(&handlerExec{h: h}, "i", Options{CallTimeout: 5 * time.Second})
}

func TestUntrustedReplies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	jsonReply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(v)
		}
	}
	t.Run("oversized body", func(t *testing.T) {
		c := evil(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"x":"`))
			chunk := bytes.Repeat([]byte("a"), 1<<20)
			for i := 0; i < 12; i++ {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		})
		if _, err := c.Info(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("oversized headers", func(t *testing.T) {
		c := evil(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Big", strings.Repeat("a", 64<<10))
			w.Write([]byte("{}"))
		})
		if _, err := c.Info(ctx); err == nil {
			t.Fatal("accepted 64 KiB header")
		}
	})
	t.Run("malformed json", func(t *testing.T) {
		c := evil(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) })
		if _, err := c.Info(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("stalled", func(t *testing.T) {
		c := NewClient(&handlerExec{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })}, "i", Options{CallTimeout: 300 * time.Millisecond})
		start := time.Now()
		if _, err := c.Info(ctx); err == nil || time.Since(start) > 3*time.Second {
			t.Fatalf("%v after %s", err, time.Since(start))
		}
	})
	t.Run("bad values", func(t *testing.T) {
		for name, v := range map[string]api.Info{
			"init":    {APIVersion: 1, Init: "rm -rf"},
			"hash":    {APIVersion: 1, Init: "none", ExeSHA256: "zz"},
			"version": {APIVersion: 0, Init: "none"},
			"address": {APIVersion: 1, Init: "none", Interfaces: []api.Interface{{Name: "eth0", Addresses: []string{"not-an-ip"}}}},
			"mac":     {APIVersion: 1, Init: "none", Interfaces: []api.Interface{{Name: "eth0", MAC: "xx"}}},
			"jobs":    {APIVersion: 1, Init: "none", RunningJobs: -4},
		} {
			c := evil(jsonReply(v))
			if _, err := c.Info(ctx); !errors.Is(err, ErrInvalidReply) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("control characters are cleaned", func(t *testing.T) {
		c := evil(jsonReply(api.Info{APIVersion: 1, Init: "none", Hostname: "a\x1b[31mred\nline"}))
		info, err := c.Info(ctx)
		if err != nil || strings.ContainsAny(info.Hostname, "\x1b\n") {
			t.Fatalf("%v %+v", err, info)
		}
	})
	t.Run("job for another id", func(t *testing.T) {
		c := evil(jsonReply(api.Job{ID: "other", State: api.JobRunning}))
		if _, err := c.Job(ctx, "mine"); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("job state", func(t *testing.T) {
		c := evil(jsonReply(api.Job{ID: "mine", State: "exploded"}))
		if _, err := c.Job(ctx, "mine"); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("error message is data", func(t *testing.T) {
		c := evil(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(api.Error{Message: "\x1b]0;pwned\x07boom", Code: "internal"})
		})
		_, err := c.Info(ctx)
		var re *RemoteError
		if !errors.As(err, &re) || strings.ContainsAny(re.Message, "\x1b\x07") {
			t.Fatalf("%v", err)
		}
	})
	events := func(lines ...string) *Client {
		return evil(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, l := range lines {
				fmt.Fprintln(w, l)
			}
		})
	}
	follow := func(c *Client) error {
		_, err := c.FollowJob(ctx, "j", FollowOptions{MaxRetries: 1}, func(api.JobEvent) error { return nil })
		return err
	}
	t.Run("events go backwards", func(t *testing.T) {
		if err := follow(events(`{"id":5,"stream":"stdout","data":"YQ=="}`, `{"id":3,"stream":"stdout","data":"YQ=="}`)); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("unknown stream", func(t *testing.T) {
		if err := follow(events(`{"id":1,"stream":"bogus"}`)); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("long event line", func(t *testing.T) {
		if err := follow(events(`{"id":1,"stream":"stdout","data":"` + strings.Repeat("A", 200<<10) + `"}`)); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("oversized event data", func(t *testing.T) {
		data := bytes.Repeat([]byte("a"), api.MaxEventData+1)
		b, _ := json.Marshal(api.JobEvent{ID: 1, Stream: "stdout", Data: data})
		if err := follow(events(string(b))); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("end of a running job", func(t *testing.T) {
		if err := follow(events(`{"id":1,"stream":"end","job":{"id":"j","state":"running"}}`)); !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("stream that never ends gives up", func(t *testing.T) {
		start := time.Now()
		err := follow(events())
		if !errors.Is(err, ErrUnreachable) || time.Since(start) > 20*time.Second {
			t.Fatalf("%v after %s", err, time.Since(start))
		}
	})
	t.Run("silent stream is dropped by the idle timeout", func(t *testing.T) {
		c := evil(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		start := time.Now()
		_, err := c.FollowJob(ctx, "j", FollowOptions{MaxRetries: 1, IdleTimeout: 200 * time.Millisecond}, func(api.JobEvent) error { return nil })
		if err == nil || time.Since(start) > 10*time.Second {
			t.Fatalf("%v after %s", err, time.Since(start))
		}
	})
	t.Run("output budget", func(t *testing.T) {
		c := events(`{"id":1,"stream":"stdout","data":"YWFhYWE="}`, `{"id":2,"stream":"stdout","data":"YWFhYWE="}`)
		_, err := c.FollowJob(ctx, "j", FollowOptions{MaxBytes: 100}, func(api.JobEvent) error { return nil })
		if !errors.Is(err, ErrInvalidReply) {
			t.Fatalf("%v", err)
		}
	})
}

// scriptedExec answers a guest where the agent isn't installed, and where the
// file that gets written can't be executed.
type scriptedExec struct {
	installStatus int
	execs         [][]string
}

func (e *scriptedExec) Exec(_ context.Context, _ string, cmd Command, _ IO) (int, error) {
	e.execs = append(e.execs, cmd.Argv)
	if len(cmd.Argv) > 1 && cmd.Argv[1] == "install" {
		return e.installStatus, nil
	}
	return 127, nil // the agent isn't installed: Incus's "Command not found"
}
func (e *scriptedExec) WriteFile(context.Context, string, string, io.Reader, FileMeta) error {
	return nil
}
func (e *scriptedExec) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

func TestEnsureInstallsWhenTheAgentFileIsMissing(t *testing.T) {
	ex := &scriptedExec{installStatus: 126}
	m := NewManager(ex, WithBinary(func() ([]byte, error) { return []byte("bin"), nil }))
	_, _, err := m.Ensure(context.Background(), "web")
	// Status 127 on the version check led on to the install, which is where
	// this guest refuses.
	if !errors.Is(err, ErrCannotRun) {
		t.Fatalf("got %v", err)
	}
	reached := false
	for _, e := range ex.execs {
		reached = reached || (len(e) > 1 && e[1] == "install")
	}
	if !reached {
		t.Errorf("the install was never reached: %v", ex.execs)
	}
}

// What the guest says about the ids it gave the user reaches the operator, but
// only as bounded, printable text: the guest is not trusted.
func TestUserStatusNotesAreBoundedAndSanitised(t *testing.T) {
	in := &api.UserStatus{Name: "vagrant", Notes: []string{"moved debian (uid 1000 to 1001)", "bad\x1b[31m" + strings.Repeat("x", 2000)}}
	out, err := validUserStatus(in, "vagrant")
	if err != nil || len(out.Notes) != 2 || out.Notes[0] != in.Notes[0] {
		t.Fatalf("%v %+v", err, out)
	}
	if strings.ContainsRune(out.Notes[1], '\x1b') || len(out.Notes[1]) > 600 {
		t.Errorf("not sanitised: %q", out.Notes[1])
	}
	in.Notes = make([]string, 17)
	if _, err := validUserStatus(in, "vagrant"); err == nil {
		t.Error("an unbounded list of notes was accepted")
	}
}

// The route and the resolver that the guest reports are what the daemon decides on (a machine whose agent says the route is
// not in place has no way out), so the validation of the status must carry them: a real agent's answer lost them, and
// every transparent machine stayed down. The fake agent has no validation to lose them in.
func TestNetworkStatusKeepsTheRouteAndTheResolver(t *testing.T) {
	in := &api.NetworkStatus{
		DNS: "systemd-resolved",
		Interfaces: []api.InterfaceStatus{{
			MAC: "00:16:3e:2c:83:77", Mode: api.ModeStatic, Found: true, Up: true,
			Addresses: []string{"10.99.36.2/24"}, Applied: true, Routed: true,
		}},
	}
	out, err := validNetworkStatus(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Interfaces) != 1 || !out.Interfaces[0].Routed {
		t.Fatalf("the route is lost: %+v", out.Interfaces)
	}
	if out.DNS != "systemd-resolved" {
		t.Fatalf("the resolver status is lost: %q", out.DNS)
	}
}

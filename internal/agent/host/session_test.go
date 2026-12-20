package host

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func muxClient(t *testing.T, ex Executor, os api.GuestOS) *Client {
	t.Helper()
	c := NewClient(ex, "i", Options{Mux: MuxOn, MuxLossDelay: 30 * time.Millisecond,
		MuxConfig: mux.Config{PingEvery: 100 * time.Millisecond, PingTimeout: 2 * time.Second}})
	if os != "" {
		c.guestOS = func(context.Context) (api.GuestOS, error) { return os, nil }
	}
	t.Cleanup(c.Close)
	return c
}

func bg() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	_ = cancel
	return c
}

// A lost session is started again by the next call: one more exec, nothing else.
func TestSessionLostIsStartedAgain(t *testing.T) {
	g := newRealGuest(t)
	g.muxTimers = mux.Config{PingEvery: 100 * time.Millisecond, PingTimeout: 2 * time.Second}
	c := muxClient(t, g, "")
	if _, err := c.Info(bg()); err != nil {
		t.Fatal(err)
	}
	s := c.liveSession()
	if s == nil {
		t.Fatal("no session")
	}
	s.s.Close() // the pipe breaks, as when the daemon or Incus loses the exec
	waitFor(t, func() bool { return !c.HasSession() })
	if _, err := c.Info(bg()); err != nil {
		t.Fatalf("after the loss: %v", err)
	}
	if c.SessionStarts() != 2 || g.muxExecs.Load() != 2 || g.execs.Load() != 2 {
		t.Fatalf("starts %d, mux execs %d, execs %d", c.SessionStarts(), g.muxExecs.Load(), g.execs.Load())
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// An agent that doesn't know `mux` exits with the usage text: the client
// asks for it once and goes on with one exec per connection.
type oldAgentExec struct {
	*realGuest
	muxTries atomic.Int64
}

func (e *oldAgentExec) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	if len(cmd.Argv) > 0 && cmd.Argv[len(cmd.Argv)-1] == "mux" {
		e.muxTries.Add(1)
		io_.Stderr.Write([]byte("usage: wei-agent serve | connect | install"))
		return 2, nil
	}
	return e.realGuest.Exec(ctx, inst, cmd, io_)
}

func TestAgentWithoutSessionsFallsBackToExecPerConnection(t *testing.T) {
	g := &oldAgentExec{realGuest: newRealGuest(t)}
	c := muxClient(t, g, "")
	for i := 0; i < 3; i++ {
		if _, err := c.Info(bg()); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if g.muxTries.Load() != 1 {
		t.Fatalf("asked for a session %d times", g.muxTries.Load())
	}
	if c.HasSession() {
		t.Fatal("a session without support")
	}
}

// A Windows machine whose Incus agent doesn't answer gets the named state, and
// the next calls don't start more execs until the retry time.
type stalledExec struct {
	execs atomic.Int64
}

func (e *stalledExec) Exec(context.Context, string, Command, IO) (int, error) {
	e.execs.Add(1)
	return 1, errors.New("Error: dial vsock vm(3876420597):8443: connect: connection timed out")
}
func (e *stalledExec) WriteFile(context.Context, string, string, io.Reader, FileMeta) error {
	return errors.New("no")
}
func (e *stalledExec) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

func TestStalledIncusAgentIsNamedAndNotHammered(t *testing.T) {
	ex := &stalledExec{}
	c := muxClient(t, ex, api.OSWindows)
	_, err := c.Info(bg())
	if !errors.Is(err, ErrIncusAgentStalled) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(err.Error(), "virtio") {
		t.Fatalf("%v", err)
	}
	// The next try is in 5 s; a call that can wait that long does (that is the
	// retry), so look at the longer pauses that follow: after the second failure.
	c.mu.Lock()
	c.mx.failures = 2
	c.mx.nextTry = time.Now().Add(muxRetry(2))
	c.mu.Unlock()
	n := ex.execs.Load()
	start := time.Now()
	_, err = c.Info(bg())
	if !errors.Is(err, ErrUnreachable) || ex.execs.Load() != n {
		t.Fatalf("a second call within the pause started another exec: %v (%d -> %d)", err, n, ex.execs.Load())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the second call waited instead of saying why")
	}
	if !strings.Contains(err.Error(), "next try in") {
		t.Fatalf("%v", err)
	}
}

func TestMuxRetryMatchesTheWatchdog(t *testing.T) {
	// The guest restarts the Incus agent 90 s after the last session, then after 3 and 6 more
	// minutes. Our attempts must come shortly after each (at 5, 35, 105, 285, 645, 945 s).
	var at time.Duration
	var times []time.Duration
	for f := 1; f <= 6; f++ {
		at += muxRetry(f)
		times = append(times, at)
	}
	want := []time.Duration{5, 35, 105, 285, 645, 945}
	for i, w := range want {
		if times[i] != w*time.Second {
			t.Fatalf("attempt %d at %s, want %ds", i+1, times[i], w)
		}
	}
	for _, restart := range []time.Duration{90 * time.Second, 270 * time.Second, 630 * time.Second} {
		ok := false
		for _, a := range times {
			if a > restart && a-restart <= 30*time.Second {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("no attempt soon after the restart at %s: %v", restart, times)
		}
	}
}

// Everything over one session: many concurrent calls, one exec.
func TestManyCallsOneExec(t *testing.T) {
	g := newRealGuest(t)
	c := muxClient(t, g, "")
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		go func() { _, err := c.Info(bg()); errs <- err }()
	}
	for i := 0; i < 40; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if g.execs.Load() != 1 {
		t.Fatalf("%d execs for 40 calls", g.execs.Load())
	}
}

// Closing a client on purpose says goodbye; the program ends.
func TestCloseSaysGoodbye(t *testing.T) {
	g := newRealGuest(t)
	c := muxClient(t, g, "")
	if _, err := c.Info(bg()); err != nil {
		t.Fatal(err)
	}
	s := c.liveSession()
	c.Shutdown(mux.ByeStopped, "test")
	select {
	case <-s.s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session still up")
	}
	if c.HasSession() {
		t.Fatal("still has a session")
	}
}

// incusAgentModel is the Incus agent of a Windows guest as it behaved on a
// real one (JOURNAL.md 2026-12-17): it goes deaf after some connections.
type incusAgentModel struct {
	*realGuest
	after  int
	starts atomic.Int64
}

func (e *incusAgentModel) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	if e.starts.Add(1) > int64(e.after) {
		return 1, errors.New("Error: dial vsock vm(3876420597):8443: connect: connection timed out")
	}
	return e.realGuest.Exec(ctx, inst, cmd, io_)
}

// Without the session, a Windows machine used for many calls loses its Incus
// agent after about as many execs as it takes; with it, one exec carries all.
// This test fails if the Windows machine goes back to an exec per connection.
func TestWindowsMachineDoesNotStallTheIncusAgent(t *testing.T) {
	run := func(mode MuxMode) (calls int, starts int64, err error) {
		m := &incusAgentModel{realGuest: newRealGuest(t), after: 20}
		c := NewClient(m, "w", Options{Mux: mode})
		c.guestOS = func(context.Context) (api.GuestOS, error) { return api.OSWindows, nil }
		defer c.Close()
		for calls = 0; calls < 100; calls++ {
			c.CloseIdle() // every call is a new connection, as when idle ones time out
			if _, err = c.Info(bg()); err != nil {
				return calls, m.starts.Load(), err
			}
		}
		return calls, m.starts.Load(), nil
	}
	// The old way, forced: the model goes deaf at the 21st exec.
	// (The guest's hello is not needed: Off means plain `connect`.)
	if calls, _, err := run(MuxOff); err == nil || calls != 20 {
		t.Fatalf("model check: %d calls, %v (an exec per connection should stall at 21)", calls, err)
	}
	// The default for a Windows machine: a session.
	if calls, starts, err := run(MuxAuto); err != nil || calls != 100 || starts != 1 {
		t.Fatalf("%d calls, %v, %d execs; want 100 calls over one exec", calls, err, starts)
	}
}

// The agent says that it can do sessions, and how many it has: Info keeps it
// (a copy that drops unknown fields once made the client give the session up
// after the first call).
func TestInfoReportsCapabilityAndSessions(t *testing.T) {
	g := newRealGuest(t)
	c := muxClient(t, g, "")
	info, err := c.Info(bg())
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(info.Capabilities, api.CapMux) {
		t.Fatalf("capabilities %v", info.Capabilities)
	}
	waitFor(t, func() bool {
		i, err := c.Info(bg())
		return err == nil && i.Mux != nil && i.Mux.Sessions == 1
	})
	if !c.HasSession() {
		t.Fatal("the session ended after Info")
	}
}

// What the session says about the installed agent is the file at the install
// path now, not the program that runs: a file replaced under a running agent
// (an upgrade that has not restarted it yet, or a person's change) must make
// Ensure install again. Over the session this once answered with the running
// program's hash and the e2e scenario agent_replacement failed.
func TestInstalledHashOverTheSessionIsTheFileNotTheProcess(t *testing.T) {
	path := t.TempDir() + "/agent"
	g := newRealGuestAt(t, path)
	m := NewManager(g, WithClientOptions(Options{Mux: MuxOn, MuxLossDelay: 30 * time.Millisecond}))
	t.Cleanup(func() { m.Forget("i") })
	lay := api.Layout{OS: api.OSLinux, InstallPath: path}
	ctx := bg()

	if h, err := m.installedHash(ctx, "i", lay); err != nil || h != "" {
		t.Fatalf("no file yet: %q %v", h, err)
	}
	for _, content := range []string{"first agent", "something else"} {
		if err := os.WriteFile(path+".new", []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		want := hashOf([]byte(content))
		if h, err := m.installedHash(ctx, "i", lay); err != nil || h != want {
			t.Fatalf("file %q: hash %q, want %q (%v)", content, h, want, err)
		}
	}
	if n := g.execs.Load(); n != 1 {
		t.Fatalf("%d execs, want the one session", n)
	}
	// an agent that looked elsewhere has nothing better than its own program
	info, err := m.Client("i").Info(ctx)
	if err != nil || info.ExeSHA256 == hashOf([]byte("something else")) {
		t.Fatalf("%v %+v", err, info)
	}
}

// After an install the next call goes to a new session (the program of the old
// one is the old file), and the old session ends only when its last stream is
// done: a terminal or a transfer that was open is not cut.
func TestRetiredSessionWaitsForItsStreams(t *testing.T) {
	g := newRealGuest(t)
	c := muxClient(t, g, "")
	ctx := bg()
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	old := c.liveSession()
	held, err := c.dialMux(ctx, api.MuxTargetAPI) // a transfer in progress
	if err != nil {
		t.Fatal(err)
	}
	c.RetireSession(mux.ByeRestart, "the agent was upgraded")
	if _, err := c.Info(ctx); err != nil {
		t.Fatal(err)
	}
	if c.liveSession() == old || c.SessionStarts() != 2 {
		t.Fatalf("no new session (%d starts)", c.SessionStarts())
	}
	select {
	case <-old.s.Done():
		t.Fatal("the old session ended with a stream open")
	case <-time.After(600 * time.Millisecond):
	}
	held.Close()
	select {
	case <-old.s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the old session did not end when its last stream did")
	}
	if b := old.s.Bye(); b != nil {
		t.Logf("bye %+v", b) // the guest's side sees it; ours sent it
	}
}

// A Windows machine's loopback interface says its MTU is 4294967295. The
// host used to refuse the whole Info for it ("bad MTU"), so no Windows machine
// could be reached (found on the first real run of the session).
func TestInfoWithAWindowsLoopbackMTUIsAccepted(t *testing.T) {
	in := &api.Info{APIVersion: api.APIVersion, Init: "scm",
		Interfaces: []api.Interface{{Name: "Loopback Pseudo-Interface 1", Loopback: true, Up: true, MTU: 4294967295, Addresses: []string{"127.0.0.1/8"}}}}
	out, err := validInfo(in)
	if err != nil {
		t.Fatal(err)
	}
	if out.Interfaces[0].MTU != 0 {
		t.Fatalf("MTU %d", out.Interfaces[0].MTU)
	}
}

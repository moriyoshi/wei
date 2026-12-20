//go:build !windows

package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// fakeSSHD is a guest whose SSH server the test changes; it counts the dear checks.
type fakeSSHD struct {
	mu        sync.Mutex
	installed bool
	running   bool
	port      int
	keys      []string
	portCalls int
	enCalls   int
	conf      string
}

func (f *fakeSSHD) set(fn func(*fakeSSHD)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func (f *fakeSSHD) probe() *sshProbe {
	return &sshProbe{
		look: func() (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if !f.installed {
				return "", errors.New("not found")
			}
			return "/usr/sbin/sshd", nil
		},
		port: func(context.Context) int {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.portCalls++
			return f.port
		},
		running: func(p int) bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.running && p == f.port
		},
		enabled: func(context.Context) bool { f.mu.Lock(); defer f.mu.Unlock(); f.enCalls++; return true },
		conf:    func() string { f.mu.Lock(); defer f.mu.Unlock(); return f.conf },
		keys:    func() []string { f.mu.Lock(); defer f.mu.Unlock(); return append([]string(nil), f.keys...) },
	}
}

func TestSSHProbeTellsNoServerInstalledAndRunning(t *testing.T) {
	f := &fakeSSHD{port: 22}
	p := f.probe()
	ctx := context.Background()
	if st := p.state(ctx); st.Available || st.Running || st.Detail == "" {
		t.Fatalf("nothing installed: %+v", st)
	}
	f.set(func(f *fakeSSHD) { f.installed = true })
	if st := p.state(ctx); !st.Available || st.Running || st.Port != 22 {
		t.Fatalf("installed, not running: %+v", st)
	}
	f.set(func(f *fakeSSHD) { f.running, f.keys = true, []string{"ssh-ed25519 AAAA"} })
	st := p.state(ctx)
	if !st.Running || !st.Enabled || len(st.HostKeys) != 1 {
		t.Fatalf("running: %+v", st)
	}
}

func TestSSHProbeRunsTheDearChecksOnlyWhenSomethingChanged(t *testing.T) {
	f := &fakeSSHD{installed: true, running: true, port: 22, keys: []string{"ssh-ed25519 AAAA"}}
	p := f.probe()
	ctx := context.Background()
	p.state(ctx)
	port, en := f.portCalls, f.enCalls
	for i := 0; i < 50; i++ {
		p.state(ctx)
	}
	if f.portCalls != port || f.enCalls != en {
		t.Errorf("50 looks at an unchanged server ran the dear checks again: sshd -T %d -> %d, enabled %d -> %d", port, f.portCalls, en, f.enCalls)
	}
	f.set(func(f *fakeSSHD) { f.running = false })
	if st := p.state(ctx); st.Running {
		t.Fatalf("stopped: %+v", st)
	}
	if f.portCalls == port || f.enCalls == en {
		t.Error("a change did not make the dear checks run")
	}
}

func TestSSHProbeFollowsAServerThatMovedToAnotherPort(t *testing.T) {
	f := &fakeSSHD{installed: true, running: true, port: 22}
	p := f.probe()
	ctx := context.Background()
	p.state(ctx)
	// the administrator changed Port and restarted: the old port stops answering, then the new one does
	f.set(func(f *fakeSSHD) { f.running = false })
	p.state(ctx)
	f.set(func(f *fakeSSHD) { f.port, f.running, f.conf = 2200, true, "edited" })
	st := p.state(ctx)
	if !st.Running || st.Port != 2200 {
		t.Fatalf("the server moved to 2200: %+v", st)
	}
	// ... and one that was stopped, whose file was edited, and that was started on the new port
	f.set(func(f *fakeSSHD) { f.running = false })
	p.state(ctx)
	f.set(func(f *fakeSSHD) { f.port, f.running, f.conf = 2300, true, "edited again" })
	if st := p.state(ctx); !st.Running || st.Port != 2300 {
		t.Fatalf("the server moved to 2300: %+v", st)
	}
}

func TestWatchSSHSaysTheStateAtOnceThenOnlyChanges(t *testing.T) {
	f := &fakeSSHD{port: 22}
	var mu sync.Mutex
	var got []api.SSHState
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- watchSSH(ctx, f.probe(), 5*time.Millisecond, time.Hour, func(s api.SSHState) error {
			mu.Lock()
			got = append(got, s)
			mu.Unlock()
			return nil
		})
	}()
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
	wait := func(n int) {
		t.Helper()
		for i := 0; i < 400 && count() < n; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if count() < n {
			t.Fatalf("waited for %d states, have %d", n, count())
		}
	}
	wait(1)
	time.Sleep(80 * time.Millisecond) // many looks, no change
	if count() != 1 {
		t.Fatalf("an unchanged server was said again: %d", count())
	}
	f.set(func(f *fakeSSHD) { f.installed, f.running, f.keys = true, true, []string{"ssh-ed25519 AAAA"} })
	wait(2)
	f.set(func(f *fakeSSHD) { f.installed, f.running = false, false })
	wait(3)
	mu.Lock()
	if got[0].Available || !got[1].Running || got[2].Available {
		t.Errorf("states: %+v", got)
	}
	mu.Unlock()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the loop ended with %v", err)
	}
}

func TestWatchSSHSaysTheSameStateAgainAfterTheRefreshTime(t *testing.T) {
	f := &fakeSSHD{installed: true, running: true, port: 22}
	var mu sync.Mutex
	n := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchSSH(ctx, f.probe(), 5*time.Millisecond, 40*time.Millisecond, func(api.SSHState) error { mu.Lock(); n++; mu.Unlock(); return nil })
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if n < 3 {
		t.Errorf("a state that did not change was said %d times in 300ms with a refresh of 40ms", n)
	}
}

func TestWatchSSHEndsWhenTheHostIsGone(t *testing.T) {
	f := &fakeSSHD{port: 22}
	err := watchSSH(context.Background(), f.probe(), time.Millisecond, time.Hour, func(api.SSHState) error { return io.ErrClosedPipe })
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("%v", err)
	}
}

func sshWatchSession(t *testing.T) *mux.Session {
	t.Helper()
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunMux(ctx, guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t",
			Dial: func() (net.Conn, error) { return nil, errors.New("no agent in this test") }})
		hostOut.Close()
		close(done)
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(sess.Peer.Features, api.CapSSHWatch) {
		t.Fatalf("the program does not offer the SSH watch: %v", sess.Peer.Features)
	}
	t.Cleanup(func() { sess.Close(); cancel(); <-done })
	return sess
}

func TestTheSSHWatchStreamReportsAndEndsWithTheHost(t *testing.T) {
	f := &fakeSSHD{port: 22}
	old, oldEvery := newProbe, sshWatchEvery
	newProbe, sshWatchEvery = f.probe, 5*time.Millisecond
	defer func() { newProbe, sshWatchEvery = old, oldEvery }()
	sess := sshWatchSession(t)
	st, err := sess.Open(context.Background(), api.MuxTargetSSHWatch)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(api.SSHWatchOpen{V: api.SSHWatchProto})
	if _, err := st.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(st)
	read := func() api.SSHWatchEvent {
		t.Helper()
		st.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("reading a line: %v", err)
		}
		var ev api.SSHWatchEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	if ev := read(); ev.SSH.Available || ev.Unsupported != "" {
		t.Fatalf("first: %+v", ev)
	}
	f.set(func(f *fakeSSHD) { f.installed, f.running, f.keys = true, true, []string{"ssh-ed25519 AAAA"} })
	if ev := read(); !ev.SSH.Running || ev.SSH.Port != 22 || len(ev.SSH.HostKeys) != 1 {
		t.Fatalf("second: %+v", ev)
	}
	st.Close()
	for i := 0; i < 400 && sshWatchStreams.Load() != 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := sshWatchStreams.Load(); n != 0 {
		t.Errorf("%d loops still run after the host closed the stream", n)
	}
}

func TestTheSSHWatchStreamRefusesAnotherVersion(t *testing.T) {
	sess := sshWatchSession(t)
	st, err := sess.Open(context.Background(), api.MuxTargetSSHWatch)
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte("{\"v\":99}\n"))
	st.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(st).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var ev api.SSHWatchEvent
	if json.Unmarshal(line, &ev) != nil || ev.Unsupported == "" {
		t.Fatalf("%s", line)
	}
}

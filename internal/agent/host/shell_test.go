package host

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// fakeTerm is a shell that echoes its input and exits with status 7 on "exit\r".
type fakeTerm struct {
	mu         sync.Mutex
	in         chan []byte
	out        chan []byte
	closed     chan struct{}
	once       sync.Once
	cols, rows int
	code       int
	buf        bytes.Buffer
	resizes    int
}

func newFakeTerm(spec api.ShellOpen) *fakeTerm {
	return &fakeTerm{in: make(chan []byte, 64), out: make(chan []byte, 64), closed: make(chan struct{}), cols: spec.Cols, rows: spec.Rows}
}

func (f *fakeTerm) Read(p []byte) (int, error) {
	select {
	case b := <-f.out:
		return copy(p, b), nil
	case <-f.closed:
		select {
		case b := <-f.out:
			return copy(p, b), nil
		default:
		}
		return 0, io.EOF
	}
}

func (f *fakeTerm) Write(p []byte) (int, error) {
	select {
	case <-f.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	f.mu.Lock()
	f.buf.Write(p)
	done := strings.HasSuffix(f.buf.String(), "exit\r")
	f.mu.Unlock()
	f.out <- append([]byte(nil), p...)
	if done {
		f.code = 7
		f.Close()
	}
	return len(p), nil
}

func (f *fakeTerm) Resize(c, r int) error {
	f.mu.Lock()
	f.cols, f.rows = c, r
	f.resizes++
	f.mu.Unlock()
	return nil
}
func (f *fakeTerm) Wait() (int, error) { return f.code, nil }
func (f *fakeTerm) Close() error       { f.once.Do(func() { close(f.closed) }); return nil }

func shellGuest(t *testing.T) (*realGuest, *[]*fakeTerm) {
	g := newRealGuest(t)
	var mu sync.Mutex
	var terms []*fakeTerm
	g.terminal = func(spec api.ShellOpen) (guest.Terminal, error) {
		if spec.User == "nobody-here" {
			return nil, errors.New("no such user")
		}
		ft := newFakeTerm(spec)
		mu.Lock()
		terms = append(terms, ft)
		mu.Unlock()
		return ft, nil
	}
	return g, &terms
}

func readUntil(t *testing.T, r io.Reader, want string) {
	t.Helper()
	var got []byte
	buf := make([]byte, 100)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(string(got), want) {
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %q, got %q", want, got)
		}
		n, err := r.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			t.Fatalf("waiting for %q, got %q: %v", want, got, err)
		}
	}
}

func TestShellEchoResizeAndExitStatus(t *testing.T) {
	g, terms := shellGuest(t)
	c := muxClient(t, g, "")
	sh, err := c.OpenShell(bg(), ShellSpec{User: "u", Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Close()
	if _, err := sh.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, sh, "hello")
	if err := sh.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("x"), 100<<10) // many messages
	go sh.Write(big)
	readUntil(t, sh, strings.Repeat("x", 99<<10))
	if _, err := sh.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := sh.Read(make([]byte, 4096)); err != nil {
			if err != io.EOF {
				t.Fatalf("end of the shell: %v", err)
			}
			break
		}
	}
	code, err := sh.Wait()
	if err != nil || code != 7 {
		t.Fatalf("exit status %d, %v", code, err)
	}
	ft := (*terms)[0]
	ft.mu.Lock()
	cols, rows, rs := ft.cols, ft.rows, ft.resizes
	ft.mu.Unlock()
	if cols != 120 || rows != 40 || rs != 1 {
		t.Fatalf("size %dx%d after %d resizes", cols, rows, rs)
	}
	if n := g.execs.Load(); n != 1 {
		t.Fatalf("%d execs for the terminal over the session, want the session's one", n)
	}
}

func TestShellCloseEndsReadAndWriteAndIsIdempotent(t *testing.T) {
	g, terms := shellGuest(t)
	c := muxClient(t, g, "")
	sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan error, 1)
	go func() { _, err := sh.Read(make([]byte, 10)); res <- err }()
	time.Sleep(50 * time.Millisecond)
	sh.Close()
	sh.Close()
	select {
	case err := <-res:
		if err != io.EOF {
			t.Fatalf("Read after Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not unblock Read")
	}
	if _, err := sh.Write([]byte("x")); err == nil {
		t.Fatal("Write after Close succeeded")
	}
	if err := sh.Resize(10, 10); err == nil {
		t.Fatal("Resize after Close succeeded")
	}
	if _, err := sh.Wait(); err == nil {
		t.Fatal("a closed terminal has no exit status")
	}
	// The guest ends its shell when the stream goes.
	waitFor(t, func() bool {
		select {
		case <-(*terms)[0].closed:
			return true
		default:
			return false
		}
	})
}

func TestShellEndsWithUnreachableWhenTheSessionIsLost(t *testing.T) {
	g, _ := shellGuest(t)
	c := muxClient(t, g, "")
	sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Close()
	res := make(chan error, 1)
	go func() { _, err := sh.Read(make([]byte, 10)); res <- err }()
	time.Sleep(50 * time.Millisecond)
	c.DropSession()
	select {
	case err := <-res:
		if !errors.Is(err, ErrUnreachable) {
			t.Fatalf("Read after the session was lost: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Read did not end with the session")
	}
	if _, err := sh.Wait(); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wait: %v", err)
	}
}

func TestShellRefusalsAreNamed(t *testing.T) {
	g, _ := shellGuest(t)
	c := muxClient(t, g, "")
	if _, err := c.OpenShell(bg(), ShellSpec{User: "nobody-here"}); err == nil || errors.Is(err, ErrShellUnsupported) || !strings.Contains(err.Error(), "no such user") {
		t.Fatalf("a refused user: %v", err)
	}
	// An agent with sessions and no terminal (no starter, no platform one here).
	g2 := newRealGuest(t)
	g2.terminal = func(api.ShellOpen) (guest.Terminal, error) { return nil, guest.ErrTerminalUnsupported }
	c2 := muxClient(t, g2, "")
	if _, err := c2.OpenShell(bg(), ShellSpec{User: "u"}); !errors.Is(err, ErrShellUnsupported) {
		t.Fatalf("no terminal in the agent: %v", err)
	}
	// A client that doesn't use sessions never tries.
	c3 := NewClient(g, "i", Options{Mux: MuxOff})
	defer c3.Close()
	if _, err := c3.OpenShell(bg(), ShellSpec{User: "u"}); !errors.Is(err, ErrShellUnsupported) {
		t.Fatalf("mux off: %v", err)
	}
	if n := g.execs.Load(); n != 1 {
		t.Fatalf("%d execs", n)
	}
}

// A terminal does not start an exec of its own when the session is there, and
// when the Incus agent is deaf it reports that instead of trying around it.
func TestShellDoesNotWorkAroundAStalledIncusAgent(t *testing.T) {
	m := &incusAgentModel{realGuest: newRealGuest(t), after: 0}
	c := muxClient(t, m, api.OSWindows)
	_, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if !errors.Is(err, ErrIncusAgentStalled) {
		t.Fatalf("%v", err)
	}
}

// The capabilities the agent reports in Info (and version --json) say it has a
// terminal; a client that has seen them still opens one. (On the first real
// Windows run Info said only "mux/1" because the list was written in two places.)
func TestShellOpensAfterTheClientHasSeenTheCapabilities(t *testing.T) {
	g, _ := shellGuest(t)
	c := muxClient(t, g, "")
	info, err := c.Info(bg())
	if err != nil || !api.HasCapability(info.Capabilities, api.CapShell) {
		t.Fatalf("%v %v", err, info.Capabilities)
	}
	sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	sh.Close()
	// capabilities seen once without it (an older agent) are looked at again
	c.noteCapabilities([]string{api.CapMux})
	sh, err = c.OpenShell(bg(), ShellSpec{User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	sh.Close()
}

// Many terminals at once over the one session: each has its own output, they
// end independently, API calls still work while they are open, and nothing
// starts another exec.
func TestManyTerminalsAtOnceOverOneSession(t *testing.T) {
	g, terms := shellGuest(t)
	c := muxClient(t, g, "")
	const n = api.MaxTerminals
	shells := make([]ShellConn, n)
	for i := range shells {
		sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
		if err != nil {
			t.Fatalf("terminal %d: %v", i, err)
		}
		defer sh.Close()
		shells[i] = sh
	}
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i, sh := range shells {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok := strings.Repeat(string(rune('a'+i)), 3000)
			go sh.Write([]byte(tok))
			var got []byte
			buf := make([]byte, 4096)
			for len(got) < len(tok) {
				k, err := sh.Read(buf)
				got = append(got, buf[:k]...)
				if err != nil {
					errs <- err
					return
				}
			}
			if string(got) != tok {
				errs <- errors.New("terminal " + string(rune('a'+i)) + " got the output of another")
				return
			}
			errs <- nil
		}()
	}
	// An API call goes through while the terminals are open.
	if _, err := c.Info(bg()); err != nil {
		t.Fatalf("Info with %d terminals open: %v", n, err)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	// One more is refused, by name, on the host...
	if _, err := c.OpenShell(bg(), ShellSpec{User: "u"}); err == nil || !strings.Contains(err.Error(), "too many terminals") {
		t.Fatalf("terminal %d: %v", n+1, err)
	}
	// ...and a closed one gives its place back.
	shells[0].Close()
	sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if err != nil {
		t.Fatalf("after a close: %v", err)
	}
	sh.Close()
	for _, s := range shells[1:] {
		s.Close()
	}
	waitFor(t, func() bool {
		for _, ft := range *terms {
			select {
			case <-ft.closed:
			default:
				return false
			}
		}
		return true
	})
	if k := g.execs.Load(); k != 1 {
		t.Fatalf("%d execs for %d terminals", k, n)
	}
}

// The guest refuses past its own limit too (a host that doesn't count).
func TestTheGuestLimitsTerminalsItself(t *testing.T) {
	g, _ := shellGuest(t)
	c := muxClient(t, g, "")
	var open []ShellConn
	defer func() {
		for _, s := range open {
			s.Close()
		}
	}()
	for i := 0; i < api.MaxTerminals; i++ {
		sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, sh)
	}
	sess := c.liveSession()
	sess.shells.Store(0) // as if the host had lost count: the guest still has its own
	_, err := c.OpenShell(bg(), ShellSpec{User: "u"})
	if err == nil || !strings.Contains(err.Error(), "too many terminals") {
		t.Fatalf("the guest accepted a terminal past its limit: %v", err)
	}
}

// A terminal that ended frees its stream by itself: a caller that reads to the
// end and never calls Close does not keep a place.
func TestAnEndedTerminalFreesItsPlaceWithoutClose(t *testing.T) {
	g, _ := shellGuest(t)
	c := muxClient(t, g, "")
	for i := 0; i < 2*api.MaxTerminals; i++ {
		sh, err := c.OpenShell(bg(), ShellSpec{User: "u"})
		if err != nil {
			t.Fatalf("terminal %d: %v", i, err)
		}
		sh.Write([]byte("exit\r"))
		for {
			if _, err := sh.Read(make([]byte, 100)); err != nil {
				break
			}
		}
	}
}

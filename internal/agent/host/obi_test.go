package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/obi"
)

// obiPeer is a fake agent: a session whose "obi" streams are handled by a test's function.
type obiPeer struct {
	features []string
	handle   func(st *mux.Stream)
}

func (p *obiPeer) Exec(ctx context.Context, _ string, cmd Command, io_ IO) (int, error) {
	if len(cmd.Argv) == 0 || cmd.Argv[len(cmd.Argv)-1] != "mux" {
		return 127, nil
	}
	sess, err := mux.Server(io_.Stdin, nopCloser{io_.Stdout}, nopCloser{io_.Stdout}, mux.Config{Agent: "fake", Features: p.features})
	if err != nil {
		return 1, err
	}
	go func() { <-ctx.Done(); sess.Close() }()
	for {
		st, target, err := sess.Accept(ctx)
		if err != nil {
			return 0, nil
		}
		if target == api.MuxTargetOBI && p.handle != nil {
			go p.handle(st)
		} else {
			st.Close()
		}
	}
}

func (p *obiPeer) WriteFile(context.Context, string, string, io.Reader, FileMeta) error { return nil }
func (p *obiPeer) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

func newOBIPeer(t *testing.T, handle func(st *mux.Stream)) (*Client, *obiPeer) {
	t.Helper()
	p := &obiPeer{features: []string{api.CapMux, api.CapOBI}, handle: handle}
	return muxClient(t, p, api.OSLinux), p
}

func obiBytes(n int) ([]byte, string) {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	s := sha256.Sum256(b)
	return b, hex.EncodeToString(s[:])
}

func obiOpenFor(b []byte, sum string) api.OBIOpen {
	return api.OBIOpen{Version: "1.0.1", SHA256: sum, Size: int64(len(b)), Arch: "amd64"}
}

func readOBIOpen(t *testing.T, st *mux.Stream) api.OBIOpen {
	t.Helper()
	var o api.OBIOpen
	if err := api.ReadOBILine(st, &o); err != nil {
		t.Errorf("the peer reading the request: %v", err)
	}
	return o
}

func program(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func TestOpenOBISendsExactlyTheProgramAndReadsTheStates(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 123)
	var got atomicBytes
	var gotOpen api.OBIOpen
	closed := make(chan struct{})
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		gotOpen = readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBINeed})
		buf := make([]byte, gotOpen.Size)
		if _, err := io.ReadFull(st, buf); err != nil {
			t.Errorf("the peer reading the program: %v", err)
			return
		}
		got.set(buf)
		api.WriteOBILine(st, api.OBIReply{State: api.OBIReady})
		api.WriteOBILine(st, api.OBIState{State: api.OBIStarting})
		api.WriteOBILine(st, api.OBIState{State: api.OBIRunning})
		api.WriteOBILine(st, api.OBIState{State: api.OBIFailing, Reason: "boom\x1b[31m red\nline", Restarts: 2})
		// nothing more must arrive from the host until it closes the stream
		st.SetReadDeadline(time.Now().Add(20 * time.Second))
		n, _ := io.Copy(io.Discard, st)
		if n != 0 {
			t.Errorf("the host sent %d bytes more than the program", n)
		}
		close(closed)
	})
	open := obiOpenFor(prog, sum)
	open.V = 99 // the client says the version of the protocol, not the caller
	s, err := c.OpenOBI(bg(), open, program(prog))
	if err != nil {
		t.Fatal(err)
	}
	if gotOpen.V != api.OBIProto || gotOpen.SHA256 != sum || gotOpen.Size != int64(len(prog)) || gotOpen.Arch != "amd64" || gotOpen.Version != "1.0.1" {
		t.Errorf("the request was %+v", gotOpen)
	}
	if !bytes.Equal(got.get(), prog) {
		t.Error("the program that arrived is not the one sent")
	}
	for i, want := range []api.OBIState{{State: "starting"}, {State: "running"}, {State: "failing", Reason: "boom?[31m red?line", Restarts: 2}} {
		st, err := s.Next()
		if err != nil || st != want {
			t.Fatalf("state %d: %+v %v, want %+v", i, st, err, want)
		}
	}
	if n := len(c.obi); n != 1 {
		t.Errorf("%d streams are held", n)
	}
	if err := s.Close(); err != nil {
		t.Log(err)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the peer did not see the stream end")
	}
	if n := len(c.obi); n != 0 {
		t.Errorf("%d streams are still held", n)
	}
}

type atomicBytes struct {
	mu sync.Mutex
	b  []byte
}

func (a *atomicBytes) set(b []byte) { a.mu.Lock(); a.b = b; a.mu.Unlock() }
func (a *atomicBytes) get() []byte  { a.mu.Lock(); defer a.mu.Unlock(); return a.b }

func TestOpenOBIAsksForNoBytesWhenTheAgentHasTheProgram(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBIReady})
		io.Copy(io.Discard, st)
	})
	called := false
	s, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), func() (io.ReadCloser, error) { called = true; return nil, errors.New("no") })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if called {
		t.Error("the program was opened though the agent had it")
	}
}

func TestOpenOBIUnsupportedMachineSaysWhyWithAHarmlessReason(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	long := "the kernel is 5.4; " + strings.Repeat("\x1b[31mé", 160) // 3 KiB with control characters, under the line limit
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBIUnsupported, Reason: long})
		st.CloseWrite()
		io.Copy(io.Discard, st)
		st.Close()
	})
	_, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog))
	var ue *OBIUnsupportedError
	if !errors.As(err, &ue) {
		t.Fatalf("%v", err)
	}
	if len(ue.Reason) > maxOBIReason || strings.ContainsRune(ue.Reason, 0x1b) || !strings.HasPrefix(ue.Reason, "the kernel is 5.4; ?[31mé") {
		t.Errorf("the reason %d bytes: %q", len(ue.Reason), ue.Reason)
	}
	if !strings.Contains(err.Error(), "can't run in this machine") {
		t.Error(err)
	}
	if n := len(c.obi); n != 0 {
		t.Errorf("%d streams held after a refusal", n)
	}
}

func TestOpenOBIRefusesALineOf100KB(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		readOBIOpen(t, st)
		b := `{"state":"unsupported","reason":"` + strings.Repeat("x", 100<<10) + `"}` + "\n"
		st.Write([]byte(b))
		io.Copy(io.Discard, st)
	})
	_, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog))
	if !errors.Is(err, ErrInvalidReply) {
		t.Fatalf("%v", err)
	}
	var ue *OBIUnsupportedError
	if errors.As(err, &ue) {
		t.Error("a reason of 100 KB was taken")
	}
}

func TestOBIReasonCutsWhatTheGuestSays(t *testing.T) {
	got := OBIReason(strings.Repeat("é", 100_000))
	if len(got) > maxOBIReason || len(got) < maxOBIReason-1 || strings.ContainsRune(got, 0xFFFD) {
		t.Errorf("%d bytes", len(got))
	}
	if got := OBIReason("a\x00b\x1b[0m\u202ec\xff"); got != "a?b?[0m?c�" {
		t.Errorf("%q", got)
	}
}

func TestOpenOBIFailingIsAnErrorWithTheAgentsReason(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBINeed})
		io.ReadFull(st, make([]byte, len(prog)))
		api.WriteOBILine(st, api.OBIReply{State: api.OBIFailing, Reason: "the program does not match the checksum the daemon stated"})
		st.CloseWrite()
		io.Copy(io.Discard, st)
	})
	_, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog))
	var fe *OBIFailedError
	if !errors.As(err, &fe) || fe.Reason != "the program does not match the checksum the daemon stated" {
		t.Fatalf("%v", err)
	}
}

func TestOpenOBIRefusesAProgramOfAnotherSize(t *testing.T) {
	for name, c := range map[string]struct {
		have int
		want string
	}{"shorter": {1<<20 + 5 - 1, "shorter"}, "longer": {1<<20 + 5 + 1, "longer"}} {
		t.Run(name, func(t *testing.T) {
			stated, sum := obiBytes(1<<20 + 5)
			actual, _ := obiBytes(c.have)
			var seen atomicBytes
			ended := make(chan struct{})
			cl, _ := newOBIPeer(t, func(st *mux.Stream) {
				defer close(ended)
				defer st.Close()
				readOBIOpen(t, st)
				api.WriteOBILine(st, api.OBIReply{State: api.OBINeed})
				b, _ := io.ReadAll(st) // until the host gives up
				seen.set(b)
			})
			_, err := cl.OpenOBI(bg(), obiOpenFor(stated, sum), program(actual))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				t.Fatal("the stream was not closed")
			}
			if len(seen.get()) > len(stated) {
				t.Errorf("the host sent %d bytes, more than the %d stated", len(seen.get()), len(stated))
			}
			if n := len(cl.obi); n != 0 {
				t.Errorf("%d streams held", n)
			}
		})
	}
}

func TestOpenOBIRefusesAnAgentThatLiesOrAsksTwice(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	for name, reply := range map[string][]api.OBIReply{
		"a state of nobody": {{State: "bogus"}},
		"need twice":        {{State: api.OBINeed}, {State: api.OBINeed}},
		"a state of OBI":    {{State: api.OBIRunning}},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newOBIPeer(t, func(st *mux.Stream) {
				defer st.Close()
				readOBIOpen(t, st)
				for i, r := range reply {
					api.WriteOBILine(st, r)
					if r.State == api.OBINeed && i == 0 {
						io.ReadFull(st, make([]byte, len(prog)))
					}
				}
				io.Copy(io.Discard, st)
			})
			if _, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog)); !errors.Is(err, ErrInvalidReply) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestOBINextRefusesWhatIsNotAState(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	lines := []any{api.OBIState{State: api.OBIStarting, Restarts: -4}, api.OBIState{State: "bogus"}}
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBIReady})
		for _, l := range lines {
			api.WriteOBILine(st, l)
		}
		st.Write([]byte("not json\n"))
		st.CloseWrite()
		io.Copy(io.Discard, st)
	})
	s, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if st, err := s.Next(); err != nil || st.State != api.OBIStarting || st.Restarts != 0 {
		t.Errorf("%+v %v", st, err)
	}
	if _, err := s.Next(); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("a state of nobody: %v", err)
	}
	if _, err := s.Next(); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("not json: %v", err)
	}
	if _, err := s.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("the end: %v", err)
	}
}

func TestOpenOBIWithoutTheCapabilityOrTheSession(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	p := &obiPeer{features: []string{api.CapMux, api.CapOTLP}}
	c := muxClient(t, p, api.OSLinux)
	if _, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog)); !errors.Is(err, ErrOBIUnsupported) || !strings.Contains(err.Error(), "older than this") {
		t.Errorf("an agent without the capability: %v", err)
	}
	off := NewClient(p, "i", Options{Mux: MuxOff})
	t.Cleanup(off.Close)
	if _, err := off.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog)); !errors.Is(err, ErrOBIUnsupported) || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("a session that is off: %v", err)
	}
}

func TestOpenOBIIsCancelledDuringTheTransfer(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	ended := make(chan struct{})
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer close(ended)
		defer st.Close()
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBINeed})
		io.Copy(io.Discard, st)
	})
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	pr, pw := io.Pipe()
	go func() { pw.Write(prog[:1000]); close(started) }() // then the reader stalls
	errc := make(chan error, 1)
	go func() {
		_, err := c.OpenOBI(ctx, obiOpenFor(prog, sum), func() (io.ReadCloser, error) { return pr, nil })
		errc <- err
	}()
	<-started
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("OpenOBI did not return after the context ended")
	}
	pw.Close()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream was left open")
	}
}

func TestRetiringTheSessionClosesTheOBIStreams(t *testing.T) {
	prog, sum := obiBytes(1<<20 + 5)
	c, _ := newOBIPeer(t, func(st *mux.Stream) {
		defer st.Close()
		readOBIOpen(t, st)
		api.WriteOBILine(st, api.OBIReply{State: api.OBIReady})
		io.Copy(io.Discard, st)
	})
	s, err := c.OpenOBI(bg(), obiOpenFor(prog, sum), program(prog))
	if err != nil {
		t.Fatal(err)
	}
	c.RetireSession(mux.ByeHalting, "test")
	if n := len(c.obi); n != 0 {
		t.Errorf("%d streams held after the session was retired", n)
	}
	if _, err := s.Next(); err == nil {
		t.Error("Next on a closed stream")
	}
}

// ---- the real handler of the guest, over the in-memory session ----

func fakeOBIScript(t *testing.T, rec string) ([]byte, string) {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	b := []byte("#!/bin/sh\necho $$ >> " + rec + "/pids\nexec " + sleep + " 300\n")
	pad := []byte("#" + strings.Repeat("x", 78) + "\n")
	for len(b) < obi.MinSize+4096 {
		b = append(b, pad...)
	}
	s := sha256.Sum256(b)
	return b, hex.EncodeToString(s[:])
}

func procGone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && i+2 < len(s) && s[i+2] == 'Z'
}

func TestOBIAgainstTheRealGuestHandler(t *testing.T) {
	root := t.TempDir()
	rec := filepath.Join(root, "rec")
	if err := os.MkdirAll(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	probe := obi.Probe{OS: "linux", Release: "6.1.0", Machine: "x86_64", HasBTF: true, Root: true}
	g := newRealGuest(t)
	g.obi = guest.OBIOptions{Dir: filepath.Join(root, "obi"), Probe: func() obi.Probe { return probe }}
	c := NewClient(g, "i", Options{Mux: MuxAuto, MuxLossDelay: 30 * time.Millisecond})
	t.Cleanup(c.Close)
	c.guestOS = func(context.Context) (api.GuestOS, error) { return api.OSLinux, nil }
	prog, sum := fakeOBIScript(t, rec)
	open := api.OBIOpen{Version: "1.0.1", SHA256: sum, Size: int64(len(prog)), Arch: "amd64"}

	calls := 0
	provider := func() (io.ReadCloser, error) { calls++; return io.NopCloser(bytes.NewReader(prog)), nil }
	s, err := c.OpenOBI(bg(), open, provider)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("the program was opened %d times", calls)
	}
	st, err := s.Next()
	if err != nil || st.State != api.OBIStarting {
		t.Fatalf("%+v %v", st, err)
	}
	if st, err = s.Next(); err != nil || st.State != api.OBIRunning { // after 3 seconds alive
		t.Fatalf("%+v %v", st, err)
	}
	var pid int
	waitFor(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(rec, "pids"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 0
	})
	if procGone(pid) {
		t.Fatal("OBI does not run")
	}
	// one at a time
	if _, err := c.OpenOBI(bg(), open, provider); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second stream: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Log(err)
	}
	waitFor(t, func() bool { return procGone(pid) })

	// the agent keeps the program: the next stream gives no bytes
	s, err = openOBIWhenFree(c, open, provider)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("the program was sent again: %d", calls)
	}
	s.Close()

	// a machine that can't says why, in the agent's words
	probe.Release = "5.4.0"
	_, err = openOBIWhenFree(c, open, provider)
	var ue *OBIUnsupportedError
	if !errors.As(err, &ue) || !strings.Contains(ue.Reason, "5.4") {
		t.Errorf("%v", err)
	}
}

// openOBIWhenFree opens OBI, waiting for the agent to have ended the stream before (it ends when it has stopped the program).
func openOBIWhenFree(c *Client, open api.OBIOpen, p func() (io.ReadCloser, error)) (OBIStream, error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		s, err := c.OpenOBI(bg(), open, p)
		if err == nil || !strings.Contains(err.Error(), "already running") || time.Now().After(deadline) {
			return s, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

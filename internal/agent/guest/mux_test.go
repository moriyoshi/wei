package guest

import (
	"context"
	"io"
	"log"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func startTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "run", "agent.sock")
	s, err := NewServer(Options{StateDir: filepath.Join(dir, "state"), SocketPath: sock, Log: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; i < 200; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			return s, sock
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("agent did not listen")
	return nil, ""
}

// The session program tells the agent a session is connected, relays a stream
// to the agent's API, and passes on a goodbye.
func TestRunMuxAttachesRelaysAndSaysGoodbye(t *testing.T) {
	s, sock := startTestServer(t)
	guestIn, hostIn := io.Pipe()   // host writes hostIn, the guest reads guestIn
	guestOut, hostOut := io.Pipe() // the guest writes hostOut, the host reads guestOut
	res := make(chan int, 1)
	go func() {
		res <- RunMux(context.Background(), guestIn, nopWriteCloser{hostOut}, MuxOptions{
			Version: "t", Dial: func() (net.Conn, error) { return net.Dial("unix", sock) },
		})
		hostOut.Close()
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Peer.Guest == "" || !api.HasCapability(sess.Peer.Features, api.CapMux) {
		t.Fatalf("hello: %+v", sess.Peer)
	}
	waitUntil(t, func() bool { return s.mux.snapshot().Attached == 1 }, "the agent to see the session")

	st, err := sess.Open(context.Background(), "api")
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte("GET /v1/info HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n"))
	st.CloseWrite()
	b, err := io.ReadAll(st)
	if err != nil || len(b) < 20 || string(b[:12]) != "HTTP/1.1 200" {
		t.Fatalf("%q %v", b, err)
	}
	// an unknown target is refused
	bad, _ := sess.Open(context.Background(), "nonsense")
	if _, err := io.ReadAll(bad); err == nil {
		t.Fatal("an unknown target was served")
	}

	sess.Goodbye(mux.ByeHalting, "test")
	select {
	case code := <-res:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the program did not end")
	}
	waitUntil(t, func() bool {
		sn := s.mux.snapshot()
		return sn.Attached == 0 && sn.StopBye != nil && sn.StopBye.Reason == mux.ByeHalting
	}, "the agent to learn of the goodbye")
}

// When the host's end just vanishes, the program ends and the agent sees no goodbye.
func TestRunMuxEndsWhenTheHostVanishes(t *testing.T) {
	s, sock := startTestServer(t)
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	res := make(chan int, 1)
	go func() {
		res <- RunMux(context.Background(), guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t", Dial: func() (net.Conn, error) { return net.Dial("unix", sock) }})
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return s.mux.snapshot().Attached == 1 }, "attach")
	sess.Close()
	select {
	case <-res:
	case <-time.After(5 * time.Second):
		t.Fatal("the program did not end")
	}
	waitUntil(t, func() bool { return s.mux.snapshot().Attached == 0 }, "detach")
	if s.mux.snapshot().StopBye != nil {
		t.Fatal("a vanished host is not a goodbye")
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func closerOf(c io.Closer) io.Closer { return c }

func waitUntil(t *testing.T, f func() bool, what string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

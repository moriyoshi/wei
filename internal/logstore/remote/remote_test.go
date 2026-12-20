package remote

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

func sock(t *testing.T) string {
	d, err := os.MkdirTemp("", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return filepath.Join(d, "s")
}

func serve(t *testing.T, st logstore.Store, path string) *Server {
	s := &Server{Store: st, Info: "test", Logf: t.Logf, AllowUID: []uint32{uint32(os.Getuid())}}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	return s
}

// The suite of the interface, over the socket, with the memory store behind it.
func TestSuiteOverSocket(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store {
		p := sock(t)
		serve(t, memstore.New(o), p)
		c := NewClient(p)
		t.Cleanup(func() { c.Close() })
		return c
	})
}

func TestHelloAndStatus(t *testing.T) {
	p := sock(t)
	c := NewClient(p)
	defer c.Close()
	if _, err := c.Usage(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("before the server is there: %v", err)
	}
	if c.Status().Up {
		t.Fatal("up without a server")
	}
	// a call during the wait does not dial again
	t0 := time.Now()
	if _, err := c.Usage(context.Background()); !errors.Is(err, ErrUnavailable) || time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("during the backoff: %v after %v", err, time.Since(t0))
	}
	serve(t, memstore.New(logstore.Options{}), p)
	c.mu.Lock()
	c.retryAt = time.Time{}
	c.mu.Unlock()
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := c.Status()
	if !st.Up || st.Server.Proto != ProtocolVersion || st.Server.Store != "test" {
		t.Fatalf("%+v", st)
	}
}

func TestReconnectsAfterRestart(t *testing.T) {
	p := sock(t)
	mem := memstore.New(logstore.Options{})
	s := serve(t, mem, p)
	c := NewClient(p)
	defer c.Close()
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// the connection broke: the next call may find it out, then calls fail at once
	var err error
	for i := 0; i < 3; i++ {
		_, err = c.Usage(context.Background())
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("with the server gone: %v", err)
	}
	if c.Status().Up || c.Status().Err == "" {
		t.Fatalf("%+v", c.Status())
	}
	_ = os.Remove(p)
	serve(t, mem, p)
	c.mu.Lock()
	c.retryAt = time.Time{}
	c.mu.Unlock()
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatalf("after the restart: %v", err)
	}
}

func TestOtherProtocolIsRefused(t *testing.T) {
	p := sock(t)
	serve(t, memstore.New(logstore.Options{}), p)
	conn, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := writeFrame(conn, Request{ID: 1, Op: OpHello, Params: []byte(`{"proto":99}`)}); err != nil {
		t.Fatal(err)
	}
	var r Response
	if err := readFrame(conn, &r); err != nil || r.Err == nil || r.Err.Code != CodeBadReq {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestFrameTooLargeClosesTheConnection(t *testing.T) {
	p := sock(t)
	serve(t, memstore.New(logstore.Options{}), p)
	c := NewClient(p)
	defer c.Close()
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	// a request of more than MaxFrame is not sent
	big := make([]api.LogRecord, 1)
	big[0].Message = strings.Repeat("x", MaxFrame)
	_, _, err := c.Append(context.Background(), logstore.Key{Env: "e", Machine: "m"}, big, nil)
	var we *WireError
	if !errors.As(err, &we) || we.Code != CodeTooLarge {
		t.Fatalf("%v", err)
	}
	// and the connection is still good
	if _, err := c.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	// a raw frame header of more than MaxFrame is refused by the server
	conn, _ := net.Dial("unix", p)
	defer conn.Close()
	_ = writeFrame(conn, Request{ID: 1, Op: OpHello, Params: []byte(`{"proto":1}`)})
	var r Response
	_ = readFrame(conn, &r)
	_, _ = conn.Write([]byte{0x7f, 0xff, 0xff, 0xff})
	_ = readFrame(conn, &r)
	if r.Err == nil || r.Err.Code != CodeTooLarge {
		t.Fatalf("%+v", r)
	}
}

// slow is a store whose Query waits until its context ends.
type slow struct {
	logstore.Store
	started   chan struct{}
	cancelled chan struct{}
}

func (s *slow) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	close(s.started)
	<-ctx.Done()
	close(s.cancelled)
	return logstore.Page{}, ctx.Err()
}

func TestCancelStopsTheWork(t *testing.T) {
	p := sock(t)
	st := &slow{Store: memstore.New(logstore.Options{}), started: make(chan struct{}), cancelled: make(chan struct{})}
	serve(t, st, p)
	c := NewClient(p)
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.Query(ctx, logstore.Key{Env: "e", Machine: "m"}, logstore.Query{}); done <- err }()
	<-st.started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	select {
	case <-st.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the server went on with a cancelled request")
	}
}

func TestInFlightIsBounded(t *testing.T) {
	p := sock(t)
	st := &slow{Store: memstore.New(logstore.Options{}), started: make(chan struct{}), cancelled: make(chan struct{})}
	serve(t, &blocking{Store: st.Store, release: make(chan struct{})}, p)
	c := NewClient(p)
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, MaxInFlight+5)
	for i := 0; i < MaxInFlight+5; i++ {
		go func() { _, err := c.Query(ctx, logstore.Key{Env: "e", Machine: "m"}, logstore.Query{}); errs <- err }()
	}
	// the surplus ones come back at once with "busy"
	busy := 0
	timeout := time.After(3 * time.Second)
	for busy < 5 {
		select {
		case err := <-errs:
			var we *WireError
			if errors.As(err, &we) && we.Code == CodeBusy {
				busy++
			}
		case <-timeout:
			t.Fatalf("%d busy answers", busy)
		}
	}
}

type blocking struct {
	logstore.Store
	release chan struct{}
}

func (b *blocking) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	select {
	case <-ctx.Done():
	case <-b.release:
	}
	return logstore.Page{}, ctx.Err()
}

// A peer whose user is not in the list is refused, root included: the check is of the peer's credentials.
func TestOtherUserIsRefused(t *testing.T) {
	p := sock(t)
	s := &Server{Store: memstore.New(logstore.Options{}), Info: "test", Logf: t.Logf, AllowUID: []uint32{uint32(os.Getuid()) + 1}}
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	defer s.Close()
	c := NewClient(p)
	defer c.Close()
	if _, err := c.Usage(context.Background()); err == nil {
		t.Fatal("a user that is not allowed was served")
	}
	if c.Status().Up {
		t.Error("the client calls it up")
	}
	// the same server with the right user
	s2 := &Server{Store: memstore.New(logstore.Options{}), Info: "test", Logf: t.Logf}
	p2 := sock(t)
	ln2, _ := net.Listen("unix", p2)
	go s2.Serve(ln2)
	defer s2.Close()
	c2 := NewClient(p2)
	defer c2.Close()
	if _, err := c2.Usage(context.Background()); err == nil {
		t.Fatal("an empty list of users let somebody in")
	}
}

// The daemon opens the store by name ("remote", logs.store) and asks the client why it is down.
func TestRegisteredAndDescribes(t *testing.T) {
	p := sock(t)
	st, err := logstore.Open("remote", logstore.OpenOptions{Socket: p})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d, ok := st.(logstore.Describer)
	if !ok {
		t.Fatal("the client does not describe itself")
	}
	if r := d.Reason(); !strings.Contains(r, "no such file or directory") {
		t.Fatalf("nothing listens, the reason says: %q", r)
	}
	if _, err := st.Usage(context.Background()); !errors.Is(err, logstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	// the program comes up; a client that has not tried yet finds out by itself
	serve(t, memstore.New(logstore.Options{}), p)
	c := NewClient(p)
	defer c.Close()
	if r := c.Reason(); r != "" {
		t.Fatalf("the program is up, the reason says: %q", r)
	}
}

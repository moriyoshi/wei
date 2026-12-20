package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// fakeHost is a device whose public ports are real loopback listeners, and whose machine is an echo service.
type fakeHost struct {
	mu        sync.Mutex
	listeners map[int]net.Listener
	listens   int
	failWith  error // Listen fails with this
	dials     atomic.Int64
	dialErr   error
	dialed    []int
}

func newFakeHost() *fakeHost { return &fakeHost{listeners: map[int]net.Listener{}} }

func (h *fakeHost) Listen(public int) (net.Listener, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listens++
	if h.failWith != nil {
		return nil, h.failWith
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h.listeners[public] = ln
	return ln, nil
}

func (h *fakeHost) addr(t *testing.T, public int) string {
	t.Helper()
	for range 200 {
		h.mu.Lock()
		ln := h.listeners[public]
		h.mu.Unlock()
		if ln != nil {
			return ln.Addr().String()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nothing listens for public port %d", public)
	return ""
}

func (h *fakeHost) Dial(_ context.Context, public int) (net.Conn, error) {
	h.dials.Add(1)
	h.mu.Lock()
	h.dialed = append(h.dialed, public)
	err := h.dialErr
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return nil, e
	}
	go func() {
		defer ln.Close()
		c, err := ln.Accept()
		if err != nil {
			return
		}
		io.Copy(c, c)
		c.Close()
	}()
	return net.Dial("tcp", ln.Addr().String())
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func funnelRig(t *testing.T, lim funnelLimits) (*funnelSet, *fakeHost, *syncBuf) {
	t.Helper()
	logs := &syncBuf{}
	h := newFakeHost()
	f := newFunnelSet("web-shop", h, lim, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(f.closeAll)
	return f, h, logs
}

func eventuallyTrue(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 300 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("not within 3 s: %s", what)
}

func exchange(t *testing.T, addr, msg string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte(msg))
	c.(*net.TCPConn).CloseWrite()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Only what the daemon lists is served; a visitor's bytes go to the machine and back; a rule that is no longer listed is closed.
func TestFunnelServesOnlyWhatTheDaemonListsAndCarriesBytes(t *testing.T) {
	f, h, _ := funnelRig(t, funnelLimits{})
	ctx := context.Background()
	f.apply(ctx, nil)
	h.mu.Lock()
	if h.listens != 0 {
		t.Fatal("something listens that the daemon did not list")
	}
	h.mu.Unlock()
	f.apply(ctx, []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	addr := h.addr(t, 443)
	if got := exchange(t, addr, "GET / HTTP/1.1"); got != "GET / HTTP/1.1" {
		t.Fatalf("%q", got)
	}
	if st := f.status(); len(st) != 1 || st[0].PublicPort != 443 || st[0].State != narrow.FunnelStatusUp || st[0].Rev != 1 {
		t.Fatalf("%+v", st)
	}
	h.mu.Lock()
	if len(h.dialed) != 1 || h.dialed[0] != 443 {
		t.Fatalf("the machine was asked for %v: only the public port is named", h.dialed)
	}
	h.mu.Unlock()
	// Not listed any more: closed at once.
	f.apply(ctx, nil)
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Fatal("a rule that is not listed still answers")
	}
	if len(f.status()) != 0 {
		t.Fatalf("%+v", f.status())
	}
}

func TestFunnelRuleLimitsConcurrentConnections(t *testing.T) {
	f, h, _ := funnelRig(t, funnelLimits{MaxConns: 2})
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	addr := h.addr(t, 443)
	var open []net.Conn
	for range 2 {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte("x"))
		open = append(open, c)
	}
	eventuallyTrue(t, "two connections are carried", func() bool { return h.dials.Load() == 2 })
	over, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	over.Write([]byte("x"))
	over.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := over.Read(make([]byte, 1)); err == nil {
		t.Fatal("a third connection was carried")
	}
	over.Close()
	if h.dials.Load() != 2 {
		t.Fatalf("the machine was asked for a connection over the limit: %d", h.dials.Load())
	}
	// One goes: the next is carried.
	open[0].Close()
	open = open[1:]
	eventuallyTrue(t, "a place is free again", func() bool {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return false
		}
		defer c.Close()
		c.Write([]byte("hi"))
		c.(*net.TCPConn).CloseWrite()
		c.SetReadDeadline(time.Now().Add(time.Second))
		b, _ := io.ReadAll(c)
		return string(b) == "hi"
	})
	for _, c := range open {
		c.Close()
	}
}

// A connection that says nothing is dropped before the machine is asked.
func TestFunnelDropsAConnectionThatSendsNoFirstByte(t *testing.T) {
	f, h, _ := funnelRig(t, funnelLimits{FirstByte: 100 * time.Millisecond})
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	c, err := net.Dial("tcp", h.addr(t, 443))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	start := time.Now()
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("data from nowhere")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the silent connection was kept for %v", time.Since(start))
	}
	if h.dials.Load() != 0 {
		t.Fatal("the machine was asked for a connection that said nothing")
	}
}

func TestFunnelMachineThatCantBeReachedClosesTheVisitor(t *testing.T) {
	f, h, _ := funnelRig(t, funnelLimits{})
	h.dialErr = errors.New("connection refused: nothing listens on port 8080")
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	if got := exchange(t, h.addr(t, 443), "hello"); got != "" {
		t.Fatalf("%q", got)
	}
	if st := f.status(); st[0].State != narrow.FunnelStatusUp {
		t.Fatalf("a machine with nothing on its port is not an error of the rule: %+v", st)
	}
}

// A rule that can't be served says why, is tried a few times and then left alone until a person acts again (a new revision).
func TestFunnelRuleThatCantBeServedIsAnErrorNotAnEndlessRetry(t *testing.T) {
	f, h, logs := funnelRig(t, funnelLimits{Attempts: 3, Pause: 5 * time.Millisecond, MaxPause: 10 * time.Millisecond})
	h.failWith = errors.New(`Funnel not available; "funnel" node attribute not set. See https://tailscale.com/s/no-funnel.`)
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	eventuallyTrue(t, "the rule is an error", func() bool { st := f.status(); return len(st) == 1 && st[0].State == narrow.FunnelStatusError })
	st := f.status()[0]
	if !strings.Contains(st.Message, "funnel") || !strings.Contains(st.Message, "owner") {
		t.Fatalf("the message does not say what to do: %q", st.Message)
	}
	h.mu.Lock()
	n := h.listens
	h.mu.Unlock()
	if n != 3 {
		t.Fatalf("%d attempts, want 3", n)
	}
	time.Sleep(150 * time.Millisecond)
	h.mu.Lock()
	if h.listens != n {
		t.Fatal("the rule is tried in silence for ever")
	}
	h.failWith = nil
	h.mu.Unlock()
	// The same revision again changes nothing; a new one (a person opened it again) tries it.
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 1}})
	time.Sleep(50 * time.Millisecond)
	if st := f.status(); st[0].State != narrow.FunnelStatusError {
		t.Fatalf("%+v", st)
	}
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 443, Rev: 2}})
	eventuallyTrue(t, "the rule is up", func() bool {
		st := f.status()
		return len(st) == 1 && st[0].State == narrow.FunnelStatusUp && st[0].Rev == 2
	})
	if !strings.Contains(logs.String(), "can't be served") {
		t.Fatalf("the failure is not in the log:\n%s", logs.String())
	}
}

// The log has the opening and closing of a rule and the hourly counts, and never a visitor's address or what the visitor sent.
func TestFunnelLogsCountsAndNeverAVisitor(t *testing.T) {
	f, h, logs := funnelRig(t, funnelLimits{Report: 40 * time.Millisecond})
	f.apply(context.Background(), []narrow.FunnelInfo{{PublicPort: 8443, Rev: 1}})
	addr := h.addr(t, 8443)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	visitor := c.LocalAddr().String()
	vhost, vport, _ := net.SplitHostPort(visitor)
	c.Write([]byte("SECRET-VISITOR-CONTENT"))
	c.(*net.TCPConn).CloseWrite()
	io.ReadAll(c)
	c.Close()
	eventuallyTrue(t, "an hourly count is logged", func() bool {
		return strings.Contains(logs.String(), "funnel counts") && strings.Contains(logs.String(), "bytes_from_visitors=22")
	})
	f.apply(context.Background(), nil)
	log := logs.String()
	for _, want := range []string{"funnel rule open", "funnel rule closed", "public_port=8443"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	for _, bad := range []string{"SECRET-VISITOR-CONTENT", visitor, vhost + ":" + vport, "remote"} {
		if strings.Contains(log, bad) {
			t.Errorf("the log has %q:\n%s", bad, log)
		}
	}
}

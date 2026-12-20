package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// listen starts a TCP server on the loopback and returns its port.
func listenLoopback(t *testing.T, h func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go h(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func tcpClient(t *testing.T) (*Client, *realGuest) {
	t.Helper()
	g := newRealGuest(t)
	return muxClient(t, g, api.OSLinux), g
}

func TestDialLoopbackCarriesBytesAndHalfClose(t *testing.T) {
	port := listenLoopback(t, func(c net.Conn) { // counts what it gets until EOF, then answers
		defer c.Close()
		n, _ := io.Copy(io.Discard, c)
		fmt.Fprintf(c, "got %d", n)
	})
	c, _ := tcpClient(t)
	conn, err := c.DialLoopback(bg(), port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload := make([]byte, 3<<20)
	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(conn)
	if err != nil || string(b) != fmt.Sprintf("got %d", len(payload)) {
		t.Fatalf("answer %q, %v", b, err)
	}
}

func TestDialLoopbackRefusedPortIsNamed(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	c, _ := tcpClient(t)
	if _, err := c.DialLoopback(bg(), port); !errors.Is(err, ErrConnectionRefused) {
		t.Fatalf("err = %v", err)
	}
	// The session is fine afterwards.
	ok := listenLoopback(t, func(c net.Conn) { io.Copy(c, c); c.Close() })
	conn, err := c.DialLoopback(bg(), ok)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestDialLoopbackRefusesBadPorts(t *testing.T) {
	c, _ := tcpClient(t)
	for _, p := range []int{0, -1, 65536} {
		if _, err := c.DialLoopback(bg(), p); err == nil || errors.Is(err, ErrConnectionRefused) {
			t.Errorf("port %d: err = %v", p, err)
		}
	}
}

func TestDialLoopbackIsLimitedPerSession(t *testing.T) {
	port := listenLoopback(t, func(c net.Conn) { io.Copy(io.Discard, c); c.Close() })
	c, _ := tcpClient(t)
	var open []net.Conn
	defer func() {
		for _, o := range open {
			o.Close()
		}
	}()
	for i := 0; i < api.MaxTCPConns; i++ {
		conn, err := c.DialLoopback(bg(), port)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		open = append(open, conn)
	}
	if _, err := c.DialLoopback(bg(), port); !errors.Is(err, ErrTooManyConnections) {
		t.Fatalf("one more: %v", err)
	}
	open[0].Close() // a place is given back
	open = open[1:]
	conn, err := c.DialLoopback(bg(), port)
	if err != nil {
		t.Fatalf("after one closed: %v", err)
	}
	conn.Close()
}

func TestDialLoopbackEndsWhenTheSessionIsLost(t *testing.T) {
	port := listenLoopback(t, func(c net.Conn) { io.Copy(io.Discard, c); c.Close() })
	c, _ := tcpClient(t)
	conn, err := c.DialLoopback(bg(), port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	errc := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 1)); errc <- err }()
	time.Sleep(100 * time.Millisecond)
	c.DropSession() // what a machine that stops looks like
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("read returned without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a connection of a lost session kept waiting")
	}
}

func TestDialLoopbackCancelledWhileOpening(t *testing.T) {
	// A listener whose accept queue is never served still completes the TCP
	// handshake, so use a context that is already done.
	port := listenLoopback(t, func(c net.Conn) { c.Close() })
	c, _ := tcpClient(t)
	ctx, cancel := contextCancelled()
	cancel()
	if _, err := c.DialLoopback(ctx, port); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("err = %v", err)
	}
}

func contextCancelled() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

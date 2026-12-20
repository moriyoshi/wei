package machine

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func echoServer(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback:", err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	t.Cleanup(func() { l.Close() })
	return l
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestForwarderRelaysAndReconfigures(t *testing.T) {
	echo := echoServer(t)
	guest := echo.Addr().(*net.TCPAddr).Port
	var dials int
	dial := func(ctx context.Context, p int) (net.Conn, error) {
		dials++
		return (&net.Dialer{}).DialContext(ctx, "tcp", ListenAddr("127.0.0.1", guest))
	}
	f := NewForwarder(nil)
	defer f.Close()
	port := freePort(t)
	fw := Forward{ListenIP: "127.0.0.1", ListenPort: port, GuestPort: 80}
	if errs := f.Set("vm1", []Forward{fw}, dial); len(errs) != 0 {
		t.Fatal(errs)
	}
	c, err := net.Dial("tcp", ListenAddr("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	// Setting the same forward again keeps the open connection.
	f.Set("vm1", []Forward{fw}, dial)
	c.Write([]byte("pong"))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "pong" {
		t.Fatalf("connection dropped by an unchanged Set: %q %v", buf, err)
	}
	// Half-close: the far side still delivers what is left.
	c.(*net.TCPConn).CloseWrite()
	if _, err := io.ReadAll(c); err != nil {
		t.Fatalf("read after half-close: %v", err)
	}

	f.Remove("vm1")
	if _, err := net.DialTimeout("tcp", ListenAddr("127.0.0.1", port), 200*time.Millisecond); err == nil {
		t.Error("forward still listening after Remove")
	}
	if len(f.Owners()) != 0 {
		t.Errorf("owners left: %v", f.Owners())
	}
}

func TestForwarderReportsBusyPortAndKeepsOthers(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer busy.Close()
	f := NewForwarder(nil)
	defer f.Close()
	ok := freePort(t)
	errs := f.Set("vm", []Forward{
		{ListenIP: "127.0.0.1", ListenPort: busy.Addr().(*net.TCPAddr).Port, GuestPort: 1},
		{ListenIP: "127.0.0.1", ListenPort: ok, GuestPort: 2},
	}, func(context.Context, int) (net.Conn, error) { return nil, io.EOF })
	if len(errs) != 1 || len(f.Active("vm")) != 1 {
		t.Fatalf("errs=%v active=%v", errs, f.Active("vm"))
	}
}

func TestForwarderClosesWhenGuestUnreachable(t *testing.T) {
	f := NewForwarder(nil)
	defer f.Close()
	port := freePort(t)
	f.Set("vm", []Forward{{ListenIP: "127.0.0.1", ListenPort: port, GuestPort: 1}}, func(context.Context, int) (net.Conn, error) { return nil, io.ErrUnexpectedEOF })
	c, err := net.Dial("tcp", ListenAddr("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("connection stayed open: %d %v", n, err)
	}
}

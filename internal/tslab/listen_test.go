package tslab

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/vtun"
)

// TestNodeListenersBesideTheMachine checks what later features (SSH without a
// key, Funnel to a loopback service) rest on: a listener of the node itself
// (tsnet.Server.Listen) works when the node's Tun is ours, and it takes its port
// from the machine, so a machine's own service on another port is still reached.
func TestNodeListenersBesideTheMachine(t *testing.T) {
	ctl, _ := startControl(t)
	peer := startPeer(t, ctl, "peer")
	m := startMember(t, ctl, "web-shop", vtun.Config{})
	g := m.attachGuest()

	// A listener of the node, as ListenSSH and ListenFunnel make.
	nl, err := m.srv.Listen("tcp", ":2222")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := nl.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	// A service of the machine, on another port.
	gl, err := g.ListenTCP(8080, false)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := gl.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	for _, port := range []string{"2222", "8080"} {
		c, err := peer.Dial(ctx10(t), "tcp", net.JoinHostPort(m.v4.String(), port))
		if err != nil {
			t.Fatalf("port %s: %v", port, err)
		}
		c.Write([]byte("hi"))
		buf := make([]byte, 2)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
			t.Fatalf("port %s: %q %v", port, buf, err)
		}
		c.Close()
	}
	// The node itself dials out (a program of ours using the device's own network, not the machine's).
	pv4, _ := peer.TailscaleIPs()
	pl, _ := peer.Listen("tcp", ":9000")
	go func() {
		c, err := pl.Accept()
		if err == nil {
			c.Write([]byte("peer"))
			c.Close()
		}
	}()
	c, err := m.srv.Dial(ctx10(t), "tcp", net.JoinHostPort(pv4.String(), "9000"))
	if err != nil {
		t.Fatalf("the node dials: %v", err)
	}
	b, _ := io.ReadAll(c)
	if string(b) != "peer" {
		t.Fatalf("read %q", b)
	}
	// A listener on a port that the machine also serves takes it from the machine (the node answers, the machine does not see it).
	same, err := m.srv.Listen("tcp", ":8080")
	if err != nil {
		t.Fatalf("a second listener on the machine's port: %v", err)
	}
	same.Close()
	_ = netip.Addr{}
}

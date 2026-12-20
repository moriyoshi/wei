package tslab

import (
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"tailscale.com/tsnet"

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

// Funnel on the simulated tailnet. The bench's control server grants a device the `funnel` attribute and HTTPS, but allows Funnel on ports
// 443 and 8080 only, so what is proved is the part that is ours: ListenFunnel with the device's own Tun is accepted for port 443 (the
// listener is the device's, and the machine's own service on another port is still reached), and a public port that the tailnet does not
// allow (8443, 10000 here) is refused with the library's own words, which the program says to the person. That a visitor from the internet
// reaches the listener needs Tailscale's ingress nodes and a real tailnet: it can't be proved here.
func TestFunnelListenerOnTheDeviceAndTheTailnetsOwnRefusal(t *testing.T) {
	ctl, _ := startControl(t)
	peer := startPeer(t, ctl, "peer")
	m := startMember(t, ctl, "web-shop", vtun.Config{})
	g := m.attachGuest()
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
	ln, err := m.srv.ListenFunnel("tcp", ":443", tsnet.FunnelOnly())
	if err != nil {
		t.Fatalf("the device's own Funnel listener on 443: %v", err)
	}
	defer ln.Close()
	for _, port := range []string{":8443", ":10000"} {
		l, err := m.srv.ListenFunnel("tcp", port, tsnet.FunnelOnly())
		if err == nil {
			l.Close()
			t.Fatalf("%s: the simulated tailnet allowed a port it does not list", port)
		}
		if !strings.Contains(err.Error(), "not allowed for funnel") {
			t.Fatalf("%s: %v", port, err)
		}
	}
	// A port that Funnel does not serve at all is refused by the library before the tailnet is asked.
	if _, err := m.srv.ListenFunnel("tcp", ":9999", tsnet.FunnelOnly()); err == nil {
		t.Fatal("a port that Funnel does not serve")
	}
	c, err := peer.Dial(ctx10(t), "tcp", net.JoinHostPort(m.v4.String(), "8080"))
	if err != nil {
		t.Fatalf("the machine's own service after the Funnel listener: %v", err)
	}
	c.Write([]byte("hi"))
	buf := make([]byte, 2)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("%q %v", buf, err)
	}
	c.Close()
}

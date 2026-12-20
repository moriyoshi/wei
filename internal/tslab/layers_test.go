package tslab

import (
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/vtun"
)

// TestThroughputLayers says which layer limits the speed: two plain tsnet
// nodes (the engine alone: WireGuard, gVisor, one process), and the member
// (the same engine with the machine's own gVisor stack behind our framed
// stream). It is a measurement, not a check: it runs when TSLAB_BENCH is set,
// and logs MB/s.
func TestThroughputLayers(t *testing.T) {
	if os.Getenv("TSLAB_BENCH") == "" {
		t.Skip("set TSLAB_BENCH=1 to measure")
	}
	const size = 256 << 20
	ctl, _ := startControl(t)
	a := startPeer(t, ctl, "a")
	b := startPeer(t, ctl, "b")
	m := startMember(t, ctl, "m", vtun.Config{})
	g := m.attachGuest()
	av4, _ := a.TailscaleIPs()
	bv4, _ := b.TailscaleIPs()

	sink := func(c net.Conn) { io.Copy(io.Discard, c); c.Close() }
	source := func(c net.Conn) {
		buf := make([]byte, 64<<10)
		for n := 0; n < size; n += len(buf) {
			if _, err := c.Write(buf); err != nil {
				break
			}
		}
		c.Close()
	}
	// b runs a sink on 7100 and a source on 7101.
	for port, h := range map[string]func(net.Conn){":7100": sink, ":7101": source} {
		ln, err := b.Listen("tcp", port)
		if err != nil {
			t.Fatal(err)
		}
		h := h
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go h(c)
			}
		}()
	}
	// Warm up the path (direct connection).
	for i := 0; i < 20; i++ {
		if c, err := a.Dial(ctx10(t), "tcp", net.JoinHostPort(bv4.String(), "7100")); err == nil {
			c.Close()
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	measure := func(name string, dial func(port string) (net.Conn, error)) {
		// up: we send to the sink
		c, err := dial("7100")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t0 := time.Now()
		buf := make([]byte, 64<<10)
		for n := 0; n < size; n += len(buf) {
			if _, err := c.Write(buf); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		c.Close()
		up := float64(size) / time.Since(t0).Seconds() / 1e6
		// down: we read from the source
		c, err = dial("7101")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t0 = time.Now()
		n, _ := io.Copy(io.Discard, c)
		c.Close()
		down := float64(n) / time.Since(t0).Seconds() / 1e6
		t.Logf("%-34s up %6.1f MB/s   down %6.1f MB/s", name, up, down)
	}
	measure("tsnet node to tsnet node", func(p string) (net.Conn, error) {
		return a.Dial(ctx10(t), "tcp", net.JoinHostPort(bv4.String(), p))
	})
	measure("member (own gVisor stack) to node", func(p string) (net.Conn, error) {
		pn, _ := net.LookupPort("tcp", p)
		return g.DialTCP(ctx10(t), netip.AddrPortFrom(bv4, uint16(pn)))
	})
	_ = av4
}

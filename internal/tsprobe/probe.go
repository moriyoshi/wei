// Package tsprobe measures a network path with plain sockets: TCP in both
// directions, round trips, and UDP loss. It is a trial's tool: it is not part
// of the product. The same code runs in a machine (kernel sockets) and on a
// tailnet node (tsnet's), through the Dialer and Listener it is given.
package tsprobe

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"time"
)

// Dialer is net.Dialer's DialContext, which tsnet's Server.Dial matches too.
type Dialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// DialFunc adapts a function.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f DialFunc) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	return f(ctx, n, a)
}

// The TCP protocol: one header of 9 bytes (mode and a count), then the data.
//
//	'E' echo: the server copies back what it gets until the client half-closes
//	'S' sink: the client sends N bytes; the server reads to the end and answers the count it got (8 bytes)
//	'G' give: the server sends N bytes and closes
const (
	modeEcho = 'E'
	modeSink = 'S'
	modeGive = 'G'
)

// ServeTCP serves connections on ln until it fails.
func ServeTCP(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go serveConn(c)
	}
}

type closeWriter interface{ CloseWrite() error }

func serveConn(c net.Conn) {
	defer c.Close()
	var h [9]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return
	}
	n := int64(binary.BigEndian.Uint64(h[1:]))
	switch h[0] {
	case modeEcho:
		_, _ = io.Copy(c, c)
		if cw, ok := c.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	case modeSink:
		got, _ := io.Copy(io.Discard, c)
		var r [8]byte
		binary.BigEndian.PutUint64(r[:], uint64(got))
		_, _ = c.Write(r[:])
	case modeGive:
		buf := make([]byte, 64<<10)
		for n > 0 {
			k := int64(len(buf))
			if n < k {
				k = n
			}
			if _, err := c.Write(buf[:k]); err != nil {
				return
			}
			n -= k
		}
		if cw, ok := c.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}
}

func header(mode byte, n int64) []byte {
	var h [9]byte
	h[0] = mode
	binary.BigEndian.PutUint64(h[1:], uint64(n))
	return h[:]
}

// Result is one measurement.
type Result struct {
	Bytes   int64
	Seconds float64
	MBps    float64
}

func (r Result) String() string {
	return fmt.Sprintf("bytes=%d seconds=%.3f MB/s=%.1f", r.Bytes, r.Seconds, r.MBps)
}

func result(n int64, d time.Duration) Result {
	return Result{Bytes: n, Seconds: d.Seconds(), MBps: float64(n) / 1e6 / d.Seconds()}
}

// TCPUp sends n bytes to a server and waits for its count.
func TCPUp(ctx context.Context, d Dialer, addr string, n int64) (Result, error) {
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Result{}, err
	}
	defer c.Close()
	start := time.Now()
	if _, err := c.Write(header(modeSink, n)); err != nil {
		return Result{}, err
	}
	buf := make([]byte, 64<<10)
	for sent := int64(0); sent < n; {
		k := min(int64(len(buf)), n-sent)
		if _, err := c.Write(buf[:k]); err != nil {
			return Result{}, err
		}
		sent += k
	}
	if cw, ok := c.(closeWriter); ok {
		_ = cw.CloseWrite()
	}
	var r [8]byte
	if _, err := io.ReadFull(c, r[:]); err != nil {
		return Result{}, err
	}
	got := int64(binary.BigEndian.Uint64(r[:]))
	if got != n {
		return Result{}, fmt.Errorf("the server counted %d bytes, %d were sent", got, n)
	}
	return result(n, time.Since(start)), nil
}

// TCPDown receives n bytes from a server.
func TCPDown(ctx context.Context, d Dialer, addr string, n int64) (Result, error) {
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Result{}, err
	}
	defer c.Close()
	start := time.Now()
	if _, err := c.Write(header(modeGive, n)); err != nil {
		return Result{}, err
	}
	got, err := io.Copy(io.Discard, c)
	if err != nil {
		return Result{}, err
	}
	if got != n {
		return Result{}, fmt.Errorf("received %d bytes, %d were asked for", got, n)
	}
	return result(n, time.Since(start)), nil
}

// Latency is a set of round trips.
type Latency struct {
	N                          int
	Min, Median, P95, P99, Max time.Duration
}

func (l Latency) String() string {
	return fmt.Sprintf("n=%d min=%s median=%s p95=%s p99=%s max=%s", l.N, l.Min, l.Median, l.P95, l.P99, l.Max)
}

func latency(ds []time.Duration) Latency {
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	n := len(ds)
	if n == 0 {
		return Latency{}
	}
	return Latency{N: n, Min: ds[0], Median: ds[n/2], P95: ds[n*95/100], P99: ds[n*99/100], Max: ds[n-1]}
}

// TCPRTT makes n one-byte round trips through an echo server.
func TCPRTT(ctx context.Context, d Dialer, addr string, n int) (Latency, error) {
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Latency{}, err
	}
	defer c.Close()
	if _, err := c.Write(header(modeEcho, 0)); err != nil {
		return Latency{}, err
	}
	ds := make([]time.Duration, 0, n)
	b := []byte{1}
	for range n {
		t0 := time.Now()
		if _, err := c.Write(b); err != nil {
			return Latency{}, err
		}
		if _, err := io.ReadFull(c, b); err != nil {
			return Latency{}, err
		}
		ds = append(ds, time.Since(t0))
	}
	return latency(ds), nil
}

// ---- UDP ----

// The UDP protocol: datagrams start with a kind byte. 'P' (echo): the server
// sends it back as it is. 'D' data: 8 bytes of sequence, then padding; the
// server counts. 'R' report: the server answers 'r' with the count of 'D' it
// has seen, their bytes and the highest sequence, and starts counting again.

// ServeUDP serves datagrams on pc until it fails.
func ServeUDP(pc net.PacketConn) error {
	buf := make([]byte, 65536)
	var mu sync.Mutex
	var count, bytes uint64
	var high uint64
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		switch buf[0] {
		case 'P':
			_, _ = pc.WriteTo(buf[:n], from)
		case 'D':
			mu.Lock()
			count++
			bytes += uint64(n)
			if n >= 9 {
				if s := binary.BigEndian.Uint64(buf[1:9]); s > high {
					high = s
				}
			}
			mu.Unlock()
		case 'R':
			mu.Lock()
			var r [25]byte
			r[0] = 'r'
			binary.BigEndian.PutUint64(r[1:], count)
			binary.BigEndian.PutUint64(r[9:], bytes)
			binary.BigEndian.PutUint64(r[17:], high)
			count, bytes, high = 0, 0, 0
			mu.Unlock()
			_, _ = pc.WriteTo(r[:], from)
		}
	}
}

// UDPRTT makes n round trips of a datagram of the given size.
func UDPRTT(ctx context.Context, d Dialer, addr string, n, size int) (Latency, int, error) {
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return Latency{}, 0, err
	}
	defer c.Close()
	msg := make([]byte, size)
	msg[0] = 'P'
	in := make([]byte, 65536)
	var ds []time.Duration
	lost := 0
	for i := 0; i < n; i++ {
		t0 := time.Now()
		if _, err := c.Write(msg); err != nil {
			return Latency{}, lost, err
		}
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(in); err != nil {
			lost++
			continue
		}
		ds = append(ds, time.Since(t0))
	}
	return latency(ds), lost, nil
}

// UDPLossResult says what a UDP flood did.
type UDPLossResult struct {
	Sent, Received uint64
	Bytes          uint64
	Seconds        float64
	OfferedMbps    float64
	DeliveredMbps  float64
}

func (r UDPLossResult) Loss() float64 {
	if r.Sent == 0 {
		return 0
	}
	return 100 * float64(r.Sent-min(r.Sent, r.Received)) / float64(r.Sent)
}

func (r UDPLossResult) String() string {
	return fmt.Sprintf("sent=%d received=%d loss=%.2f%% offered=%.1fMbit/s delivered=%.1fMbit/s over %.1fs", r.Sent, r.Received, r.Loss(), r.OfferedMbps, r.DeliveredMbps, r.Seconds)
}

// UDPLoss sends datagrams of size bytes at mbit megabits a second for secs
// seconds and asks the server how many arrived.
func UDPLoss(ctx context.Context, d Dialer, addr string, size int, mbit float64, secs float64) (UDPLossResult, error) {
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return UDPLossResult{}, err
	}
	defer c.Close()
	if size < 9 {
		size = 9
	}
	// Reset the server's counters.
	if _, _, err := report(c); err != nil {
		return UDPLossResult{}, fmt.Errorf("the server does not answer: %w", err)
	}
	msg := make([]byte, size)
	msg[0] = 'D'
	interval := time.Duration(float64(size*8) / (mbit * 1e6) * float64(time.Second))
	start := time.Now()
	deadline := start.Add(time.Duration(secs * float64(time.Second)))
	var sent uint64
	next := start
	for time.Now().Before(deadline) {
		sent++
		binary.BigEndian.PutUint64(msg[1:], sent)
		_, _ = c.Write(msg) // an error is the interface's queue being full: a drop, as for any sender
		next = next.Add(interval)
		if wait := time.Until(next); wait > 0 {
			if wait > 200*time.Microsecond {
				time.Sleep(wait)
			}
		}
	}
	el := time.Since(start)
	time.Sleep(300 * time.Millisecond)
	cnt, byt, err := report(c)
	if err != nil {
		return UDPLossResult{}, err
	}
	return UDPLossResult{Sent: sent, Received: cnt, Bytes: byt, Seconds: el.Seconds(),
		OfferedMbps: float64(sent) * float64(size) * 8 / 1e6 / el.Seconds(), DeliveredMbps: float64(byt) * 8 / 1e6 / el.Seconds()}, nil
}

func report(c net.Conn) (count, bytes uint64, err error) {
	in := make([]byte, 64)
	for try := 0; try < 10; try++ {
		if _, err = c.Write([]byte{'R'}); err != nil {
			return 0, 0, err
		}
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		for {
			n, rerr := c.Read(in)
			if rerr != nil {
				err = rerr
				break
			}
			if n >= 25 && in[0] == 'r' {
				return binary.BigEndian.Uint64(in[1:]), binary.BigEndian.Uint64(in[9:]), nil
			}
		}
	}
	return 0, 0, err
}

package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// Funnel: the rules that the daemon lists for a machine (narrow.MachineInfo.Funnel) become listeners on the device's public ports, and each
// visitor's connection becomes a connection to the machine port that the person's rule names, which the daemon alone knows (the program asks
// for the public port; a visitor never chooses where it goes).
//
// What this file promises, each with a test (funnel_test.go):
//   - it serves nothing the daemon did not list, and stops a rule the moment the daemon stops listing it;
//   - one rule carries at most MaxConns connections at once; a connection that sends no byte within FirstByte is dropped before the machine is asked;
//   - it logs a rule's opening and closing and, once an hour, how many connections and bytes it carried; never a visitor's address or content;
//   - a rule that can't be served (the tailnet does not allow Funnel for the device, no certificate) is an error that is said, tried a few
//     times and then left alone until a person acts again (a new revision); it is not retried in silence for ever.

// funnelHost is what a rule needs of its device.
type funnelHost interface {
	// Listen announces on the device's public port (tsnet's ListenFunnel, for the internet only).
	Listen(public int) (net.Listener, error)
	// Dial opens the connection to the machine's port that the daemon's rule for the public port names.
	Dial(ctx context.Context, public int) (net.Conn, error)
}

// funnelLimits are what bounds a rule.
type funnelLimits struct {
	// MaxConns is how many connections one rule carries at once.
	MaxConns int
	// FirstByte is how long a connection may take to send its first byte (which includes the TLS handshake) before it is dropped.
	FirstByte time.Duration
	// Attempts is how many times a rule that can't be served is tried before it is an error that stays until a person acts.
	Attempts int
	// Pause is the wait after the first failed attempt; it doubles up to MaxPause.
	Pause, MaxPause time.Duration
	// Report is how often the counts are logged.
	Report time.Duration
}

func (l funnelLimits) withDefaults() funnelLimits {
	if l.MaxConns <= 0 {
		l.MaxConns = 64
	}
	if l.FirstByte <= 0 {
		l.FirstByte = 15 * time.Second
	}
	if l.Attempts <= 0 {
		l.Attempts = 5
	}
	if l.Pause <= 0 {
		l.Pause = 3 * time.Second
	}
	if l.MaxPause <= 0 {
		l.MaxPause = 30 * time.Second
	}
	if l.Report <= 0 {
		l.Report = time.Hour
	}
	return l
}

// funnelSet is the rules of one device.
type funnelSet struct {
	node string
	host funnelHost
	lim  funnelLimits
	log  *slog.Logger

	mu    sync.Mutex
	rules map[int]*funnelRun
	done  bool
	wg    sync.WaitGroup
}

func newFunnelSet(node string, host funnelHost, lim funnelLimits, log *slog.Logger) *funnelSet {
	return &funnelSet{node: node, host: host, lim: lim.withDefaults(), log: log, rules: map[int]*funnelRun{}}
}

// funnelRun is one rule being served.
type funnelRun struct {
	info   narrow.FunnelInfo
	cancel context.CancelFunc

	mu    sync.Mutex
	state string // "", narrow.FunnelStatusUp or narrow.FunnelStatusError
	msg   string
	ln    net.Listener

	active atomic.Int64
	// The counts of the hour, taken and reset by the report.
	accepted, refused, noByte, dialFailed, bytesIn, bytesOut atomic.Int64
}

// apply makes the rules that are served the rules that the daemon lists: new ones are opened, ones that are gone are closed, and one whose
// revision changed (a person acted) is closed and opened again, which is how a rule that gave up is tried again.
func (f *funnelSet) apply(ctx context.Context, want []narrow.FunnelInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done {
		return
	}
	keep := map[int]narrow.FunnelInfo{}
	for _, w := range want {
		keep[w.PublicPort] = w
	}
	for port, r := range f.rules {
		if w, ok := keep[port]; !ok || w.Rev != r.info.Rev {
			f.stopLocked(port, r)
		}
	}
	for _, w := range want {
		if _, ok := f.rules[w.PublicPort]; ok {
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		r := &funnelRun{info: w, cancel: cancel}
		f.rules[w.PublicPort] = r
		f.wg.Add(1)
		go func() { defer f.wg.Done(); f.run(rctx, r) }()
	}
}

// stopLocked ends a rule: no new connection, the open ones are closed with its context. f.mu is held.
func (f *funnelSet) stopLocked(port int, r *funnelRun) {
	delete(f.rules, port)
	r.cancel()
	r.mu.Lock()
	ln := r.ln
	r.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	f.report(port, r, "funnel rule closed")
}

// closeAll ends every rule and waits for them.
func (f *funnelSet) closeAll() {
	f.mu.Lock()
	f.done = true
	for port, r := range f.rules {
		f.stopLocked(port, r)
	}
	f.mu.Unlock()
	f.wg.Wait()
}

// status is how each rule that has an answer is doing; a rule that is still being tried says nothing (the daemon shows it as pending).
func (f *funnelSet) status() []narrow.FunnelStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []narrow.FunnelStatus
	for port, r := range f.rules {
		r.mu.Lock()
		if r.state != "" {
			out = append(out, narrow.FunnelStatus{PublicPort: port, Rev: r.info.Rev, State: r.state, Message: r.msg})
		}
		r.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b narrow.FunnelStatus) int { return a.PublicPort - b.PublicPort })
	return out
}

func (r *funnelRun) set(state, msg string) {
	r.mu.Lock()
	r.state, r.msg = state, msg
	r.mu.Unlock()
}

// report logs the counts of a rule and resets them. It never names a visitor.
func (f *funnelSet) report(port int, r *funnelRun, what string) {
	f.log.Info(what, "node", f.node, "public_port", port, "connections", r.accepted.Swap(0), "refused_at_the_limit", r.refused.Swap(0),
		"no_first_byte", r.noByte.Swap(0), "machine_unreachable", r.dialFailed.Swap(0), "bytes_from_visitors", r.bytesIn.Swap(0), "bytes_to_visitors", r.bytesOut.Swap(0))
}

// run serves one rule until its context ends.
func (f *funnelSet) run(ctx context.Context, r *funnelRun) {
	port := r.info.PublicPort
	tick := time.NewTicker(f.lim.Report)
	defer tick.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				f.report(port, r, "funnel counts of the last period")
			}
		}
	}()
	pause := f.lim.Pause
	failed := 0
	for ctx.Err() == nil {
		ln, err := f.host.Listen(port)
		if err != nil {
			failed++
			msg := funnelWhy(err)
			if failed >= f.lim.Attempts {
				r.set(narrow.FunnelStatusError, msg)
				f.log.Error("funnel rule can't be served; it stays closed until a person acts on it again", "node", f.node, "public_port", port, "attempts", failed, "reason", msg)
				<-ctx.Done()
				return
			}
			f.log.Warn("funnel rule can't be served yet", "node", f.node, "public_port", port, "attempt", failed, "reason", msg)
			sleepCtx(ctx, pause)
			pause = min(pause*2, f.lim.MaxPause)
			continue
		}
		r.mu.Lock()
		r.ln = ln
		r.mu.Unlock()
		if ctx.Err() != nil { // closed while it was being made
			_ = ln.Close()
			return
		}
		r.set(narrow.FunnelStatusUp, "")
		f.log.Info("funnel rule open: the machine's service is public on the internet", "node", f.node, "public_port", port)
		started := time.Now()
		f.accept(ctx, r, ln)
		_ = ln.Close()
		if ctx.Err() != nil {
			return
		}
		// The listener ended by itself. That is a failure to be counted, unless it had served for a while.
		r.set("", "")
		if time.Since(started) > time.Minute {
			failed, pause = 0, f.lim.Pause
		}
		failed++
		f.log.Warn("funnel listener ended; making it again", "node", f.node, "public_port", port)
		sleepCtx(ctx, pause)
	}
}

// funnelWhy words an error of the listener for a person: what tsnet says, with what to do when it is the tailnet's own setting.
func funnelWhy(err error) string {
	msg := tidyLine(err.Error())
	switch {
	case strings.Contains(msg, "node attribute not set"):
		msg += " The tailnet's access rules must give this device the funnel attribute (a node attribute `funnel`); only the tailnet's owner can."
	case strings.Contains(msg, "HTTPS must be enabled"):
		msg += " Turn on HTTPS certificates for the tailnet in its admin console; only the tailnet's owner can."
	}
	return msg
}

func tidyLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 240 {
		s = string(r[:240])
	}
	return strings.TrimSpace(s)
}

// accept takes visitors until the listener ends.
func (f *funnelSet) accept(ctx context.Context, r *funnelRun, ln net.Listener) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		wg.Add(1)
		go func() { defer wg.Done(); f.visit(ctx, r, c) }()
	}
}

// visit carries one visitor's connection.
func (f *funnelSet) visit(ctx context.Context, r *funnelRun, c net.Conn) {
	defer c.Close()
	if r.active.Add(1) > int64(f.lim.MaxConns) {
		r.active.Add(-1)
		r.refused.Add(1)
		return
	}
	defer r.active.Add(-1)
	r.accepted.Add(1)
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	// The machine is not asked until the visitor has said something (the TLS handshake is part of that), so a connection that only sits
	// there costs a socket and no more.
	_ = c.SetReadDeadline(time.Now().Add(f.lim.FirstByte))
	br := bufio.NewReader(c)
	if _, err := br.Peek(1); err != nil {
		r.noByte.Add(1)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	g, err := f.host.Dial(dctx, r.info.PublicPort)
	cancel()
	if err != nil {
		r.dialFailed.Add(1)
		return
	}
	narrow.Join(ctx, &countReader{r: br, n: &r.bytesIn}, &meterConn{Conn: c, n: &r.bytesOut}, g)
}

type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// meterConn counts what is written to a visitor, and passes a half-close on.
type meterConn struct {
	net.Conn
	n *atomic.Int64
}

func (m *meterConn) Write(p []byte) (int, error) {
	n, err := m.Conn.Write(p)
	m.n.Add(int64(n))
	return n, err
}

func (m *meterConn) CloseWrite() error {
	if cw, ok := m.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return m.Conn.Close()
}

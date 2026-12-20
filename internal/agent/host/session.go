package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// MuxMode says when the client carries its traffic over one long session
// (package mux) instead of one `incus exec` per connection.
type MuxMode int

const (
	// MuxAuto uses the session for Windows machines and exec per connection for the rest.
	MuxAuto MuxMode = iota
	// MuxOn uses the session on every system (tests; WEI_AGENT_MUX=on).
	MuxOn
	// MuxOff never uses it (WEI_AGENT_MUX=off).
	MuxOff
)

// ErrIncusAgentStalled is the named state of a Windows machine whose Incus
// agent doesn't answer: a known fault of its virtio socket driver.
var ErrIncusAgentStalled = errors.New("the machine's Incus agent stopped answering: a known fault of its virtio socket driver (virtio-win viosock, upstream issue 1684; see docs/windows.md)")

// errMuxUnsupported means the installed agent has no `mux` command (not
// installed yet, or older): the caller falls back to one exec per connection.
var errMuxUnsupported = errors.New("the agent in the machine has no session support")

// muxRetry is the wait before the n-th consecutive attempt to start a
// session after a failure. It matches the guest's watchdog, which restarts
// the Incus agent 90 s after the last session ended and then after 3 and 6
// more minutes (at 90, 270 and 630 s): attempts follow each restart by about
// 15 s (at 5, 35, 105, 285 and 645 s, then every 5 minutes).
func muxRetry(failures int) time.Duration {
	table := []time.Duration{0, 5 * time.Second, 30 * time.Second, 70 * time.Second, 180 * time.Second, 360 * time.Second}
	if failures < len(table) {
		return table[failures]
	}
	return 300 * time.Second
}

// muxSession is the host's end of a session in one machine.
type muxSession struct {
	s      *mux.Session
	cancel context.CancelFunc
	inW    *io.PipeWriter
	shells atomic.Int32 // terminals open on it
	tcps   atomic.Int32 // loopback connections open on it
}

func (m *muxSession) alive() bool {
	select {
	case <-m.s.Done():
		return false
	default:
		return true
	}
}

// muxState is the client's bookkeeping of the session.
type muxState struct {
	startMu  sync.Mutex // one start at a time
	sess     *muxSession
	failures int
	nextTry  time.Time
	lastErr  error
	// unsupported: the agent there has no `mux`; cleared when it is replaced.
	unsupported bool
	// capsSeen: the agent said what it can do (Info, `version --json`); hasMux
	// is whether that includes sessions. An agent seen without it is not asked
	// for one.
	capsSeen, hasMux bool
	hasShell         bool
	hasTCP           bool
	guest            string // the guest id of the last session (a change: the machine was replaced)
	boot             string
	starts           int // sessions started, for tests and diagnostics
}

// useMux says whether this client carries traffic over a session.
func (c *Client) useMux(ctx context.Context) bool {
	switch c.opts.Mux {
	case MuxOff:
		return false
	case MuxOn:
		return !c.muxUnsupported()
	}
	lay, err := c.Layout(ctx)
	return err == nil && lay.OS == api.OSWindows && !c.muxUnsupported()
}

// sessionUp says that the session to the machine is connected, whatever the mode: a machine whose session some other feature holds (the SSH
// watch, the logs) takes its calls over it instead of an exec for each, and nothing has to ask first whether the agent can have one.
func (c *Client) sessionUp() bool {
	return c.opts.Mux != MuxOff && c.liveSession() != nil
}

func (c *Client) muxUnsupported() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mx.unsupported || c.mx.capsSeen && !c.mx.hasMux
}

// noteCapabilities records what the agent says it can do.
func (c *Client) noteCapabilities(caps []string) {
	c.mu.Lock()
	c.mx.capsSeen, c.mx.hasMux = true, api.HasCapability(caps, api.CapMux)
	c.mx.hasShell = api.HasCapability(caps, api.CapShell)
	c.mx.hasTCP = api.HasCapability(caps, api.CapTCP)
	c.mu.Unlock()
}

func (c *Client) setMuxUnsupported(v bool) {
	c.mu.Lock()
	c.mx.unsupported = v
	if !v {
		c.mx.capsSeen = false // the agent may have been replaced: ask again
	}
	c.mu.Unlock()
}

// Session returns the live session, if there is one.
func (c *Client) liveSession() *muxSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mx.sess != nil && c.mx.sess.alive() {
		return c.mx.sess
	}
	return nil
}

// HasSession reports whether a session to the machine is connected now.
func (c *Client) HasSession() bool { return c.liveSession() != nil }

// SessionStarts returns how many sessions this client has started (each cost
// one exec).
func (c *Client) SessionStarts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mx.starts
}

// dialMux opens a stream to the agent's API through the session, starting the
// session if needed.
func (c *Client) dialMux(ctx context.Context, target string) (net.Conn, error) {
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if err != nil {
			return nil, err
		}
		st, err := sess.s.Open(ctx, target)
		if err == nil {
			return st, nil
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
		// The session ended between the check and the open: once more.
	}
}

// ensureSession returns a live session, starting one if none is.
func (c *Client) ensureSession(ctx context.Context) (*muxSession, error) {
	if s := c.liveSession(); s != nil {
		return s, nil
	}
	c.mx.startMu.Lock()
	defer c.mx.startMu.Unlock()
	if s := c.liveSession(); s != nil {
		return s, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	wait := time.Until(c.mx.nextTry)
	last := c.mx.lastErr
	c.mu.Unlock()
	if wait > 0 {
		// Too long to wait inside a call: say why, don't hold the caller.
		limit := 10 * time.Second
		if dl, ok := ctx.Deadline(); ok {
			limit = min(limit, time.Until(dl))
		}
		if wait > limit {
			if last == nil {
				last = errors.New("a session to the machine is not available yet")
			}
			return nil, fmt.Errorf("%w: %w (next try in %s)", ErrUnreachable, last, wait.Truncate(time.Second))
		}
		if !sleep(ctx, wait) {
			return nil, ctx.Err()
		}
	}
	// One attempt per call: a failure is returned, and the next call waits for
	// the retry time.
	sess, err := c.startSession(ctx)
	if err == nil {
		return sess, nil
	}
	if errors.Is(err, errMuxUnsupported) {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
}

// startSession runs `mux` in the machine with one exec and sets the session up.
func (c *Client) startSession(ctx context.Context) (*muxSession, error) {
	lay, err := c.Layout(ctx)
	if err != nil {
		return nil, err
	}
	inR, inW := io.Pipe()   // the session writes, the exec reads
	outR, outW := io.Pipe() // the exec writes, the session reads
	ectx, cancel := context.WithCancel(context.Background())
	stderr := &stderrCap{}
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := c.ex.Exec(ectx, c.instance, Command{Argv: []string{lay.InstallPath, "mux"}},
			IO{Stdin: inR, Stdout: outW, Stderr: stderr})
		_ = outW.Close() // the session sees the end of the program
		_ = inR.Close()
		cancel()
		done <- result{code, err}
	}()
	closer := closerFunc(func() error {
		_ = inW.Close() // the program ends at the end of its input
		time.AfterFunc(3*time.Second, cancel)
		return nil
	})
	cfg := c.opts.MuxConfig
	cfg.Agent = "wei-host"
	if cfg.PingEvery <= 0 && lay.OS != api.OSWindows {
		cfg.PingEvery = mux.PingHost // the guest answers and does not ask (mux.PingHost)
	}
	if cfg.HelloTimeout <= 0 {
		cfg.HelloTimeout = 90 * time.Second
	}
	s, err := mux.Client(outR, inW, closer, cfg)
	if err == nil && !api.HasCapability(s.Peer.Features, api.CapMux) {
		_ = s.Close()
		err = fmt.Errorf("%w: the agent does not offer %s", ErrInvalidReply, api.CapMux)
	}
	if err != nil {
		// Why did the program end? Its exit status and stderr say more than
		// the end of the pipe does.
		cancelIfSlow := time.AfterFunc(5*time.Second, cancel)
		var r result
		select {
		case r = <-done:
		case <-time.After(6 * time.Second):
		}
		cancelIfSlow.Stop()
		cancel()
		return nil, c.noteMuxFailure(lay, err, r.code, r.err, stderr.String())
	}

	ms := &muxSession{s: s, cancel: cancel, inW: inW}
	c.mu.Lock()
	c.mx.sess = ms
	c.mx.failures = 0
	c.mx.nextTry = time.Time{}
	c.mx.lastErr = nil
	c.mx.starts++
	replaced := c.mx.guest != "" && s.Peer.Guest != "" && c.mx.guest != s.Peer.Guest
	c.mx.guest, c.mx.boot = s.Peer.Guest, s.Peer.Boot
	c.lastExec = ""
	c.mu.Unlock()
	if replaced {
		c.forgetLayout() // another machine under the same name: ask again what it runs
	}
	go func() {
		<-s.Done()
		r := <-done // the program has ended or is about to
		c.mu.Lock()
		if c.mx.sess == ms {
			c.mx.nextTry = time.Now().Add(c.opts.muxLossDelay())
			if err := s.Err(); err != nil {
				c.mx.lastErr = fmt.Errorf("the session to the machine was lost: %w", err)
			} else if b := s.Bye(); b == nil {
				c.mx.lastErr = fmt.Errorf("the session to the machine ended (exec status %d)", r.code)
			}
		}
		c.mu.Unlock()
	}()
	return ms, nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

func (o *Options) muxLossDelay() time.Duration {
	if o.MuxLossDelay > 0 {
		return o.MuxLossDelay
	}
	return 2 * time.Second
}

// noteMuxFailure classifies a failed start, remembers when to try again, and
// returns the error to give to the caller.
func (c *Client) noteMuxFailure(lay api.Layout, handshake error, code int, execErr error, stderr string) error {
	var err error
	switch {
	case execErr != nil:
		err = fmt.Errorf("exec failed: %s", sanitize(execErr.Error(), 512))
		if lay.OS == api.OSWindows && looksStalled(execErr) {
			err = fmt.Errorf("%w (%s)", ErrIncusAgentStalled, sanitize(execErr.Error(), 200))
		}
	case code == 126 || code == 127, code == 2 && strings.Contains(stderr, "usage:"):
		// No program, or one that doesn't know `mux`: use one exec per connection.
		c.setMuxUnsupported(true)
		return fmt.Errorf("%w (status %d)", errMuxUnsupported, code)
	case code != 0:
		err = fmt.Errorf("the session program exited with status %d: %s", code, stderr)
	default:
		err = fmt.Errorf("the session did not start: %w", handshake)
		if stderr != "" {
			err = fmt.Errorf("%w (%s)", err, stderr)
		}
	}
	c.mu.Lock()
	c.mx.failures++
	c.mx.nextTry = time.Now().Add(muxRetry(c.mx.failures))
	c.mx.lastErr = err
	c.lastExec = err.Error()
	c.mu.Unlock()
	return err
}

// looksStalled recognises the failure of Incus to reach an agent whose
// socket driver is stuck: the connection is accepted by the driver and never
// answered.
func looksStalled(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "vsock") && (strings.Contains(m, "timed out") || strings.Contains(m, "timeout") || strings.Contains(m, "deadline"))
}

// closeSession ends the session on purpose, telling the guest why.
func (c *Client) closeSession(reason int, text string) {
	c.mu.Lock()
	s := c.mx.sess
	c.mx.sess = nil
	c.mu.Unlock()
	if s != nil {
		s.s.Goodbye(reason, text)
	}
}

// RetireSession hands over to a new session: the next call starts one (a new
// program may have been installed, which the old session's process doesn't run),
// and the old one ends with the goodbye when its last stream is done. A
// terminal or a transfer that is open on it is not cut.
func (c *Client) RetireSession(reason int, text string) {
	c.closeLogs() // a stream of logs would keep the old session for hours
	c.closeOTLP()
	c.closeOBI()
	c.closeSSHWatch()
	c.closeLifecycle()
	c.mu.Lock()
	s := c.mx.sess
	c.mx.sess = nil
	c.mu.Unlock()
	if s == nil {
		return
	}
	c.hc.CloseIdleConnections() // pooled connections are idle streams of it
	go func() {
		deadline := time.Now().Add(retireWait)
		for time.Now().Before(deadline) {
			select {
			case <-s.s.Done():
				return
			default:
			}
			if s.s.NumStreams() == 0 {
				break
			}
			time.Sleep(retirePoll)
		}
		s.s.Goodbye(reason, text)
	}()
}

// How long a retired session may wait for its streams, and how often it looks.
var (
	retireWait = 6 * time.Hour
	retirePoll = 200 * time.Millisecond
)

// DropSession ends the session without a goodbye, as a lost connection does
// (tests and measurements; the next call starts a new one).
func (c *Client) DropSession() {
	if s := c.liveSession(); s != nil {
		_ = s.s.Close()
	}
}

// Shutdown closes the client's session on purpose: the daemon stops or the
// machine halts. The guest then does not try to revive the Incus agent when
// the reason says nobody will be back soon.
func (c *Client) Shutdown(reason int, text string) {
	c.closeLogs()
	c.closeOTLP()
	c.closeOBI()
	c.closeSSHWatch()
	c.closeLifecycle()
	c.closeSession(reason, text)
	c.hc.CloseIdleConnections()
}

var _ = os.Getenv

// muxModeFromEnv reads WEI_AGENT_MUX: on, off or auto (default).
func muxModeFromEnv() MuxMode {
	switch strings.ToLower(os.Getenv("WEI_AGENT_MUX")) {
	case "on", "1", "true":
		return MuxOn
	case "off", "0", "false":
		return MuxOff
	}
	return MuxAuto
}

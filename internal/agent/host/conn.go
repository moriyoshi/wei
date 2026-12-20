package host

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// execConn is a net.Conn whose other end is `wei-agent connect`
// running in the instance. net.Pipe provides the deadlines and the close
// semantics for free; the exec session is attached to its far side.
type execConn struct {
	net.Conn
	cancel context.CancelFunc
	once   sync.Once
}

func (c *execConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		// Closing our side ends the session's stdin, so `connect` exits on its
		// own. The cancel is the backstop for an exec that ignores that.
		time.AfterFunc(3*time.Second, c.cancel)
	})
	return err
}

// stderrCap keeps the tail of the agent's stderr for error messages.
type stderrCap struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *stderrCap) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if room := 4096 - s.buf.Len(); room > 0 {
		s.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (s *stderrCap) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sanitize(s.buf.String(), 1024)
}

// dialExec opens one exec session to the agent and returns it as a conn.
func (c *Client) dialExec(ctx context.Context, _, _ string) (net.Conn, error) {
	lay, err := c.Layout(ctx)
	if err != nil {
		return nil, err
	}
	if c.useMux(ctx) || c.sessionUp() {
		conn, err := c.dialMux(ctx, api.MuxTargetAPI)
		if !errors.Is(err, errMuxUnsupported) {
			return conn, err
		}
		// The agent there can't do sessions: one exec per connection, as before.
	}
	return c.dialExecArgs(ctx, []string{lay.InstallPath, "connect"})
}

func (c *Client) dialExecArgs(ctx context.Context, argv []string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	near, far := net.Pipe()
	// The session outlives the dial context: the conn is pooled and reused
	// by later requests.
	ectx, cancel := context.WithCancel(context.Background())
	stderr := &stderrCap{}
	go func() {
		code, err := c.ex.Exec(ectx, c.instance, Command{Argv: argv},
			IO{Stdin: far, Stdout: far, Stderr: stderr})
		far.Close()
		cancel()
		c.noteExec(code, err, stderr.String())
	}()
	return &execConn{Conn: near, cancel: cancel}, nil
}

func (c *Client) noteExec(code int, err error, stderr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err != nil:
		c.lastExec = "exec failed: " + sanitize(err.Error(), 512)
	case code != 0:
		c.lastExec = "agent connect exited with status " + itoa(code)
		if stderr != "" {
			c.lastExec += ": " + stderr
		}
	}
}

func newTransport(c *Client) *http.Transport {
	return &http.Transport{
		DialContext:            c.dialExec,
		MaxIdleConns:           4,
		MaxIdleConnsPerHost:    2,
		MaxConnsPerHost:        c.opts.MaxConns,
		IdleConnTimeout:        60 * time.Second,
		ResponseHeaderTimeout:  c.opts.HeaderTimeout,
		MaxResponseHeaderBytes: 16 << 10,
		DisableCompression:     true,
		ForceAttemptHTTP2:      false,
		Proxy:                  nil,
		// Dialing is a whole exec session; do not be clever about it.
		ExpectContinueTimeout: 0,
	}
}

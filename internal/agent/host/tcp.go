package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ErrConnectionRefused is the agent's answer when nothing listens on the port
// of the machine's loopback.
var ErrConnectionRefused = errors.New("connection refused: nothing listens on that port in the machine")

// ErrTooManyConnections is the refusal of a session that carries its share.
var ErrTooManyConnections = errors.New("too many connections to this machine")

// tcpOpenTimeout bounds the agent's connect to the port and its answer.
const tcpOpenTimeout = 15 * time.Second

// DialLoopback opens a TCP connection to a port on the machine's own
// loopback, over the machine's session (which it starts if there is none, on
// any system). The returned conn ends the way a TCP connection does: CloseWrite
// is a half-close, Close ends both directions, and the end of the machine's
// side or of its session is an error on Read.
//
// It returns ErrConnectionRefused when nothing listens, ErrTooManyConnections
// when the session carries MaxTCPConns already, and ErrAgentTooOld (wrapped)
// when the agent in the machine has no "tcp" target.
func (c *Client) DialLoopback(ctx context.Context, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("bad port %d", port)
	}
	c.mu.Lock()
	noTCP := c.mx.capsSeen && !c.mx.hasTCP
	c.mu.Unlock()
	if noTCP {
		// What was seen may be older than the agent: ask again once.
		if _, err := c.Info(ctx); err == nil {
			c.mu.Lock()
			noTCP = c.mx.capsSeen && !c.mx.hasTCP
			c.mu.Unlock()
		}
		if noTCP {
			return nil, fmt.Errorf("%w: the agent in the machine has no loopback connections", ErrAgentTooOld)
		}
	}
	var st *mux.Stream
	var sess *muxSession
	for try := 0; ; try++ {
		var err error
		sess, err = c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, fmt.Errorf("%w: the agent in the machine has no session", ErrAgentTooOld)
		}
		if err != nil {
			return nil, err
		}
		if st, err = sess.s.Open(ctx, api.MuxTargetTCP); err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	if int(sess.tcps.Add(1)) > api.MaxTCPConns {
		sess.tcps.Add(-1)
		_ = st.Close()
		return nil, fmt.Errorf("%w (at most %d at once)", ErrTooManyConnections, api.MaxTCPConns)
	}
	conn := &tcpConn{Stream: st, release: func() { sess.tcps.Add(-1) }}
	fail := func(err error) (net.Conn, error) {
		_ = conn.Close()
		return nil, err
	}
	hdr, _ := json.Marshal(api.TCPOpen{Port: port})
	_ = st.SetDeadline(time.Now().Add(tcpOpenTimeout))
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	defer stop()
	if _, err := st.Write(append(hdr, '\n')); err != nil {
		return fail(fmt.Errorf("%w: opening the connection: %v", ErrUnreachable, err))
	}
	line, err := api.ReadShellLine(st)
	if err != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		// An agent that has the session but not the target resets the stream.
		return fail(fmt.Errorf("%w: opening the connection: %v", ErrAgentTooOld, err))
	}
	var r api.TCPOpened
	if err := json.Unmarshal(line, &r); err != nil {
		return fail(fmt.Errorf("%w: connection answer: %v", ErrInvalidReply, err))
	}
	if !r.OK {
		if r.Refused {
			return fail(ErrConnectionRefused)
		}
		return fail(fmt.Errorf("the machine could not connect to port %d: %s", port, sanitize(r.Error, 300)))
	}
	_ = st.SetDeadline(time.Time{})
	return conn, nil
}

// tcpConn is a stream that gives its place in the session back when it ends.
type tcpConn struct {
	*mux.Stream
	once    sync.Once
	release func()
}

func (c *tcpConn) Close() error {
	err := c.Stream.Close()
	c.once.Do(c.release)
	return err
}

var _ io.Closer = (*tcpConn)(nil)

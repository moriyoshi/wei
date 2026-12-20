package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// ErrOTLPUnsupported means the machine's agent can't receive OTLP over the session: the session is turned off,
// or the agent is older than this.
var ErrOTLPUnsupported = errors.New("the machine's agent has no OTLP receiver")

// OTLPStream is what the daemon's receiver of a machine needs of the stream, which the fake agents of the
// tests give too.
type OTLPStream interface {
	// Next reads the next frame (see api.ReadOTLPFrame); a payload over the limit is an error.
	Next() (typ, flags byte, payload []byte, err error)
	Close() error
}

var _ OTLPStream = (*OTLPConn)(nil)

// OTLPConn is the host's end of an OTLP stream (api.MuxTargetOTLP).
type OTLPConn struct {
	st   net.Conn
	br   *bufio.Reader
	max  int
	once sync.Once
	c    *Client
}

// OpenOTLP opens a stream that makes the agent listen for OTLP/HTTP in the machine, over the machine's session
// (started if there is none). The agent listens until the stream is closed.
func (c *Client) OpenOTLP(ctx context.Context, open api.OTLPOpen) (OTLPStream, error) {
	if c.opts.Mux == MuxOff {
		return nil, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrOTLPUnsupported)
	}
	var st net.Conn
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrOTLPUnsupported
		}
		if err != nil {
			return nil, err
		}
		if !api.HasCapability(sess.s.Peer.Features, api.CapOTLP) {
			return nil, fmt.Errorf("%w: the agent in the machine is older than this (it is replaced at the next start of the machine)", ErrOTLPUnsupported)
		}
		st, err = sess.s.Open(ctx, api.MuxTargetOTLP)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	open.V = api.OTLPProto
	b, _ := json.Marshal(open)
	if _, err := st.Write(append(b, '\n')); err != nil {
		st.Close()
		return nil, err
	}
	oc := &OTLPConn{st: st, br: bufio.NewReaderSize(st, 64<<10), max: max(open.MaxBody, api.MaxOTLPBody), c: c}
	c.mu.Lock()
	if c.otlp == nil {
		c.otlp = map[*OTLPConn]struct{}{}
	}
	c.otlp[oc] = struct{}{}
	c.mu.Unlock()
	return oc, nil
}

// Next implements OTLPStream.
func (o *OTLPConn) Next() (typ, flags byte, payload []byte, err error) {
	return api.ReadOTLPFrame(o.br, o.max)
}

// Close ends the stream, and with it the receiver in the guest.
func (o *OTLPConn) Close() error {
	o.once.Do(func() {
		o.c.mu.Lock()
		delete(o.c.otlp, o)
		o.c.mu.Unlock()
	})
	return o.st.Close()
}

// closeOTLP closes every OTLP stream (the session ends or is replaced; the receiver opens a new one).
func (c *Client) closeOTLP() {
	c.mu.Lock()
	ls := make([]*OTLPConn, 0, len(c.otlp))
	for l := range c.otlp {
		ls = append(ls, l)
	}
	c.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
}

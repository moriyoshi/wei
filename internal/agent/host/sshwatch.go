package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// ErrSSHWatchUnsupported means the machine's agent can't tell of its SSH server over the session: the session is turned off, or the
// agent is older than this (then `provision` finds a server that appeared).
var ErrSSHWatchUnsupported = errors.New("the machine's agent does not watch its SSH server")

// SSHWatchStream is what the daemon's follower of a machine needs of the stream, which the fake agents of the tests give too.
type SSHWatchStream interface {
	// Next reads the next state the agent reported, checked (ValidSSHState). A line that is not valid is an error, which ends the
	// stream: the guest is not trusted.
	Next() (api.SSHState, error)
	Close() error
}

var _ SSHWatchStream = (*SSHWatchConn)(nil)

// SSHWatchConn is the host's end of an SSH watch stream (api.MuxTargetSSHWatch).
type SSHWatchConn struct {
	st   net.Conn
	br   *bufio.Reader
	once sync.Once
	c    *Client
}

// OpenSSHWatch opens a stream that reports the machine's SSH server over the machine's session, which it starts if there is none.
// The first state comes at once; a later one when it changed.
func (c *Client) OpenSSHWatch(ctx context.Context) (SSHWatchStream, error) {
	if c.opts.Mux == MuxOff {
		return nil, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrSSHWatchUnsupported)
	}
	var st net.Conn
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrSSHWatchUnsupported
		}
		if err != nil {
			return nil, err
		}
		if !api.HasCapability(sess.s.Peer.Features, api.CapSSHWatch) {
			return nil, fmt.Errorf("%w: the agent in the machine is older than this (it is replaced at the next start of the machine)", ErrSSHWatchUnsupported)
		}
		st, err = sess.s.Open(ctx, api.MuxTargetSSHWatch)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	b, _ := json.Marshal(api.SSHWatchOpen{V: api.SSHWatchProto})
	if _, err := st.Write(append(b, '\n')); err != nil {
		st.Close()
		return nil, err
	}
	w := &SSHWatchConn{st: st, br: bufio.NewReaderSize(st, 16<<10), c: c}
	c.mu.Lock()
	if c.sshw == nil {
		c.sshw = map[*SSHWatchConn]struct{}{}
	}
	c.sshw[w] = struct{}{}
	c.mu.Unlock()
	return w, nil
}

// Next implements SSHWatchStream.
func (w *SSHWatchConn) Next() (api.SSHState, error) {
	var line []byte
	for {
		chunk, err := w.br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > api.MaxSSHWatchLine {
			return api.SSHState{}, errors.New("the guest sent a line over the limit")
		}
		if err == nil {
			break
		}
		if err != bufio.ErrBufferFull {
			if err == io.EOF && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return api.SSHState{}, err
		}
	}
	var ev api.SSHWatchEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return api.SSHState{}, fmt.Errorf("the guest sent a line that is not a state: %w", err)
	}
	if ev.Unsupported != "" {
		return api.SSHState{}, fmt.Errorf("%w: %s", ErrSSHWatchUnsupported, sanitize(ev.Unsupported, 256))
	}
	return ValidSSHState(ev.SSH)
}

// Close ends the stream, and with it the loop in the guest.
func (w *SSHWatchConn) Close() error {
	w.once.Do(func() {
		w.c.mu.Lock()
		delete(w.c.sshw, w)
		w.c.mu.Unlock()
	})
	return w.st.Close()
}

// closeSSHWatch closes every SSH watch stream (the session ends or is replaced; the follower opens a new one).
func (c *Client) closeSSHWatch() {
	c.mu.Lock()
	ls := make([]*SSHWatchConn, 0, len(c.sshw))
	for l := range c.sshw {
		ls = append(ls, l)
	}
	c.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
}

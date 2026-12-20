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

// ErrLogsUnsupported means the machine's agent can't follow a journal over the
// session: the session is turned off, or the agent is older than the logs.
var ErrLogsUnsupported = errors.New("the machine's agent has no logs over the session")

// LogsStream is what a follower needs of a stream of logs, which the fake agents of
// the tests give too.
type LogsStream interface {
	// Next reads the next message and the bytes its line took (at most
	// api.MaxLogsLine). An error ends the stream.
	Next() (api.LogsMsg, int, error)
	// Ack tells the guest that every message read so far is dealt with.
	Ack() error
	Close() error
}

var _ LogsStream = (*LogsConn)(nil)

// LogsConn is the host's end of a logs stream (api.MuxTargetLogs): the lines of the
// guest, and the acknowledgements the host sends back.
type LogsConn struct {
	st   net.Conn
	br   *bufio.Reader
	mu   sync.Mutex // writes
	read int64      // bytes of the guest's lines read, newlines included
	once sync.Once
	c    *Client
}

// OpenLogs opens a stream that follows the machine's journal, over the machine's
// session, which it starts if there is none (one `incus exec` for the machine,
// and one stream of its own inside it: terminals and screens on the same session
// are not held up by it). open says where to start from.
func (c *Client) OpenLogs(ctx context.Context, open api.LogsOpen) (LogsStream, error) {
	if c.opts.Mux == MuxOff {
		return nil, fmt.Errorf("%w: the session is turned off (WEI_AGENT_MUX)", ErrLogsUnsupported)
	}
	var st net.Conn
	for try := 0; ; try++ {
		sess, err := c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrLogsUnsupported
		}
		if err != nil {
			return nil, err
		}
		if !api.HasCapability(sess.s.Peer.Features, api.CapLogs) {
			return nil, fmt.Errorf("%w: the agent in the machine is older than its logs (it is replaced at the next start of the machine)", ErrLogsUnsupported)
		}
		st, err = sess.s.Open(ctx, api.MuxTargetLogs)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	open.V = api.LogsProto
	b, _ := json.Marshal(open)
	if _, err := st.Write(append(b, '\n')); err != nil {
		st.Close()
		return nil, err
	}
	lc := &LogsConn{st: st, br: bufio.NewReaderSize(st, 64<<10), c: c}
	c.mu.Lock()
	if c.logs == nil {
		c.logs = map[*LogsConn]struct{}{}
	}
	c.logs[lc] = struct{}{}
	c.mu.Unlock()
	return lc, nil
}

// Next reads the next line of the guest, at most api.MaxLogsLine bytes; a longer
// one is an error (the guest is not trusted). n is the bytes the line took.
func (l *LogsConn) Next() (m api.LogsMsg, n int, err error) {
	var line []byte
	for {
		chunk, err := l.br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > api.MaxLogsLine {
			return api.LogsMsg{}, 0, errors.New("the guest sent a line over the limit")
		}
		if err == nil {
			break
		}
		if err != bufio.ErrBufferFull {
			if err == io.EOF && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return api.LogsMsg{}, 0, err
		}
	}
	l.mu.Lock()
	l.read += int64(len(line))
	l.mu.Unlock()
	if err := json.Unmarshal(line, &m); err != nil {
		return api.LogsMsg{}, len(line), fmt.Errorf("the guest sent a line that is not a message: %w", err)
	}
	return m, len(line), nil
}

// Ack tells the guest that every line read so far is dealt with (stored, for an
// entry): it may send that much more.
func (l *LogsConn) Ack() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, _ := json.Marshal(api.LogsAck{Ack: l.read})
	_, err := l.st.Write(append(b, '\n'))
	return err
}

// Close ends the stream, and with it the follower in the guest.
func (l *LogsConn) Close() error {
	l.once.Do(func() {
		l.c.mu.Lock()
		delete(l.c.logs, l)
		l.c.mu.Unlock()
	})
	return l.st.Close()
}

// closeLogs closes every logs stream: the session they are on ends or is
// replaced, and the follower opens a new one on the new session.
func (c *Client) closeLogs() {
	c.mu.Lock()
	ls := make([]*LogsConn, 0, len(c.logs))
	for l := range c.logs {
		ls = append(ls, l)
	}
	c.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
}

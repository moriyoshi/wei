package host

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ErrShellUnsupported means a terminal can't be opened over a session here:
// the machine has none (or the client is set not to use one), or its agent has
// no terminal for this system. The caller then uses another way (an exec).
var ErrShellUnsupported = errors.New("the machine's agent has no terminal over the session")

// ShellSpec says what terminal to open.
type ShellSpec struct {
	// User is the machine's user the shell runs as.
	User       string
	Cols, Rows int
}

// shellOpenTimeout bounds the guest's start of the shell (a logon can take a
// few seconds).
const shellOpenTimeout = 60 * time.Second

// OpenShell opens a terminal in the machine over its session. It does not
// start another exec when the session exists; when the session can't be
// started the error says why (ErrIncusAgentStalled among them), and the caller
// should not fall back to an exec for that. Only ErrShellUnsupported means
// there is no terminal of this kind here.
func (c *Client) OpenShell(ctx context.Context, spec ShellSpec) (ShellConn, error) {
	if !c.useMux(ctx) {
		return nil, ErrShellUnsupported
	}
	c.mu.Lock()
	noShell := c.mx.capsSeen && !c.mx.hasShell
	c.mu.Unlock()
	if noShell {
		// What was seen may be older than the agent (an upgrade since): ask
		// again once, over the session, before giving up.
		if _, err := c.Info(ctx); err == nil {
			c.mu.Lock()
			noShell = c.mx.capsSeen && !c.mx.hasShell
			c.mu.Unlock()
		}
		if noShell {
			return nil, ErrShellUnsupported
		}
	}
	var st net.Conn
	var sess *muxSession
	for try := 0; ; try++ {
		var err error
		sess, err = c.ensureSession(ctx)
		if errors.Is(err, errMuxUnsupported) {
			return nil, ErrShellUnsupported
		}
		if err != nil {
			return nil, err
		}
		st, err = sess.s.Open(ctx, api.MuxTargetShell)
		if err == nil {
			break
		}
		if ctx.Err() != nil || try >= 1 {
			return nil, err
		}
	}
	if int(sess.shells.Add(1)) > api.MaxTerminals {
		sess.shells.Add(-1)
		st.Close()
		return nil, fmt.Errorf("too many terminals are open in this machine (at most %d)", api.MaxTerminals)
	}
	sh := &Shell{st: st, ended: make(chan struct{}), release: func() { sess.shells.Add(-1) }}
	fail := func(err error) (ShellConn, error) {
		_ = sh.Close()
		return nil, err
	}
	hdr, _ := json.Marshal(api.ShellOpen{User: spec.User, Cols: spec.Cols, Rows: spec.Rows})
	_ = st.SetDeadline(time.Now().Add(shellOpenTimeout))
	stop := context.AfterFunc(ctx, func() { st.Close() })
	defer stop()
	if _, err := st.Write(append(hdr, '\n')); err != nil {
		return fail(fmt.Errorf("%w: opening the terminal: %v", ErrUnreachable, err))
	}
	line, err := api.ReadShellLine(st)
	if err != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		// An agent that has the session but not the target resets the stream.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, mux.ErrClosed) && strings.Contains(err.Error(), "reset by the peer") {
			return fail(ErrShellUnsupported)
		}
		return fail(fmt.Errorf("%w: opening the terminal: %v", ErrUnreachable, err))
	}
	var r api.ShellOpened
	if err := json.Unmarshal(line, &r); err != nil {
		return fail(fmt.Errorf("%w: terminal answer: %v", ErrInvalidReply, err))
	}
	if !r.OK {
		if r.Unsupported {
			return fail(ErrShellUnsupported)
		}
		return fail(fmt.Errorf("the terminal could not be started: %s", sanitize(r.Error, 300)))
	}
	_ = st.SetDeadline(time.Time{})
	return sh, nil
}

// ShellConn is a terminal in a machine; *Shell is the one over a session.
type ShellConn interface {
	// Read is the shell's output: io.EOF when it ended (it exited or Close
	// was called), an error wrapping ErrUnreachable when its session was lost.
	// Write is the input, Resize the size of the window, Wait the exit status
	// (after Read ended). Close ends the terminal, once or twice, from any
	// goroutine.
	io.ReadWriteCloser
	Resize(cols, rows int) error
	Wait() (int, error)
}

var _ ShellConn = (*Shell)(nil)

// Shell is a terminal in a machine: Read is its output, Write its input.
type Shell struct {
	st net.Conn

	rmu     sync.Mutex // Read
	pending []byte
	buf     []byte

	wmu sync.Mutex // Write, Resize

	mu      sync.Mutex
	closed  bool // Close was called here
	gotExit bool
	code    int
	endErr  error
	endOnce sync.Once
	ended   chan struct{} // closed when the output ended

	release     func() // gives the terminal's place in the session back
	releaseOnce sync.Once
}

func (s *Shell) end(err error) {
	s.endOnce.Do(func() {
		s.mu.Lock()
		s.endErr = err
		s.mu.Unlock()
		close(s.ended)
		// A terminal that ended is not one the session carries any more; the
		// stream goes too, for a caller that only reads to the end.
		s.releaseOnce.Do(s.release)
		go s.st.Close()
	})
}

// Read returns the shell's output. It returns io.EOF when the shell has ended
// (it exited, or Close was called); when the session was lost, the error wraps
// ErrUnreachable.
func (s *Shell) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	empty := 0
	for {
		if len(s.pending) > 0 {
			n := copy(p, s.pending)
			s.pending = s.pending[n:]
			return n, nil
		}
		select {
		case <-s.ended:
			return 0, s.readEnd()
		default:
		}
		typ, payload, err := api.ReadShellMsg(s.st, s.buf)
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				s.end(nil)
				return 0, io.EOF
			}
			if errors.Is(err, api.ErrShellMessage) {
				s.end(fmt.Errorf("%w: %v", ErrInvalidReply, err))
			} else {
				s.end(fmt.Errorf("%w: the terminal's session ended: %v", ErrUnreachable, err))
			}
			return 0, s.readEnd()
		}
		s.buf = payload[:0]
		switch typ {
		case api.ShellData:
			if len(payload) == 0 {
				if empty++; empty > 64 {
					s.end(fmt.Errorf("%w: only empty output", ErrInvalidReply))
					return 0, s.readEnd()
				}
				continue
			}
			empty = 0
			s.pending = append([]byte(nil), payload...)
		case api.ShellExit:
			if len(payload) != 4 {
				s.end(fmt.Errorf("%w: bad exit message", ErrInvalidReply))
				return 0, s.readEnd()
			}
			s.mu.Lock()
			s.gotExit, s.code = true, int(int32(binary.LittleEndian.Uint32(payload)))
			s.mu.Unlock()
			s.end(nil)
			return 0, io.EOF
		default:
			s.end(fmt.Errorf("%w: terminal message type %d", ErrInvalidReply, typ))
			return 0, s.readEnd()
		}
	}
}

func (s *Shell) readEnd() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.endErr != nil {
		return s.endErr
	}
	return io.EOF
}

// Write sends keystrokes. It blocks only for the session's flow control.
func (s *Shell) Write(p []byte) (int, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	n := 0
	for len(p) > 0 {
		c := min(len(p), api.MaxShellData)
		if err := api.WriteShellMsg(s.st, api.ShellData, p[:c]); err != nil {
			return n, s.writeErr(err)
		}
		p = p[c:]
		n += c
	}
	return n, nil
}

func (s *Shell) writeErr(err error) error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	return fmt.Errorf("%w: %v", ErrUnreachable, err)
}

// Resize tells the shell the size of the window.
func (s *Shell) Resize(cols, rows int) error {
	var b [4]byte
	binary.LittleEndian.PutUint16(b[:], uint16(max(1, min(cols, 1000))))
	binary.LittleEndian.PutUint16(b[2:], uint16(max(1, min(rows, 1000))))
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := api.WriteShellMsg(s.st, api.ShellResize, b[:]); err != nil {
		return s.writeErr(err)
	}
	return nil
}

// Wait returns the shell's exit status. It is for after Read ended; it waits
// a few seconds at most for the end.
func (s *Shell) Wait() (int, error) {
	select {
	case <-s.ended:
	case <-time.After(10 * time.Second):
		return -1, fmt.Errorf("%w: the terminal did not report its end", ErrUnreachable)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gotExit {
		return s.code, nil
	}
	if s.endErr != nil {
		return -1, s.endErr
	}
	return -1, errors.New("the terminal was closed")
}

// Close ends the terminal: the guest closes its pseudo console, which ends the
// shell. It is safe to call twice and while Read or Write is blocked.
func (s *Shell) Close() error {
	s.mu.Lock()
	first := !s.closed
	s.closed = true
	s.mu.Unlock()
	if first {
		_ = s.st.Close()
		s.end(nil)
	}
	return nil
}

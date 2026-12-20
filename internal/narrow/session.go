package narrow

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// The session's frames are WebSocket binary messages: a type byte, then the
// payload.
//
//	client to daemon: FrameStdin (bytes), FrameStdinEOF, FrameResize (cols, rows:
//	                  two 16-bit big-endian numbers), FrameSignal (a 32-bit number)
//	daemon to client: FrameStdout (bytes), FrameStderr (bytes; a command only),
//	                  FrameExit (a 32-bit status), then the close
//
// A session has a terminal when the query says pty=1 (the shell: stdout carries
// everything), else it runs the query's cmd with separate streams.
const (
	FrameStdin    byte = 'i'
	FrameStdinEOF byte = 'c'
	FrameResize   byte = 'r'
	FrameSignal   byte = 's'
	FrameStdout   byte = 'o'
	FrameStderr   byte = 'e'
	FrameExit     byte = 'x'
)

// MaxFrame bounds one message from the program.
const MaxFrame = 64 << 10

func (h *Handler) session(w http.ResponseWriter, r *http.Request, env, machine string) {
	rule, ok := h.rule(w, r, env, machine)
	if !ok {
		return
	}
	if !rule.SSH {
		// The program serves SSH only for the machines whose person asked for it; the daemon holds it to that.
		refuse(w, http.StatusForbidden, "ssh", "SSH is not enabled for machine %q of environment %q", machine, env)
		return
	}
	q := r.URL.Query()
	pty := q.Get("pty") == "1"
	cmd := q.Get("cmd")
	if pty && cmd != "" {
		refuse(w, http.StatusBadRequest, "cmd", "a session has a terminal or a command, not both (a command with a terminal is not offered)")
		return
	}
	if !pty && cmd == "" {
		// ssh -T host: the login shell reads its commands from the input.
		cmd = `exec "${SHELL:-/bin/sh}" -l`
	}
	size := api.TerminalSize{Cols: 80, Rows: 24}
	for _, f := range []struct {
		key string
		dst *int
	}{{"cols", &size.Cols}, {"rows", &size.Rows}} {
		if s := q.Get(f.key); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > 1000 {
				refuse(w, http.StatusBadRequest, f.key, "%s must be an integer from 1 to 1000", f.key)
				return
			}
			*f.dst = n
		}
	}
	user, err := h.o.Engine.GuestUser(r.Context(), env, machine)
	if err != nil {
		refuse(w, engineStatus(err), "machine", "%v", err)
		return
	}
	want := q.Get("user")
	allowed := rule.Users
	if len(allowed) == 0 {
		allowed = []string{user}
	}
	if want == "" {
		want = user
	}
	if !slices.Contains(allowed, want) {
		refuse(w, http.StatusForbidden, "user", "user %q is not allowed on %s; allowed: %s", want, Node(env, machine), strings.Join(allowed, ", "))
		return
	}
	if want != user {
		refuse(w, http.StatusNotImplemented, "users", "user %q is allowed by the policy but sessions run as the machine's normal user %q only", want, user)
		return
	}
	release, ok := h.take(h.sessions, env+"/"+machine, h.o.MaxSessionsPerMachine)
	if !ok {
		refuse(w, http.StatusTooManyRequests, "", "too many sessions are open on %s (at most %d)", Node(env, machine), h.o.MaxSessionsPerMachine)
		return
	}
	defer release()

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(MaxFrame + 1)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var wmu sync.Mutex
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return conn.Write(ctx, websocket.MessageBinary, append([]byte{typ}, p...))
	}
	stdin := newPipe()
	resize := make(chan api.TerminalSize, 1)
	signals := make(chan int, 8)
	go func() { // frames from the program
		defer cancel()
		defer stdin.CloseWithError(io.EOF)
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				stdin.CloseWithError(io.ErrClosedPipe)
				return
			}
			if len(data) == 0 {
				continue
			}
			body := data[1:]
			switch data[0] {
			case FrameStdin:
				if _, err := stdin.Write(body); err != nil {
					return
				}
			case FrameStdinEOF:
				stdin.CloseWithError(io.EOF)
			case FrameResize:
				if len(body) == 4 {
					c, rw := int(binary.BigEndian.Uint16(body)), int(binary.BigEndian.Uint16(body[2:]))
					if c >= 1 && c <= 1000 && rw >= 1 && rw <= 1000 {
						select {
						case <-resize:
						default:
						}
						select {
						case resize <- api.TerminalSize{Cols: c, Rows: rw}:
						default:
						}
					}
				}
			case FrameSignal:
				if len(body) == 4 {
					select {
					case signals <- int(binary.BigEndian.Uint32(body)):
					default:
					}
				}
			}
			_ = typ
		}
	}()

	var code int
	if pty {
		code, err = h.o.Engine.Terminal(ctx, env, machine, size, ptyStream{stdin, frameWriter{send, FrameStdout}}, resize)
	} else {
		code, err = h.o.Engine.Exec(ctx, env, machine, engine.ExecRequest{Command: cmd, Signals: signals}, engine.ExecStreams{
			Stdin: stdin, Stdout: frameWriter{send, FrameStdout}, Stderr: frameWriter{send, FrameStderr},
		})
	}
	h.log.Debug("narrow session engine returned", "code", code, "err", err)
	if err != nil {
		if ctx.Err() == nil {
			h.log.Info("narrow session ended with an error", "machine", Node(env, machine), "error", err)
			_ = send(FrameStderr, []byte(err.Error()+"\r\n"))
			_ = conn.Close(websocket.StatusInternalError, "session failed")
		}
		return
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	_ = send(FrameExit, b[:])
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

type frameWriter struct {
	send func(byte, []byte) error
	typ  byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += MaxFrame {
		end := min(off+MaxFrame, len(p))
		if err := f.send(f.typ, p[off:end]); err != nil {
			return off, err
		}
	}
	return len(p), nil
}

type ptyStream struct {
	io.Reader
	io.Writer
}

// pipe is a bounded in-memory pipe: Write blocks while Read has not caught up,
// so a program that sends faster than the shell reads is slowed, not buffered.
type pipe struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newPipe() *pipe {
	r, w := io.Pipe()
	return &pipe{r, w}
}

func (p *pipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipe) CloseWithError(err error)    { p.w.CloseWithError(err) }

var _ = errors.Is

package provision

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// maxClientMessage bounds one WebSocket message from the browser. Keystrokes
// and pastes are small; this stops a client from making the daemon buffer
// megabytes per message.
const maxClientMessage = 256 << 10

func termSize(w http.ResponseWriter, r *http.Request) (api.TerminalSize, bool) {
	size := api.TerminalSize{Cols: 80, Rows: 24}
	for _, f := range []struct {
		key string
		dst *int
	}{{"cols", &size.Cols}, {"rows", &size.Rows}} {
		if s := r.URL.Query().Get(f.key); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > 1000 {
				response.InvalidField(w, "/"+f.key, "must be an integer from 1 to 1000")
				return size, false
			}
			*f.dst = n
		}
	}
	return size, true
}

func (h *Handler) openTerminal(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	size, ok := termSize(w, r)
	if !ok {
		return
	}
	// Answer errors as plain HTTP before the upgrade, where clients can read
	// them; after it, all we can send is a close code.
	m, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if m.State != api.StateRunning {
		response.Conflict(w, "machine is not running", "")
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, nil))
	if err != nil {
		return // Accept has already written the error
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if l := r.URL.Query().Get("ssh_agent_lease"); l != "" && h.d.SSHAgent != nil {
		// The agent that the command line's own terminal offers (wei ssh): only if the machine forwards its agent, which the engine's
		// hook finds out.
		ctx = sshagent.WithLease(ctx, l)
	}
	stream := newWSStream(ctx, conn)
	code, err := h.d.Engine.Terminal(ctx, p["env"], p["machine"], size, stream, stream.resize)
	if err != nil {
		switch {
		case ctx.Err() != nil || errors.Is(err, io.EOF) || websocket.CloseStatus(err) != -1:
			// The browser closed the tab, or the connection with it: normal.
			h.log.Debug("terminal closed", "env", p["env"], "machine", p["machine"], "error", err)
		case isMachineGone(err):
			h.log.Info("terminal ended: the machine went away", "env", p["env"], "machine", p["machine"])
		default:
			h.log.Warn("terminal ended with an error", "env", p["env"], "machine", p["machine"], "error", err)
		}
		_ = conn.Close(websocket.StatusInternalError, "terminal failed")
		return
	}
	msg, _ := json.Marshal(api.TerminalControl{Exit: &code})
	_ = conn.Write(ctx, websocket.MessageText, msg)
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// wsStream presents a WebSocket as the engine's io.ReadWriter: binary
// messages are the terminal's bytes, and text messages are control messages
// that never reach the shell.
type wsStream struct {
	ctx    context.Context
	conn   *websocket.Conn
	resize chan api.TerminalSize

	rmu  sync.Mutex
	left []byte // unread part of the last binary message
}

func newWSStream(ctx context.Context, conn *websocket.Conn) *wsStream {
	conn.SetReadLimit(maxClientMessage)
	return &wsStream{ctx: ctx, conn: conn, resize: make(chan api.TerminalSize, 1)}
}

func (s *wsStream) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	for len(s.left) == 0 {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			// A tab that is closed sends no status at all (1005); that and a
			// normal or going-away close are the client leaving, not a failure.
			switch websocket.CloseStatus(err) {
			case websocket.StatusNormalClosure, websocket.StatusGoingAway, websocket.StatusNoStatusRcvd:
				return 0, io.EOF
			}
			return 0, err
		}
		if typ == websocket.MessageBinary {
			s.left = data
			continue
		}
		s.control(data)
	}
	n := copy(p, s.left)
	s.left = s.left[n:]
	return n, nil
}

// control handles a text message. Unknown or malformed ones are ignored: the
// browser is untrusted, and a bad message must not end the session.
func (s *wsStream) control(data []byte) {
	var c api.TerminalControl
	if json.Unmarshal(data, &c) != nil || c.Resize == nil {
		return
	}
	sz := *c.Resize
	if sz.Cols < 1 || sz.Cols > 1000 || sz.Rows < 1 || sz.Rows > 1000 {
		return
	}
	// Only the latest size matters: replace a pending one.
	select {
	case <-s.resize:
	default:
	}
	select {
	case s.resize <- sz:
	default:
	}
}

func (s *wsStream) Write(p []byte) (int, error) {
	if err := s.conn.Write(s.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// isMachineGone tells the engine's answer for a machine that stopped under the
// request (409 screen_unavailable) from a terminal's failure.
func isMachineGone(err error) bool {
	var ee *engine.Error
	return errors.As(err, &ee) && ee.Kind == engine.KindConflict && ee.Code == api.CodeScreenUnavailable
}

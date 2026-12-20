package provision

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/termsession"
)

var termHandleRe = regexp.MustCompile(`^term_[0-9a-f]{16}$`)

// terminalTicketScope is what the web UI listener's tickets for watching a
// terminal session are bound to, in place of an environment and a machine.
const terminalTicketScope = "terminal-session"

// TerminalTicketScope is terminalTicketScope for the listener that checks
// the tickets.
const TerminalTicketScope = terminalTicketScope

// The people who use the web UI or the socket are trusted with every
// session, whoever opened it: they run the daemon.
func (h *Handler) termSession(w http.ResponseWriter, p params) *termsession.Session {
	if !termHandleRe.MatchString(p["id"]) {
		response.NotFound(w, "no such terminal session")
		return nil
	}
	s, err := h.d.Terminals.GetAny(p["id"])
	if err != nil {
		response.NotFound(w, "no such terminal session")
		return nil
	}
	return s
}

func (h *Handler) listTerminalSessions(w http.ResponseWriter, r *http.Request, _ params) {
	response.Sync(w, api.TerminalSessionList{Sessions: h.d.Terminals.ListAll()})
}

func (h *Handler) getTerminalSession(w http.ResponseWriter, r *http.Request, p params) {
	if s := h.termSession(w, p); s != nil {
		response.Sync(w, s.Info())
	}
}

func (h *Handler) closeTerminalSession(w http.ResponseWriter, r *http.Request, p params) {
	if s := h.termSession(w, p); s != nil {
		if s.Running() {
			_ = h.d.Terminals.CloseAny(s.ID())
		}
		response.Empty(w)
	}
}

func (h *Handler) terminalSessionTicket(w http.ResponseWriter, r *http.Request, p params) {
	s := h.termSession(w, p)
	if s == nil {
		return
	}
	if h.d.Auth == nil {
		response.Error(w, http.StatusNotImplemented, "tickets are not available", nil)
		return
	}
	t, err := h.d.Auth.IssueTicket(terminalTicketScope, s.ID(), OriginFrom(r.Context()))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Secret(w, t)
}

// watchTerminalSession streams a terminal session to a person. The framing is
// the machine terminal's: binary messages are terminal bytes, text messages are
// api.TerminalControl.
func (h *Handler) watchTerminalSession(w http.ResponseWriter, r *http.Request, p params) {
	s := h.termSession(w, p)
	if s == nil {
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, nil))
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxClientMessage)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	watcher, snapshot := s.Watch()
	defer watcher.Close()

	sendCtl := func(c api.TerminalControl) error {
		b, _ := json.Marshal(c)
		return conn.Write(ctx, websocket.MessageText, b)
	}
	if len(snapshot) > 0 {
		if conn.Write(ctx, websocket.MessageBinary, snapshot) != nil {
			return
		}
	}
	if sendCtl(api.TerminalControl{Controller: watcher.Controller()}) != nil {
		return
	}

	// What the person types and asks for. A watcher that doesn't have the
	// keyboard has its input dropped, not answered: the controller messages
	// are how it learns.
	go func() {
		defer cancel()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if err := watcher.Write(ctx, data); err != nil && !errors.Is(err, termsession.ErrNotController) {
					return
				}
				continue
			}
			var c api.TerminalControl
			if json.Unmarshal(data, &c) != nil {
				continue
			}
			switch {
			case c.TakeOver:
				if watcher.TakeOver() != nil {
					return
				}
			case c.Release:
				watcher.Release()
			case c.Resize != nil && c.Resize.Cols >= 1 && c.Resize.Cols <= 1000 && c.Resize.Rows >= 1 && c.Resize.Rows <= 1000:
				_ = watcher.Resize(c.Resize.Cols, c.Resize.Rows)
			}
		}
	}()

	for {
		ev, err := watcher.Next(ctx)
		if err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				h.log.Debug("watching a terminal session ended", "error", err)
			}
			_ = conn.Close(websocket.StatusGoingAway, "")
			return
		}
		switch ev.Kind {
		case termsession.EventOutput:
			if ev.Lost > 0 && sendCtl(api.TerminalControl{Lost: ev.Lost}) != nil {
				return
			}
			if conn.Write(ctx, websocket.MessageBinary, ev.Data) != nil {
				return
			}
		case termsession.EventController:
			if sendCtl(api.TerminalControl{Controller: ev.Controller}) != nil {
				return
			}
		case termsession.EventEnd:
			// Why it ended, when somebody or something ended it (the shell's
			// own exit has no reason), and the shell's status, if it left one.
			if ev.Reason != "" {
				_ = sendCtl(api.TerminalControl{Ended: ev.Reason})
			}
			if ev.ExitCode != nil {
				_ = sendCtl(api.TerminalControl{Exit: ev.ExitCode})
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

// --- MCP tokens --------------------------------------------------------------

func (h *Handler) mcpTokensAllowed(w http.ResponseWriter, write bool) bool {
	switch {
	case h.d.MCPTokens == nil:
		response.Error(w, http.StatusNotImplemented, "MCP tokens are not available", nil)
	case h.d.Kind == Proxy:
		response.Forbidden(w, "MCP tokens can only be managed on the Unix socket")
	case write && h.d.Kind != Socket:
		response.Forbidden(w, "MCP tokens can only be created and revoked on the Unix socket")
	default:
		return true
	}
	return false
}

func (h *Handler) listMCPTokens(w http.ResponseWriter, r *http.Request, _ params) {
	if !h.mcpTokensAllowed(w, false) {
		return
	}
	response.Sync(w, struct {
		Tokens []api.MCPToken `json:"tokens"`
	}{h.d.MCPTokens.List()})
}

func (h *Handler) createMCPToken(w http.ResponseWriter, r *http.Request, _ params) {
	if !h.mcpTokensAllowed(w, true) {
		return
	}
	var req api.MCPTokenRequest
	if !h.body(w, r, &req) {
		return
	}
	t, err := h.d.MCPTokens.Create(req)
	if err != nil {
		response.Conflict(w, err.Error(), "")
		return
	}
	if h.d.WebURL != nil {
		if base := h.d.WebURL(); base != "" {
			t.MCPURL = base + "/mcp"
		}
	}
	h.log.Info("MCP token created", "id", t.ID, "name", t.Name, "environments", t.Environments, "allow", t.Allow, "expires", t.ExpiresAt)
	response.Created(w, t)
}

var tokenIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (h *Handler) revokeMCPToken(w http.ResponseWriter, r *http.Request, p params) {
	if !h.mcpTokensAllowed(w, true) {
		return
	}
	if !tokenIDRe.MatchString(p["id"]) {
		response.NotFound(w, "no such token")
		return
	}
	ok, err := h.d.MCPTokens.Revoke(p["id"])
	if !ok {
		response.NotFound(w, "no such token")
		return
	}
	if err != nil {
		// Revoked in memory; only the file couldn't be written.
		h.log.Error("could not save the revocation of an MCP token", "id", p["id"], "error", err)
	}
	h.log.Info("MCP token revoked", "id", p["id"])
	response.Empty(w)
}

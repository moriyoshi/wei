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

// WebOwner owns every terminal that the web UI keeps. There is one operator
// of the daemon, so one owner; the field exists so that the manager's checks
// are the same as for MCP clients' sessions.
const WebOwner = "web"

var webTerminalRe = regexp.MustCompile(`^wterm_[0-9a-f]{16}$`)

// webTerminal finds the session a request names, on the machine it names.
func (h *Handler) webTerminal(w http.ResponseWriter, p params) *termsession.Session {
	if !h.names(w, p, "env", "machine") {
		return nil
	}
	if !webTerminalRe.MatchString(p["id"]) {
		response.NotFound(w, "no such terminal")
		return nil
	}
	s, err := h.d.WebTerminals.GetOn(WebOwner, p["env"], p["machine"], p["id"])
	if err != nil {
		response.NotFound(w, "no such terminal")
		return nil
	}
	return s
}

func (h *Handler) listWebTerminals(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	// The machine must exist, so that a typo is a 404 and not an empty list.
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, api.WebTerminalList{DetachMinutes: h.d.WebTerminals.DetachMinutes(), Terminals: h.d.WebTerminals.ListMachine(p["env"], p["machine"])})
}

func (h *Handler) createWebTerminal(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.WebTerminalRequest
	if r.ContentLength != 0 && !h.body(w, r, &req) {
		return
	}
	for _, f := range []struct {
		name string
		v    int
	}{{"/cols", req.Cols}, {"/rows", req.Rows}} {
		if f.v < 0 || f.v > 1000 {
			response.InvalidField(w, f.name, "must be an integer from 1 to 1000")
			return
		}
	}
	if req.Cols == 0 {
		req.Cols = 80
	}
	if req.Rows == 0 {
		req.Rows = 24
	}
	s, err := h.d.WebTerminals.Open(r.Context(), termsession.OpenRequest{
		Owner: WebOwner, Client: "web UI", Env: p["env"], Machine: p["machine"], Cols: req.Cols, Rows: req.Rows,
	})
	switch {
	case errors.Is(err, termsession.ErrTooMany), errors.Is(err, termsession.ErrTooManyOnMachine):
		response.Error(w, http.StatusConflict, err.Error()+": end one first", &api.ErrorMetadata{Code: api.CodeTooManyTerminals})
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	response.Created(w, s.WebInfo())
}

func (h *Handler) getWebTerminal(w http.ResponseWriter, r *http.Request, p params) {
	if s := h.webTerminal(w, p); s != nil {
		response.Sync(w, s.WebInfo())
	}
}

func (h *Handler) deleteWebTerminal(w http.ResponseWriter, r *http.Request, p params) {
	s := h.webTerminal(w, p)
	if s == nil {
		return
	}
	_ = h.d.WebTerminals.End(WebOwner, s.ID())
	response.Empty(w)
}

// attachWebTerminal gives a person a view of a kept terminal. The framing is
// the machine terminal's; what is more is described in the contract.
func (h *Handler) attachWebTerminal(w http.ResponseWriter, r *http.Request, p params) {
	s := h.webTerminal(w, p)
	if s == nil {
		return
	}
	size, ok := termSize(w, r)
	if !ok {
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
	// The viewer leaves when its connection goes, which is not the end of the
	// terminal: Close starts the countdown.
	watcher, snapshot := s.Attach(size.Cols, size.Rows)
	defer watcher.Close()

	sendCtl := func(c api.TerminalControl) error {
		b, _ := json.Marshal(c)
		return conn.Write(ctx, websocket.MessageText, b)
	}
	if len(snapshot) > 0 && conn.Write(ctx, websocket.MessageBinary, snapshot) != nil {
		return
	}

	go func() {
		defer cancel()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if err := watcher.Write(ctx, data); err != nil && !errors.Is(err, termsession.ErrEnded) {
					return
				}
				continue
			}
			var c api.TerminalControl
			if json.Unmarshal(data, &c) != nil || c.Resize == nil {
				continue // the browser is untrusted: a bad message is ignored
			}
			if c.Resize.Cols >= 1 && c.Resize.Cols <= 1000 && c.Resize.Rows >= 1 && c.Resize.Rows <= 1000 {
				_ = watcher.Resize(c.Resize.Cols, c.Resize.Rows)
			}
		}
	}()

	for {
		ev, err := watcher.Next(ctx)
		if err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				h.log.Debug("attached to a web terminal ended", "error", err)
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
		case termsession.EventViewers:
			if n := ev.Viewers; sendCtl(api.TerminalControl{Viewers: &n}) != nil {
				return
			}
		case termsession.EventSize:
			if sendCtl(api.TerminalControl{Size: &api.TerminalSize{Cols: ev.Cols, Rows: ev.Rows}}) != nil {
				return
			}
		case termsession.EventEnd:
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

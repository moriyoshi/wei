package client

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

// TerminalSessions lists the terminals that MCP clients hold.
func (c *Client) TerminalSessions(ctx context.Context) ([]api.TerminalSessionInfo, error) {
	var out api.TerminalSessionList
	err := c.do(ctx, "GET", "/terminal-sessions", nil, &out)
	return out.Sessions, err
}

// TerminalSession returns one terminal session.
func (c *Client) TerminalSession(ctx context.Context, id string) (api.TerminalSessionInfo, error) {
	var out api.TerminalSessionInfo
	err := c.do(ctx, "GET", "/terminal-sessions/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CloseTerminalSession ends a terminal session.
func (c *Client) CloseTerminalSession(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/terminal-sessions/"+url.PathEscape(id), nil, nil)
}

// TerminalSessionTicket returns the single-use ticket that the web UI
// listener wants for WatchTerminalSession.
func (c *Client) TerminalSessionTicket(ctx context.Context, id string) (api.Secret, error) {
	var out api.Secret
	err := c.do(ctx, "POST", "/terminal-sessions/"+url.PathEscape(id)+"/:watch-ticket", nil, &out)
	return out, err
}

// WatchTerminalSession follows a terminal session live. ticket is needed on
// the web UI listener only. The result reads the session's output, starting
// with a repaint of its screen; after TakeOver it also types.
func (c *Client) WatchTerminalSession(ctx context.Context, id, ticket string) (*Terminal, error) {
	u := c.base + "/terminal-sessions/" + url.PathEscape(id) + "/watch"
	if ticket != "" {
		u += "?" + url.Values{"ticket": {ticket}}.Encode()
	}
	hdr := http.Header{}
	if c.token != "" && ticket == "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}
	if ticket != "" {
		hdr.Set("Origin", c.origin)
	}
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: hdr, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			return nil, errorFromResponse(resp, data)
		}
		return nil, err
	}
	conn.SetReadLimit(4 << 20)
	return newTerminal(ctx, conn), nil
}

// TakeOver asks for the keyboard of a watched terminal session: from then on
// the client that opened it can't type, and this watcher can. Release gives
// it back. Controller says who has it, as the server last announced.
func (t *Terminal) TakeOver() error {
	msg, _ := json.Marshal(api.TerminalControl{TakeOver: true})
	return t.conn.Write(t.ctx, websocket.MessageText, msg)
}

// Release gives the keyboard back.
func (t *Terminal) Release() error {
	msg, _ := json.Marshal(api.TerminalControl{Release: true})
	return t.conn.Write(t.ctx, websocket.MessageText, msg)
}

// Controller says who types into a watched session, as last announced.
func (t *Terminal) Controller() api.TerminalController {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.controller
}

// Ended is the reason a watched session ended, if it ended other than by its
// shell exiting.
func (t *Terminal) Ended() string {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.ended
}

// Lost is how many bytes of output this watcher missed.
func (t *Terminal) Lost() int64 {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.lost
}

// MCPTokens lists the tokens of the MCP endpoint.
func (c *Client) MCPTokens(ctx context.Context) ([]api.MCPToken, error) {
	var out struct {
		Tokens []api.MCPToken `json:"tokens"`
	}
	err := c.do(ctx, "GET", "/mcp/tokens", nil, &out)
	return out.Tokens, err
}

// CreateMCPToken makes a token. Only on the Unix socket. The secret is in the
// result, once.
func (c *Client) CreateMCPToken(ctx context.Context, req api.MCPTokenRequest) (api.MCPTokenCreated, error) {
	var out api.MCPTokenCreated
	err := c.do(ctx, "POST", "/mcp/tokens", req, &out)
	return out, err
}

// RevokeMCPToken revokes a token and ends the terminals it opened.
func (c *Client) RevokeMCPToken(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/mcp/tokens/"+url.PathEscape(id), nil, nil)
}

// MCPPost sends one MCP message to the daemon's /mcp endpoint, which is next
// to the API and not under it, and returns the raw response. The caller
// closes the body. It is for the stdio bridge: the daemon holds all the
// state, so a message is all it takes. On the Unix socket the caller is
// identified by the connection, elsewhere the client's token (a token made
// with CreateMCPToken, not a session) is sent.
func (c *Client) MCPPost(ctx context.Context, body []byte, header http.Header) (*http.Response, error) {
	u := strings.TrimSuffix(c.base, apiPrefix) + "/mcp"
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.hc.Do(req)
}

// MCPScreens lists the screens that MCP clients hold.
func (c *Client) MCPScreens(ctx context.Context) ([]api.MCPScreenInfo, error) {
	var out api.MCPScreenList
	err := c.do(ctx, "GET", "/mcp/screens", nil, &out)
	return out.Screens, err
}

// CloseMCPScreen ends the use that an MCP client makes of a screen.
func (c *Client) CloseMCPScreen(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/mcp/screens/"+url.PathEscape(id), nil, nil)
}

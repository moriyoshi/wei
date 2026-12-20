package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

// WebTerminals lists the terminals the daemon keeps for the web UI on a
// machine: the people's, which are not those of MCP clients.
func (c *Client) WebTerminals(ctx context.Context, env, machine string) ([]api.WebTerminal, error) {
	var out api.WebTerminalList
	err := c.do(ctx, "GET", machinePath(env, machine)+"/web-terminals", nil, &out)
	return out.Terminals, err
}

// CreateWebTerminal starts a kept terminal; attach to it next.
func (c *Client) CreateWebTerminal(ctx context.Context, env, machine string, cols, rows int) (api.WebTerminal, error) {
	var out api.WebTerminal
	err := c.do(ctx, "POST", machinePath(env, machine)+"/web-terminals", api.WebTerminalRequest{Cols: cols, Rows: rows}, &out)
	return out, err
}

// WebTerminal returns one kept terminal.
func (c *Client) WebTerminal(ctx context.Context, env, machine, id string) (api.WebTerminal, error) {
	var out api.WebTerminal
	err := c.do(ctx, "GET", machinePath(env, machine)+"/web-terminals/"+url.PathEscape(id), nil, &out)
	return out, err
}

// EndWebTerminal ends a kept terminal ("End session"), or removes one that has
// ended from the list.
func (c *Client) EndWebTerminal(ctx context.Context, env, machine, id string) error {
	return c.do(ctx, "DELETE", machinePath(env, machine)+"/web-terminals/"+url.PathEscape(id), nil, nil)
}

// AttachWebTerminal looks at a kept terminal. The result reads the terminal's
// output, starting with a repaint of its screen, and types into it. Closing it
// is leaving: the terminal stays. ticket is needed on the web UI listener only
// (see TerminalTicket).
func (c *Client) AttachWebTerminal(ctx context.Context, env, machine, id string, opts TerminalOptions) (*Terminal, error) {
	q := url.Values{}
	if opts.Cols > 0 {
		q.Set("cols", strconv.Itoa(opts.Cols))
	}
	if opts.Rows > 0 {
		q.Set("rows", strconv.Itoa(opts.Rows))
	}
	if opts.Ticket != "" {
		q.Set("ticket", opts.Ticket)
	}
	u := c.base + machinePath(env, machine) + "/web-terminals/" + url.PathEscape(id) + "/attach"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	hdr := http.Header{}
	if c.token != "" && opts.Ticket == "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}
	if opts.Ticket != "" {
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

// Viewers is how many are attached to a kept terminal, as the server last
// said (zero until it has).
func (t *Terminal) Viewers() int {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.viewers
}

// Size is the terminal's size when it is not the one this viewer asked for,
// as the server last said; ok is false until it has.
func (t *Terminal) Size() (api.TerminalSize, bool) {
	t.smu.Lock()
	defer t.smu.Unlock()
	if t.size == nil {
		return api.TerminalSize{}, false
	}
	return *t.size, true
}

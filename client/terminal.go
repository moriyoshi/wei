package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

// TerminalOptions configures OpenTerminal.
type TerminalOptions struct {
	// Cols and Rows are the initial size (default 80x24).
	Cols, Rows int
	// Ticket is required on the web UI listener (see Client.TerminalTicket).
	Ticket string
	// SSHAgentLease is the agent this caller offers for the terminal (Client.DialSSHAgentLease); empty: none.
	SSHAgentLease string
}

// Terminal is an interactive shell in a machine. Read returns the shell's
// output; Write sends keystrokes.
type Terminal struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	mu   sync.Mutex
	left []byte
	exit *int

	// Set by the server's messages on a watched session. They have their own
	// lock: Read holds mu while it waits.
	smu        sync.Mutex
	controller api.TerminalController
	ended      string
	lost       int64
	viewers    int
	size       *api.TerminalSize
}

func newTerminal(ctx context.Context, conn *websocket.Conn) *Terminal {
	tctx, cancel := context.WithCancel(ctx)
	return &Terminal{conn: conn, ctx: tctx, cancel: cancel}
}

// OpenTerminal opens a login shell over a WebSocket.
func (c *Client) OpenTerminal(ctx context.Context, env, machine string, opts TerminalOptions) (*Terminal, error) {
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
	if opts.SSHAgentLease != "" {
		q.Set("ssh_agent_lease", opts.SSHAgentLease)
	}
	u := c.base + machinePath(env, machine) + "/terminal"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	hdr := http.Header{}
	if c.token != "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}
	if opts.Ticket != "" {
		// The web UI listener insists on an Origin that matches its own.
		hdr.Set("Origin", c.origin)
	}
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: hdr})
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

// Read returns shell output. It returns io.EOF when the shell has ended; then
// ExitCode reports its status.
func (t *Terminal) Read(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.left) == 0 {
		typ, data, err := t.conn.Read(t.ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return 0, io.EOF
			}
			return 0, err
		}
		if typ == websocket.MessageBinary {
			t.left = data
			continue
		}
		var ctl api.TerminalControl
		if json.Unmarshal(data, &ctl) == nil {
			if ctl.Exit != nil {
				t.exit = ctl.Exit
			}
			t.smu.Lock()
			if ctl.Controller != "" {
				t.controller = ctl.Controller
			}
			if ctl.Ended != "" {
				t.ended = ctl.Ended
			}
			t.lost += ctl.Lost
			if ctl.Viewers != nil {
				t.viewers = *ctl.Viewers
			}
			if ctl.Size != nil {
				sz := *ctl.Size
				t.size = &sz
			}
			t.smu.Unlock()
		}
	}
	n := copy(p, t.left)
	t.left = t.left[n:]
	return n, nil
}

// Write sends input to the shell.
func (t *Terminal) Write(p []byte) (int, error) {
	if err := t.conn.Write(t.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Resize tells the shell about a new window size.
func (t *Terminal) Resize(cols, rows int) error {
	msg, _ := json.Marshal(api.TerminalControl{Resize: &api.TerminalSize{Cols: cols, Rows: rows}})
	return t.conn.Write(t.ctx, websocket.MessageText, msg)
}

// ExitCode returns the shell's exit status once Read has reported io.EOF.
func (t *Terminal) ExitCode() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.exit == nil {
		return 0, false
	}
	return *t.exit, true
}

// Close ends the session.
func (t *Terminal) Close() error {
	t.cancel()
	err := t.conn.CloseNow()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

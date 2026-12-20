package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

// ListScreens says which screens a machine can show, and why not.
func (c *Client) ListScreens(ctx context.Context, env, machine string) ([]api.ScreenInfo, error) {
	var out api.ScreenList
	err := c.do(ctx, "GET", machinePath(env, machine)+"/screens", nil, &out)
	return out.Screens, err
}

// OpenScreen opens a screen session. A console that is open elsewhere is
// IsScreenInUse; req.TakeOver ends the other session.
func (c *Client) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (api.ScreenSession, error) {
	var out api.ScreenSession
	err := c.do(ctx, "POST", machinePath(env, machine)+"/screens", req, &out)
	return out, err
}

// CloseScreen ends a screen session.
func (c *Client) CloseScreen(ctx context.Context, env, machine, id string) error {
	return c.do(ctx, "DELETE", machinePath(env, machine)+"/screens/"+url.PathEscape(id), nil, nil)
}

// DesktopApps lists what a machine's desktop can launch.
func (c *Client) DesktopApps(ctx context.Context, env, machine string) ([]api.DesktopApp, error) {
	out, err := c.FindDesktopApps(ctx, env, machine, "", false, 0)
	return out.Apps, err
}

// FindDesktopApps lists the applications of the machine's menu that match the
// words of query (every word must; empty lists all), and the programs that have
// windows; running leaves out those without a window. limit is 0 for the
// default. Total says how many matched when the guest could search.
func (c *Client) FindDesktopApps(ctx context.Context, env, machine, query string, running bool, limit int) (api.DesktopApps, error) {
	v := url.Values{}
	if query != "" {
		v.Set("q", query)
	}
	if running {
		v.Set("running", "true")
	}
	if limit != 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	var out api.DesktopApps
	p := machinePath(env, machine) + "/desktop/apps"
	if len(v) > 0 {
		p += "?" + v.Encode()
	}
	err := c.do(ctx, "GET", p, nil, &out)
	return out, err
}

// DesktopWindows lists the windows of the machine's desktop with their
// application and order of use. With after (the revision of a list you have)
// the call is held for up to waitMS milliseconds until the list changes.
func (c *Client) DesktopWindows(ctx context.Context, env, machine string, after uint64, waitMS int) (api.DesktopWindows, error) {
	v := url.Values{}
	if after != 0 {
		v.Set("after", strconv.FormatUint(after, 10))
	}
	if waitMS != 0 {
		v.Set("wait_ms", strconv.Itoa(waitMS))
	}
	var out api.DesktopWindows
	p := machinePath(env, machine) + "/desktop/windows"
	if len(v) > 0 {
		p += "?" + v.Encode()
	}
	err := c.do(ctx, "GET", p, nil, &out)
	return out, err
}

// LaunchDesktopApp starts an application on the machine's desktop.
func (c *Client) LaunchDesktopApp(ctx context.Context, env, machine string, req api.DesktopLaunch) error {
	_, err := c.OpenDesktopApp(ctx, env, machine, req)
	return err
}

// OpenDesktopApp starts an application or a command and waits for its window:
// the answer says whether one appeared (see api.DesktopOpened).
func (c *Client) OpenDesktopApp(ctx context.Context, env, machine string, req api.DesktopLaunch) (api.DesktopOpened, error) {
	var out api.DesktopOpened
	err := c.do(ctx, "POST", machinePath(env, machine)+"/desktop/:launch", req, &out)
	return out, err
}

// SwitchDesktopWindow raises a window with its dialogs and gives it the
// keyboard; the answer says what has the keyboard then.
func (c *Client) SwitchDesktopWindow(ctx context.Context, env, machine string, window int) (api.DesktopSwitched, error) {
	var out api.DesktopSwitched
	err := c.do(ctx, "POST", machinePath(env, machine)+"/desktop/:switch", api.DesktopSwitch{Window: window}, &out)
	return out, err
}

// CloseDesktopWindow asks a window to close, as its close button does. waitMS
// is 0 for the default.
func (c *Client) CloseDesktopWindow(ctx context.Context, env, machine string, window, waitMS int) (api.DesktopClosed, error) {
	var out api.DesktopClosed
	err := c.do(ctx, "POST", machinePath(env, machine)+"/desktop/:close", api.DesktopClose{Window: window, WaitMS: waitMS}, &out)
	return out, err
}

// StopDesktop stops the machine's desktop.
func (c *Client) StopDesktop(ctx context.Context, env, machine string) error {
	return c.do(ctx, "POST", machinePath(env, machine)+"/desktop/:stop", nil, nil)
}

// InstallDesktopDeps installs what the machine's desktop is missing (the
// `missing` of its ScreenInfo), as an operation.
func (c *Client) InstallDesktopDeps(ctx context.Context, env, machine string) (*Operation, error) {
	return c.startOp(ctx, "POST", machinePath(env, machine)+"/desktop/:install-deps", nil)
}

// ScreenChannel is one SPICE channel of a screen session: a byte stream whose
// WebSocket messages mean nothing. When it ends, CloseStatus says how.
type ScreenChannel struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	rmu  sync.Mutex
	left []byte

	mu     sync.Mutex
	code   int
	reason string
}

// DialScreenChannel opens one channel of a session. On the web UI listener
// (a client with a login) it does what a browser does: the ticket goes in the
// query, the Origin is the client's own and there is no bearer token. On the
// Unix socket and incusd's proxy there are no tickets and no Origin to check,
// so none are sent.
func (c *Client) DialScreenChannel(ctx context.Context, env, machine string, sess api.ScreenSession) (*ScreenChannel, error) {
	u := c.base + machinePath(env, machine) + "/screens/" + url.PathEscape(sess.ID) + "/channel"
	hdr := http.Header{}
	if c.token != "" {
		u += "?" + url.Values{"ticket": {sess.Ticket}}.Encode()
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
	conn.SetReadLimit(16 << 20)
	cctx, cancel := context.WithCancel(ctx)
	return &ScreenChannel{conn: conn, ctx: cctx, cancel: cancel, code: -1}, nil
}

// Read reads the channel's bytes. At the end it returns io.EOF, and
// CloseStatus has the close code and reason the server gave.
func (s *ScreenChannel) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	for len(s.left) == 0 {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			var ce websocket.CloseError
			if errors.As(err, &ce) {
				s.mu.Lock()
				s.code, s.reason = int(ce.Code), ce.Reason
				s.mu.Unlock()
				return 0, io.EOF
			}
			return 0, err
		}
		if typ == websocket.MessageBinary {
			s.left = data
		}
	}
	n := copy(p, s.left)
	s.left = s.left[n:]
	return n, nil
}

// Write sends bytes to the channel.
func (s *ScreenChannel) Write(p []byte) (int, error) {
	if err := s.conn.Write(s.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseStatus is the close code and reason the server sent, once Read has
// returned io.EOF; the code is -1 before that.
func (s *ScreenChannel) CloseStatus() (code int, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code, s.reason
}

// Close ends the channel.
func (s *ScreenChannel) Close() error {
	s.cancel()
	return s.conn.CloseNow()
}

// SetDesktopKeymap changes the keyboard layout of the machine's running
// desktop and returns the desktop as it is now.
func (c *Client) SetDesktopKeymap(ctx context.Context, env, machine, keymap string) (api.ScreenInfo, error) {
	var out api.ScreenInfo
	err := c.do(ctx, "POST", machinePath(env, machine)+"/desktop/:keymap", api.DesktopKeymapRequest{Keymap: keymap}, &out)
	return out, err
}

// KeyboardLayouts lists the keyboard layouts a desktop can have
// (GET /keyboard-layouts).
func (c *Client) KeyboardLayouts(ctx context.Context) ([]api.KeyboardLayout, error) {
	var out api.KeyboardLayoutList
	if err := c.do(ctx, "GET", "/keyboard-layouts", nil, &out); err != nil {
		return nil, err
	}
	return out.Layouts, nil
}

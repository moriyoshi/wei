package narrow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Client talks to the narrow socket.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient returns a client of the socket at path.
func NewClient(socket string) *Client {
	return &Client{socket: socket, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns: 2,
	}}}
}

// RefusedError is an answer of the socket that says no, with its reason.
type RefusedError struct {
	Status  int
	Message string
	Field   string
}

func (e *RefusedError) Error() string { return e.Message }

func refusal(status int, body io.Reader) error {
	var b errBody
	data, _ := io.ReadAll(io.LimitReader(body, 64<<10))
	if json.Unmarshal(data, &b) != nil || b.Error == "" {
		b.Error = fmt.Sprintf("the daemon answered %d", status)
	}
	return &RefusedError{Status: status, Message: b.Error, Field: b.Field}
}

// Listing is the answer of GET /machines.
type Listing struct {
	Machines []MachineInfo `json:"machines"`
	EnvKeys  []EnvKeyInfo  `json:"env_keys"`
}

// List returns the enabled machines.
func (c *Client) List(ctx context.Context) ([]MachineInfo, error) {
	l, err := c.Listing(ctx)
	return l.Machines, err
}

// Listing returns the enabled machines and the environments that have a key of their own.
func (c *Client) Listing(ctx context.Context) (Listing, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://narrow/machines", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return Listing{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Listing{}, refusal(resp.StatusCode, resp.Body)
	}
	var out Listing
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return Listing{}, err
	}
	return out, nil
}

// PendingKeys returns the auth keys that wait to be kept.
func (c *Client) PendingKeys(ctx context.Context) ([]PendingKey, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://narrow/env-keys/pending", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, refusal(resp.StatusCode, resp.Body)
	}
	var out struct {
		Keys []PendingKey `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out.Keys, nil
}

// KeyStored tells the daemon that a pending key was kept (problem empty) or could not be.
func (c *Client) KeyStored(ctx context.Context, env, id, problem string) error {
	b, _ := json.Marshal(KeyStoredRequest{ID: id, Problem: problem})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, "http://narrow/env-keys/"+url.PathEscape(env)+"/stored", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return refusal(resp.StatusCode, resp.Body)
	}
	return nil
}

// PutStatus tells the daemon how the devices are doing.
func (c *Client) PutStatus(ctx context.Context, rep StatusReport) error {
	if rep.Machines == nil {
		rep.Machines = []MachineStatus{}
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, "http://narrow/status", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return refusal(resp.StatusCode, resp.Body)
	}
	return nil
}

// SessionRequest says what to run.
type SessionRequest struct {
	User string
	// Cmd is a command line; empty with PTY set means the login shell.
	Cmd        string
	PTY        bool
	Cols, Rows int
}

// Session is an open session: a shell or one command.
type Session struct {
	conn *websocket.Conn
	ctx  context.Context
	wmu  sync.Mutex
}

// OpenSession starts a session. A refusal is a *RefusedError.
func (c *Client) OpenSession(ctx context.Context, env, machine string, r SessionRequest) (*Session, error) {
	q := url.Values{}
	q.Set("user", r.User)
	if r.Cmd != "" {
		q.Set("cmd", r.Cmd)
	}
	if r.PTY {
		q.Set("pty", "1")
		q.Set("cols", strconv.Itoa(max(r.Cols, 1)))
		q.Set("rows", strconv.Itoa(max(r.Rows, 1)))
	}
	u := "http://narrow/machines/" + url.PathEscape(env) + "/" + url.PathEscape(machine) + "/session?" + q.Encode()
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.http})
	if err != nil {
		if resp != nil {
			return nil, refusal(resp.StatusCode, resp.Body)
		}
		return nil, err
	}
	conn.SetReadLimit(MaxFrame + 16)
	return &Session{conn: conn, ctx: ctx}, nil
}

func (s *Session) send(typ byte, p []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.conn.Write(s.ctx, websocket.MessageBinary, append([]byte{typ}, p...))
}

// Stdin sends input (split to the frame limit).
func (s *Session) Stdin(p []byte) error {
	for off := 0; off < len(p); off += MaxFrame {
		if err := s.send(FrameStdin, p[off:min(off+MaxFrame, len(p))]); err != nil {
			return err
		}
	}
	return nil
}

// CloseStdin passes the end of the input on.
func (s *Session) CloseStdin() error { return s.send(FrameStdinEOF, nil) }

// Resize sets the terminal's size.
func (s *Session) Resize(cols, rows int) error {
	var b [4]byte
	binary.BigEndian.PutUint16(b[:], uint16(cols))
	binary.BigEndian.PutUint16(b[2:], uint16(rows))
	return s.send(FrameResize, b[:])
}

// Signal sends a signal number to the command.
func (s *Session) Signal(n int) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n))
	return s.send(FrameSignal, b[:])
}

// Recv returns the next frame from the daemon: FrameStdout, FrameStderr or
// FrameExit (whose payload is the status; see ExitCode). io.EOF after the
// session ended normally.
func (s *Session) Recv() (byte, []byte, error) {
	_, data, err := s.conn.Read(s.ctx)
	if err != nil {
		switch websocket.CloseStatus(err) {
		case websocket.StatusNormalClosure, websocket.StatusGoingAway:
			return 0, nil, io.EOF
		}
		return 0, nil, err
	}
	if len(data) == 0 {
		return 0, nil, errors.New("empty frame")
	}
	return data[0], data[1:], nil
}

// ExitCode decodes a FrameExit payload.
func ExitCode(p []byte) int {
	if len(p) != 4 {
		return 255
	}
	return int(int32(binary.BigEndian.Uint32(p)))
}

// Close ends the session.
func (s *Session) Close() { _ = s.conn.CloseNow() }

// Connect opens a TCP connection to an enabled port of a machine. The conn
// supports CloseWrite.
func (c *Client) Connect(ctx context.Context, env, machine string, port int) (net.Conn, error) {
	return c.upgrade(ctx, "/machines/"+url.PathEscape(env)+"/"+url.PathEscape(machine)+"/ports/"+strconv.Itoa(port))
}

// ConnectFunnel opens the connection of a visitor of a Funnel rule: to the machine port that the person's rule names for the device's public
// port. The program names the public port only. The conn supports CloseWrite.
func (c *Client) ConnectFunnel(ctx context.Context, env, machine string, public int) (net.Conn, error) {
	return c.upgrade(ctx, "/machines/"+url.PathEscape(env)+"/"+url.PathEscape(machine)+"/funnel/"+strconv.Itoa(public))
}

func (c *Client) upgrade(ctx context.Context, path string) (net.Conn, error) {
	var d net.Dialer
	raw, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	} else {
		_ = raw.SetDeadline(time.Now().Add(30 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	fmt.Fprintf(raw, "GET %s HTTP/1.1\r\nHost: narrow\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n", path)
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer raw.Close()
		return nil, refusal(resp.StatusCode, resp.Body)
	}
	_ = raw.SetDeadline(time.Time{})
	return &upgraded{UnixConn: raw.(*net.UnixConn), r: br}, nil
}

// upgraded is the socket after the 101, with what the reader already took.
type upgraded struct {
	*net.UnixConn
	r *bufio.Reader
}

func (u *upgraded) Read(p []byte) (int, error) { return u.r.Read(p) }

// OpenLink gives a machine its network link and opens the stream of its
// packets (frames of package netframe, both ways). The machine's rule must allow
// it. A newer stream for the same machine replaces an older one. A refusal is a
// *RefusedError.
func (c *Client) OpenLink(ctx context.Context, env, machine string, lr LinkRequest) (net.Conn, error) {
	conn, _, err := c.OpenLinkInfo(ctx, env, machine, lr)
	return conn, err
}

// LinkInfo is what the daemon says about the link it made, besides the stream.
type LinkInfo struct {
	// DNS says how names were set up in the machine ("systemd-resolved", or why not).
	DNS string
	// Warnings are what the agent had to say.
	Warnings string
}

// OpenLinkInfo is OpenLink that also returns what the daemon said about the link.
func (c *Client) OpenLinkInfo(ctx context.Context, env, machine string, lr LinkRequest) (net.Conn, LinkInfo, error) {
	conn, info, err := c.openLink(ctx, env, machine, lr)
	return conn, info, err
}

func (c *Client) openLink(ctx context.Context, env, machine string, lr LinkRequest) (net.Conn, LinkInfo, error) {
	body, _ := json.Marshal(lr)
	var d net.Dialer
	raw, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, LinkInfo{}, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	} else {
		_ = raw.SetDeadline(time.Now().Add(60 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	fmt.Fprintf(raw, "POST /machines/%s/%s/link HTTP/1.1\r\nHost: narrow\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		url.PathEscape(env), url.PathEscape(machine), len(body), body)
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		raw.Close()
		return nil, LinkInfo{}, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer raw.Close()
		return nil, LinkInfo{}, refusal(resp.StatusCode, resp.Body)
	}
	_ = raw.SetDeadline(time.Time{})
	return &upgraded{UnixConn: raw.(*net.UnixConn), r: br}, LinkInfo{DNS: resp.Header.Get("Link-DNS"), Warnings: resp.Header.Get("Link-Warnings")}, nil
}

// RemoveLink takes a machine's link away.
func (c *Client) RemoveLink(ctx context.Context, env, machine string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, "http://narrow/machines/"+url.PathEscape(env)+"/"+url.PathEscape(machine)+"/link", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return refusal(resp.StatusCode, resp.Body)
	}
	return nil
}

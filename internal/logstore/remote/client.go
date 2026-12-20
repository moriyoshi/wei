package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Status is how the connection to the store program is.
type Status struct {
	Up bool
	// Since is when it came up, or went down.
	Since time.Time
	// Err is why the last try failed (empty when up).
	Err string
	// Server is what the program said of itself in its hello.
	Server Hello
	// Retries counts the tries since it went down.
	Retries int
}

// Client is a logstore.Store that talks to a Server. It connects when it is first used, and again, with
// a growing wait (1 s up to 30 s), after the connection broke: until then every call gives ErrUnavailable
// at once, so the daemon is not held up by a store that is down. Status says how it is.
type Client struct {
	path        string
	dialTimeout time.Duration

	mu      sync.Mutex
	conn    net.Conn
	wmu     sync.Mutex
	pending map[uint64]chan Response
	nextID  uint64
	closed  bool
	st      Status
	retryAt time.Time
	backoff time.Duration
}

// NewClient makes a client of the socket at path. It does not connect yet.
func NewClient(path string) *Client {
	return &Client{path: path, dialTimeout: 2 * time.Second, pending: map[uint64]chan Response{}, st: Status{Since: time.Now()}}
}

var _ logstore.Store = (*Client)(nil)

// Status says whether the store program is reachable.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *Client) down(err error) {
	// c.mu held
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	if c.st.Up || c.st.Since.IsZero() {
		c.st = Status{Since: time.Now()}
		c.backoff = 0
	}
	c.st.Up = false
	c.st.Err = err.Error()
	c.st.Retries++
	c.backoff = min(max(c.backoff*2, time.Second), 30*time.Second)
	c.retryAt = time.Now().Add(c.backoff)
	for id, ch := range c.pending {
		ch <- Response{ID: id, Err: &WireError{Code: CodeInternal, Msg: "connection lost"}}
		delete(c.pending, id)
	}
}

// connect makes sure there is a connection, or says why not.
func (c *Client) connect(ctx context.Context) (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, logstore.ErrClosed
	}
	if c.conn != nil {
		return c.conn, nil
	}
	if time.Now().Before(c.retryAt) {
		return nil, fmt.Errorf("%w (%s)", ErrUnavailable, c.st.Err)
	}
	d := net.Dialer{Timeout: c.dialTimeout}
	conn, err := d.DialContext(ctx, "unix", c.path)
	if err == nil {
		err = c.hello(conn)
		if err != nil {
			_ = conn.Close()
		}
	}
	if err != nil {
		c.down(err)
		return nil, fmt.Errorf("%w (%v)", ErrUnavailable, err)
	}
	c.conn = conn
	c.st.Up, c.st.Since, c.st.Err, c.st.Retries = true, time.Now(), "", 0
	go c.read(conn)
	return conn, nil
}

func (c *Client) hello(conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(c.dialTimeout))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	p, _ := json.Marshal(Hello{Proto: ProtocolVersion, Client: "weid"})
	if err := writeFrame(conn, Request{ID: 1, Op: OpHello, Params: p}); err != nil {
		return err
	}
	var r Response
	if err := readFrame(conn, &r); err != nil {
		return err
	}
	if r.Err != nil {
		return r.Err
	}
	var h Hello
	if err := json.Unmarshal(r.Result, &h); err != nil {
		return err
	}
	if h.Proto != ProtocolVersion {
		return fmt.Errorf("the store program speaks protocol %d, this is %d", h.Proto, ProtocolVersion)
	}
	c.st.Server = h
	return nil
}

func (c *Client) read(conn net.Conn) {
	for {
		var r Response
		if err := readFrame(conn, &r); err != nil {
			c.mu.Lock()
			if c.conn == conn {
				c.down(err)
			}
			c.mu.Unlock()
			return
		}
		c.mu.Lock()
		ch := c.pending[r.ID]
		delete(c.pending, r.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
}

// call sends a request and waits for its answer. When ctx ends first, the server is told to stop the work.
func (c *Client) call(ctx context.Context, op string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan Response, 1)
	c.mu.Lock()
	c.nextID++
	id := c.nextID + 1 // 1 is the hello
	c.pending[id] = ch
	c.mu.Unlock()
	c.wmu.Lock()
	err = writeFrame(conn, Request{ID: id, Op: op, Params: pb})
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		var we *WireError
		if !errors.As(err, &we) && c.conn == conn {
			c.down(err)
		}
		c.mu.Unlock()
		if errors.As(err, &we) {
			return we
		}
		return fmt.Errorf("%w (%v)", ErrUnavailable, err)
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			if r.Err.Code == CodeInternal && r.Err.Msg == "connection lost" {
				return ErrUnavailable
			}
			return fromWire(r.Err)
		}
		if result != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, result)
		}
		return nil
	case <-ctx.Done():
		cp, _ := json.Marshal(cancelParams{ID: id})
		c.wmu.Lock()
		_ = writeFrame(conn, Request{Op: OpCancel, Params: cp})
		c.wmu.Unlock()
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Append implements logstore.Store.
func (c *Client) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	var r appendResult
	if err := c.call(ctx, OpAppend, appendParams{Key: k, Records: recs, CP: cp}, &r); err != nil {
		return nil, 0, err
	}
	return r.Kept, r.NotKept, nil
}

// Checkpoint implements logstore.Store.
func (c *Client) Checkpoint(ctx context.Context, k logstore.Key) (logstore.Checkpoint, bool, error) {
	var r checkpointResult
	if err := c.call(ctx, OpCheckpoint, keyParams{k}, &r); err != nil {
		return logstore.Checkpoint{}, false, err
	}
	return r.CP, r.OK, nil
}

// Query implements logstore.Store.
func (c *Client) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	var p logstore.Page
	err := c.call(ctx, OpQuery, queryParams{k, q}, &p)
	return p, err
}

// DeleteMachine implements logstore.Store.
func (c *Client) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	var d logstore.Deleted
	err := c.call(ctx, OpDelete, keyParams{k}, &d)
	return d, err
}

// MachineUsage implements logstore.Store.
func (c *Client) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	var u logstore.MachineUsage
	err := c.call(ctx, OpMachineUse, keyParams{k}, &u)
	return u, err
}

// Usage implements logstore.Store.
func (c *Client) Usage(ctx context.Context) (api.LogStoreUsage, error) {
	var u api.LogStoreUsage
	err := c.call(ctx, OpUsage, struct{}{}, &u)
	return u, err
}

// Problems lists what the store program found damaged and set aside.
func (c *Client) Problems(ctx context.Context) ([]Problem, error) {
	var p []Problem
	err := c.call(ctx, OpProblems, struct{}{}, &p)
	return p, err
}

// Close closes the connection; the program goes on. Later calls give ErrClosed.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	for id, ch := range c.pending {
		ch <- Response{ID: id, Err: &WireError{Code: CodeClosed, Msg: logstore.ErrClosed.Error()}}
		delete(c.pending, id)
	}
	return nil
}

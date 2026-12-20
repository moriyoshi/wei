package obihost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// Controller is what the daemon asks of the helper. Client is the real one; Fake stands in for it in tests.
type Controller interface {
	// Sync gives the helper the whole set to run and renews its lease; it returns the status of each.
	Sync(ctx context.Context, want []Instance, lease time.Duration) (Response, error)
	// Support says why this computer can't run OBI for containers, "" when it can; an error when the helper can't be reached.
	Support(ctx context.Context) (Response, error)
	// Stop stops every OBI now.
	Stop(ctx context.Context) error
}

// Client talks to the helper over its socket.
type Client struct {
	Socket  string
	Timeout time.Duration
}

// NewClient returns a client of the helper listening at socket (empty: DefaultSocket).
func NewClient(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket
	}
	return &Client{Socket: socket}
}

// ErrUnreachable wraps what happens when the helper's socket can't be used.
var ErrUnreachable = errors.New("the helper wei-obi can't be reached")

func (c *Client) do(ctx context.Context, r Request) (Response, error) {
	to := c.Timeout
	if to <= 0 {
		to = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return Response{}, fmt.Errorf("%w at %s (install the wei-obi package, or start wei-obi.service): %v", ErrUnreachable, c.Socket, err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	b, _ := json.Marshal(r)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return Response{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	line, err := bufio.NewReaderSize(conn, 1<<20).ReadBytes('\n')
	if err != nil {
		return Response{}, fmt.Errorf("wei-obi did not answer: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, fmt.Errorf("wei-obi answered something else: %w", err)
	}
	return resp, nil
}

// Sync implements Controller. A refusal by the helper is in Response.Error (with Response.Support when the computer can't).
func (c *Client) Sync(ctx context.Context, want []Instance, lease time.Duration) (Response, error) {
	return c.do(ctx, Request{Op: OpSync, Instances: want, LeaseSeconds: int(lease / time.Second)})
}

// Support implements Controller.
func (c *Client) Support(ctx context.Context) (Response, error) {
	return c.do(ctx, Request{Op: OpSupport})
}

// Stop implements Controller.
func (c *Client) Stop(ctx context.Context) error {
	resp, err := c.do(ctx, Request{Op: OpStop})
	if err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

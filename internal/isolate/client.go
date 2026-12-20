package isolate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// Client talks to the program over its socket. It implements Controller.
type Client struct {
	Socket string
	// Timeout of one request (default 15 s).
	Timeout time.Duration
}

// NewClient returns a client of the program listening at socket (empty: DefaultSocket).
func NewClient(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket
	}
	return &Client{Socket: socket}
}

func (c *Client) do(ctx context.Context, r Request) (Response, error) {
	to := c.Timeout
	if to <= 0 {
		to = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return Response{}, fmt.Errorf("the program that isolates networks (wei-isolate) can't be reached at %s: %w", c.Socket, err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	b, _ := json.Marshal(r)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return Response{}, err
	}
	line, err := bufio.NewReaderSize(conn, 1<<20).ReadBytes('\n')
	if err != nil {
		return Response{}, fmt.Errorf("wei-isolate did not answer: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, fmt.Errorf("wei-isolate answered something else: %w", err)
	}
	return resp, nil
}

func (c *Client) call(ctx context.Context, r Request) error {
	resp, err := c.do(ctx, r)
	if err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

// Add implements Controller.
func (c *Client) Add(ctx context.Context, bridge string) error {
	return c.call(ctx, Request{Op: "add", Bridge: bridge})
}

// Remove implements Controller.
func (c *Client) Remove(ctx context.Context, bridge string) error {
	return c.call(ctx, Request{Op: "remove", Bridge: bridge})
}

// Verify implements Controller.
func (c *Client) Verify(ctx context.Context, bridge string) error {
	return c.call(ctx, Request{Op: "check", Bridge: bridge})
}

// Transparent implements Controller.
func (c *Client) Transparent(ctx context.Context, bridge string, t *Transparent) error {
	return c.call(ctx, Request{Op: "transparent", Bridge: bridge, Transparent: t})
}

// Features implements Controller.
func (c *Client) Features(ctx context.Context) (Features, error) {
	resp, err := c.do(ctx, Request{Op: "features"})
	if err != nil {
		return Features{}, err
	}
	if !resp.OK {
		return Features{}, errors.New(resp.Error)
	}
	if resp.Features == nil {
		return Features{}, errors.New("wei-isolate answered without saying what the kernel can do (an older version of it?)")
	}
	return *resp.Features, nil
}

// Ports implements Controller.
func (c *Client) Ports(ctx context.Context, bridge string, ports []Port) error {
	return c.call(ctx, Request{Op: "ports", Bridge: bridge, Ports: ports})
}

// Routed implements Controller.
func (c *Client) Routed(ctx context.Context, bridge string, r *Routed) error {
	return c.call(ctx, Request{Op: "routed", Bridge: bridge, Routed: r})
}

// Stats implements Controller.
func (c *Client) Stats(ctx context.Context, bridge string) (*Stats, error) {
	resp, err := c.do(ctx, Request{Op: "stats", Bridge: bridge})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	if resp.Stats == nil {
		return nil, errors.New("wei-isolate answered without counters (an older version of it?)")
	}
	return resp.Stats, nil
}

// Denied implements Controller.
func (c *Client) Denied(ctx context.Context, bridge string) (*Denied, error) {
	resp, err := c.do(ctx, Request{Op: "denied", Bridge: bridge})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	if resp.Denied == nil {
		return nil, errors.New("wei-isolate answered without the list of what was denied (an older version of it?)")
	}
	return resp.Denied, nil
}

// VerifyPort implements Controller.
func (c *Client) VerifyPort(ctx context.Context, bridge, port string) error {
	return c.call(ctx, Request{Op: "checkport", Bridge: bridge, Name: port})
}

// List returns the bridges the program holds.
func (c *Client) List(ctx context.Context) ([]string, error) {
	resp, err := c.do(ctx, Request{Op: "list"})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	return resp.Bridges, nil
}

var _ Controller = (*Client)(nil)

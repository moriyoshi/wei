package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Transport carries one request to the program that holds the store and brings back its answer. An error is the transport's (the program is not
// running, the call was refused, the body was not an answer): the answer's own errors are in Response.Err. The daemon's transport is a call to the
// plugin's `store` endpoint (internal/logstore/pluginstore); a test's is Local.
type Transport func(ctx context.Context, req Request) (Response, error)

// Local is the transport that hands each request straight to s, through the same JSON that a call to the plugin would go through.
func Local(s *Server) Transport {
	return func(ctx context.Context, req Request) (Response, error) {
		b, err := json.Marshal(req)
		if err != nil {
			return Response{}, err
		}
		var in Request
		if err := json.Unmarshal(b, &in); err != nil {
			return Response{}, err
		}
		out, err := json.Marshal(s.Handle(ctx, in))
		if err != nil {
			return Response{}, err
		}
		var resp Response
		return resp, json.Unmarshal(out, &resp)
	}
}

// Client is a logstore.Store (and logstore.Telemetry) that makes each call a request of the protocol.
type Client struct {
	do     Transport
	closed atomic.Bool
}

// NewClient makes a client over a transport.
func NewClient(do Transport) *Client { return &Client{do: do} }

var _ logstore.Store = (*Client)(nil)

// call sends a request and decodes its answer into result (nil when there is none to keep).
func (c *Client) call(ctx context.Context, op string, params, result any) error {
	if c.closed.Load() {
		return logstore.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if len(pb) > MaxFrame {
		return &WireError{Code: CodeTooLarge, Msg: fmt.Sprintf("%d bytes is more than the %d of a request", len(pb), MaxFrame)}
	}
	r, err := c.do(ctx, Request{ID: 1, Op: op, Params: pb})
	if err != nil {
		return err
	}
	if r.Err != nil {
		return fromWire(r.Err)
	}
	if result != nil && len(r.Result) > 0 {
		return json.Unmarshal(r.Result, result)
	}
	return nil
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

// Close makes later calls give ErrClosed; the program and the transport belong to whoever made them.
func (c *Client) Close() error {
	c.closed.Store(true)
	return nil
}

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"

	"github.com/moriyoshi/wei/api"
)

// FollowOperation delivers an operation's events to fn, from the first one,
// until its `done` event, and returns the final operation. Connections that
// drop are resumed with Last-Event-ID, so fn sees each event exactly once and
// in order. A nil fn just waits.
func (c *Client) FollowOperation(ctx context.Context, id string, fn func(api.OperationEvent) error) (api.Operation, error) {
	path := "/operations/" + url.PathEscape(id) + "/events"
	var lastID int64
	failures := 0
	for {
		delivered, final, err := c.followOnce(ctx, path, &lastID, fn)
		if final != nil {
			return *final, nil
		}
		var cbErr *callbackError
		if errors.As(err, &cbErr) {
			return api.Operation{}, cbErr.err
		}
		if err != nil && (ctx.Err() != nil || !retryable(err)) {
			return api.Operation{}, err
		}
		if delivered {
			failures = 0
		}
		failures++
		if failures > c.retry.MaxAttempts {
			if err == nil {
				err = errStreamEnded
			}
			return api.Operation{}, err
		}
		if err := sleep(ctx, c.retry.delay(failures)); err != nil {
			return api.Operation{}, err
		}
	}
}

// callbackError marks an error returned by the caller's function, which must
// end following rather than trigger a reconnect.
type callbackError struct{ err error }

func (e *callbackError) Error() string { return e.err.Error() }

func (c *Client) followOnce(ctx context.Context, path string, lastID *int64, fn func(api.OperationEvent) error) (delivered bool, final *api.Operation, err error) {
	last := ""
	if *lastID > 0 {
		last = strconv.FormatInt(*lastID, 10)
	}
	resp, err := c.openStream(ctx, path, last)
	if err != nil {
		return false, nil, err
	}
	defer resp.Body.Close()
	rd := newSSEReader(resp.Body)
	for {
		ev, err := rd.next()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				err = nil // dropped without a done event: reconnect
			}
			return delivered, nil, err
		}
		id, perr := strconv.ParseInt(ev.ID, 10, 64)
		if perr != nil || id <= *lastID {
			continue // not ours, or already delivered before a reconnect
		}
		var body api.OperationEvent
		if err := json.Unmarshal([]byte(ev.Data), &body); err != nil {
			return delivered, nil, err
		}
		*lastID = id
		delivered = true
		if fn != nil {
			if err := fn(body); err != nil {
				return delivered, nil, &callbackError{err}
			}
		}
		if body.Kind == api.EventDone && body.Operation != nil {
			return delivered, body.Operation, nil
		}
	}
}

// StateWatcher follows GET /events. It reconnects by itself; after a
// reconnect the next event is a fresh `snapshot`, so the caller can rebuild
// its view from whatever it receives.
type StateWatcher struct {
	c      *Client
	ctx    context.Context
	cancel context.CancelFunc

	body io.Closer
	rd   *sseReader
}

// WatchState starts following live state. Close it when done.
func (c *Client) WatchState(ctx context.Context) *StateWatcher {
	ctx, cancel := context.WithCancel(ctx)
	return &StateWatcher{c: c, ctx: ctx, cancel: cancel}
}

// Close stops the watcher.
func (w *StateWatcher) Close() {
	w.cancel()
	if w.body != nil {
		w.body.Close()
	}
}

// Next returns the next state event, connecting or reconnecting as needed.
func (w *StateWatcher) Next() (api.StateEvent, error) {
	failures := 0
	for {
		if w.rd == nil {
			resp, err := w.c.openStream(w.ctx, "/events", "")
			if err != nil {
				if w.ctx.Err() != nil || !retryable(err) {
					return api.StateEvent{}, err
				}
				failures++
				if failures > w.c.retry.MaxAttempts {
					return api.StateEvent{}, err
				}
				if err := sleep(w.ctx, w.c.retry.delay(failures)); err != nil {
					return api.StateEvent{}, err
				}
				continue
			}
			w.body, w.rd = resp.Body, newSSEReader(resp.Body)
		}
		ev, err := w.rd.next()
		if err == nil {
			var se api.StateEvent
			if err := json.Unmarshal([]byte(ev.Data), &se); err != nil {
				return api.StateEvent{}, err
			}
			return se, nil
		}
		w.body.Close()
		w.body, w.rd = nil, nil
		if w.ctx.Err() != nil {
			return api.StateEvent{}, w.ctx.Err()
		}
		failures++
		if failures > w.c.retry.MaxAttempts {
			return api.StateEvent{}, err
		}
		if err := sleep(w.ctx, w.c.retry.delay(failures)); err != nil {
			return api.StateEvent{}, err
		}
	}
}

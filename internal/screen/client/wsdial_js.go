//go:build js

package client

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"syscall/js"
)

// maxQueued bounds the bytes received but not yet read: browsers give a
// WebSocket no backpressure, so a runaway server is cut off.
const maxQueued = 128 << 20

// WSDialer returns a DialFunc that opens one browser WebSocket per channel
// to url, which may be relative to the page (the ticket is part of it).
// The daemon takes the channel from the link message, so nothing else is in
// the URL. origin is unused: the browser sets Origin.
//
// It talks to the browser's WebSocket directly, so that the wasm file does
// not carry net/http and crypto/tls.
func WSDialer(rawURL, origin string) DialFunc {
	return func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
		u := js.Global().Get("URL").New(rawURL, js.Global().Get("location").Get("href"))
		switch u.Get("protocol").String() {
		case "https:", "wss:":
			u.Set("protocol", "wss:")
		case "http:", "ws:":
			u.Set("protocol", "ws:")
		default:
			return nil, errors.New("the screen URL must be http or https")
		}
		url := u.Call("toString").String()
		c := &jsConn{ws: js.Global().Get("WebSocket").New(url), ready: make(chan struct{}), wake: make(chan struct{}, 1)}
		c.ws.Set("binaryType", "arraybuffer")
		c.on("open", func(js.Value) { close(c.ready) })
		c.on("message", func(ev js.Value) {
			var at int64
			if a := c.arrivals.Load(); a != nil {
				at = a.Now() // before the copy: the time the browser delivered it
			}
			arr := js.Global().Get("Uint8Array").New(ev.Get("data"))
			b := make([]byte, arr.Get("length").Int())
			js.CopyBytesToGo(b, arr)
			c.mu.Lock()
			c.queued += len(b)
			over := c.queued > maxQueued
			if !over {
				c.queue = append(c.queue, b)
			}
			c.mu.Unlock()
			if over {
				c.fail(errors.New("receive queue overflow"))
				return
			}
			if a := c.arrivals.Load(); a != nil {
				a.Arrive(at, len(b))
			}
			c.signal()
		})
		c.on("close", func(ev js.Value) {
			c.fail(&CloseError{Code: ev.Get("code").Int(), Reason: ev.Get("reason").String()})
		})
		c.on("error", func(ev js.Value) { c.fail(errors.New("websocket error")) })
		select {
		case <-c.ready:
			return c, nil
		case <-c.dead():
			c.Close()
			var ce *CloseError
			if errors.As(c.err, &ce) && ce.Reason != "" {
				return nil, c.err
			}
			return nil, errors.New("the server did not accept the connection (the session may have ended, or its ticket expired)")
		case <-ctx.Done():
			c.Close()
			return nil, ctx.Err()
		}
	}
}

type jsConn struct {
	arrivals atomic.Pointer[Arrivals]
	ws       js.Value
	ready    chan struct{}
	wake     chan struct{}

	mu     sync.Mutex
	queue  [][]byte
	queued int
	cur    []byte
	err    error
	done   chan struct{}
	funcs  []js.Func
}

// SetArrivals makes the connection stamp each message it receives (ArrivalSetter).
func (c *jsConn) SetArrivals(a *Arrivals) { c.arrivals.Store(a) }

func (c *jsConn) dead() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done == nil {
		c.done = make(chan struct{})
	}
	return c.done
}

func (c *jsConn) on(name string, f func(ev js.Value)) {
	jf := js.FuncOf(func(_ js.Value, a []js.Value) any { f(a[0]); return nil })
	c.funcs = append(c.funcs, jf)
	c.ws.Call("addEventListener", name, jf)
}

func (c *jsConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *jsConn) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
		if c.done == nil {
			c.done = make(chan struct{})
		}
		close(c.done)
	}
	c.mu.Unlock()
	c.signal()
}

func (c *jsConn) Read(p []byte) (int, error) {
	for {
		c.mu.Lock()
		if len(c.cur) == 0 && len(c.queue) > 0 {
			c.cur = c.queue[0]
			c.queue[0] = nil
			c.queue = c.queue[1:]
			c.queued -= len(c.cur)
		}
		if len(c.cur) > 0 {
			n := copy(p, c.cur)
			c.cur = c.cur[n:]
			c.mu.Unlock()
			return n, nil
		}
		err := c.err
		c.mu.Unlock()
		if err != nil {
			return 0, err
		}
		<-c.wake
	}
}

func (c *jsConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	arr := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(arr, p)
	c.ws.Call("send", arr)
	return len(p), nil
}

func (c *jsConn) Close() error {
	c.fail(io.ErrClosedPipe)
	c.ws.Call("close")
	return nil
}

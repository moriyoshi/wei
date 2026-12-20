//go:build !js

package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/coder/websocket"
)

// WSDialer returns a DialFunc that opens one WebSocket per channel to
// rawURL (http, https, ws or wss; the ticket is part of it). Natively
// origin is sent as the Origin header if it is not empty; in the browser the
// browser sets it.
func WSDialer(rawURL, origin string) DialFunc {
	return func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		switch u.Scheme {
		case "https", "wss":
			u.Scheme = "wss"
		case "http", "ws":
			u.Scheme = "ws"
		default:
			return nil, errors.New("the screen URL must be http or https")
		}
		opts := &websocket.DialOptions{CompressionMode: websocket.CompressionDisabled}
		if origin != "" {
			opts.HTTPHeader = http.Header{"Origin": {origin}}
		}
		c, _, err := websocket.Dial(ctx, u.String(), opts)
		if err != nil {
			return nil, err
		}
		c.SetReadLimit(16 << 20)
		return &nativeConn{c: c}, nil
	}
}

// nativeConn is a byte stream over WebSocket messages that reports the
// close code and reason of the other end.
type nativeConn struct {
	c *websocket.Conn
	r io.Reader
}

func (n *nativeConn) Read(p []byte) (int, error) {
	for {
		if n.r == nil {
			_, r, err := n.c.Reader(context.Background())
			if err != nil {
				return 0, closeErr(err)
			}
			n.r = r
		}
		k, err := n.r.Read(p)
		if err == io.EOF {
			n.r = nil
			if k > 0 {
				return k, nil
			}
			continue
		}
		if err != nil {
			return k, closeErr(err)
		}
		return k, nil
	}
}

func closeErr(err error) error {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return &CloseError{Code: int(ce.Code), Reason: ce.Reason}
	}
	return err
}

func (n *nativeConn) Write(p []byte) (int, error) {
	if err := n.c.Write(context.Background(), websocket.MessageBinary, p); err != nil {
		return 0, closeErr(err)
	}
	return len(p), nil
}

func (n *nativeConn) Close() error { return n.c.CloseNow() }

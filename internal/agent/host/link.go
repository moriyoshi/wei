package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// SetLink makes the machine's link interface as cfg says, or changes it
// (api/link.go). A machine that can't have it is refused with ErrLinkUnsupported.
func (c *Client) SetLink(ctx context.Context, cfg api.LinkConfig) (*api.LinkStatus, error) {
	var in api.LinkStatus
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", api.PathLink, nil, cfg, &in); err != nil {
		return nil, err
	}
	return &in, nil
}

// LinkStatus says what the machine's link is.
func (c *Client) LinkStatus(ctx context.Context) (*api.LinkStatus, error) {
	var in api.LinkStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathLink, nil, nil, &in); err != nil {
		return nil, err
	}
	return &in, nil
}

// RemoveLink takes the link interface away and makes the agent forget it. It
// is not an error if there was none.
func (c *Client) RemoveLink(ctx context.Context) error {
	return c.do(ctx, c.opts.CallTimeout, "DELETE", api.PathLink, nil, nil, nil)
}

// linkConn is the host's end of a link stream: the bytes after the upgrade,
// including any that came with the answer.
type linkConn struct {
	net.Conn
	r io.Reader
}

func (l *linkConn) Read(p []byte) (int, error) { return l.r.Read(p) }

// DialLink opens the stream of packets of the machine's link, over the
// machine's session (which it starts if there is none). What is carried on it
// is frames of package netframe, both ways. A newer stream replaces an older
// one in the machine. The link must have been made with SetLink.
func (c *Client) DialLink(ctx context.Context) (net.Conn, error) {
	lay, err := c.Layout(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := c.dialMux(ctx, api.MuxTargetAPI)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(c.opts.CallTimeout))
	req, _ := http.NewRequest("GET", "http://agent"+api.PathLinkStream, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", lay.LinkUpgradeFor())
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: opening the link: %v", ErrUnreachable, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: opening the link: %v", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: the agent in the machine has no link", ErrAgentTooOld)
		}
		return nil, remoteError(resp)
	}
	_ = conn.SetDeadline(time.Time{})
	return &linkConn{Conn: conn, r: br}, nil
}

var _ = errors.New
var _ = json.Marshal

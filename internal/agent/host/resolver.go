package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ErrResolverUnsupported is the answer of a machine that can't have the resolver (a Windows machine that is not isolated, which needs NRPT: phase 5b).
var ErrResolverUnsupported = errors.New("the machine can't have the resolver")

func resolverErr(err error) error {
	var re *RemoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == http.StatusNotFound:
			return fmt.Errorf("%w: the agent in the machine has no resolver/1", ErrAgentTooOld)
		case re.Code == api.CodeUnsupported:
			return fmt.Errorf("%w: %s", ErrResolverUnsupported, re.Message)
		}
	}
	return err
}

// SetResolver sets the machine's resolver up as cfg says, or changes it (api/resolver.go). The agent points the machine's resolution at it, so
// the call takes as long as that does (a restart of systemd-resolved, and a lookup that checks it).
func (c *Client) SetResolver(ctx context.Context, cfg api.ResolverConfig) (*api.ResolverStatus, error) {
	var in api.ResolverStatus
	if err := c.do(ctx, c.opts.CallTimeout*3, "PUT", api.PathResolver, nil, cfg, &in); err != nil {
		return nil, resolverErr(err)
	}
	return &in, nil
}

// ResolverStatus says what the machine's resolver is.
func (c *Client) ResolverStatus(ctx context.Context) (*api.ResolverStatus, error) {
	var in api.ResolverStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathResolver, nil, nil, &in); err != nil {
		return nil, resolverErr(err)
	}
	return &in, nil
}

// RemoveResolver stops the machine's resolver and has the agent put back what it found. It is not an error if there was none.
func (c *Client) RemoveResolver(ctx context.Context) error {
	return resolverErr(c.do(ctx, c.opts.CallTimeout*3, "DELETE", api.PathResolver, nil, nil, nil))
}

// DialResolverControl opens the resolver's control stream over the machine's session and starts the host's end of the nested session (as its server):
// the agent opens a stream for every question about a name outside the zone. A newer session replaces an older one in the machine.
// host.ErrAgentTooOld is an agent that has no such route, and ErrResolverUnsupported one whose machine can't have the resolver.
func (c *Client) DialResolverControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	conn, err := c.dialMux(ctx, api.MuxTargetAPI)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(c.opts.CallTimeout))
	req, _ := http.NewRequest("GET", "http://agent"+api.PathResolverControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.ResolverUpgrade)
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: opening the resolver's control stream: %v", ErrUnreachable, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: opening the resolver's control stream: %v", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()
		return nil, resolverErr(remoteError(resp))
	}
	_ = conn.SetDeadline(time.Time{})
	cfg.Agent = "wei"
	sess, err := mux.Server(br, conn, conn, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: the resolver's control session: %v", ErrUnreachable, err)
	}
	return sess, nil
}

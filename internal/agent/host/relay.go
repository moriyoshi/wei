package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ErrRelayUnsupported is the answer of a machine that can't have a relay (a Windows agent, which makes none yet).
var ErrRelayUnsupported = errors.New("the machine can't have a relay")

func relayErr(err error) error {
	var re *RemoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == http.StatusNotFound:
			return fmt.Errorf("%w: the agent in the machine has no relay/1", ErrAgentTooOld)
		case re.Code == api.CodeUnsupported:
			return fmt.Errorf("%w: %s", ErrRelayUnsupported, re.Message)
		}
	}
	return err
}

func relayPath(name string) (string, error) {
	if err := api.CheckRelayName(name); err != nil {
		return "", fmt.Errorf("relay %w", err)
	}
	return api.PathRelays + "/" + url.PathEscape(name), nil
}

// PutRelay has the agent make the named relay's socket (api/relay.go); the same configuration again answers the same socket.
func (c *Client) PutRelay(ctx context.Context, name string, cfg api.RelayConfig) (*api.RelayStatus, error) {
	if err := cfg.Check(name); err != nil {
		return nil, fmt.Errorf("relay %w", err)
	}
	p, err := relayPath(name)
	if err != nil {
		return nil, err
	}
	var out api.RelayStatus
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", p, nil, cfg, &out); err != nil {
		return nil, relayErr(err)
	}
	return &out, nil
}

// DeleteRelay removes the socket. It is not an error if there was none.
func (c *Client) DeleteRelay(ctx context.Context, name string) error {
	p, err := relayPath(name)
	if err != nil {
		return err
	}
	return relayErr(c.do(ctx, c.opts.CallTimeout, "DELETE", p, nil, nil, nil))
}

// DialRelayControl opens the named relay's control stream over the machine's session and starts the host's end of the nested session (as
// its server). A newer stream replaces an older one in the machine.
func (c *Client) DialRelayControl(ctx context.Context, name string, cfg mux.Config) (*mux.Session, error) {
	p, err := relayPath(name)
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
	req, _ := http.NewRequest("GET", "http://agent"+p+"/control", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.RelayUpgrade)
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: opening the control stream: %v", ErrUnreachable, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: opening the control stream: %v", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: the agent in the machine has no relay/1", ErrAgentTooOld)
		}
		return nil, relayErr(remoteError(resp))
	}
	_ = conn.SetDeadline(time.Time{})
	cfg.Agent = "wei"
	sess, err := mux.Server(br, conn, conn, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: the control session: %v", ErrUnreachable, err)
	}
	return sess, nil
}

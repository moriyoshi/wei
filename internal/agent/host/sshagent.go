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

// ErrSSHAgentUnsupported is the answer of a machine that can't have an agent socket (a Windows agent that does not make one yet).
var ErrSSHAgentUnsupported = errors.New("the machine can't have an ssh-agent socket")

func sshAgentErr(err error) error {
	var re *RemoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == http.StatusNotFound:
			return fmt.Errorf("%w: the agent in the machine has no ssh-agent/1", ErrAgentTooOld)
		case re.Code == api.CodeUnsupported:
			return fmt.Errorf("%w: %s", ErrSSHAgentUnsupported, re.Message)
		}
	}
	return err
}

// PutSSHAgentSession has the agent make a session's socket for user (api/sshagent.go); the same session and user again answers the
// same socket.
func (c *Client) PutSSHAgentSession(ctx context.Context, id, user string) (*api.SSHAgentSession, error) {
	var out api.SSHAgentSession
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", api.PathSSHAgentSession(id), nil, api.SSHAgentSessionRequest{User: user}, &out); err != nil {
		return nil, sshAgentErr(err)
	}
	return &out, nil
}

// DeleteSSHAgentSession removes a session's socket. It is not an error if there was none.
func (c *Client) DeleteSSHAgentSession(ctx context.Context, id string) error {
	return sshAgentErr(c.do(ctx, c.opts.CallTimeout, "DELETE", api.PathSSHAgentSession(id), nil, nil, nil))
}

// DialSSHAgentControl opens the control stream over the machine's session and starts the host's end of the nested session (as its
// server). A newer stream replaces an older one in the machine.
func (c *Client) DialSSHAgentControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	conn, err := c.dialMux(ctx, api.MuxTargetAPI)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(c.opts.CallTimeout))
	req, _ := http.NewRequest("GET", "http://agent"+api.PathSSHAgentControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.SSHAgentUpgrade)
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
			return nil, fmt.Errorf("%w: the agent in the machine has no ssh-agent/1", ErrAgentTooOld)
		}
		return nil, sshAgentErr(remoteError(resp))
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

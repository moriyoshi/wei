package client

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
)

func sshAgentPath(env, machine string) string { return machinePath(env, machine) + "/ssh-agent" }

// SSHAgent is GET /ssh-agent: whether the feature is on, the daemon's own agent, and every request that waits for a person.
func (c *Client) SSHAgent(ctx context.Context) (api.SSHAgentOverview, error) {
	var out api.SSHAgentOverview
	err := c.do(ctx, "GET", "/ssh-agent", nil, &out)
	return out, err
}

// MachineSSHAgent is a machine's agent forwarding: its policy, whose it is, and what it did.
func (c *Client) MachineSSHAgent(ctx context.Context, env, machine string) (api.SSHAgentMachine, error) {
	var out api.SSHAgentMachine
	err := c.do(ctx, "GET", sshAgentPath(env, machine), nil, &out)
	return out, err
}

// SetSSHAgent makes a person's policy for a machine (it wins over the Vagrantfile's).
func (c *Client) SetSSHAgent(ctx context.Context, env, machine string, p api.SSHAgentPolicy) (api.SSHAgentMachine, error) {
	var out api.SSHAgentMachine
	err := c.do(ctx, "PUT", sshAgentPath(env, machine), p, &out)
	return out, err
}

// ResetSSHAgent removes the person's policy; the Vagrantfile's applies again.
func (c *Client) ResetSSHAgent(ctx context.Context, env, machine string) (api.SSHAgentMachine, error) {
	var out api.SSHAgentMachine
	err := c.do(ctx, "DELETE", sshAgentPath(env, machine), nil, &out)
	return out, err
}

// SSHAgentPending lists the signatures of an environment that wait for a person, and those decided in the last ten minutes.
func (c *Client) SSHAgentPending(ctx context.Context, env string) ([]api.SSHAgentAsked, error) {
	var out []api.SSHAgentAsked
	err := c.do(ctx, "GET", envPath(env)+"/ssh-agent/pending", nil, &out)
	return out, err
}

// DecideSSHAgent answers a signature that waits.
func (c *Client) DecideSSHAgent(ctx context.Context, env, id string, d api.SSHAgentDecision) (api.SSHAgentAsked, error) {
	var out api.SSHAgentAsked
	err := c.do(ctx, "POST", envPath(env)+"/ssh-agent/pending/"+url.PathEscape(id), d, &out)
	return out, err
}

// SSHAgentLog is the audit of an environment.
func (c *Client) SSHAgentLog(ctx context.Context, env string) (api.SSHAgentLog, error) {
	var out api.SSHAgentLog
	err := c.do(ctx, "GET", envPath(env)+"/ssh-agent/log", nil, &out)
	return out, err
}

// dialSSHAgent opens one of the agent WebSockets as a connection that carries bytes.
func (c *Client) dialSSHAgent(ctx context.Context, path string) (net.Conn, error) {
	hdr := http.Header{}
	if c.token != "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}
	conn, resp, err := websocket.Dial(ctx, c.base+path, &websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: hdr})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			return nil, errorFromResponse(resp, data)
		}
		return nil, err
	}
	conn.SetReadLimit(1 << 20)
	return websocket.NetConn(ctx, conn, websocket.MessageBinary), nil
}

// DialSSHAgentLease opens the connection on which the caller's own agent is offered for a machine (internal/sshagent.OfferAgent serves it).
func (c *Client) DialSSHAgentLease(ctx context.Context, env, machine string) (net.Conn, error) {
	return c.dialSSHAgent(ctx, sshAgentPath(env, machine)+"/lease")
}

// DialSSHAgentConnect opens a connection that speaks the agent protocol through the machine's policy, for the lease named.
func (c *Client) DialSSHAgentConnect(ctx context.Context, env, machine, lease string) (net.Conn, error) {
	return c.dialSSHAgent(ctx, sshAgentPath(env, machine)+"/connect?lease="+url.QueryEscape(lease))
}

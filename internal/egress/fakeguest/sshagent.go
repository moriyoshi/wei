package fakeguest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The ssh-agent half of the guest agent, as the daemon's engine drives it through the agent's HTTP routes.

// PutSSHAgentSession has the agent make a session's socket (its folder is under the guest's own directory).
func (g *Guest) PutSSHAgentSession(ctx context.Context, id, user string) (*api.SSHAgentSession, error) {
	body, _ := json.Marshal(api.SSHAgentSessionRequest{User: user})
	req, _ := http.NewRequestWithContext(ctx, "PUT", g.url+api.PathSSHAgentSession(id), bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		var e api.Error
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode == 409 && e.Code == api.CodeUnsupported {
			return nil, fmt.Errorf("%w: %s", host.ErrSSHAgentUnsupported, e.Message)
		}
		return nil, fmt.Errorf("PUT session: %s: %s", resp.Status, e.Message)
	}
	var s api.SSHAgentSession
	return &s, json.Unmarshal(b, &s)
}

// DeleteSSHAgentSession removes a session's socket.
func (g *Guest) DeleteSSHAgentSession(ctx context.Context, id string) error {
	req, _ := http.NewRequestWithContext(ctx, "DELETE", g.url+api.PathSSHAgentSession(id), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// AttachSSHAgent opens the control stream: the session returned is the host's end.
func (g *Guest) AttachSSHAgent(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", g.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", "http://agent"+api.PathSSHAgentControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.SSHAgentUpgrade)
	if err := req.Write(c); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != 101 {
		c.Close()
		return nil, fmt.Errorf("the control stream answered %s", resp.Status)
	}
	return mux.Server(br, c, c, cfg)
}

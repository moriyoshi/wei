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

// The generic relay's half of the guest agent, as the daemon's engine drives it through the agent's HTTP routes.

// PutRelay has the agent make the named relay's socket (its folder is under the guest's own directory).
func (g *Guest) PutRelay(ctx context.Context, name string, cfg api.RelayConfig) (*api.RelayStatus, error) {
	body, _ := json.Marshal(cfg)
	p := api.PathRelays + "/" + name
	req, _ := http.NewRequestWithContext(ctx, "PUT", g.url+p, bytes.NewReader(body))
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
			return nil, fmt.Errorf("%w: %s", host.ErrRelayUnsupported, e.Message)
		}
		return nil, fmt.Errorf("PUT %s: %s: %s", p, resp.Status, e.Message)
	}
	var st api.RelayStatus
	return &st, json.Unmarshal(b, &st)
}

// DeleteRelay removes the named relay's socket.
func (g *Guest) DeleteRelay(ctx context.Context, name string) error {
	req, _ := http.NewRequestWithContext(ctx, "DELETE", g.url+api.PathRelays+"/"+name, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// AttachRelay opens the named relay's control stream: the session returned is the host's end.
func (g *Guest) AttachRelay(ctx context.Context, name string, cfg mux.Config) (*mux.Session, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", g.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", "http://agent"+api.PathRelays+"/"+name+"/control", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.RelayUpgrade)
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

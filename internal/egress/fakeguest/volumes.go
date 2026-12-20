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

// The volumes half of the guest agent, as the daemon's engine drives it through the agent's HTTP routes: the real projector runs in
// this process, with the machine's paths under FS (the guest's root).

// PutVolume has the agent project a volume.
func (g *Guest) PutVolume(ctx context.Context, name string, p api.VolumeProjection) (*api.VolumeProjected, error) {
	body, _ := json.Marshal(p)
	req, _ := http.NewRequestWithContext(ctx, "PUT", g.url+api.PathVolumeProjection(name), bytes.NewReader(body))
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
			return nil, fmt.Errorf("%w: %s", host.ErrVolumesUnsupported, e.Message)
		}
		return nil, fmt.Errorf("PUT projection: %s: %s", resp.Status, e.Message)
	}
	var out api.VolumeProjected
	return &out, json.Unmarshal(b, &out)
}

// DeleteVolume has the agent remove a volume's files.
func (g *Guest) DeleteVolume(ctx context.Context, name string) error {
	req, _ := http.NewRequestWithContext(ctx, "DELETE", g.url+api.PathVolumeProjection(name), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("DELETE projection: %s: %s", resp.Status, b)
	}
	return nil
}

// AttachVolumes opens the control stream: the session returned is the host's end. The agent's local socket is made too.
func (g *Guest) AttachVolumes(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	if err := g.Srv.ListenVolumes(); err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", g.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", "http://agent"+api.PathVolumesControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.VolumesUpgrade)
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

// VolumesSocket is the agent's local socket, where `wei-agent volume` connects.
func (g *Guest) VolumesSocket() string { return g.Srv.VolumesSocket() }

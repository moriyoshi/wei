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

// ErrVolumesUnsupported is the answer of a machine whose agent can't project a volume (a secret that finds no tmpfs to mount).
var ErrVolumesUnsupported = errors.New("the machine can't hold the volume")

func volumesErr(err error) error {
	var re *RemoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == http.StatusNotFound:
			return fmt.Errorf("%w: the agent in the machine has no volumes/1", ErrAgentTooOld)
		case re.Code == api.CodeUnsupported:
			return fmt.Errorf("%w: %s", ErrVolumesUnsupported, re.Message)
		}
	}
	return err
}

// PutVolumeProjection has the agent hold the files of a config or secret volume at the projection's path (api/volumes.go); the same
// files again are found in place, new ones are swapped in whole.
func (c *Client) PutVolumeProjection(ctx context.Context, name string, p api.VolumeProjection) (*api.VolumeProjected, error) {
	var out api.VolumeProjected
	if err := c.do(ctx, c.opts.CallTimeout*3, "PUT", api.PathVolumeProjection(name), nil, p, &out); err != nil {
		return nil, volumesErr(err)
	}
	return &out, nil
}

// DeleteVolumeProjection has the agent remove a volume's files. It is not an error if there were none.
func (c *Client) DeleteVolumeProjection(ctx context.Context, name string) error {
	return volumesErr(c.do(ctx, c.opts.CallTimeout*3, "DELETE", api.PathVolumeProjection(name), nil, nil, nil))
}

// VolumeProjections lists what the agent holds (names, paths and digests; never contents).
func (c *Client) VolumeProjections(ctx context.Context) (*api.VolumeProjections, error) {
	var out api.VolumeProjections
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathVolumes, nil, nil, &out); err != nil {
		return nil, volumesErr(err)
	}
	return &out, nil
}

// DialVolumesControl opens the control stream over the machine's session and starts the host's end of the nested session (as its
// server). A newer stream replaces an older one in the machine.
func (c *Client) DialVolumesControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	conn, err := c.dialMux(ctx, api.MuxTargetAPI)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(c.opts.CallTimeout))
	req, _ := http.NewRequest("GET", "http://agent"+api.PathVolumesControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.VolumesUpgrade)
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
			return nil, fmt.Errorf("%w: the agent in the machine has no volumes/1", ErrAgentTooOld)
		}
		return nil, volumesErr(remoteError(resp))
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

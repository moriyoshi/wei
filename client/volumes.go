package client

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/moriyoshi/wei/api"
)

// VolumeArchiveName is the name an export of a volume is offered under.
func VolumeArchiveName(env, volume string) string {
	return "wei-volume-" + env + "-" + volume + ".tar.gz"
}

func volumesPath(env string) string { return envPath(env) + "/volumes" }

func volumePath(env, volume string) string { return volumesPath(env) + "/" + url.PathEscape(volume) }

// Volumes lists the volumes of an environment.
func (c *Client) Volumes(ctx context.Context, env string) ([]api.Volume, error) {
	var out []api.Volume
	err := c.do(ctx, "GET", volumesPath(env), nil, &out)
	return out, err
}

// Volume reads one volume.
func (c *Client) Volume(ctx context.Context, env, name string) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "GET", volumePath(env, name), nil, &out)
	return out, err
}

// CreateVolume makes a volume. Only a person does this.
func (c *Client) CreateVolume(ctx context.Context, env string, req api.VolumeRequest) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "POST", volumesPath(env), req, &out)
	return out, err
}

// UpdateVolume changes a volume's size or members.
func (c *Client) UpdateVolume(ctx context.Context, env, name string, req api.VolumePatch) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "PATCH", volumePath(env, name), req, &out)
	return out, err
}

// DeleteVolume deletes a volume and the files in it.
func (c *Client) DeleteVolume(ctx context.Context, env, name string) error {
	return c.do(ctx, "DELETE", volumePath(env, name), nil, nil)
}

// AddVolumeMember adds a member to a volume, or replaces the member of the same machine name.
func (c *Client) AddVolumeMember(ctx context.Context, env, name string, m api.VolumeMemberSpec) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "POST", volumePath(env, name)+"/members", m, &out)
	return out, err
}

// RemoveVolumeMember removes a member (a machine name or pattern as it was given).
func (c *Client) RemoveVolumeMember(ctx context.Context, env, name, member string) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "DELETE", volumePath(env, name)+"/members/"+url.PathEscape(member), nil, &out)
	return out, err
}

// MachineVolumes is what a machine has.
func (c *Client) MachineVolumes(ctx context.Context, env, machine string) (api.MachineVolumes, error) {
	var out api.MachineVolumes
	err := c.do(ctx, "GET", machinePath(env, machine)+"/volumes", nil, &out)
	return out, err
}

// MountVolume mounts a volume in a machine that is a member of it, at path (empty: the member's path).
func (c *Client) MountVolume(ctx context.Context, env, machine, volume, path string) (api.MachineVolume, error) {
	var out api.MachineVolume
	var in any
	if path != "" {
		in = api.VolumeMountRequest{Path: path}
	}
	err := c.do(ctx, "PUT", machinePath(env, machine)+"/volumes/"+url.PathEscape(volume)+"/mount", in, &out)
	return out, err
}

// UnmountVolume takes a dynamic mount away.
func (c *Client) UnmountVolume(ctx context.Context, env, machine, volume string) (api.MachineVolume, error) {
	var out api.MachineVolume
	err := c.do(ctx, "DELETE", machinePath(env, machine)+"/volumes/"+url.PathEscape(volume)+"/mount", nil, &out)
	return out, err
}

// VolumeFiles reads the files of a config volume (their contents) or a secret volume (their keys and sizes only).
func (c *Client) VolumeFiles(ctx context.Context, env, name string) (api.VolumeFiles, error) {
	var out api.VolumeFiles
	err := c.do(ctx, "GET", volumePath(env, name)+"/files", nil, &out)
	return out, err
}

// SetVolumeFile writes one file of a config or secret volume (a secret's value is never read back).
func (c *Client) SetVolumeFile(ctx context.Context, env, name, key string, body api.VolumeFileBody) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "PUT", volumePath(env, name)+"/files/"+url.PathEscape(key), body, &out)
	return out, err
}

// RemoveVolumeFile removes one file of a config or secret volume.
func (c *Client) RemoveVolumeFile(ctx context.Context, env, name, key string) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "DELETE", volumePath(env, name)+"/files/"+url.PathEscape(key), nil, &out)
	return out, err
}

// VolumeRequests lists the requests of an environment's machines for volumes they are not members of: those that wait for a person, and
// those answered or given up in the last ten minutes.
func (c *Client) VolumeRequests(ctx context.Context, env string) ([]api.VolumeAsk, error) {
	var out []api.VolumeAsk
	err := c.do(ctx, "GET", envPath(env)+"/volume-requests", nil, &out)
	return out, err
}

// DecideVolumeRequest answers a request. Only a person does this.
func (c *Client) DecideVolumeRequest(ctx context.Context, env, id string, d api.VolumeAskDecision) (api.VolumeAsk, error) {
	var out api.VolumeAsk
	err := c.do(ctx, "POST", envPath(env)+"/volume-requests/"+url.PathEscape(id), d, &out)
	return out, err
}

func volumeSnapshotPath(env, volume, snap string) string {
	return volumePath(env, volume) + "/snapshots/" + url.PathEscape(snap)
}

// VolumeSnapshots lists a volume's snapshots, newest first. A secret volume has none (409 volume_no_snapshots).
func (c *Client) VolumeSnapshots(ctx context.Context, env, volume string) ([]api.VolumeSnapshot, error) {
	var out []api.VolumeSnapshot
	err := c.do(ctx, "GET", volumePath(env, volume)+"/snapshots", nil, &out)
	return out, err
}

// SaveVolumeSnapshot takes a snapshot of a volume as it is now. Only a person does this.
func (c *Client) SaveVolumeSnapshot(ctx context.Context, env, volume, name string) (api.VolumeSnapshot, error) {
	var out api.VolumeSnapshot
	err := c.do(ctx, "POST", volumePath(env, volume)+"/snapshots", api.VolumeSnapshotRequest{Name: api.Name(name)}, &out)
	return out, err
}

// DeleteVolumeSnapshot removes a snapshot.
func (c *Client) DeleteVolumeSnapshot(ctx context.Context, env, volume, name string) error {
	return c.do(ctx, "DELETE", volumeSnapshotPath(env, volume, name), nil, nil)
}

// RestoreVolumeSnapshot puts a volume back to a snapshot. A shared volume's machines must be stopped (409 volume_machines_running).
func (c *Client) RestoreVolumeSnapshot(ctx context.Context, env, volume, name string) (api.Volume, error) {
	var out api.Volume
	err := c.do(ctx, "POST", volumeSnapshotPath(env, volume, name)+"/restore", nil, &out)
	return out, err
}

// ExportVolume streams a volume's archive to w, as the daemon sends it (nothing is kept in memory), and says its size. A stream the
// daemon cut off is an error, not a short archive. A secret volume is refused (409 volume_no_export).
func (c *Client) ExportVolume(ctx context.Context, env, name string, w io.Writer) (int64, error) {
	req, err := c.newRequest(ctx, "GET", volumePath(env, name)+"/export", nil, "")
	if err != nil {
		return 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
		return 0, errorFromResponse(resp, data)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, &Error{StatusCode: resp.StatusCode, Message: "unexpected response from the server"}
	}
	return io.Copy(w, resp.Body)
}

// ImportVolume makes a volume in env from an archive that an export made, streaming r to the daemon. name is the new volume's name; ""
// takes the archive's own. The daemon checks the archive before it makes anything (400 naming /archive, 409 volume_cap_reached, 413).
func (c *Client) ImportVolume(ctx context.Context, env, name string, r io.Reader) (api.Volume, error) {
	path := "/environments/" + url.PathEscape(env) + "/volume-import"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	req, err := c.newRequest(ctx, "POST", path, r, "application/gzip")
	if err != nil {
		return api.Volume{}, err
	}
	var out api.Volume
	err = c.send(req, &out)
	return out, err
}

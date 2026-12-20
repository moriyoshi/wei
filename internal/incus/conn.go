package incus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/cancel"
)

// Conn is the real API: the local Incus over its Unix socket. It connects on
// first use and reconnects after Incus restarts, so the daemon can start
// before Incus does and survive Incus being upgraded. While Incus can't be
// reached every call fails with an *UnavailableError.
type Conn struct {
	socket string

	mu  sync.Mutex
	srv client.InstanceServer
}

// NewConn returns a connection to the Incus at socket. An empty socket uses
// $INCUS_SOCKET, then $INCUS_DIR, then the usual default locations. Nothing is
// contacted until the first call.
func NewConn(socket string) *Conn { return &Conn{socket: socket} }

var _ API = (*Conn)(nil)

// server returns the connected client, connecting if needed.
func (c *Conn) server() (client.InstanceServer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.srv != nil {
		return c.srv, nil
	}
	srv, err := client.ConnectIncusUnix(c.socket, &client.ConnectionArgs{UserAgent: "wei", SkipGetEvents: true})
	if err != nil {
		return nil, c.unavailable(err)
	}
	c.srv = srv
	return srv, nil
}

// eventServer dials a connection for one event stream, which owns it.
func (c *Conn) eventServer() (client.InstanceServer, error) {
	srv, err := client.ConnectIncusUnix(c.socket, &client.ConnectionArgs{UserAgent: "wei-events"})
	if err != nil {
		return nil, c.unavailable(err)
	}
	return srv, nil
}

// drop forgets a connection that has failed so the next call dials again.
func (c *Conn) drop(srv client.InstanceServer) {
	c.mu.Lock()
	if c.srv == srv {
		c.srv = nil
	}
	c.mu.Unlock()
	srv.Disconnect()
}

func (c *Conn) path() string {
	if c.socket != "" {
		return c.socket
	}
	p, _ := client.ResolveUnixSocket("")
	return p
}

func (c *Conn) unavailable(err error) error {
	var u *UnavailableError
	if errors.As(err, &u) {
		return err
	}
	p := c.path()
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOENT):
		return &UnavailableError{Reason: fmt.Sprintf("the Incus socket %s doesn't exist; is Incus installed and running?", p)}
	case errors.Is(err, syscall.ECONNREFUSED):
		return &UnavailableError{Reason: fmt.Sprintf("Incus isn't accepting connections on %s; it may be starting or stopped", p)}
	case errors.Is(err, fs.ErrPermission):
		return &UnavailableError{Reason: fmt.Sprintf("permission denied on %s; the daemon must run as root or as a member of incus-admin", p)}
	case api.StatusErrorCheck(err, http.StatusServiceUnavailable):
		return &UnavailableError{Reason: "Incus is still starting"}
	}
	return &UnavailableError{Reason: err.Error()}
}

// isConnErr reports whether err is the connection failing, as opposed to
// Incus answering with an error.
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	var se api.StatusError
	if errors.As(err, &se) {
		return se.Status() == http.StatusServiceUnavailable
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		// The caller's own context ended (a step's time, a cancelled operation): it says nothing of the connection, which others
		// share. It is a net.Error too (Timeout), and dropping the connection for it cut the event streams of every other wait
		// ("Lost connection to the event listener", a 500) and told a person that Incus is not available. Found on a real Incus:
		// `privileged_synced_folder_ids`, `plugin_box_image`.
		return false
	}
	var ne net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist) ||
		errors.As(err, &ne) || strings.Contains(err.Error(), "use of closed network connection")
}

// call runs f against the connection, turning connection failures into
// *UnavailableError and dropping the dead connection.
func (c *Conn) call(f func(client.InstanceServer) error) error {
	srv, err := c.server()
	if err != nil {
		return err
	}
	if err := f(srv); err != nil {
		if isConnErr(err) {
			c.drop(srv)
			return c.unavailable(err)
		}
		return err
	}
	return nil
}

// wait waits for an operation, cancelling it if ctx ends first. A context that
// ended to be continued later (see Detaches) leaves it running instead.
func wait(ctx context.Context, op client.Operation) error { return waitFor(ctx, op, false) }

// waitAbort is wait for an operation that must not be left running: an
// instance being created has nobody to find it afterwards.
func waitAbort(ctx context.Context, op client.Operation) error { return waitFor(ctx, op, true) }

func waitFor(ctx context.Context, op client.Operation, abort bool) error {
	err := op.WaitContext(ctx)
	if err != nil && ctx.Err() == nil && lostListener(err) {
		// The client library gives up on an operation when the event connection it waits on is closed, which also happens when
		// something else of ours drops the connection (a failed call on it): the operation goes on in Incus, so it is looked at
		// until it ends (found on a real Incus: `plugin_box_image`, a plugin's container restart answered 500).
		err = pollOperation(ctx, op, err)
	}
	if err != nil {
		if ctx.Err() != nil {
			if abort || !Detaches(ctx) {
				_ = op.Cancel()
			}
			return ctx.Err()
		}
		return err
	}
	return nil
}

// lostListener says that err is the client library's answer to an event connection that went away under a wait.
func lostListener(err error) bool {
	return strings.HasPrefix(err.Error(), "Lost connection to the event listener")
}

// operationPoll is how often pollOperation asks Incus.
var operationPoll = 500 * time.Millisecond

// pollOperation waits for an operation by asking for it, without an event connection. When it can't be asked (it is gone, the
// connection is) it returns lost, the error that sent it here.
func pollOperation(ctx context.Context, op client.Operation, lost error) error {
	for {
		if err := op.Refresh(); err != nil {
			return lost
		}
		if a := op.Get(); a.StatusCode.IsFinal() {
			if a.Err != "" {
				return errors.New(a.Err)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(operationPoll):
		}
	}
}

// Detaches reports whether ctx ended because the work continues after a
// restart, so operations started on its behalf are to be left to finish rather
// than cancelled. The cause says so with a Detach method.
func Detaches(ctx context.Context) bool {
	d, ok := context.Cause(ctx).(interface{ Detach() bool })
	return ok && d.Detach()
}

var percentRE = regexp.MustCompile(`(\d+)%`)

// percent reads the first percentage in an Incus progress string such as
// "rootfs: 42% (5.1MB/s)", or returns -1.
func percent(s string) int {
	m := percentRE.FindStringSubmatch(s)
	if m == nil {
		return -1
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// progressInterval is how often a remote operation's progress is read.
const progressInterval = 500 * time.Millisecond

// remoteProgress forwards the progress of a remote operation to fn until the
// returned stop is called. It polls the operation because the connection
// doesn't deliver events to operation handlers (see Conn.Events).
func remoteProgress(s client.InstanceServer, op targeted, fn func(string, int)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(progressInterval)
		defer t.Stop()
		last := ""
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			target, err := op.GetTarget()
			if err != nil {
				continue
			}
			o, _, err := s.GetOperation(target.ID)
			if err != nil {
				continue
			}
			for k, v := range o.Metadata {
				if str, ok := v.(string); ok && strings.HasSuffix(k, "_progress") && str != last {
					last = str
					fn(strings.ReplaceAll(strings.TrimSuffix(k, "_progress"), "_", " "), percent(str))
					break
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// --- Server -------------------------------------------------------------------------------------

// Info implements API.
func (c *Conn) Info(ctx context.Context) (info ServerInfo, err error) {
	err = c.call(func(s client.InstanceServer) error {
		srv, _, err := s.GetServer()
		if err != nil {
			return err
		}
		info = ServerInfo{
			Version: srv.Environment.ServerVersion, Addresses: srv.Environment.Addresses,
			Driver: srv.Environment.Driver, VMCapable: strings.Contains(srv.Environment.Driver, "qemu"),
			OSName: srv.Environment.OSName, Extensions: srv.APIExtensions,
		}
		if res, err := s.GetServerResources(); err == nil {
			info.CPUs, info.MemTotal, info.MemUsed = int(res.CPU.Total), res.Memory.Total, res.Memory.Used
		}
		return nil
	})
	return info, err
}

// DefaultPool implements API.
func (c *Conn) DefaultPool(ctx context.Context) (pool string, err error) {
	err = c.call(func(s client.InstanceServer) error {
		p, _, err := s.GetProfile("default")
		if err != nil {
			return err
		}
		pool = p.Devices["root"]["pool"]
		return nil
	})
	if err == nil && pool == "" {
		err = errors.New("the default profile has no root disk, so there is no default storage pool")
	}
	return pool, err
}

// DefaultProfileCards implements API.
func (c *Conn) DefaultProfileCards(ctx context.Context) (cards []string, err error) {
	err = c.call(func(s client.InstanceServer) error {
		p, _, err := s.GetProfile("default")
		if err != nil {
			return err
		}
		for name, d := range p.Devices {
			if d["type"] == "nic" {
				cards = append(cards, name)
			}
		}
		sort.Strings(cards)
		return nil
	})
	return cards, err
}

// ListUSBDevices implements API.
func (c *Conn) ListUSBDevices(ctx context.Context) (devs []api.ResourcesUSBDevice, err error) {
	err = c.call(func(s client.InstanceServer) error {
		r, err := s.GetServerResources()
		if err != nil {
			return err
		}
		devs = r.USB.Devices
		return nil
	})
	return devs, err
}

// Pool implements API.
func (c *Conn) Pool(ctx context.Context, name string) (info PoolInfo, err error) {
	err = c.call(func(s client.InstanceServer) error {
		p, _, err := s.GetStoragePool(name)
		if err != nil {
			return err
		}
		info = PoolInfo{Name: name, Driver: p.Driver, Source: p.Config["source"]}
		if r, err := s.GetStoragePoolResources(name); err == nil {
			info.Total, info.Used = r.Space.Total, r.Space.Used
		}
		return nil
	})
	return info, err
}

// --- Storage volumes -------------------------------------------------------------------------------

// GetStorageVolume implements API.
func (c *Conn) GetStorageVolume(ctx context.Context, pool, name string) (v *api.StorageVolume, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		v, _, err = s.GetStoragePoolVolume(pool, "custom", name)
		return err
	})
	return v, err
}

// ListStorageVolumes implements API.
func (c *Conn) ListStorageVolumes(ctx context.Context, pool string) (out []api.StorageVolume, err error) {
	err = c.call(func(s client.InstanceServer) error {
		all, err := s.GetStoragePoolVolumes(pool)
		for _, v := range all {
			if v.Type == "custom" {
				out = append(out, v)
			}
		}
		return err
	})
	return out, err
}

// CreateStorageVolume implements API.
func (c *Conn) CreateStorageVolume(ctx context.Context, pool string, post api.StorageVolumesPost) error {
	post.Type, post.ContentType = "custom", "filesystem"
	return c.call(func(s client.InstanceServer) error { return s.CreateStoragePoolVolume(pool, post) })
}

// UpdateStorageVolumeConfig implements API.
func (c *Conn) UpdateStorageVolumeConfig(ctx context.Context, pool, name string, edit func(cfg map[string]string) map[string]string) error {
	return c.call(func(s client.InstanceServer) error {
		v, etag, err := s.GetStoragePoolVolume(pool, "custom", name)
		if err != nil {
			return err
		}
		put := v.Writable()
		put.Config = edit(v.Config)
		return s.UpdateStoragePoolVolume(pool, "custom", name, put, etag)
	})
}

// DeleteStorageVolume implements API.
func (c *Conn) DeleteStorageVolume(ctx context.Context, pool, name string) error {
	return c.call(func(s client.InstanceServer) error { return s.DeleteStoragePoolVolume(pool, "custom", name) })
}

// StorageVolumeUsage implements API.
func (c *Conn) StorageVolumeUsage(ctx context.Context, pool, name string) (used, total int64, err error) {
	err = c.call(func(s client.InstanceServer) error {
		st, err := s.GetStoragePoolVolumeState(pool, "custom", name)
		if err != nil {
			return err
		}
		if st.Usage != nil {
			used, total = int64(st.Usage.Used), st.Usage.Total
		}
		return nil
	})
	return used, total, err
}

// ListStorageVolumeSnapshots implements API.
func (c *Conn) ListStorageVolumeSnapshots(ctx context.Context, pool, name string) (out []api.StorageVolumeSnapshot, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetStoragePoolVolumeSnapshots(pool, "custom", name)
		return err
	})
	return out, err
}

// CreateStorageVolumeSnapshot implements API.
func (c *Conn) CreateStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.CreateStoragePoolVolumeSnapshot(pool, "custom", name, api.StorageVolumeSnapshotsPost{Name: snapshot})
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// DeleteStorageVolumeSnapshot implements API.
func (c *Conn) DeleteStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.DeleteStoragePoolVolumeSnapshot(pool, "custom", name, snapshot)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// RestoreStorageVolumeSnapshot implements API.
func (c *Conn) RestoreStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	return c.call(func(s client.InstanceServer) error {
		return s.UpdateStoragePoolVolume(pool, "custom", name, api.StorageVolumePut{Restore: snapshot}, "")
	})
}

// streamOnly is the writer that Incus's backup download wants: it takes bytes and is never asked to go back.
type streamOnly struct{ io.Writer }

func (streamOnly) Seek(int64, int) (int64, error) { return 0, errors.New("a stream can't seek") }

// ExportStorageVolume implements API.
func (c *Conn) ExportStorageVolume(ctx context.Context, pool, name string, w io.Writer) error {
	return c.call(func(s client.InstanceServer) error {
		canceler := cancel.NewHTTPRequestCanceller()
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				_ = canceler.Cancel()
			case <-done:
			}
		}()
		err := s.CreateStorageVolumeBackupStream(pool, name, api.StorageVolumeBackupsPost{
			// No Name: Incus refuses a direct backup that names one.
			VolumeOnly: false, CompressionAlgorithm: "gzip",
		}, &client.BackupFileRequest{BackupFile: streamOnly{w}, Canceler: canceler})
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	})
}

// ImportStorageVolume implements API.
func (c *Conn) ImportStorageVolume(ctx context.Context, pool, name string, r io.Reader) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.CreateStoragePoolVolumeFromBackup(pool, client.StorageVolumeBackupArgs{BackupFile: r, Name: name})
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// --- Instances -------------------------------------------------------------------------------------

// ListInstances implements API.
func (c *Conn) ListInstances(ctx context.Context) (out []api.InstanceFull, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetInstancesFull(api.InstanceTypeAny)
		return err
	})
	return out, err
}

// ListInstancesLight implements API.
func (c *Conn) ListInstancesLight(ctx context.Context) (out []api.Instance, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetInstances(api.InstanceTypeAny)
		return err
	})
	return out, err
}

// GetInstanceLight implements API.
func (c *Conn) GetInstanceLight(ctx context.Context, name string) (inst *api.Instance, etag string, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		inst, etag, err = s.GetInstance(name)
		return err
	})
	return inst, etag, err
}

// ListInstancesFullExcept implements API. The names are matched exactly (a
// filter of "name ne X" clauses), and none of the excluded instances is read
// with its state.
func (c *Conn) ListInstancesFullExcept(ctx context.Context, names []string) (out []api.InstanceFull, err error) {
	err = c.call(func(s client.InstanceServer) error {
		// The client's own filter helper can only say "equals", so the query
		// is made by hand.
		resp, _, err := s.RawQuery("GET", ExceptQuery(names), nil, "")
		if err != nil {
			return err
		}
		return resp.MetadataAsStruct(&out)
	})
	return out, err
}

// ExceptQuery is the request for every instance with its state except the named
// ones: a filter of "name ne" clauses. The names are not quoted: Incus's filter
// takes a quote as the start of a value with spaces in it, looks for the end of it
// in the next word only, and refuses the request ("unterminated quote"). Instance
// names have only letters, digits and dashes, which mean themselves there.
func ExceptQuery(names []string) string {
	q := url.Values{"recursion": {"2"}}
	var clauses []string
	for _, n := range names {
		clauses = append(clauses, "name ne "+n)
	}
	if len(clauses) > 0 {
		q.Set("filter", strings.Join(clauses, " and "))
	}
	return "/1.0/instances?" + q.Encode()
}

// GetInstance implements API.
func (c *Conn) GetInstance(ctx context.Context, name string) (inst *api.InstanceFull, etag string, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		inst, etag, err = s.GetInstanceFull(name)
		return err
	})
	return inst, etag, err
}

// CreateInstance implements API.
func (c *Conn) CreateInstance(ctx context.Context, req api.InstancesPost, img ImageRef, progress func(string, int)) error {
	return c.call(func(s client.InstanceServer) error {
		if img.Empty {
			req.Source = api.InstanceSource{Type: "none"}
			op, err := s.CreateInstance(req)
			if err != nil {
				return err
			}
			return waitAbort(ctx, op)
		}
		if img.Server == "" {
			req.Source = api.InstanceSource{Type: "image", Alias: img.Alias, Fingerprint: img.Fingerprint}
			if img.Fingerprint != "" {
				req.Source.Alias = ""
			}
			op, err := s.CreateInstance(req)
			if err != nil {
				return err
			}
			return waitAbort(ctx, op)
		}
		imgSrv, err := client.ConnectSimpleStreams(img.Server, nil)
		if err != nil {
			return fmt.Errorf("connect to %s: %w", img.Server, err)
		}
		defer imgSrv.Disconnect()
		alias, _, err := imgSrv.GetImageAliasType(img.Type, img.Alias)
		if err != nil {
			return fmt.Errorf("find image %q on %s: %w", img.Alias, img.Server, err)
		}
		image, _, err := imgSrv.GetImage(alias.Target)
		if err != nil {
			return err
		}
		op, err := s.CreateInstanceFromImage(imgSrv, *image, req)
		if err != nil {
			return err
		}
		stop := remoteProgress(s, op, progress)
		err = waitRemote(ctx, op)
		stop()
		if err == nil || ctx.Err() != nil || !incusLacksImage(err) {
			return err
		}
		// Incus keeps its own copy of the image server's list, and an image
		// published since it read the list isn't in it, though we, who read
		// the list just now, named it by fingerprint. Ask by name once more:
		// Incus then takes the image its own list has under that name.
		slog.Warn("Incus does not know the newest image yet, asking for it by name", "server", img.Server, "alias", img.Alias, "fingerprint", image.Fingerprint)
		if progress != nil {
			progress("download (Incus's image list is older, asking by name)", 0)
		}
		req.Source = api.InstanceSource{Alias: img.Alias}
		op, err = s.CreateInstanceFromImage(imgSrv, *image, req)
		if err != nil {
			return err
		}
		defer remoteProgress(s, op, progress)()
		if err := waitRemote(ctx, op); err != nil {
			if incusLacksImage(err) {
				return StaleImageList(img, err)
			}
			return err
		}
		return nil
	})
}

// CopyInstance implements API: a local copy (`source` type "copy"), the way `incus copy` makes one on the same server.
func (c *Conn) CopyInstance(ctx context.Context, name, source string, put api.InstancePut) error {
	return c.call(func(s client.InstanceServer) error {
		req := api.InstancesPost{
			Name:        name,
			InstancePut: put,
			Source:      api.InstanceSource{Type: "copy", Source: source, InstanceOnly: true},
		}
		op, err := s.CreateInstance(req)
		if err != nil {
			return err
		}
		return waitAbort(ctx, op)
	})
}

// incusImageListAge is how long Incus keeps its copy of an image server's list
// (its simplestreams cache expires after an hour).
const incusImageListAge = "an hour"

// incusLacksImage reports whether err is Incus saying that the image server
// it was told to download from has no such image, as it does for a fingerprint
// that is newer than its copy of the server's list. The answer for an image
// that exists only for the other kind of instance is a different one.
func incusLacksImage(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "image couldn't be found") && !strings.Contains(m, "for instance type")
}

// StaleImageList is the error for an image Incus doesn't have in its list
// under the name either; err is what Incus said, or nil. The fake Incus makes
// it too.
func StaleImageList(img ImageRef, err error) error {
	msg := fmt.Sprintf("Incus does not know the image %q of %s yet: it keeps its copy of the server's list of images for up to %s, so a release published since is missing from it; try again later",
		img.Alias, img.Server, incusImageListAge)
	if err == nil {
		return errors.New(msg)
	}
	return fmt.Errorf("%s (%w)", msg, err)
}

// targeted is an operation that can say which operation on the target server
// does the work: a remote operation, or the target's own (a local one is its own
// target).
type targeted interface {
	GetTarget() (*api.Operation, error)
}

// ownTarget is the target of an operation that runs on the server itself.
type ownTarget struct{ client.Operation }

func (o ownTarget) GetTarget() (*api.Operation, error) {
	a := o.Get()
	return &a, nil
}

func waitRemote(ctx context.Context, op client.RemoteOperation) error {
	done := make(chan error, 1)
	go func() { done <- op.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = op.CancelTarget()
		return ctx.Err()
	}
}

// UpdateInstance implements API.
func (c *Conn) UpdateInstance(ctx context.Context, name string, put api.InstancePut, etag string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.UpdateInstance(name, put, etag)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// DeleteInstance implements API.
func (c *Conn) DeleteInstance(ctx context.Context, name string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.DeleteInstance(name)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// SetState implements API.
func (c *Conn) SetState(ctx context.Context, name string, put api.InstanceStatePut) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.UpdateInstanceState(name, put, "")
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// VMDiskUsage implements API.
func (c *Conn) VMDiskUsage(ctx context.Context, pool, name string) (used int64, err error) {
	err = c.call(func(s client.InstanceServer) error {
		st, err := s.GetStoragePoolVolumeState(pool, "virtual-machine", name)
		if err != nil {
			return err
		}
		if st != nil && st.Usage != nil {
			used = int64(st.Usage.Used)
		}
		return nil
	})
	return used, err
}

// --- Snapshots ---------------------------------------------------------------------------------------

// ListSnapshots implements API.
func (c *Conn) ListSnapshots(ctx context.Context, name string) (out []api.InstanceSnapshot, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetInstanceSnapshots(name)
		return err
	})
	return out, err
}

// CreateSnapshot implements API.
func (c *Conn) CreateSnapshot(ctx context.Context, name string, post api.InstanceSnapshotsPost) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.CreateInstanceSnapshot(name, post)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// DeleteSnapshot implements API.
func (c *Conn) DeleteSnapshot(ctx context.Context, name, snapshot string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.DeleteInstanceSnapshot(name, snapshot)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// RenameSnapshot implements API.
func (c *Conn) RenameSnapshot(ctx context.Context, name, snapshot, newName string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.RenameInstanceSnapshot(name, snapshot, api.InstanceSnapshotPost{Name: newName})
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// RestoreSnapshot implements API.
func (c *Conn) RestoreSnapshot(ctx context.Context, name, snapshot string, stateful bool) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.UpdateInstance(name, api.InstancePut{Restore: snapshot, Stateful: stateful}, "")
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}

// --- Networks -------------------------------------------------------------------------------------------

// ListNetworks implements API.
func (c *Conn) ListNetworks(ctx context.Context) (out []api.Network, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetNetworks()
		return err
	})
	return out, err
}

// GetNetwork implements API.
func (c *Conn) GetNetwork(ctx context.Context, name string) (n *api.Network, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		n, _, err = s.GetNetwork(name)
		return err
	})
	return n, err
}

// GetNetworkLeases implements API.
func (c *Conn) GetNetworkLeases(ctx context.Context, name string) (l []api.NetworkLease, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		l, err = s.GetNetworkLeases(name)
		return err
	})
	return l, err
}

// CreateNetwork implements API.
func (c *Conn) CreateNetwork(ctx context.Context, post api.NetworksPost) error {
	return c.call(func(s client.InstanceServer) error { return s.CreateNetwork(post) })
}

// UpdateNetworkConfig implements API.
func (c *Conn) UpdateNetworkConfig(ctx context.Context, name string, edit func(cfg map[string]string) map[string]string) error {
	return c.call(func(s client.InstanceServer) error {
		n, etag, err := s.GetNetwork(name)
		if err != nil {
			return err
		}
		put := n.Writable()
		put.Config = edit(n.Config)
		return s.UpdateNetwork(name, put, etag)
	})
}

// DeleteNetwork implements API.
func (c *Conn) DeleteNetwork(ctx context.Context, name string) error {
	return c.call(func(s client.InstanceServer) error { return s.DeleteNetwork(name) })
}

package volumes

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
)

// IncusStorage keeps shared volumes as custom storage volumes in Incus.
type IncusStorage struct {
	Incus incus.API
	// Pool is the configured storage pool (storage.pool); empty: the default profile's root pool.
	PoolName string
}

var _ Storage = (*IncusStorage)(nil)

// Pool implements Storage.
func (s *IncusStorage) Pool(ctx context.Context) (string, error) {
	if s.PoolName != "" {
		return s.PoolName, nil
	}
	p, err := s.Incus.DefaultPool(ctx)
	if err != nil {
		return "", err
	}
	if p == "" {
		return "", fmt.Errorf("there is no default storage pool in Incus to keep volumes in; set storage.pool in the daemon configuration")
	}
	return p, nil
}

func ours(v *api.StorageVolume, labels map[string]string) bool {
	if v.Config[LabelManaged] != "true" {
		return false
	}
	for _, k := range []string{LabelEnvironment, LabelVolume} {
		if l, ok := labels[k]; ok && v.Config[k] != l {
			return false
		}
	}
	return true
}

// quotaRefused says whether Incus refused a size because the pool can't hold one.
func quotaRefused(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "quota")
}

// Ensure implements Storage.
func (s *IncusStorage) Ensure(ctx context.Context, pool, name string, size int64, labels map[string]string) (bool, error) {
	v, err := s.Incus.GetStorageVolume(ctx, pool, name)
	switch {
	case err == nil:
		if !ours(v, labels) {
			return false, ErrForeign
		}
		return v.Config["size"] != "", nil
	case !incus.IsNotFound(err):
		return false, err
	}
	post := api.StorageVolumesPost{Name: name}
	// No security.shifted: it needs idmapped mounts (or shiftfs) on the host, which a host in a container, such as the e2e
	// environment, does not have ("Required idmapping abilities not available" when the device starts). Containers that share the
	// default id map see the same owners without it; see "As built" in design/volumes.md.
	post.Config = map[string]string{}
	for k, l := range labels {
		post.Config[k] = l
	}
	post.Description = "wei volume (docs/volumes.md)"
	enforced := false
	if size > 0 {
		post.Config["size"] = strconv.FormatInt(size, 10)
		enforced = true
	}
	err = s.Incus.CreateStorageVolume(ctx, pool, post)
	if err != nil && post.Config[LabelInitialMode] != "" && strings.Contains(strings.ToLower(err.Error()), "initial") {
		// A pool whose driver does not know the key makes the volume as it makes any: the plugin's inbox then needs a user that can write there.
		delete(post.Config, LabelInitialMode)
		err = s.Incus.CreateStorageVolume(ctx, pool, post)
	}
	if err != nil && size > 0 && quotaRefused(err) {
		// A dir pool on a file system without project quotas can't hold a volume to a size: the volume is made without one, and
		// says so (Volume.size_enforced).
		delete(post.Config, "size")
		enforced = false
		err = s.Incus.CreateStorageVolume(ctx, pool, post)
	}
	if err != nil && incus.IsConflict(err) {
		// Made by someone else between our look and our create.
		return s.Ensure(ctx, pool, name, size, labels)
	}
	return enforced, err
}

// Resize implements Storage.
func (s *IncusStorage) Resize(ctx context.Context, pool, name string, size int64) (bool, error) {
	v, err := s.Incus.GetStorageVolume(ctx, pool, name)
	if err != nil {
		return false, err
	}
	if !ours(v, nil) {
		return false, ErrForeign
	}
	err = s.Incus.UpdateStorageVolumeConfig(ctx, pool, name, func(cfg map[string]string) map[string]string {
		if cfg == nil {
			cfg = map[string]string{}
		}
		cfg["size"] = strconv.FormatInt(size, 10)
		return cfg
	})
	return err == nil, err
}

// Remove implements Storage.
func (s *IncusStorage) Remove(ctx context.Context, pool, name string) error {
	v, err := s.Incus.GetStorageVolume(ctx, pool, name)
	if err != nil {
		if incus.IsNotFound(err) {
			return nil
		}
		return err
	}
	if !ours(v, nil) {
		return ErrForeign
	}
	if err := s.Incus.DeleteStorageVolume(ctx, pool, name); err != nil {
		switch {
		case incus.IsNotFound(err):
			return nil
		case incus.IsVolumeInUse(err):
			return ErrInUse
		}
		return err
	}
	return nil
}

// Usage implements Storage.
func (s *IncusStorage) Usage(ctx context.Context, pool, name string) int64 {
	used, _, err := s.Incus.StorageVolumeUsage(ctx, pool, name)
	if err != nil {
		return 0
	}
	return used
}

// ours checks that the volume is there and ours.
func (s *IncusStorage) mine(ctx context.Context, pool, name string) error {
	v, err := s.Incus.GetStorageVolume(ctx, pool, name)
	switch {
	case incus.IsNotFound(err):
		return ErrNoVolume
	case err != nil:
		return err
	case !ours(v, nil):
		return ErrForeign
	}
	return nil
}

// Snapshots implements Storage.
func (s *IncusStorage) Snapshots(ctx context.Context, pool, name string) ([]Snap, error) {
	if err := s.mine(ctx, pool, name); err != nil {
		return nil, err
	}
	list, err := s.Incus.ListStorageVolumeSnapshots(ctx, pool, name)
	if err != nil {
		return nil, err
	}
	out := make([]Snap, 0, len(list))
	for _, x := range list {
		// Incus names a snapshot of a volume "volume/snapshot" in some answers.
		n := x.Name
		if i := strings.LastIndex(n, "/"); i >= 0 {
			n = n[i+1:]
		}
		out = append(out, Snap{Name: n, CreatedAt: x.CreatedAt})
	}
	slices.SortStableFunc(out, func(a, b Snap) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// Snapshot implements Storage.
func (s *IncusStorage) Snapshot(ctx context.Context, pool, name, snap string) error {
	if err := s.mine(ctx, pool, name); err != nil {
		return err
	}
	err := s.Incus.CreateStorageVolumeSnapshot(ctx, pool, name, snap)
	if err != nil && incus.IsConflict(err) {
		return ErrSnapshotExists
	}
	return err
}

// DeleteSnapshot implements Storage.
func (s *IncusStorage) DeleteSnapshot(ctx context.Context, pool, name, snap string) error {
	if err := s.mine(ctx, pool, name); err != nil {
		return err
	}
	err := s.Incus.DeleteStorageVolumeSnapshot(ctx, pool, name, snap)
	if incus.IsNotFound(err) {
		return ErrNoSnapshot
	}
	return err
}

// Restore implements Storage.
func (s *IncusStorage) Restore(ctx context.Context, pool, name, snap string) error {
	if err := s.mine(ctx, pool, name); err != nil {
		return err
	}
	err := s.Incus.RestoreStorageVolumeSnapshot(ctx, pool, name, snap)
	switch {
	case incus.IsVolumeRunning(err):
		return ErrRunning
	case incus.IsNotFound(err):
		return ErrNoSnapshot
	}
	return err
}

// Export implements Storage.
func (s *IncusStorage) Export(ctx context.Context, pool, name string, w io.Writer) error {
	if err := s.mine(ctx, pool, name); err != nil {
		return err
	}
	return s.Incus.ExportStorageVolume(ctx, pool, name, w)
}

// Import implements Storage. Incus makes the volume from the tarball with the configuration the tarball carries; it is then given the
// configuration this daemon gives a volume (the labels, the size) and loses the rest, and a volume that could not be finished is removed.
func (s *IncusStorage) Import(ctx context.Context, pool, name string, size int64, labels map[string]string, r io.Reader) (bool, error) {
	switch v, err := s.Incus.GetStorageVolume(ctx, pool, name); {
	case err == nil && !ours(v, nil):
		return false, ErrForeign
	case err == nil:
		return false, ErrExists
	case !incus.IsNotFound(err):
		return false, err
	}
	if err := s.Incus.ImportStorageVolume(ctx, pool, name, r); err != nil {
		if incus.IsConflict(err) {
			return false, ErrExists
		}
		return false, err
	}
	setConfig := func(withSize bool) error {
		return s.Incus.UpdateStorageVolumeConfig(ctx, pool, name, func(cfg map[string]string) map[string]string {
			next := map[string]string{}
			for k, v := range cfg {
				if strings.HasPrefix(k, "volatile.") { // Incus's own
					next[k] = v
				}
			}
			for k, l := range labels {
				next[k] = l
			}
			if withSize && size > 0 {
				next["size"] = strconv.FormatInt(size, 10)
			}
			return next
		})
	}
	enforced := size > 0
	err := setConfig(true)
	if err != nil && size > 0 && quotaRefused(err) {
		enforced = false
		err = setConfig(false)
	}
	if err != nil {
		_ = s.Incus.DeleteStorageVolume(ctx, pool, name) // ours: it did not exist a moment ago
		return false, err
	}
	return enforced, nil
}

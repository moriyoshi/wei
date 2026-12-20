package incustest

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/api"
	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/internal/incus"
)

// Custom storage volumes, as Incus keeps them. What this models of the real thing:
//   - a volume is made in a pool that exists, once: the same name again is a 409;
//   - its config has the keys Incus knows (`size`, `security.*`, `snapshots.*`, `user.*`); another key is a 400;
//   - `UsedBy` is not stored: it is the instances whose disk devices name the volume, read when asked;
//   - a volume that an instance uses can't be deleted (a 400, "still in use"), and a disk device that names a volume that doesn't
//     exist is refused when the instance is created or changed;
//   - `size` needs a pool that holds quotas (SetPoolQuotas(false) is a `dir` pool on a file system without them).

func volKey(pool, name string) string { return pool + "|" + name }

// SetPoolQuotas says whether the pool can hold a volume to a size (default true). Without, creating a volume that has a `size`
// fails as Incus does on a `dir` pool whose file system has no project quotas.
func (f *Fake) SetPoolQuotas(v bool) { f.mu.Lock(); f.noQuota = !v; f.mu.Unlock() }

// SetPoolSource says what the pool's `source` setting is (a folder on the server's computer, as a `dir` pool has), "" for none (the default) or a
// pool of another driver.
func (f *Fake) SetPoolSource(source, driver string) {
	f.mu.Lock()
	f.poolSource, f.poolDriver = source, driver
	f.mu.Unlock()
}

func (f *Fake) poolExistsLocked(pool string) bool { return pool == f.pool || pool == "local" }

func validVolumeConfigKey(k string) bool {
	return k == "size" || strings.HasPrefix(k, "security.") || strings.HasPrefix(k, "snapshots.") || strings.HasPrefix(k, "user.") ||
		k == "initial.uid" || k == "initial.gid" || k == "initial.mode"
}

func (f *Fake) checkVolumeConfigLocked(cfg map[string]string) error {
	for k, v := range cfg {
		if !validVolumeConfigKey(k) {
			return incus.Errorf(http.StatusBadRequest, "Invalid config: Unknown configuration key %q", k)
		}
		if k == "size" && v != "" {
			if _, ok := parseSize(v); !ok {
				return incus.Errorf(http.StatusBadRequest, "Invalid config: Invalid value for \"size\": %q", v)
			}
			if f.noQuota {
				return incus.Errorf(http.StatusBadRequest, "Failed to create storage volume: Quotas are not supported on this storage pool")
			}
		}
	}
	return nil
}

// usersLocked lists the URLs of the instances whose disk devices have the volume.
func (f *Fake) usersLocked(pool, name string) []string {
	var out []string
	for n, fi := range f.insts {
		for _, d := range fi.inst.Devices {
			if d["type"] == "disk" && d["pool"] == pool && d["source"] == name && d["path"] != "/" {
				out = append(out, "/1.0/instances/"+n)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// checkVolumeDeviceLocked is what Incus checks of a disk device that names a custom volume.
func (f *Fake) checkVolumeDeviceLocked(dev string, d map[string]string) error {
	if d["pool"] == "" || d["path"] == "/" || d["source"] == "" || strings.HasPrefix(d["source"], "/") || strings.Contains(d["source"], ":") {
		return nil
	}
	if !f.poolExistsLocked(d["pool"]) {
		return incus.Errorf(http.StatusBadRequest, "Device %q: storage pool %q not found", dev, d["pool"])
	}
	if f.vols[volKey(d["pool"], d["source"])] == nil {
		return incus.Errorf(http.StatusBadRequest, "Failed add validation for device %q: Storage volume %q not found", dev, d["source"])
	}
	return nil
}

// SetIdmappedMounts says whether the fake's host can mount a volume shifted to a container's ids (security.shifted). A host in a
// container, such as the e2e podman environment, can't, and Incus then fails to start the device ("Required idmapping abilities not
// available"); the fake behaves like that host unless a test says otherwise.
func (f *Fake) SetIdmappedMounts(ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idmap = ok
}

// checkVolumeStartLocked is what Incus checks when a device is started (at the instance's start, or when it is added to a running
// instance): a volume with security.shifted needs idmapped mounts or shiftfs for a container.
func (f *Fake) checkVolumeStartLocked(typ string, dev map[string]map[string]string) error {
	if typ == "virtual-machine" || f.idmap {
		return nil
	}
	for name, d := range dev {
		if d["type"] != "disk" || d["pool"] == "" || d["source"] == "" {
			continue
		}
		if v := f.vols[volKey(d["pool"], d["source"])]; v != nil && v.Config["security.shifted"] == "true" {
			return incus.Errorf(http.StatusInternalServerError, "Failed to start device %q: Required idmapping abilities not available", name)
		}
	}
	return nil
}

// checkVolumeIdmapLocked is what Incus checks when a container's volume device starts (found on a real Incus: `volumes_vagrantfile`, two machines that
// share a volume and restart one after the other to attach synced folders, whose raw.idmap changes the map): a running container that has the same
// volume mounted with another map keeps the volume from being mounted with this one, "Idmaps of container ... and storage volume ... are not identical".
func (f *Fake) checkVolumeIdmapLocked(name string, fi *finst) error {
	if fi.inst.Type == "virtual-machine" {
		return nil
	}
	for dn, d := range fi.inst.Devices {
		if d["type"] != "disk" || d["pool"] == "" || d["source"] == "" {
			continue
		}
		if f.vols[volKey(d["pool"], d["source"])] == nil {
			continue
		}
		for on, other := range f.insts {
			if on == name || other.inst.StatusCode != api.Running || other.inst.Type == "virtual-machine" {
				continue
			}
			for _, od := range other.inst.Devices {
				if od["type"] == "disk" && od["pool"] == d["pool"] && od["source"] == d["source"] && other.inst.Config["raw.idmap"] != fi.inst.Config["raw.idmap"] {
					return incus.Errorf(http.StatusInternalServerError, "Failed to start device %q: Failed mounting volume: Failed shifting custom storage volume %q on storage pool %q: Idmaps of container %q and storage volume %q are not identical", dn, d["source"], d["pool"], on, d["source"])
				}
			}
		}
	}
	return nil
}

func (f *Fake) volumeLocked(pool, name string) api.StorageVolume {
	v := *f.vols[volKey(pool, name)]
	v.Config = cloneMap(v.Config)
	v.UsedBy = f.usersLocked(pool, name)
	return v
}

// GetStorageVolume implements incus.API.
func (f *Fake) GetStorageVolume(ctx context.Context, pool, name string) (*api.StorageVolume, error) {
	if err := f.begin("GetStorageVolume", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.poolExistsLocked(pool) {
		return nil, notFound("Storage pool", pool)
	}
	if f.vols[volKey(pool, name)] == nil {
		return nil, notFound("Storage volume", name)
	}
	v := f.volumeLocked(pool, name)
	return &v, nil
}

// ListStorageVolumes implements incus.API.
func (f *Fake) ListStorageVolumes(ctx context.Context, pool string) ([]api.StorageVolume, error) {
	if err := f.begin("ListStorageVolumes", pool); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.poolExistsLocked(pool) {
		return nil, notFound("Storage pool", pool)
	}
	var out []api.StorageVolume
	for k := range f.vols {
		if p, n, _ := strings.Cut(k, "|"); p == pool {
			out = append(out, f.volumeLocked(p, n))
		}
	}
	slices.SortFunc(out, func(a, b api.StorageVolume) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// CreateStorageVolume implements incus.API.
func (f *Fake) CreateStorageVolume(ctx context.Context, pool string, post api.StorageVolumesPost) error {
	if err := f.begin("CreateStorageVolume", post.Name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.poolExistsLocked(pool) {
		return notFound("Storage pool", pool)
	}
	if post.Name == "" || strings.ContainsAny(post.Name, "/\\ ") {
		return incus.Errorf(http.StatusBadRequest, "Invalid storage volume name %q", post.Name)
	}
	if f.vols[volKey(pool, post.Name)] != nil {
		return incus.Errorf(http.StatusConflict, "Volume by that name already exists")
	}
	if err := f.checkVolumeConfigLocked(post.Config); err != nil {
		return err
	}
	v := &api.StorageVolume{Name: post.Name, Type: "custom", ContentType: "filesystem", Project: "default", CreatedAt: time.Now()}
	v.Config, v.Description = cloneMap(post.Config), post.Description
	if v.Config == nil {
		v.Config = map[string]string{}
	}
	f.vols[volKey(pool, post.Name)] = v
	return nil
}

// UpdateStorageVolumeConfig implements incus.API.
func (f *Fake) UpdateStorageVolumeConfig(ctx context.Context, pool, name string, edit func(cfg map[string]string) map[string]string) error {
	if err := f.begin("UpdateStorageVolumeConfig", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[volKey(pool, name)]
	if v == nil {
		return notFound("Storage volume", name)
	}
	cfg := edit(cloneMap(v.Config))
	if err := f.checkVolumeConfigLocked(cfg); err != nil {
		return err
	}
	if n, _ := parseSize(cfg["size"]); n > 0 && n < f.vused[volKey(pool, name)] {
		return incus.Errorf(http.StatusBadRequest, "Failed to update storage volume: the volume holds %d bytes, more than %q", f.vused[volKey(pool, name)], cfg["size"])
	}
	v.Config = cfg
	return nil
}

// DeleteStorageVolume implements incus.API.
func (f *Fake) DeleteStorageVolume(ctx context.Context, pool, name string) error {
	if err := f.begin("DeleteStorageVolume", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vols[volKey(pool, name)] == nil {
		return notFound("Storage volume", name)
	}
	if users := f.usersLocked(pool, name); len(users) > 0 {
		return incus.Errorf(http.StatusBadRequest, "The storage volume is still in use by %s", strings.Join(users, ", "))
	}
	delete(f.vols, volKey(pool, name))
	delete(f.vsnaps, volKey(pool, name)) // Incus removes a volume's snapshots with it
	return nil
}

// --- Snapshots of custom volumes. What the fake models of Incus (seen on a real one, 2026-12-25, a dir pool): a snapshot can be taken
// while instances run; a name in use or with a "/" is refused; restoring is refused while any instance that has the volume is running
// or frozen ("Cannot restore custom volume used by running instances", also for a snapshot that does not exist: the running check
// comes first), and works when they are all stopped, even with the devices still on them; deleting the volume deletes its snapshots.
// The fake has no files: a snapshot remembers what the volume held (SetVolumeUsed) and a restore puts that back.

type vsnap struct {
	api.StorageVolumeSnapshot
	used int64
}

// ListStorageVolumeSnapshots implements incus.API.
func (f *Fake) ListStorageVolumeSnapshots(ctx context.Context, pool, name string) ([]api.StorageVolumeSnapshot, error) {
	if err := f.begin("ListStorageVolumeSnapshots", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vols[volKey(pool, name)] == nil {
		return nil, notFound("Storage volume", name)
	}
	var out []api.StorageVolumeSnapshot
	for _, s := range f.vsnaps[volKey(pool, name)] {
		s.StorageVolumeSnapshot.Config = cloneMap(s.StorageVolumeSnapshot.Config)
		out = append(out, s.StorageVolumeSnapshot)
	}
	return out, nil
}

// CreateStorageVolumeSnapshot implements incus.API.
func (f *Fake) CreateStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	if err := f.begin("CreateStorageVolumeSnapshot", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[volKey(pool, name)]
	if v == nil {
		return notFound("Storage volume", name)
	}
	if snapshot == "" || strings.Contains(snapshot, "/") {
		return incus.Errorf(http.StatusBadRequest, "Invalid storage volume snapshot name: Name contains invalid character \"/\"")
	}
	for _, s := range f.vsnaps[volKey(pool, name)] {
		if s.Name == snapshot {
			return incus.Errorf(http.StatusConflict, "Snapshot %q already in use", snapshot)
		}
	}
	s := vsnap{used: f.vused[volKey(pool, name)]}
	s.Name, s.Config, s.ContentType, s.CreatedAt = snapshot, cloneMap(v.Config), "filesystem", time.Now()
	f.vsnaps[volKey(pool, name)] = append(f.vsnaps[volKey(pool, name)], s)
	return nil
}

// DeleteStorageVolumeSnapshot implements incus.API.
func (f *Fake) DeleteStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	if err := f.begin("DeleteStorageVolumeSnapshot", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vols[volKey(pool, name)] == nil {
		return notFound("Storage volume", name)
	}
	list := f.vsnaps[volKey(pool, name)]
	for i, s := range list {
		if s.Name == snapshot {
			f.vsnaps[volKey(pool, name)] = slices.Delete(slices.Clone(list), i, i+1)
			return nil
		}
	}
	return notFound("Storage volume snapshot", snapshot)
}

// RestoreStorageVolumeSnapshot implements incus.API.
func (f *Fake) RestoreStorageVolumeSnapshot(ctx context.Context, pool, name, snapshot string) error {
	if err := f.begin("RestoreStorageVolumeSnapshot", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vols[volKey(pool, name)] == nil {
		return notFound("Storage volume", name)
	}
	for _, u := range f.usersLocked(pool, name) {
		if fi := f.insts[strings.TrimPrefix(u, "/1.0/instances/")]; fi != nil && (fi.inst.StatusCode == api.Running || fi.inst.StatusCode == api.Frozen) {
			return incus.Errorf(http.StatusBadRequest, "Cannot restore custom volume used by running instances")
		}
	}
	for _, s := range f.vsnaps[volKey(pool, name)] {
		if s.Name == snapshot {
			f.vused[volKey(pool, name)] = s.used
			f.vrestored[volKey(pool, name)] = snapshot
			return nil
		}
	}
	return notFound("Storage volume snapshot", snapshot)
}

// VolumeRestoredFrom is the snapshot the volume was last restored to ("" if none), for tests.
func (f *Fake) VolumeRestoredFrom(pool, name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vrestored[volKey(pool, name)]
}

// SetVolumeUsed sets what the pool says the volume holds, in bytes.
func (f *Fake) SetVolumeUsed(pool, name string, bytes int64) {
	f.mu.Lock()
	f.vused[volKey(pool, name)] = bytes
	f.mu.Unlock()
}

// parseSize reads a size as Incus does: a number of bytes, or one with KiB, MiB, GiB, TiB (or KB...) after it.
func parseSize(s string) (int64, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, false
	}
	switch strings.TrimSpace(s[i:]) {
	case "":
		return n, true
	case "KiB", "KB":
		return n << 10, true
	case "MiB", "MB":
		return n << 20, true
	case "GiB", "GB":
		return n << 30, true
	case "TiB", "TB":
		return n << 40, true
	}
	return 0, false
}

// StorageVolumeUsage implements incus.API.
func (f *Fake) StorageVolumeUsage(ctx context.Context, pool, name string) (int64, int64, error) {
	if err := f.begin("StorageVolumeUsage", name); err != nil {
		return 0, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.vols[volKey(pool, name)]
	if v == nil {
		return 0, 0, notFound("Storage volume", name)
	}
	total, _ := parseSize(v.Config["size"])
	return f.vused[volKey(pool, name)], total, nil
}

// Volumes lists the custom volumes the fake holds, for tests ("pool|name").
func (f *Fake) Volumes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.vols {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// --- Backups of custom volumes. As seen on a real Incus (2026-12-26, a dir pool): a gzip tarball with backup/index.yaml (name, backend,
// pool, the snapshot names, optimized, type custom, and config.volume and config.volume_snapshots as the API shows them),
// backup/volume/... and backup/volume-snapshots/NAME/...; an import (with the name override) makes the volume with the configuration the
// index carries, its created_at and its snapshots. The fake has no files: the volume holds one note.

type backupVol struct {
	Name        string            `yaml:"name"`
	Type        string            `yaml:"type,omitempty"`
	ContentType string            `yaml:"content_type"`
	Config      map[string]string `yaml:"config"`
	Description string            `yaml:"description"`
	CreatedAt   time.Time         `yaml:"created_at"`
}

type backupDoc struct {
	Name      string   `yaml:"name"`
	Backend   string   `yaml:"backend"`
	Pool      string   `yaml:"pool"`
	Snapshots []string `yaml:"snapshots,omitempty"`
	Optimized bool     `yaml:"optimized"`
	Type      string   `yaml:"type"`
	Config    struct {
		Volume          *backupVol  `yaml:"volume"`
		VolumeSnapshots []backupVol `yaml:"volume_snapshots,omitempty"`
	} `yaml:"config"`
}

// ExportStorageVolume implements incus.API.
func (f *Fake) ExportStorageVolume(ctx context.Context, pool, name string, w io.Writer) error {
	if err := f.begin("ExportStorageVolume", name); err != nil {
		return err
	}
	f.mu.Lock()
	v := f.vols[volKey(pool, name)]
	if v == nil {
		f.mu.Unlock()
		return notFound("Storage volume", name)
	}
	doc := backupDoc{Name: name, Backend: "dir", Pool: pool, Type: "custom"}
	doc.Config.Volume = &backupVol{Name: name, Type: "custom", ContentType: "filesystem", Config: cloneMap(v.Config), CreatedAt: v.CreatedAt.UTC()}
	snaps := f.vsnaps[volKey(pool, name)]
	for _, s := range snaps {
		doc.Snapshots = append(doc.Snapshots, s.Name)
		doc.Config.VolumeSnapshots = append(doc.Config.VolumeSnapshots, backupVol{Name: s.Name, ContentType: "filesystem", Config: cloneMap(s.Config), CreatedAt: s.CreatedAt.UTC()})
	}
	used := f.vused[volKey(pool, name)]
	f.mu.Unlock()
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	put := func(n string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	dir := func(n string) error { return tw.WriteHeader(&tar.Header{Name: n, Mode: 0o711, Typeflag: tar.TypeDir}) }
	note := []byte("the fake has no files; the volume held " + strconv.FormatInt(used, 10) + " bytes\n")
	steps := []func() error{
		func() error { return put("backup/index.yaml", raw) },
		func() error { return dir("backup/volume") },
		func() error { return put("backup/volume/note.txt", note) },
	}
	for _, s := range snaps {
		n := s.Name
		steps = append(steps, func() error { return dir("backup/volume-snapshots/" + n) }, func() error { return put("backup/volume-snapshots/"+n+"/note.txt", note) })
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// ImportStorageVolume implements incus.API.
func (f *Fake) ImportStorageVolume(ctx context.Context, pool, name string, r io.Reader) error {
	if err := f.begin("ImportStorageVolume", name); err != nil {
		return err
	}
	var src io.Reader
	br := bufio.NewReader(r)
	if h, _ := br.Peek(2); len(h) == 2 && h[0] == 0x1f && h[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return incus.Errorf(http.StatusBadRequest, "Failed to read the backup: %v", err)
		}
		src = gz
	} else {
		src = br
	}
	tr := tar.NewReader(src)
	var doc *backupDoc
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return incus.Errorf(http.StatusBadRequest, "Error reading backup file info: %v", err)
		}
		if hdr.Name == "backup/index.yaml" {
			doc = &backupDoc{}
			if err := yaml.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(doc); err != nil {
				return incus.Errorf(http.StatusBadRequest, "Failed to read the backup index: %v", err)
			}
		}
	}
	if doc == nil {
		return incus.Errorf(http.StatusBadRequest, "Backup is missing at %q", "backup/index.yaml")
	}
	if doc.Config.Volume == nil {
		return incus.Errorf(http.StatusBadRequest, "Backup has no volume in its index")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.poolExistsLocked(pool) {
		return notFound("Storage pool", pool)
	}
	if f.vols[volKey(pool, name)] != nil {
		return incus.Errorf(http.StatusConflict, "Volume by that name already exists")
	}
	if err := f.checkVolumeConfigLocked(doc.Config.Volume.Config); err != nil {
		return err
	}
	v := &api.StorageVolume{Name: name, Type: "custom", ContentType: "filesystem", Project: "default", CreatedAt: doc.Config.Volume.CreatedAt}
	v.Config = cloneMap(doc.Config.Volume.Config)
	if v.Config == nil {
		v.Config = map[string]string{}
	}
	f.vols[volKey(pool, name)] = v
	for _, s := range doc.Config.VolumeSnapshots {
		sn := vsnap{}
		sn.Name, sn.Config, sn.ContentType, sn.CreatedAt = s.Name, cloneMap(s.Config), "filesystem", s.CreatedAt
		f.vsnaps[volKey(pool, name)] = append(f.vsnaps[volKey(pool, name)], sn)
	}
	return nil
}

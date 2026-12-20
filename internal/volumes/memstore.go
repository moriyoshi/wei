package volumes

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// MemStorage keeps volumes in memory, for the fake daemon (the developer build and the scenarios of the fake target). It marks
// its objects as ours the way IncusStorage does, so that the rules about foreign ones hold here too.
type MemStorage struct {
	mu   sync.Mutex
	vols map[string]map[string]string // pool|name -> labels
	size map[string]int64
	snap map[string][]Snap
}

var _ Storage = (*MemStorage)(nil)

// NewMemStorage returns an empty store with the pool "default".
func NewMemStorage() *MemStorage {
	return &MemStorage{vols: map[string]map[string]string{}, size: map[string]int64{}, snap: map[string][]Snap{}}
}

// Pool implements Storage.
func (m *MemStorage) Pool(context.Context) (string, error) { return "default", nil }

// Ensure implements Storage.
func (m *MemStorage) Ensure(_ context.Context, pool, name string, size int64, labels map[string]string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.vols[pool+"|"+name]; ok {
		if l[LabelManaged] != "true" {
			return false, ErrForeign
		}
		return m.size[pool+"|"+name] > 0, nil
	}
	l := map[string]string{}
	for k, v := range labels {
		l[k] = v
	}
	m.vols[pool+"|"+name], m.size[pool+"|"+name] = l, size
	return size > 0, nil
}

// Resize implements Storage.
func (m *MemStorage) Resize(_ context.Context, pool, name string, size int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vols[pool+"|"+name]; !ok {
		return false, ErrForeign
	}
	m.size[pool+"|"+name] = size
	return true, nil
}

// Remove implements Storage.
func (m *MemStorage) Remove(_ context.Context, pool, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.vols, pool+"|"+name)
	delete(m.size, pool+"|"+name)
	delete(m.snap, pool+"|"+name)
	return nil
}

// Usage implements Storage.
func (m *MemStorage) Usage(context.Context, string, string) int64 { return 0 }

func (m *MemStorage) mineLocked(pool, name string) error {
	l, ok := m.vols[pool+"|"+name]
	switch {
	case !ok:
		return ErrNoVolume
	case l[LabelManaged] != "true":
		return ErrForeign
	}
	return nil
}

// Snapshots implements Storage.
func (m *MemStorage) Snapshots(_ context.Context, pool, name string) ([]Snap, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mineLocked(pool, name); err != nil {
		return nil, err
	}
	return append([]Snap(nil), m.snap[pool+"|"+name]...), nil
}

// Snapshot implements Storage.
func (m *MemStorage) Snapshot(_ context.Context, pool, name, snap string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mineLocked(pool, name); err != nil {
		return err
	}
	for _, s := range m.snap[pool+"|"+name] {
		if s.Name == snap {
			return ErrSnapshotExists
		}
	}
	m.snap[pool+"|"+name] = append(m.snap[pool+"|"+name], Snap{Name: snap, CreatedAt: time.Now()})
	return nil
}

// DeleteSnapshot implements Storage.
func (m *MemStorage) DeleteSnapshot(_ context.Context, pool, name, snap string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mineLocked(pool, name); err != nil {
		return err
	}
	list := m.snap[pool+"|"+name]
	for i, s := range list {
		if s.Name == snap {
			m.snap[pool+"|"+name] = slices.Delete(slices.Clone(list), i, i+1)
			return nil
		}
	}
	return ErrNoSnapshot
}

// Restore implements Storage. The memory store has no files: the restore only checks that the snapshot is there.
func (m *MemStorage) Restore(_ context.Context, pool, name, snap string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.mineLocked(pool, name); err != nil {
		return err
	}
	if !slices.ContainsFunc(m.snap[pool+"|"+name], func(s Snap) bool { return s.Name == snap }) {
		return ErrNoSnapshot
	}
	return nil
}

// Names lists the volumes held, as "pool|name" (tests).
func (m *MemStorage) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.vols {
		out = append(out, k)
	}
	return out
}

// Export implements Storage. The memory store has no files: the tarball is a real Incus-shaped backup of a volume that holds one note,
// so that the fake daemon's export and import go through the same checks as a real one's.
func (m *MemStorage) Export(_ context.Context, pool, name string, w io.Writer) error {
	m.mu.Lock()
	if err := m.mineLocked(pool, name); err != nil {
		m.mu.Unlock()
		return err
	}
	labels, size, snaps := map[string]string{}, m.size[pool+"|"+name], slices.Clone(m.snap[pool+"|"+name])
	for k, v := range m.vols[pool+"|"+name] {
		labels[k] = v
	}
	m.mu.Unlock()
	cfg := map[string]string{}
	for k, v := range labels {
		cfg[k] = v
	}
	if size > 0 {
		cfg["size"] = strconv.FormatInt(size, 10)
	}
	var idx backupIndex
	idx.Name, idx.Type = name, "custom"
	idx.Config.Volume = &backupIndexVolume{Name: name, Type: "custom", ContentType: "filesystem", Config: cfg}
	for _, sn := range snaps {
		idx.Snapshots = append(idx.Snapshots, sn.Name)
		idx.Config.VolumeSnapshots = append(idx.Config.VolumeSnapshots, backupIndexVolume{Name: sn.Name, ContentType: "filesystem", Config: cfg})
	}
	raw, err := yaml.Marshal(idx)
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
	if err := put("backup/index.yaml", raw); err != nil {
		return err
	}
	if err := dir("backup/volume"); err != nil {
		return err
	}
	if err := put("backup/volume/note.txt", []byte("the memory store has no files\n")); err != nil {
		return err
	}
	for _, sn := range snaps {
		if err := dir("backup/volume-snapshots/" + sn.Name); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// Import implements Storage.
func (m *MemStorage) Import(_ context.Context, pool, name string, size int64, labels map[string]string, r io.Reader) (bool, error) {
	m.mu.Lock()
	if l, ok := m.vols[pool+"|"+name]; ok {
		m.mu.Unlock()
		if l[LabelManaged] != "true" {
			return false, ErrForeign
		}
		return false, ErrExists
	}
	m.mu.Unlock()
	info, err := scanBackup(r)
	if err != nil {
		return false, err
	}
	l := map[string]string{}
	for k, v := range labels {
		l[k] = v
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vols[pool+"|"+name], m.size[pool+"|"+name] = l, size
	for _, sn := range info.Snapshots {
		m.snap[pool+"|"+name] = append(m.snap[pool+"|"+name], Snap{Name: sn, CreatedAt: time.Now()})
	}
	return size > 0, nil
}

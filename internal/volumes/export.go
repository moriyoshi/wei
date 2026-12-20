package volumes

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// ArchiveName is the file name an export is offered under.
func ArchiveName(env, volume string) string { return "wei-volume-" + env + "-" + volume + ".tar.gz" }

// counting counts the bytes that pass.
type counting struct {
	w io.Writer
	n int64
}

func (c *counting) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// exportTarget finds the volume for an export: kept volumes can be exported (that is how their data is got out; they can't be restored),
// and a secret volume can't.
func (s *Service) exportTarget(ctx context.Context, env, name string) (*record, error) {
	if _, err := s.checkKept(ctx, env); err != nil {
		return nil, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	s.mu.Unlock()
	if r == nil {
		return nil, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if r.Kind == string(api.VolumeSecret) {
		return nil, conflict(api.CodeVolumeNoExport, "volume %s is a secret volume, which is not exported: its values are write-only and never leave the daemon (to move them, set the files again in the other volume)", r.Name)
	}
	return r, nil
}

// ExportCheck says whether the volume can be exported now, with the refusals that Export would give before its first byte (a volume that
// is gone, a secret volume, one not made in Incus yet, one that is not ours). It writes nothing to the change log.
func (s *Service) ExportCheck(ctx context.Context, env, name string) error {
	r, err := s.exportTarget(ctx, env, name)
	if err != nil {
		return err
	}
	if r.Kind == string(api.VolumeConfig) {
		return nil
	}
	_, _, err = s.sharedForExport(ctx, r)
	return err
}

// sharedForExport finds where a shared volume is in Incus, with a look at it first, so that a volume that is gone or is not ours is an
// answer and not a download that fails.
func (s *Service) sharedForExport(ctx context.Context, r *record) (pool, obj string, err error) {
	s.mu.Lock()
	pool, obj, ready := r.Pool, r.Incus, r.Ready
	s.mu.Unlock()
	if !ready || pool == "" {
		return "", "", conflict(api.CodeVolumesUnavailable, "volume %s is not made in Incus yet (%s): there is nothing to export", r.Name, orWord(r.Reason, "Incus can't be used now"))
	}
	if _, err := s.o.Storage.Snapshots(ctx, pool, obj); err != nil {
		return "", "", s.storageSnapErr(r, err)
	}
	return pool, obj, nil
}

// Export sends a volume as an archive. begin is called once the volume is known to be exportable and before the first byte (a handler
// sets its headers there): it says the name the archive is offered under and gives the writer. An error before begin is the whole answer; one
// after it is a stream that ends short, and the caller must not tell it as a clean end.
//
// A shared volume is an Incus backup tarball taken from the pool while the machines run, with its snapshots, streamed through (nothing is
// kept in memory or in Incus); a config volume is an archive of ours with its files and snapshots. A secret volume is refused.
func (s *Service) Export(ctx context.Context, env, name, by string, begin func(filename string) (io.Writer, error)) error {
	r, err := s.exportTarget(ctx, env, name)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) && ee.Code == api.CodeVolumeNoExport {
			s.note(env, "export", name, "", "", by, "refused", err.Error())
		}
		return err
	}
	if r.Kind == string(api.VolumeConfig) {
		s.mu.Lock()
		files := s.filesLocked(env, r)
		snaps := make([]snapRec, len(r.Snaps))
		copy(snaps, r.Snaps)
		s.mu.Unlock()
		var buf bytes.Buffer
		if err := writeConfigArchive(&buf, r.Name, files, snaps, s.o.Now()); err != nil {
			s.note(env, "export", r.Name, "", "", by, "failed", err.Error())
			return err
		}
		w, err := begin(ArchiveName(env, r.Name))
		if err != nil {
			return err
		}
		n, err := io.Copy(w, &buf)
		if err != nil {
			s.note(env, "export", r.Name, "", "", by, "failed", err.Error())
			return err
		}
		s.note(env, "export", r.Name, "", "", by, "ok", fmt.Sprintf("config, %d file(s), %d snapshot(s), %d bytes", len(files), len(snaps), n))
		return nil
	}
	pool, obj, err := s.sharedForExport(ctx, r)
	if err != nil {
		return err
	}
	w, err := begin(ArchiveName(env, r.Name))
	if err != nil {
		return err
	}
	cw := &counting{w: w}
	if err := s.o.Storage.Export(ctx, pool, obj, cw); err != nil {
		s.note(env, "export", r.Name, "", "", by, "failed", fmt.Sprintf("%v (after %d bytes)", err, cw.n))
		return s.storageSnapErr(r, err)
	}
	s.note(env, "export", r.Name, "", "", by, "ok", fmt.Sprintf("shared, %d bytes", cw.n))
	return nil
}

// Import makes a volume of the environment from an archive that an export made. body is spooled to a private file (at most limit bytes),
// read through once, and only then used: a config volume is made of what the scan found, a shared volume's tarball is given to Incus
// as it is, after the scan has found nothing wrong with any entry. name, when given, is the new volume's name; else the archive's own.
func (s *Service) Import(ctx context.Context, env, name string, body io.Reader, limit int64, by string) (api.Volume, error) {
	if name != "" {
		if !api.ValidName(name) {
			return api.Volume{}, invalid("/name", "%q is not a valid volume name: letters, digits, '-' and '_', at most 63, starting with a letter or digit", name)
		}
		if reservedName(name) {
			return api.Volume{}, errReserved("/name", name)
		}
	}
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	dir := ""
	if s.o.Dir != "" {
		dir = filepath.Join(s.o.Dir, "volume-import")
	}
	f, size, err := spool(dir, body, limit)
	if err != nil {
		return api.Volume{}, err
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	fail := func(err error) (api.Volume, error) {
		var ee *engine.Error
		if errors.As(err, &ee) && (ee.Kind == engine.KindInvalid || ee.Kind == engine.KindConflict) {
			s.note(env, "import", orWord(name, "(archive)"), "", "", by, "refused", err.Error())
		}
		return api.Volume{}, err
	}
	kind, err := sniffArchive(f)
	if err != nil {
		return fail(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return api.Volume{}, err
	}
	if kind == api.VolumeConfig {
		a, err := readConfigArchive(f)
		if err != nil {
			return fail(err)
		}
		if name == "" {
			name = a.Name
			if reservedName(name) {
				return fail(errReserved("/name", name))
			}
		}
		req := api.VolumeRequest{Name: api.Name(name), Kind: api.VolumeConfig}
		for k, v := range a.Files {
			req.Files = append(req.Files, api.VolumeFileRequest{Key: k, ContentBase64: strPtr(base64.StdEncoding.EncodeToString(v))})
		}
		s.op.Lock()
		defer s.op.Unlock()
		s.mu.Lock()
		inUse := s.volLocked(env, name) != nil
		s.mu.Unlock()
		if inUse {
			return fail(engine.Conflict("volume %s exists in environment %s: import under another name (--name)", name, env))
		}
		v, err := s.createLocked(ctx, env, req, SourcePerson, a.Snaps)
		if err != nil {
			return fail(err)
		}
		s.note(env, "import", name, "", "", by, "ok", fmt.Sprintf("config, %d file(s), %d snapshot(s), %d bytes of archive", len(a.Files), len(a.Snaps), size))
		return v, nil
	}
	info, err := scanBackup(f)
	if err != nil {
		return fail(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return api.Volume{}, err
	}
	if name == "" {
		name = info.Name
		if reservedName(name) {
			return fail(errReserved("/name", name))
		}
	}
	// The quota: the archive's, else the default; never less than the volume holds.
	quota := info.Size
	switch {
	case quota != 0 && (quota < api.MinVolumeSize || quota > api.MaxVolumeSize):
		return fail(badArchive("says the volume's size is %d bytes; a volume's size is from %d to %d", quota, api.MinVolumeSize, int64(api.MaxVolumeSize)))
	case quota == 0:
		quota = api.DefaultVolumeSize
	}
	if info.Content > quota {
		quota = (info.Content + api.MinVolumeSize - 1) / api.MinVolumeSize * api.MinVolumeSize
		if quota > api.MaxVolumeSize {
			return fail(badArchive("holds %d bytes of files, more than the %d a volume can be", info.Content, int64(api.MaxVolumeSize)))
		}
	}
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	if s.volLocked(env, name) != nil {
		s.mu.Unlock()
		return fail(engine.Conflict("volume %s exists in environment %s: import under another name (--name)", name, env))
	}
	if e := s.d.Environments[env]; e != nil && e.counted() >= api.MaxVolumesPerEnvironment {
		s.mu.Unlock()
		return fail(engine.Conflict("environment %s has %d volumes, the most there are", env, len(e.Volumes)))
	}
	err = s.checkImportLocked(name, quota, len(info.Snapshots))
	s.mu.Unlock()
	if err != nil {
		return fail(err)
	}
	pool, err := s.o.Storage.Pool(ctx)
	if err != nil {
		return api.Volume{}, engine.Unavailable("%s", err.Error())
	}
	obj := machine.VolumeObjectName(env, name)
	labels := map[string]string{LabelManaged: "true", LabelEnvironment: env, LabelVolume: name}
	// Incus is handed what the scan saw (gzip or plain tar as it is; xz and zstd decoded by the daemon, recompressed as gzip on the way).
	rc, err := handoff(f, maxBackupStream)
	if err != nil {
		return fail(err)
	}
	enforced, err := s.o.Storage.Import(ctx, pool, obj, quota, labels, rc)
	_ = rc.Close()
	switch {
	case errors.Is(err, ErrForeign):
		return fail(conflict(api.CodeVolumeForeign, "an Incus volume named %s exists that this daemon did not make; it is left alone", obj))
	case errors.Is(err, ErrExists):
		return fail(conflict(api.CodeVolumeForeign, "an Incus volume named %s exists, made by this daemon, that it has no record of; it is left alone (delete it in Incus, or import under another name)", obj))
	case err != nil:
		var ee *engine.Error
		if errors.As(err, &ee) {
			return fail(err)
		}
		s.note(env, "import", name, "", "", by, "failed", err.Error())
		return api.Volume{}, fmt.Errorf("incus could not import the archive: %w", err)
	}
	r := &record{Name: name, Kind: string(api.VolumeShared), Source: SourcePerson, SizeBytes: quota, SizeEnforced: enforced, Pool: pool, Incus: obj, Ready: true,
		CreatedAt: s.o.Now().UTC(), SnapCount: len(info.Snapshots)}
	s.mu.Lock()
	e := s.envLocked(env, true)
	e.Volumes = append(e.Volumes, r)
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		_ = s.o.Storage.Remove(ctx, pool, obj)
		return api.Volume{}, err
	}
	s.note(env, "import", name, "", "", by, "ok", fmt.Sprintf("shared, %d bytes, %d snapshot(s), %d bytes of archive", quota, len(info.Snapshots), size))
	return s.Get(ctx, env, name)
}

func strPtr(s string) *string { return &s }

// checkImportLocked refuses a volume of quota bytes with snaps snapshots (each counting at the volume's size) that would bring the shared
// volumes over volumes.max_total_bytes (mu held).
func (s *Service) checkImportLocked(name string, quota int64, snaps int) error {
	max := s.o.MaxTotalBytes
	if max <= 0 {
		return nil
	}
	total, want := s.totalLocked(), quota*int64(1+snaps)
	if total+want <= max {
		return nil
	}
	with := ""
	if snaps > 0 {
		with = fmt.Sprintf(", with its %d snapshot(s) counting at the same size", snaps)
	}
	return conflict(api.CodeVolumeCapReached, "importing %s (%s%s) would bring the shared volumes of all environments to %s; this daemon allows %s in all (volumes.max_total_bytes) and they have %s now: delete a snapshot or a volume, or ask the administrator to raise the limit",
		name, humanBytes(quota), with, humanBytes(total+want), humanBytes(max), humanBytes(total))
}

// sniffArchive says which kind of archive this is from its first entry: ours (a config volume's) or an Incus backup (a shared volume's).
func sniffArchive(r io.Reader) (api.VolumeKind, error) {
	src, closeSrc, err := tarSource(r, maxSniffStream)
	if err != nil {
		return "", err
	}
	defer closeSrc()
	hdr, err := tar.NewReader(src).Next()
	if err != nil {
		if err == io.EOF {
			return "", badArchive("is empty")
		}
		return "", tarErr(err)
	}
	switch {
	case hdr.Name == archiveManifest:
		return api.VolumeConfig, nil
	case len(hdr.Name) >= 7 && hdr.Name[:7] == "backup/", hdr.Name == "backup":
		return api.VolumeShared, nil
	}
	return "", badArchive("begins with %q: not an export made by wei (a config volume's begins with %s, a shared volume's with backup/)", clip(hdr.Name), archiveManifest)
}

package state

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/api"
)

// UploadMaxAge is how long an unreferenced upload is kept.
const UploadMaxAge = 24 * time.Hour

// ErrTooLarge is returned when an upload exceeds the size limit.
var ErrTooLarge = errors.New("upload is too large")

func (s *Store) uploadPath(id string) (string, error) {
	if !api.ValidUploadID(id) {
		return "", ErrNotFound
	}
	return filepath.Join(s.root, "uploads", id), nil
}

// PutUpload streams r to disk while hashing it, and stores it under its
// SHA-256. Content larger than maxSize fails with ErrTooLarge and leaves
// nothing behind. Storing identical content again returns the same ID and
// restarts the 24 hour clock instead of writing a second copy.
func (s *Store) PutUpload(r io.Reader, maxSize int64, now time.Time) (api.UploadResult, error) {
	tmp, err := os.CreateTemp(filepath.Join(s.root, "uploads", ".tmp"), "up-*")
	if err != nil {
		return api.UploadResult{}, err
	}
	tmpName := tmp.Name()
	fail := func(err error) (api.UploadResult, error) {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return api.UploadResult{}, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	h := sha256.New()
	// One byte past the limit tells "exactly at the limit" from "over".
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, maxSize+1))
	if err != nil {
		return fail(err)
	}
	if n > maxSize {
		return fail(ErrTooLarge)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return api.UploadResult{}, err
	}
	id := hex.EncodeToString(h.Sum(nil))
	dst, _ := s.uploadPath(id)

	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if _, err := os.Stat(dst); err == nil {
		_ = os.Remove(tmpName)
		_ = os.Chtimes(dst, now, now)
	} else if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return api.UploadResult{}, err
	} else {
		_ = os.Chtimes(dst, now, now)
	}
	return api.UploadResult{ID: api.UploadID(id), Size: n}, nil
}

// OpenUpload opens a stored upload for reading.
func (s *Store) OpenUpload(id string) (*os.File, int64, error) {
	p, err := s.uploadPath(id)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// HasUpload reports whether an upload is stored.
func (s *Store) HasUpload(id string) bool {
	p, err := s.uploadPath(id)
	if err != nil {
		return false
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	_, err = os.Stat(p)
	return err == nil
}

func (s *Store) touchUploads(ids []string, now time.Time) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	for _, id := range ids {
		if p, err := s.uploadPath(id); err == nil {
			_ = os.Chtimes(p, now, now)
		}
	}
}

// ReferencedUploads returns the uploads named by stored specs.
func (s *Store) ReferencedUploads() (map[string]bool, error) {
	specs, err := s.ListSpecs()
	refs := map[string]bool{}
	for _, sp := range specs {
		for _, id := range SpecUploads(sp.Spec) {
			refs[id] = true
		}
	}
	return refs, err
}

// GCUploads deletes uploads older than UploadMaxAge that no stored spec and
// no entry in extraRefs (for example the box an operation is importing) refers
// to. If any spec failed to load it deletes nothing: an unreadable spec might
// be the one that refers to an upload. It also clears temporary files of uploads abandoned for as long.
func (s *Store) GCUploads(now time.Time, extraRefs map[string]bool) (removed int, err error) {
	refs, err := s.ReferencedUploads()
	if err != nil {
		return 0, fmt.Errorf("state: not collecting uploads, a spec is unreadable: %w", err)
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()

	tmpDir := filepath.Join(s.root, "uploads", ".tmp")
	if entries, err := os.ReadDir(tmpDir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > UploadMaxAge {
				_ = os.Remove(filepath.Join(tmpDir, e.Name()))
			}
		}
	}

	entries, err := os.ReadDir(filepath.Join(s.root, "uploads"))
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		id := e.Name()
		if e.IsDir() || !api.ValidUploadID(id) || refs[id] || extraRefs[id] {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) <= UploadMaxAge {
			continue
		}
		if err := os.Remove(filepath.Join(s.root, "uploads", id)); err == nil {
			removed++
		}
	}
	return removed, nil
}

// SessionPrefix starts the names of the files of uploads in pieces, in
// UploadTempDir. Open removes them: a session doesn't outlive the daemon.
const SessionPrefix = "sess-"

// UploadTempDir is where files that are still being uploaded live.
func (s *Store) UploadTempDir() string { return filepath.Join(s.root, "uploads", ".tmp") }

// AdoptUpload moves a finished file of an upload in pieces (made in
// UploadTempDir, 0600) into the uploads under its SHA-256, as PutUpload does:
// identical content that is stored already is kept and its 24 hours restart.
// The file is gone afterwards in both cases.
func (s *Store) AdoptUpload(tmpPath, id string, now time.Time) error {
	dst, err := s.uploadPath(id)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if _, err := os.Stat(dst); err == nil {
		_ = os.Remove(tmpPath)
	} else if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Chtimes(dst, now, now)
	return nil
}

// UploadSize returns the size of a stored upload.
func (s *Store) UploadSize(id string) (int64, error) {
	f, n, err := s.OpenUpload(id)
	if err != nil {
		return 0, err
	}
	f.Close()
	return n, nil
}

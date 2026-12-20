// Package state is the daemon's on-disk storage: environment specs,
// content-addressed uploads and per-operation event logs. Incus itself is the
// source of truth for machines; only what Incus can't hold lives here.
//
// Everything is written 0600 inside 0700 directories because specs may carry
// secrets (provisioner environment variables) and uploads may carry keys.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrNotFound is returned when a spec, upload or operation doesn't exist.
var ErrNotFound = errors.New("not found")

// ErrExists is returned by CreateSpec when the environment is already there.
var ErrExists = errors.New("already exists")

// Store is a state directory.
type Store struct {
	root string

	// uploadMu orders garbage collection against uploads that deduplicate
	// onto an existing file: without it a collection could delete a file in
	// the instant after another request decided to reuse it.
	uploadMu sync.Mutex

	// specMu makes a change to a spec and the checks that go with it one
	// step: writes, creates and deletes of specs/<name>.json. Reads don't
	// take it; they see a whole file either way.
	specMu sync.Mutex

	// suggestMu makes a read and the write that follows it one step (boxplugins.go).
	suggestMu sync.Mutex
}

// Open creates the directory layout under root and removes leftovers of
// interrupted writes.
func Open(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("state: empty root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	s := &Store{root: abs}
	for _, d := range []string{"", "specs", "uploads", "uploads/.tmp", "operations"} {
		if err := os.MkdirAll(filepath.Join(abs, d), 0o700); err != nil {
			return nil, fmt.Errorf("state: %w", err)
		}
	}
	s.cleanTemp(abs)
	s.cleanTemp(filepath.Join(abs, "specs"))
	s.cleanTemp(filepath.Join(abs, "operations"))
	s.cleanSessions(filepath.Join(abs, "uploads", ".tmp"))
	return s, nil
}

// Root returns the state directory.
func (s *Store) Root() string { return s.root }

// cleanSessions removes the files of uploads in pieces that a previous daemon
// left: their sessions were in memory.
func (s *Store) cleanSessions(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), SessionPrefix) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (s *Store) cleanTemp(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeFileAtomic replaces path with data. A crash leaves either the old or
// the new file, never a torn one.
func writeFileAtomic(path string, data []byte) error { return writeFile(path, data, false) }

// writeFileNew writes path only if nothing is there: the finished temporary
// file is linked into place, and a link never replaces an existing name.
func writeFileNew(path string, data []byte) error { return writeFile(path, data, true) }

func writeFile(path string, data []byte, exclusive bool) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if exclusive {
		err := os.Link(name, path)
		_ = os.Remove(name)
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
		if err != nil {
			return err
		}
		return syncDir(dir)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	// Some filesystems refuse to fsync a directory; the rename has still
	// happened, so don't fail the write over it.
	_ = d.Sync()
	return nil
}

package pkgfile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Store keeps packages by the SHA-256 of their bytes, one file each (`<dir>/<digest>`). The name is the digest, so a file that no longer hashes
// to its name is refused (ErrCorrupt) when it is used again: the window between "reviewed" and "run" is closed by a hash, which costs little.
type Store struct {
	dir string
	mu  sync.Mutex
}

// ErrNotFound is a digest the store does not have.
var ErrNotFound = errors.New("no such package")

// ErrCorrupt is a stored file that no longer hashes to its name.
type ErrCorrupt struct{ Digest, Got string }

func (e *ErrCorrupt) Error() string {
	return fmt.Sprintf("the stored package %s now hashes to %s: it was changed after it was stored", e.Digest, e.Got)
}

// ErrTooLarge is an upload over the limit.
type ErrTooLarge struct{ Max int64 }

func (e *ErrTooLarge) Error() string {
	return fmt.Sprintf("the package is larger than %d bytes", e.Max)
}

// ErrMismatch is an upload whose bytes do not hash to the digest the sender gave.
type ErrMismatch struct{ Want, Got string }

func (e *ErrMismatch) Error() string {
	return fmt.Sprintf("the package hashes to %s, and the digest given is %s", e.Got, e.Want)
}

// OpenStore opens (and makes, owner only) the store's folder.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir}
	s.sweep()
	return s, nil
}

// sweep removes what an interrupted upload left.
func (s *Store) sweep() {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			_ = os.Remove(filepath.Join(s.dir, e.Name()))
		}
	}
}

// Dir is the store's folder.
func (s *Store) Dir() string { return s.dir }

// Path is where the package of a digest is (it may not exist). A digest that is not 64 hexadecimal digits has no path.
func (s *Store) Path(digest string) (string, error) {
	if !Hex(digest) {
		return "", fmt.Errorf("%q is not a SHA-256 in hexadecimal", digest)
	}
	return filepath.Join(s.dir, digest), nil
}

// Put streams r into the store: it hashes while it writes into a staging file, refuses more than max bytes, and refuses bytes that do not hash to
// want (when it is not empty); then the file takes its digest's name. The same bytes again are the same file (it is not written twice).
func (s *Store) Put(r io.Reader, want string, max int64) (digest string, size int64, err error) {
	if want != "" && !Hex(want) {
		return "", 0, fmt.Errorf("%q is not a SHA-256 in hexadecimal", want)
	}
	tmp, err := os.CreateTemp(s.dir, ".tmp-")
	if err != nil {
		return "", 0, err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, max+1))
	if err != nil {
		_ = tmp.Close()
		return "", n, err
	}
	if n > max {
		_ = tmp.Close()
		return "", n, &ErrTooLarge{Max: max}
	}
	digest = hex.EncodeToString(h.Sum(nil))
	if want != "" && want != digest {
		_ = tmp.Close()
		return "", n, &ErrMismatch{Want: want, Got: digest}
	}
	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", n, err
	}
	if err = tmp.Close(); err != nil {
		return "", n, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	final := filepath.Join(s.dir, digest)
	if _, serr := os.Stat(final); serr == nil {
		_ = os.Remove(tmp.Name())
		return digest, n, nil
	}
	if err = os.Rename(tmp.Name(), final); err != nil {
		return "", n, err
	}
	return digest, n, nil
}

// Open opens a stored package.
func (s *Store) Open(digest string) (*os.File, error) {
	p, err := s.Path(digest)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

// Verify hashes the stored file again and says whether it is what its name says.
func (s *Store) Verify(digest string) error {
	f, err := s.Open(digest)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != digest {
		return &ErrCorrupt{Digest: digest, Got: got}
	}
	return nil
}

// Delete removes a package (one that is not there is no error).
func (s *Store) Delete(digest string) error {
	p, err := s.Path(digest)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Has says whether the store has the package.
func (s *Store) Has(digest string) bool {
	p, err := s.Path(digest)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

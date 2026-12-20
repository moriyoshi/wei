package egress

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Secrets holds the values of the headers that rules add to requests (R7). They live in the daemon's state (egress-secrets.json,
// 0600) and nowhere else: not in the rules' file, not in an API answer, an event, the audit log or a log line, and never in a
// machine. A value is written, replaced or removed; it is read in one place only, at the moment a request is sent (Lookup).
type Secrets struct {
	mu   sync.Mutex
	path string
	m    map[string]map[string]string // rule id -> header (lower case) -> value
}

const secretsFileVersion = 1

type secretsFile struct {
	Version int                          `json:"version"`
	Secrets map[string]map[string]string `json:"secrets"`
}

// OpenSecrets reads the file at path (it need not exist). "" keeps nothing on disk (tests).
func OpenSecrets(path string) (*Secrets, error) {
	s := &Secrets{path: path, m: map[string]map[string]string{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var f secretsFile
	if err := json.Unmarshal(b, &f); err != nil {
		_ = os.Rename(path, path+".damaged")
		// The error never carries the file's text: json errors quote nothing of the input beyond an offset, but be sure.
		return s, fmt.Errorf("%s is damaged and was moved to %s.damaged", path, path)
	}
	if f.Version > secretsFileVersion {
		return s, fmt.Errorf("%s is from a newer version of the daemon (version %d)", path, f.Version)
	}
	if f.Secrets != nil {
		s.m = f.Secrets
	}
	return s, nil
}

func (s *Secrets) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(secretsFile{Version: secretsFileVersion, Secrets: s.m}, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Set replaces the values a rule has: the headers listed (lower case names) and their values. A nil map removes every value.
func (s *Secrets) Set(id string, values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.m[id]
	if len(values) == 0 {
		delete(s.m, id)
	} else {
		s.m[id] = values
	}
	if err := s.saveLocked(); err != nil {
		if had {
			s.m[id] = old
		} else {
			delete(s.m, id)
		}
		return fmt.Errorf("keep the credentials: %w", err)
	}
	return nil
}

// Has says whether a rule has a value for a header.
func (s *Secrets) Has(id, header string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[id][lower(header)]
	return ok
}

// Values returns a copy of the values a rule has (for an update that keeps some). The caller must not log it.
func (s *Secrets) values(id string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.m[id]))
	for k, v := range s.m[id] {
		out[k] = v
	}
	return out
}

// Lookup is the one read of a value: the request that is about to be sent.
func (s *Secrets) Lookup(id, header string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[id][lower(header)]
	return v, ok
}

// Prune forgets the values of rules that are gone: keep lists the ids that exist.
func (s *Secrets) Prune(keep map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id := range s.m {
		if !keep[id] {
			delete(s.m, id)
			n++
		}
	}
	if n > 0 {
		_ = s.saveLocked()
	}
}

func lower(h string) string {
	b := []byte(h)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

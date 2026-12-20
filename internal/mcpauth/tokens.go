package mcpauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Token errors. Callers answer all of them as one "unauthorised": what is
// wrong with a token is for the log, not for whoever holds it.
var (
	ErrInvalidToken = errors.New("invalid token")
	ErrExpired      = errors.New("token expired")
)

// MaxTokens bounds the store.
const MaxTokens = 64

const (
	tokenPrefix = "ipm_"
	idLen       = 16 // hex characters
	secretLen   = 43 // base64url of 32 bytes
)

type record struct {
	ID           string         `json:"id"`
	Name         string         `json:"name,omitempty"`
	Hash         string         `json:"hash"` // hex SHA-256 of the secret part
	Environments []string       `json:"environments"`
	Allow        []api.MCPAllow `json:"allow"`
	CreatedAt    time.Time      `json:"created_at"`
	ExpiresAt    time.Time      `json:"expires_at"`
}

type file struct {
	Tokens []record `json:"tokens"`
}

// Store keeps the tokens in a file that only root can read. Only a hash of
// each secret is stored: the secret is shown once, when it is made.
type Store struct {
	path string
	now  func() time.Time

	mu       sync.Mutex
	tokens   []record
	lastUsed map[string]time.Time
	onRevoke func(owner string)
	// broken is why the file could not be read. Such a store holds no tokens,
	// makes none, and never writes the file, so that what is there is left
	// for a person to repair.
	broken error
}

// Open reads the store at path, which may not exist yet. Tokens that have
// expired are dropped.
//
// When the file can't be read or is damaged, Open returns the error and also a
// store that is safe to use: it accepts no token, lists none, refuses Create
// with a message that names the file, and leaves the file as it is. A caller
// that can do without tokens (the daemon) logs the error and carries on.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, lastUsed: map[string]time.Time{}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		s.broken = fmt.Errorf("the MCP token file %s can't be read: %w", path, err)
		return s, s.broken
	default:
		var f file
		if err := json.Unmarshal(data, &f); err != nil {
			s.broken = fmt.Errorf("the MCP token file %s is damaged (%w)", path, err)
			return s, s.broken
		}
		s.tokens = f.Tokens
	}
	s.pruneLocked()
	return s, nil
}

// SetClock replaces the clock, for tests.
func (s *Store) SetClock(now func() time.Time) { s.mu.Lock(); s.now = now; s.mu.Unlock() }

// OnRevoke registers f to be called, with the lock released, with the owner
// of every token that is revoked, so that what it owns can be ended at once.
func (s *Store) OnRevoke(f func(owner string)) { s.mu.Lock(); s.onRevoke = f; s.mu.Unlock() }

// OwnerOf is the Owner of the caller that token id stands for.
func OwnerOf(id string) string { return "token:" + id }

func (s *Store) pruneLocked() {
	now := s.now()
	s.tokens = slices.DeleteFunc(s.tokens, func(r record) bool { return !r.ExpiresAt.After(now) })
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(file{Tokens: s.tokens}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".mcp-tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func random(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

func hashSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// Create makes a token. The secret is in the result and nowhere else.
func (s *Store) Create(req api.MCPTokenRequest) (api.MCPTokenCreated, error) {
	idb, err := random(idLen / 2)
	if err != nil {
		return api.MCPTokenCreated{}, err
	}
	sb, err := random(32)
	if err != nil {
		return api.MCPTokenCreated{}, err
	}
	id, secret := hex.EncodeToString(idb), base64.RawURLEncoding.EncodeToString(sb)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return api.MCPTokenCreated{}, fmt.Errorf("%w: it is left as it is, so no token can be made; repair or remove it and restart the daemon", s.broken)
	}
	s.pruneLocked()
	if len(s.tokens) >= MaxTokens {
		return api.MCPTokenCreated{}, fmt.Errorf("there are %d tokens already; revoke one first", MaxTokens)
	}
	now := s.now()
	ttl := api.MCPTokenDefaultTTL
	if req.ExpiresIn > 0 {
		ttl = time.Duration(req.ExpiresIn) * time.Second
	}
	r := record{
		ID: id, Name: req.Name, Hash: hashSecret(secret), Environments: slices.Clone(req.Environments),
		Allow: slices.Clone(req.Allow), CreatedAt: now.UTC(), ExpiresAt: now.Add(ttl).UTC(),
	}
	s.tokens = append(s.tokens, r)
	if err := s.saveLocked(); err != nil {
		s.tokens = s.tokens[:len(s.tokens)-1]
		return api.MCPTokenCreated{}, fmt.Errorf("saving the token: %w", err)
	}
	return api.MCPTokenCreated{MCPToken: s.infoLocked(r), Token: tokenPrefix + id + secret}, nil
}

func (s *Store) infoLocked(r record) api.MCPToken {
	t := api.MCPToken{ID: r.ID, Name: r.Name, Environments: slices.Clone(r.Environments), Allow: slices.Clone(r.Allow), CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt}
	if u, ok := s.lastUsed[r.ID]; ok {
		t.LastUsedAt = &u
	}
	return t
}

// List returns the tokens that haven't expired, oldest first.
func (s *Store) List() []api.MCPToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	out := make([]api.MCPToken, 0, len(s.tokens))
	for _, r := range s.tokens {
		out = append(out, s.infoLocked(r))
	}
	return out
}

// Any says whether a token exists that could still be used. Until one does,
// the endpoint on the web listener doesn't exist.
func (s *Store) Any() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	return len(s.tokens) > 0
}

// Revoke deletes a token. It reports whether there was one.
func (s *Store) Revoke(id string) (bool, error) {
	s.mu.Lock()
	i := slices.IndexFunc(s.tokens, func(r record) bool { return r.ID == id })
	if i < 0 {
		s.mu.Unlock()
		return false, nil
	}
	s.tokens = slices.Delete(slices.Clone(s.tokens), i, i+1)
	if err := s.saveLocked(); err != nil {
		// It is revoked in memory all the same: a token must not outlive the
		// attempt to end it.
		delete(s.lastUsed, id)
		s.mu.Unlock()
		s.fireRevoked(id)
		return true, fmt.Errorf("saving the change: %w", err)
	}
	delete(s.lastUsed, id)
	s.mu.Unlock()
	s.fireRevoked(id)
	return true, nil
}

// OwnerValid says whether the caller that owner stands for may still act. An
// owner that isn't a token's (a person at the socket) always may; a token's may
// until it is revoked or expires.
func (s *Store) OwnerValid(owner string) bool {
	id, ok := strings.CutPrefix(owner, "token:")
	if !ok {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	return slices.ContainsFunc(s.tokens, func(r record) bool { return r.ID == id && r.ExpiresAt.After(now) })
}

func (s *Store) fireRevoked(id string) {
	s.mu.Lock()
	f := s.onRevoke
	s.mu.Unlock()
	if f != nil {
		f(OwnerOf(id))
	}
}

// Authenticate checks a bearer token and returns the caller it stands for.
// The secret is compared in constant time, and a token whose id is unknown
// takes as long to refuse as one with a wrong secret.
func (s *Store) Authenticate(token string) (Caller, error) {
	if len(token) != len(tokenPrefix)+idLen+secretLen || token[:len(tokenPrefix)] != tokenPrefix {
		return Caller{}, ErrInvalidToken
	}
	id, secret := token[len(tokenPrefix):len(tokenPrefix)+idLen], token[len(tokenPrefix)+idLen:]
	want := hashSecret(secret)

	s.mu.Lock()
	defer s.mu.Unlock()
	var found *record
	match := 0
	for i := range s.tokens {
		r := &s.tokens[i]
		m := subtle.ConstantTimeCompare([]byte(r.Hash), []byte(want))
		if r.ID == id {
			found = r
			match = m
		}
	}
	if found == nil {
		// Spend the same time as a comparison, so ids can't be probed.
		subtle.ConstantTimeCompare([]byte(want), []byte(want))
		return Caller{}, ErrInvalidToken
	}
	if match != 1 {
		return Caller{}, ErrInvalidToken
	}
	now := s.now()
	if !found.ExpiresAt.After(now) {
		return Caller{}, ErrExpired
	}
	s.lastUsed[id] = now.UTC()
	c := Caller{Owner: OwnerOf(id), Name: found.Name, Allow: slices.Clone(found.Allow), Environments: slices.Clone(found.Environments)}
	if c.Name == "" {
		c.Name = "token " + id[:8]
	}
	if slices.Contains(found.Environments, api.AllEnvironments) {
		c.AllEnvironments = true
	}
	return c, nil
}

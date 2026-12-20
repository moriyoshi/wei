package tailnet

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// The auth key is written-only here: the daemon puts it where the host program's service takes it from (the file named by
// Options.AuthKeyFile, mode 0600, owned by the daemon's user), says whether it is there, and removes it. It never reads the key
// back to anyone, never logs it, and never puts any part of it into an error.

// badAuthKey is the text of a key that does not have the form of an auth key; it never contains the key.
const badAuthKey = "this is not an auth key: it starts with tskey-auth- and holds letters, digits and hyphens only"

// ErrAuthKeyAttempts is returned when keys are tried too often (the web API answers 429 for it).
var ErrAuthKeyAttempts error = attemptsError{}

type attemptsError struct{}

func (attemptsError) Error() string         { return "too many attempts to set the auth key: wait a minute" }
func (attemptsError) TooManyAttempts() bool { return true }

var authKeyForm = regexp.MustCompile(`^tskey-auth-[A-Za-z0-9]+-[A-Za-z0-9]+$`)

// maxAuthKeyAttempts in authKeyWindow: a person pasting a key does not need more.
const (
	maxAuthKeyAttempts = 5
	authKeyWindow      = time.Minute
)

func (s *Service) attempt() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	keep := s.keyTries[:0]
	for _, t := range s.keyTries {
		if now.Sub(t) < authKeyWindow {
			keep = append(keep, t)
		}
	}
	s.keyTries = keep
	if len(s.keyTries) >= maxAuthKeyAttempts {
		return false
	}
	s.keyTries = append(s.keyTries, now)
	return true
}

// AuthKeySet says whether the key file is there.
func (s *Service) AuthKeySet() bool {
	if s.o.AuthKeyFile == "" {
		return false
	}
	st, err := os.Stat(s.o.AuthKeyFile)
	return err == nil && st.Mode().IsRegular()
}

// SetAuthKey checks the form of key and stores it (replacing one that is there).
func (s *Service) SetAuthKey(key string) error {
	if !s.attempt() {
		return ErrAuthKeyAttempts
	}
	key = strings.TrimSpace(key)
	if len(key) > 256 || !authKeyForm.MatchString(key) {
		return engine.Invalid(api.FieldErrors{{Pointer: "/auth_key", Reason: badAuthKey}}, "%s", badAuthKey)
	}
	path := s.o.AuthKeyFile
	if path == "" {
		return errors.New("the daemon has no place for the auth key")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return engine.Unavailable("the auth key could not be kept: %v", pathless(err))
	}
	tmp, err := os.CreateTemp(dir, ".authkey-*")
	if err != nil {
		return engine.Unavailable("the auth key could not be kept: %v", pathless(err))
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return engine.Unavailable("the auth key could not be kept: %v", pathless(err))
	}
	_, werr := tmp.WriteString(key + "\n")
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		return engine.Unavailable("the auth key could not be kept: the file could not be written")
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return engine.Unavailable("the auth key could not be kept: %v", pathless(err))
	}
	s.o.Log.Info("auth key set") // never with the key
	s.notify()
	return nil
}

// ClearAuthKey removes the key file; no key is not an error.
func (s *Service) ClearAuthKey() error {
	if s.o.AuthKeyFile == "" {
		return nil
	}
	if err := os.Remove(s.o.AuthKeyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return engine.Unavailable("the auth key could not be removed: %v", pathless(err))
	}
	s.o.Log.Info("auth key removed")
	s.notify()
	return nil
}

// pathless is err without the path it names (an error of the os package carries one; it is harmless here, but the text
// goes to a browser).
func pathless(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

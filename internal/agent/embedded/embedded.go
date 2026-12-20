// Package embedded carries the guest agent binaries inside the supervisor: one
// for Linux guests and one for Windows guests.
//
// The Makefile builds the static agents into bin/ before the supervisor is
// compiled (make agent). bin/.gitkeep is committed so the package always
// compiles, and Binary reports a clear error, rather than shipping an empty
// agent, when the build step was skipped.
package embedded

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
)

//go:embed all:bin
var files embed.FS

// File names of the agents inside bin/.
const (
	FileName        = "wei-agent"     // Linux
	FileNameWindows = "wei-agent.exe" // Windows, amd64
)

// ErrMissing is returned when the Linux agent was not embedded at build time.
var ErrMissing = errors.New("the guest agent is not embedded in this build: build cmd/wei-agent into internal/agent/embedded/bin first (make agent)")

// ErrMissingWindows is returned when the Windows agent was not embedded.
var ErrMissingWindows = errors.New("the Windows guest agent is not embedded in this build: build cmd/wei-agent for GOOS=windows into internal/agent/embedded/bin/wei-agent.exe first (make agent)")

// FileFor names the agent file of a guest system.
func FileFor(os api.GuestOS) string {
	if os == api.OSWindows {
		return FileNameWindows
	}
	return FileName
}

func missingFor(os api.GuestOS) error {
	if os == api.OSWindows {
		return ErrMissingWindows
	}
	return ErrMissing
}

// Binary returns the embedded Linux agent executable.
func Binary() ([]byte, error) { return BinaryFor(api.OSLinux) }

// BinaryFor returns the embedded agent executable of a guest system.
func BinaryFor(os api.GuestOS) ([]byte, error) {
	b, err := files.ReadFile("bin/" + FileFor(os))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, missingFor(os)
		}
		return nil, fmt.Errorf("read embedded agent: %w", err)
	}
	if len(b) == 0 {
		return nil, missingFor(os)
	}
	return b, nil
}

// SHA256 returns the hex SHA-256 of the embedded Linux agent.
func SHA256() (string, error) { return SHA256For(api.OSLinux) }

// SHA256For returns the hex SHA-256 of the embedded agent of a guest system.
//
// The embedded file never changes while the program runs, and the daemon asks
// for the hash of every machine each time it builds that machine's view (in
// bursts: 400 views at a time with 20 machines): hashing a file of 10 MiB each time took
// 17% of a processor with nothing going on. So the hash is made once. A failure
// is not kept (the file may be put there later in a test).
func SHA256For(os api.GuestOS) (string, error) {
	if v, ok := hashes.Load(os); ok {
		return v.(string), nil
	}
	b, err := BinaryFor(os)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	sum := hex.EncodeToString(h[:])
	hashes.Store(os, sum)
	return sum, nil
}

var hashes sync.Map // api.GuestOS -> hex string

// File names of the signed manifest of the agents inside bin/ (internal/agent/update), made by `make agent`.
const (
	ManifestName    = "manifest.json"
	ManifestSigName = "manifest.sig"
)

// ErrNoManifest is returned when this build carries no signed manifest of its agents: updates over the network are then off.
var ErrNoManifest = errors.New("this build carries no signed manifest of its agents (make agent makes it)")

// Manifest returns the signed manifest of the embedded agents and its signature.
func Manifest() (manifest, sig []byte, err error) {
	manifest, err = files.ReadFile("bin/" + ManifestName)
	if err == nil {
		sig, err = files.ReadFile("bin/" + ManifestSigName)
	}
	if err != nil || len(manifest) == 0 || len(sig) == 0 {
		return nil, nil, ErrNoManifest
	}
	return manifest, sig, nil
}

// Package update is the guest agent's own update over the network (Option B of .agents/docs/design/agent-updates.md).
//
// The daemon serves the agent programs it carries and a signed manifest on the gateway address of the bridges it made. A guest
// agent that finds its own program is not the one in the manifest downloads the program, checks the signature of the manifest
// with the public key that was put into the agent when it was built (never anything the network says), checks the size and
// the hash of the download against the manifest, and only then puts it in place with `install`, which keeps the previous
// program and puts it back when the new one does not answer.
//
// The package has no cgo and no native code: it is part of the guest agent.
package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// PublicKeyHex is the ed25519 public key (64 hex digits) that manifests must be signed with. It is set at build time
// (-ldflags -X github.com/moriyoshi/wei/internal/agent/update.PublicKeyHex=...); an agent built without one refuses every update over
// the network.
var PublicKeyHex string

// Serial is the build's serial (seconds since 1970 at the build, as a decimal number), set at build time like PublicKeyHex. An
// agent refuses a manifest of an earlier serial than its own: the network does not take a guest back to an older program.
var Serial string

// Paths on the daemon's endpoint.
const (
	PathPrefix   = "/agent-update/v1"
	PathManifest = PathPrefix + "/manifest.json"
	PathSig      = PathPrefix + "/manifest.sig"
	PathFiles    = PathPrefix + "/files/"
	// DefaultPort is the port the daemon listens on, on the gateway address of each bridge it made.
	DefaultPort = 8470
)

// MaxManifestBytes bounds the manifest and the signature as an agent reads them.
const MaxManifestBytes = 64 << 10

// Entry is one agent program.
type Entry struct {
	OS     string `json:"os"`   // "linux" or "windows"
	Arch   string `json:"arch"` // "amd64"
	File   string `json:"file"` // the name under PathFiles
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest lists the programs of one build of the daemon.
type Manifest struct {
	Format  int     `json:"format"`
	Version string  `json:"version"`
	Serial  int64   `json:"serial"`
	Agents  []Entry `json:"agents"`
}

// Find returns the entry for a system.
func (m *Manifest) Find(os, arch string) (Entry, bool) {
	for _, e := range m.Agents {
		if e.OS == os && e.Arch == arch {
			return e, true
		}
	}
	return Entry{}, false
}

// File returns the entry served under a name.
func (m *Manifest) File(name string) (Entry, bool) {
	for _, e := range m.Agents {
		if e.File == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Validate refuses a manifest that could make an agent write or ask for something odd.
func (m *Manifest) Validate() error {
	if m.Format != 1 {
		return fmt.Errorf("manifest format %d is not understood", m.Format)
	}
	for _, e := range m.Agents {
		if e.File == "" || strings.ContainsAny(e.File, `/\`) || e.File == "." || e.File == ".." {
			return fmt.Errorf("manifest file name %q is not a plain name", e.File)
		}
		if b, err := hex.DecodeString(e.SHA256); err != nil || len(b) != sha256.Size {
			return fmt.Errorf("manifest hash of %s is not a SHA-256", e.File)
		}
		if e.Size <= 0 || e.Size > 1<<30 {
			return fmt.Errorf("manifest size of %s is %d", e.File, e.Size)
		}
	}
	return nil
}

// Sign signs the bytes of a manifest; the signature is what Verify wants, in base64 (a text file).
func Sign(priv ed25519.PrivateKey, manifest []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifest)) + "\n")
}

// ErrNoKey says this agent has no public key: it takes no update over the network.
var ErrNoKey = errors.New("this agent was built without a key for updates over the network")

// Key is the key this agent was built with.
func Key() (ed25519.PublicKey, error) {
	if PublicKeyHex == "" {
		return nil, ErrNoKey
	}
	b, err := hex.DecodeString(PublicKeyHex)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("the key built into this agent is not an ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// Verify checks sig over manifest with key and decodes it.
func Verify(key ed25519.PublicKey, manifest, sig []byte) (*Manifest, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize || !ed25519.Verify(key, manifest, raw) {
		return nil, errors.New("the signature of the manifest is not valid")
	}
	var m Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, fmt.Errorf("the manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

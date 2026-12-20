// Command wei-sign makes the key that signs the manifest of the guest agents, and the manifest (make agent).
//
//	wei-sign gen DIR                   makes DIR/agent-sign.key (never committed) and prints the public key (hex)
//	wei-sign sign DIR BINDIR VERSION SERIAL   writes BINDIR/manifest.json and manifest.sig for the agents in BINDIR
//
// The key is made again for each build: the public half goes into the agent (-X ...update.PublicKeyHex), the private half
// stays in the build directory and signs one manifest.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/moriyoshi/wei/internal/agent/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wei-sign:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) >= 2 && args[0] == "gen" {
		if err := os.MkdirAll(args[1], 0o700); err != nil {
			return err
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(args[1], "agent-sign.key"), []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Println(hex.EncodeToString(pub))
		return nil
	}
	if len(args) == 5 && args[0] == "sign" {
		return sign(args[1], args[2], args[3], args[4])
	}
	return fmt.Errorf("usage: gen DIR | sign DIR BINDIR VERSION SERIAL")
}

func sign(dir, bin, version, serial string) error {
	seedHex, err := os.ReadFile(filepath.Join(dir, "agent-sign.key"))
	if err != nil {
		return err
	}
	seed, err := hex.DecodeString(string(trim(seedHex)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("the key file is not a key")
	}
	n, err := strconv.ParseInt(serial, 10, 64)
	if err != nil {
		return err
	}
	m := update.Manifest{Format: 1, Version: version, Serial: n}
	for _, a := range []struct{ os, file string }{{"linux", "wei-agent"}, {"windows", "wei-agent.exe"}} {
		b, err := os.ReadFile(filepath.Join(bin, a.file))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m.Agents = append(m.Agents, update.Entry{OS: a.os, Arch: "amd64", File: a.file, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
	}
	mb, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bin, "manifest.json"), mb, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(bin, "manifest.sig"), update.Sign(ed25519.NewKeyFromSeed(seed), mb), 0o644)
}

func trim(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moriyoshi/wei/internal/narrow"
)

// An environment can have an auth key of its own (internal/tailnet/envkey.go says how it gets here). This program keeps it, in a
// file of mode 0600 in a directory of mode 0700 of its own inside the state directory, one file for each environment. The
// key is used only when a device joins; it is not logged, not put into an error that is told to anybody, and not given back.
// A key of an environment that the daemon no longer lists is deleted.

// keysDirName starts with a dot, which is how the code that goes through the state directory (a folder for each device) knows that
// it is not a device.
const keysDirName = ".env-keys"

// keyUsedFile in a device's folder says which key made the device join ("environment" or "host"): written when the device
// registers, never when it already had its keys.
const keyUsedFile = ".key-used"

type keyFile struct {
	Env       string `json:"env"`
	Key       string `json:"key"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

type keyStore struct{ dir string }

func newKeyStore(stateDir string) *keyStore {
	return &keyStore{dir: filepath.Join(stateDir, keysDirName)}
}

func (k *keyStore) path(env string) string {
	return filepath.Join(k.dir, hex.EncodeToString([]byte(env))+".json")
}

// put keeps a key, replacing one; a crash leaves the old file or the new one.
func (k *keyStore) put(env, key string, ephemeral bool) error {
	if env == "" || strings.ContainsAny(env, "/\x00") {
		return errors.New("the environment's name is not one this program keeps keys for")
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return errors.New("the keys' folder could not be made")
	}
	_ = os.Chmod(k.dir, 0o700)
	b, _ := json.Marshal(keyFile{Env: env, Key: key, Ephemeral: ephemeral})
	tmp, err := os.CreateTemp(k.dir, ".tmp-")
	if err != nil {
		return errors.New("the key could not be written")
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return errors.New("the key could not be written")
	}
	_, werr := tmp.Write(b)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if werr != nil || serr != nil || cerr != nil {
		return errors.New("the key could not be written")
	}
	if err := os.Rename(tmp.Name(), k.path(env)); err != nil {
		return errors.New("the key could not be kept")
	}
	return nil
}

// get returns the key of an environment.
func (k *keyStore) get(env string) (key string, ephemeral, ok bool) {
	b, err := os.ReadFile(k.path(env))
	if err != nil {
		return "", false, false
	}
	var f keyFile
	if json.Unmarshal(b, &f) != nil || f.Env != env || f.Key == "" {
		return "", false, false
	}
	return f.Key, f.Ephemeral, true
}

func (k *keyStore) has(env string) bool { _, _, ok := k.get(env); return ok }

// held lists the environments that have a key here.
func (k *keyStore) held() []string {
	out := []string{}
	ents, _ := os.ReadDir(k.dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name, err := hex.DecodeString(strings.TrimSuffix(e.Name(), ".json"))
		if err == nil && k.has(string(name)) {
			out = append(out, string(name))
		}
	}
	return out
}

// prune deletes the keys of environments that are not in keep.
func (k *keyStore) prune(keep map[string]bool) (deleted []string) {
	ents, _ := os.ReadDir(k.dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		name, err := hex.DecodeString(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || !strings.HasSuffix(e.Name(), ".json") || keep[string(name)] {
			continue
		}
		if os.Remove(filepath.Join(k.dir, e.Name())) == nil {
			deleted = append(deleted, string(name))
		}
	}
	return deleted
}

// scrub cuts a key out of a text (an error of the network library might quote what it sent).
func scrub(text, key string) string {
	if key == "" {
		return text
	}
	return strings.ReplaceAll(text, key, "[the key]")
}

// syncKeys follows the daemon: keys of environments it does not list are deleted, and keys it has just been given are kept and
// acknowledged (it forgets them only then).
func (s *supervisor) syncKeys(ctx context.Context, listed []narrow.EnvKeyInfo) {
	keep := map[string]bool{}
	for _, e := range listed {
		keep[e.Env] = true
	}
	for _, env := range s.keys.prune(keep) {
		s.o.Log.Info("the auth key of an environment is deleted: the daemon no longer has one for it", "environment", env)
	}
	pend, err := s.client.PendingKeys(ctx)
	if err != nil {
		return
	}
	for _, p := range pend {
		problem := ""
		if err := s.keys.put(p.Env, p.Key, p.Ephemeral); err != nil {
			problem = err.Error()
			s.o.Log.Error("an auth key could not be kept", "environment", p.Env, "reason", problem) // never with the key
		} else {
			s.o.Log.Info("the auth key of an environment is kept", "environment", p.Env, "ephemeral", p.Ephemeral)
		}
		if err := s.client.KeyStored(ctx, p.Env, p.ID, problem); err != nil && ctx.Err() == nil {
			s.o.Log.Warn("the daemon could not be told that a key was kept", "environment", p.Env, "reason", err.Error())
		}
	}
}

// keyFor says which key a device joins with: the environment's own when the daemon says the environment has one, else the host's.
//
// The host-wide key is optional: a program that was started without one serves the environments that have a key of their own, and
// says for the others that no key is there. A device that has joined before needs none (its keys are in its folder).
func (s *supervisor) keyFor(m narrow.MachineInfo, joinedBefore bool) (key string, ephemeral bool, kind string, err error) {
	if m.Key == "environment" {
		k, eph, ok := s.keys.get(m.Env)
		if !ok {
			return "", false, "", fmt.Errorf("the auth key of environment %s is not kept by the host program (it was lost): set it again with `wei tailnet key set --env %s`", m.Env, m.Env)
		}
		return k, eph, "environment", nil
	}
	if s.o.AuthKey == "" && !joinedBefore {
		return "", false, "", errors.New(noKeyMessage(m.Env))
	}
	return s.o.AuthKey, s.o.Ephemeral, "host", nil
}

// noKeyMessage is what a machine says when neither its environment nor the host has an auth key.
func noKeyMessage(env string) string {
	return fmt.Sprintf("no key for this environment or host: set one for environment %s with `wei tailnet key set --env %s`, or a host-wide one with `wei tailnet key set`", env, env)
}

// registered says that a device folder already has its keys: the device has joined, and no auth key is needed to start it.
func registered(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "tailscaled.state"))
	return err == nil
}

// keyUsed reads which key made the device join ("" when not recorded).
func keyUsed(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, keyUsedFile))
	if err != nil {
		return ""
	}
	if v := strings.TrimSpace(string(b)); v == "environment" || v == "host" {
		return v
	}
	return ""
}

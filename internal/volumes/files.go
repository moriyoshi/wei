package volumes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// The files of config and secret volumes. A config volume's files are in the record (volumes.json). A secret volume's files are in
// volumes-secrets.json (0600, in a 0700 directory) and nowhere else: not in the record, not in an API answer, an event, the audit log,
// a log line, an error, a spec or a Vagrantfile. A value is written, replaced or removed; it is read in one place only, when the daemon
// sends it to the machine's agent.

const secretsFileVersion = 1

type secretsFile struct {
	Version int                                     `json:"version"`
	Secrets map[string]map[string]map[string][]byte `json:"secrets"` // environment -> volume -> key -> value
}

// secretStore holds the values of secret volumes. dir "" keeps nothing on disk (tests).
type secretStore struct {
	mu   sync.Mutex
	path string
	m    map[string]map[string]map[string][]byte
}

func openSecrets(dir string) (*secretStore, error) {
	s := &secretStore{m: map[string]map[string]map[string][]byte{}}
	if dir == "" {
		return s, nil
	}
	s.path = filepath.Join(dir, "volumes-secrets.json")
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f secretsFile
	if err := json.Unmarshal(b, &f); err != nil {
		_ = os.Rename(s.path, s.path+".damaged")
		// The error never carries the file's text.
		return nil, fmt.Errorf("%s is damaged and was moved to %s.damaged", s.path, s.path)
	}
	if f.Version > secretsFileVersion {
		return nil, fmt.Errorf("%s is from a newer version of the daemon (version %d)", s.path, f.Version)
	}
	if f.Secrets != nil {
		s.m = f.Secrets
	}
	return s, nil
}

func (s *secretStore) saveLocked() error {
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

// get returns a copy of the values of a volume (the caller must not log them).
func (s *secretStore) get(env, vol string) map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range s.m[env][vol] {
		out[k] = bytes.Clone(v)
	}
	return out
}

// set replaces the values of a volume.
func (s *secretStore) set(env, vol string, files map[string][]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.m[env][vol]
	if len(files) == 0 {
		if s.m[env] != nil {
			delete(s.m[env], vol)
			if len(s.m[env]) == 0 {
				delete(s.m, env)
			}
		}
	} else {
		if s.m[env] == nil {
			s.m[env] = map[string]map[string][]byte{}
		}
		cp := make(map[string][]byte, len(files))
		for k, v := range files {
			cp[k] = bytes.Clone(v)
		}
		s.m[env][vol] = cp
	}
	if err := s.saveLocked(); err != nil {
		if had {
			if s.m[env] == nil {
				s.m[env] = map[string]map[string][]byte{}
			}
			s.m[env][vol] = old
		} else if s.m[env] != nil {
			delete(s.m[env], vol)
		}
		return fmt.Errorf("keep the secret's files: %w", err)
	}
	return nil
}

// prune forgets the values of volumes that are gone: keep lists, for each environment, the volumes that exist.
func (s *secretStore) prune(keep map[string]map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for env, vols := range s.m {
		for vol := range vols {
			if !keep[env][vol] {
				delete(vols, vol)
				n++
			}
		}
		if len(vols) == 0 {
			delete(s.m, env)
		}
	}
	if n > 0 {
		_ = s.saveLocked()
	}
}

func isFilesKind(kind string) bool {
	return kind == string(api.VolumeConfig) || kind == string(api.VolumeSecret)
}

// filesLocked returns a copy of the files of a volume (mu is not needed for a secret's, which has its own lock; r's own fields are
// read, so the caller holds mu).
func (s *Service) filesLocked(env string, r *record) map[string][]byte {
	if r.Kind == string(api.VolumeSecret) {
		return s.secrets.get(env, r.Name)
	}
	out := make(map[string][]byte, len(r.Config))
	for k, v := range r.Config {
		out[k] = bytes.Clone(v)
	}
	return out
}

func notFilesKind(r *record) error {
	return conflict(api.CodeVolumeNotFiles, "volume %s is shared: its files are written by the machines that are members, not through the daemon", r.Name)
}

// changeFilesLocked applies a PATCH's files to a record (mu held): the keys listed are set or removed, the others stay. It returns the
// keys set and removed (names only: the caller may log them), and changes nothing when anything is wrong.
func (s *Service) changeFilesLocked(env string, r *record, reqs []api.VolumeFileRequest, base string) (set, removed []string, err error) {
	cur := s.filesLocked(env, r)
	next := maps.Clone(cur)
	// Every key is cleaned (NFC) here, the one place a key reaches the files, whoever sent it. Removals go first, so that a rename that
	// changes only the case (remove Old.txt, set old.txt) works in one change; then each new name is checked against the ones the volume
	// has: two that fold alike would be one file in a Windows machine's folder.
	keyAt := func(i int) string { // a PUT of one file has its key in the path, so the pointer is the key's own
		if base == "" {
			return "/key"
		}
		return fmt.Sprintf("%s/%d/key", base, i)
	}
	keys := make([]string, len(reqs))
	for i, f := range reqs {
		key, why := api.CleanVolumeKey(f.Key)
		if why != "" {
			return nil, nil, invalid(keyAt(i), "%q %s", f.Key, why)
		}
		keys[i] = key
		if _, _, bad := api.DecodeVolumeFile(f); bad != "" {
			return nil, nil, invalid(fmt.Sprintf("%s/%d", base, i), "%s: %s", f.Key, bad)
		}
	}
	for i, f := range reqs {
		if f.Remove {
			if _, ok := next[keys[i]]; ok {
				delete(next, keys[i])
				removed = append(removed, keys[i])
			}
		}
	}
	for i, f := range reqs {
		if f.Remove {
			continue
		}
		data, _, _ := api.DecodeVolumeFile(f)
		key := keys[i]
		if old, ok := next[key]; ok && bytes.Equal(old, data) {
			continue
		}
		if _, ok := next[key]; !ok {
			fold := api.FoldVolumeKey(key)
			for other := range next {
				if api.FoldVolumeKey(other) == fold {
					return nil, nil, invalid(keyAt(i), "%q is the same name as the file %q that the volume has, apart from case: a Windows machine's folder can't hold both; remove one first", key, other)
				}
			}
		}
		next[key] = data
		set = append(set, key)
	}
	if len(next) > api.MaxVolumeFiles {
		return nil, nil, invalid(base, "the volume would have %d files, the most there are", len(next))
	}
	total := 0
	for _, v := range next {
		total += len(v)
	}
	if total > api.MaxVolumeBytes {
		return nil, nil, invalid(base, "the volume would hold %d bytes, the most there are", total)
	}
	if len(set) == 0 && len(removed) == 0 {
		return nil, nil, nil
	}
	if r.Kind == string(api.VolumeSecret) {
		if err := s.secrets.set(env, r.Name, next); err != nil {
			return nil, nil, err
		}
	} else {
		r.Config = next
	}
	r.Generation++
	slices.Sort(set)
	slices.Sort(removed)
	return set, removed, nil
}

func fileInfos(files map[string][]byte, secret bool) []api.VolumeFile {
	out := make([]api.VolumeFile, 0, len(files))
	for k, v := range files {
		f := api.VolumeFile{Key: k, SizeBytes: int64(len(v)), Set: true}
		if !secret {
			sum := sha256.Sum256(v)
			f.SHA256 = hex.EncodeToString(sum[:])
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b api.VolumeFile) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func totalSize(files map[string][]byte) int64 {
	var n int64
	for _, v := range files {
		n += int64(len(v))
	}
	return n
}

// Files returns what the daemon holds of a config or secret volume's files: a config volume's contents, and of a secret volume the
// keys and sizes only.
func (s *Service) Files(ctx context.Context, env, name string) (api.VolumeFiles, error) {
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.VolumeFiles{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return api.VolumeFiles{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if !isFilesKind(r.Kind) {
		s.mu.Unlock()
		return api.VolumeFiles{}, notFilesKind(r)
	}
	files := s.filesLocked(env, r)
	kind, gen := api.VolumeKind(r.Kind), r.Generation
	s.mu.Unlock()
	secret := kind == api.VolumeSecret
	out := api.VolumeFiles{Volume: api.Name(name), Kind: kind, Generation: gen, TotalBytes: totalSize(files), Files: fileInfos(files, secret)}
	if !secret {
		for i := range out.Files {
			b := files[out.Files[i].Key]
			if api.IsText(b) {
				t := string(b)
				out.Files[i].Content = &t
			} else {
				e := base64.StdEncoding.EncodeToString(b)
				out.Files[i].ContentBase64 = &e
			}
		}
	}
	return out, nil
}

// SetFile sets one file of a config or secret volume.
func (s *Service) SetFile(ctx context.Context, env, name, key string, body api.VolumeFileBody, by string) (api.Volume, error) {
	return s.patchFiles(ctx, env, name, []api.VolumeFileRequest{{Key: key, Content: body.Content, ContentBase64: body.ContentBase64}}, by, false)
}

// RemoveFile removes one file of a config or secret volume.
func (s *Service) RemoveFile(ctx context.Context, env, name, key, by string) (api.Volume, error) {
	return s.patchFiles(ctx, env, name, []api.VolumeFileRequest{{Key: key, Remove: true}}, by, true)
}

func (s *Service) patchFiles(ctx context.Context, env, name string, reqs []api.VolumeFileRequest, by string, mustExist bool) (api.Volume, error) {
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return api.Volume{}, err
	}
	s.mu.Lock()
	r := s.volLocked(env, name)
	if r == nil {
		s.mu.Unlock()
		return api.Volume{}, engine.NotFound("no volume named %q in environment %q", name, env)
	}
	if !isFilesKind(r.Kind) {
		s.mu.Unlock()
		return api.Volume{}, notFilesKind(r)
	}
	if mustExist {
		key, why := api.CleanVolumeKey(reqs[0].Key)
		if why != "" {
			s.mu.Unlock()
			return api.Volume{}, invalid("/key", "%q %s", reqs[0].Key, why)
		}
		if _, ok := s.filesLocked(env, r)[key]; !ok {
			s.mu.Unlock()
			return api.Volume{}, engine.NotFound("volume %s has no file %q", name, key)
		}
	}
	base := "/files"
	if len(reqs) == 1 && !reqs[0].Remove {
		base = "" // a body of one file: the pointer is the body's own
	}
	set, removed, err := s.changeFilesLocked(env, r, reqs, base)
	if err == nil && (len(set) > 0 || len(removed) > 0) {
		err = s.saveLocked()
	}
	s.mu.Unlock()
	if err != nil {
		return api.Volume{}, err
	}
	s.noteFiles(env, r.Name, by, set, removed)
	s.applyEnv(ctx, env)
	return s.Get(ctx, env, name)
}

// noteFiles writes the audit line of a change of files: the names of the keys, never what is in them.
func (s *Service) noteFiles(env, vol, by string, set, removed []string) {
	if len(set) == 0 && len(removed) == 0 {
		return
	}
	var parts []string
	if len(set) > 0 {
		parts = append(parts, "set "+strings.Join(set, ", "))
	}
	if len(removed) > 0 {
		parts = append(parts, "removed "+strings.Join(removed, ", "))
	}
	s.note(env, "files", vol, "", "", by, "ok", strings.Join(parts, "; "))
}

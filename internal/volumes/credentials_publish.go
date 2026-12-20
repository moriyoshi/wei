package volumes

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/moriyoshi/wei/api"
)

// madeCredentialsOf says whether the daemon keeps a service's credentials in the volume: it made the volume, or EnsureCredentials put the
// service's machine into it as a member of its own source (a Vagrantfile that names the volume for another machine to join makes it first,
// with its own source, and the service then uses it: the usual way, since the other machine needs the volume in its Vagrantfile).
func madeCredentialsOf(r *record) bool {
	return r.Source == SourceCatalog || slices.ContainsFunc(r.Members, func(m memberRec) bool { return m.Source == SourceCatalog })
}

// PublishCredentials implements engine.ServiceCredentials: files that a service's first boot made (a kubeconfig, which the server writes
// only once it runs) go into the machine's credentials volume. The names are the entry's own list (the engine took the guest's files only
// under those names); the volume must be the secret volume that the catalog made or uses for the service (madeCredentialsOf). A file that is
// in the volume with the same content is left alone, so that a first boot that is said again does not make a new version of the volume.
func (s *Service) PublishCredentials(ctx context.Context, env, volume string, files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	s.op.Lock()
	defer s.op.Unlock()
	if _, err := s.checkEnvironment(ctx, env); err != nil {
		return err
	}
	s.mu.Lock()
	r := s.volLocked(env, volume)
	if r == nil {
		s.mu.Unlock()
		return invalid("/volume", "no volume %s in the environment %s", volume, env)
	}
	if r.Kind != string(api.VolumeSecret) || !madeCredentialsOf(r) {
		s.mu.Unlock()
		return conflict(api.CodeVolumeNotFiles, "volume %s is not the credentials volume that the catalog made: the files of a first boot are not put into it", volume)
	}
	cur := s.secrets.get(env, r.Name)
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var reqs []api.VolumeFileRequest
	for _, k := range keys {
		if old, ok := cur[k]; ok && bytes.Equal(old, files[k]) {
			continue
		}
		v := string(files[k])
		reqs = append(reqs, api.VolumeFileRequest{Key: k, Content: &v})
	}
	var set []string
	if len(reqs) > 0 {
		var err error
		if set, _, err = s.changeFilesLocked(env, r, reqs, "/files"); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("the files that the first boot made, for %s: %w", volume, err)
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if len(set) > 0 {
		s.noteFiles(env, r.Name, "daemon", set, nil)
		s.applyEnv(ctx, env)
	}
	return nil
}

package plugin

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// poolsThatEnforce are the storage drivers whose disk limits are walls. A `dir` pool accepts a size and enforces nothing (measured in T0), whatever the
// file system under it; one on a file system with project quotas is not detected and counts as "no".
var poolsThatEnforce = []string{"btrfs", "zfs", "lvm", "lvmcluster", "ceph", "cephfs", "cephobject"}

// diskEnforced says whether this computer's storage pool enforces the disk limits that are asked of it. It is looked at every half minute at most.
func (s *Service) diskEnforced(ctx context.Context) bool {
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	if s.diskKnow && s.now().Sub(s.diskAt) < 30*time.Second {
		return s.diskVal
	}
	driver, err := s.o.Engine.PluginPoolDriver(ctx)
	if err != nil {
		return s.diskVal // not known: what was known, and for a first look, the cautious answer (not enforced)
	}
	s.diskVal, s.diskKnow, s.diskAt = false, true, s.now()
	for _, d := range poolsThatEnforce {
		if driver == d || strings.HasPrefix(driver, d) {
			s.diskVal = true
		}
	}
	return s.diskVal
}

// diskState is diskEnforced as the API says it.
func (s *Service) diskState(ctx context.Context) string {
	if s.diskEnforced(ctx) {
		return api.PluginDiskEnforced
	}
	return api.PluginDiskNotEnforced
}

// Policy is the policy in force and what this computer's pool does, for the web UI and the command line.
func (s *Service) Policy(ctx context.Context) api.PluginPolicy {
	pol := s.policy()
	forbid := append([]string{}, pol.Forbid...)
	sources := pol.Sources
	if len(sources) == 0 {
		sources = []string{"file", "url"}
	}
	return api.PluginPolicy{Mode: pol.Mode, Sources: slices.Clone(sources), RequireSignature: pol.RequireSignature, URLAllow: append([]string{}, pol.URLAllow...), Allow: append([]string{}, pol.Allow...), MaxPerEnvironment: pol.MaxPerEnvironment, MaxMemoryMiB: pol.MaxMemoryMiB, MaxCPUs: pol.MaxCPUs,
		MaxVolumeMiB: pol.MaxVolumeMiB, MaxPackageMiB: pol.MaxPackageMiB, MaxImageMiB: pol.MaxImageMiB, MaxImageEntries: pol.MaxImageEntries,
		RequireDiskQuota: pol.RequireDiskQuota, DiskLimit: s.diskState(ctx), Forbid: forbid}
}

// rewrittenImage is the file of a rewritten image: reading it is reading the image, and closing it removes the file.
type rewrittenImage struct {
	*os.File
}

func (r rewrittenImage) Close() error {
	name := r.File.Name()
	err := r.File.Close()
	_ = os.Remove(name)
	return err
}

// openRewritten rewrites the plugin's image into a file (which is removed when it is closed) and opens it for the engine to import. The package's
// hash is checked first: a file that changed since it was stored is not read.
func (s *Service) openRewritten(p *Plugin) (io.ReadSeeker, error) {
	if err := p.Package.Verify(); err != nil {
		return nil, err
	}
	dir := ""
	if s.pk != nil {
		dir = s.pk.dir
	}
	f, err := os.CreateTemp(dir, ".tmp-image-")
	if err != nil {
		return nil, err
	}
	if err := s.RewriteImage(p, f); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, manifestImageError(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return rewrittenImage{f}, nil
}

// manifestImageError says a refusal of the rewrite as the plugin's image state.
func manifestImageError(err error) error {
	if r, ok := manifestRefusal(err).(*Refusal); ok {
		return &imageError{state: api.PluginImageInvalid, detail: r.Message}
	}
	return err
}

// dataKey is the key of a plugin's data in the index.
func dataKey(env, name string) string { return env + "/" + name }

// noteData records that the package made the plugin's data in the environment.
func (s *Service) noteData(env, name, digest string) {
	if s.pk == nil {
		return
	}
	s.pk.mu.Lock()
	defer s.pk.mu.Unlock()
	if s.pk.idx.Data == nil {
		s.pk.idx.Data = map[string]string{}
	}
	if s.pk.idx.Data[dataKey(env, name)] != digest {
		s.pk.idx.Data[dataKey(env, name)] = digest
		_ = s.pk.save()
	}
}

// forgetData forgets who made a plugin's data (it was deleted); name "" is every plugin of the environment.
func (s *Service) forgetData(env, name string) {
	if s.pk == nil {
		return
	}
	s.pk.mu.Lock()
	defer s.pk.mu.Unlock()
	changed := false
	for k := range s.pk.idx.Data {
		if name != "" && k == dataKey(env, name) || name == "" && strings.HasPrefix(k, env+"/") {
			delete(s.pk.idx.Data, k)
			changed = true
		}
	}
	if changed {
		_ = s.pk.save()
	}
}

// dataNoteOf is the sentence of the review when volumes of the plugin's name exist from a package with another digest.
func (s *Service) dataNoteOf(env string, p *Plugin) string {
	if s.pk == nil || p.Package == nil {
		return ""
	}
	s.pk.mu.Lock()
	owner := s.pk.idx.Data[dataKey(env, p.Manifest.Name)]
	s.pk.mu.Unlock()
	if owner != "" && owner != p.Package.Digest {
		return "This name has data in this environment from a package with another digest (" + shortDigest(owner) + "): the plugin will read it."
	}
	return ""
}

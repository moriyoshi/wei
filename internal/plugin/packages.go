package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
)

// PackageSource is where a third-party plugin comes from: the package in the store and what was read of it. The manifest's text is kept in the
// index, so a daemon that starts again reads no package; the package file is read when the image is imported, and its hash is checked then.
type PackageSource struct {
	Digest, Version, Publisher, Suggested string
	Size                                  int64
	// Arch is the architecture of the image used, ImageSHA256 its digest (which the manifest said and the reader checked).
	Arch, ImageSHA256 string
	StagedAt          time.Time
	Readme            string
	ManifestYAML      []byte
	// Signer is the key that signed the package, when its plugin.sig verified when the package was staged (nil: not signed). Whether anyone trusts the key
	// is the trust list's to say, now.
	Signer *manifest.Signer
	store  *pkgfile.Store
}

// OpenPackage opens the package file.
func (p *PackageSource) OpenPackage() (io.ReadCloser, error) { return p.store.Open(p.Digest) }

// OpenImage opens the package's image for this computer's architecture (not decompressed: the rewrite does that).
func (p *PackageSource) OpenImage() (io.ReadCloser, error) {
	return pkgfile.OpenImage(func() (io.ReadCloser, error) { return p.store.Open(p.Digest) }, p.Arch, pkgfile.Limits{})
}

// Verify hashes the stored package again: a file that changed since it was stored is refused (package_corrupt).
func (p *PackageSource) Verify() error {
	if err := p.store.Verify(p.Digest); err != nil {
		var c *pkgfile.ErrCorrupt
		if errors.As(err, &c) || errors.Is(err, pkgfile.ErrNotFound) {
			return refuse(http.StatusConflict, api.CodePackageCorrupt, "the stored package %s is not what it was: %v", shortDigest(p.Digest), err)
		}
		return err
	}
	return nil
}

func shortDigest(d string) string {
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// pkgRec is what the index keeps of a stored package.
type pkgRec struct {
	Digest   string    `json:"digest"`
	Local    string    `json:"local"`
	Size     int64     `json:"size"`
	StagedAt time.Time `json:"staged_at"`
	Manifest string    `json:"manifest"`
	Readme   string    `json:"readme,omitempty"`
	// Signer is the key whose signature of the package verified at staging.
	Signer *manifest.Signer `json:"signer,omitempty"`
	// Skills is the text of the package's skills (skill, file, text), kept with the manifest so that a daemon that starts again reads no package: they were
	// checked as text when the package was staged, and are checked again whenever the manifest is read.
	Skills map[string]map[string]string `json:"skills,omitempty"`
}

type pkgIndex struct {
	Version  int                `json:"version"`
	Packages map[string]*pkgRec `json:"packages"`
	// Data says, for the volumes a third-party plugin made in an environment ("env/name"), which package made them: a package that is installed
	// later under the name of one that was removed is told "this name has data from a package with another digest".
	Data map[string]string `json:"data,omitempty"`
}

const packagesFile = "packages.json"

// packages is the store and its index, under Service.mu for the index.
type packages struct {
	store *pkgfile.Store
	mu    sync.Mutex
	idx   pkgIndex
	dir   string
}

func (p *packages) save() error {
	b, err := json.MarshalIndent(p.idx, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(p.dir, ".tmp-index-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(p.dir, packagesFile))
}

func (s *Service) policy() ThirdParty {
	if s.o.ThirdParty == nil {
		return ThirdParty{}.Defaults()
	}
	return s.o.ThirdParty().Defaults()
}

// initPackages opens the store and registers the plugins of the packages the index holds. A package that no longer passes the rules (the policy
// was narrowed, a name was taken by a plugin that ships now) is left in the index and is not registered; the daemon says so.
func (s *Service) initPackages() error {
	if s.o.PackageDir == "" {
		return nil
	}
	st, err := pkgfile.OpenStore(s.o.PackageDir)
	if err != nil {
		return err
	}
	s.pk = &packages{store: st, dir: s.o.PackageDir, idx: pkgIndex{Version: 1, Packages: map[string]*pkgRec{}}}
	b, err := os.ReadFile(filepath.Join(s.o.PackageDir, packagesFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(b, &s.pk.idx); err != nil {
			return fmt.Errorf("%s: %w", packagesFile, err)
		}
		if s.pk.idx.Packages == nil {
			s.pk.idx.Packages = map[string]*pkgRec{}
		}
	}
	for _, d := range slices.Sorted(mapsKeys(s.pk.idx.Packages)) {
		rec := s.pk.idx.Packages[d]
		p, err := s.pluginOf(rec)
		if err != nil {
			s.log.Warn("plugins: an installed package is not offered", "package", shortDigest(d), "name", rec.Local, "error", err)
			continue
		}
		if err := s.o.Registry.Add(p); err != nil {
			s.log.Warn("plugins: an installed package is not offered", "package", shortDigest(d), "name", rec.Local, "error", err)
		}
	}
	return nil
}

func mapsKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// pluginOf makes the plugin of a stored package: its manifest is read again, with the rules of now.
func (s *Service) pluginOf(rec *pkgRec) (*Plugin, error) {
	arch := s.hostArch()
	skills := skillTreeOf(rec.Skills)
	parsed, err := ParseManifest([]byte(rec.Manifest), ParseOptions{Local: rec.Local, Arch: arch, Policy: s.policy(), Reserved: Reserved(s.o.Registry.BuiltinNames()), Skills: skills})
	if err != nil {
		return nil, err
	}
	d := parsed.Doc
	src := &PackageSource{Digest: rec.Digest, Version: d.Version, Publisher: api.CleanClaim(d.Publisher.Name, api.ThirdPartyPublisherMax), Suggested: parsed.Suggested, Size: rec.Size,
		Arch: arch, ImageSHA256: parsed.Images[arch], StagedAt: rec.StagedAt, Readme: rec.Readme, ManifestYAML: []byte(rec.Manifest), Signer: rec.Signer, store: s.pk.store}
	p := &Plugin{Manifest: parsed.Manifest, Package: src, Skills: skills}
	if PackageServe != nil {
		p.Serve = PackageServe(parsed.Manifest)
	}
	return p, nil
}

// PackageServe is how the fake engine runs a third-party plugin's code inside the daemon's process (it has no container to run the package's
// image in). It is set only by the end-to-end tests' daemons (build tag egress_test); a daemon that is shipped has none, and the fake engine
// refuses to run a package's plugin there.
var PackageServe func(m Manifest) func(ctx context.Context, ln net.Listener, env ServeEnv) error

func refuseField(status int, code, pointer, format string, a ...any) *Refusal {
	r := refuse(status, code, format, a...)
	r.Pointer = pointer
	return r
}

// manifestRefusal turns what the readers say into the daemon's refusal, naming the field.
func manifestRefusal(err error) error {
	var me *ManifestError
	var pe *pkgfile.Error
	switch {
	case errors.As(err, &me):
		return refuseField(http.StatusBadRequest, me.Code, me.Pointer, "%s: %s", me.Pointer, me.Reason)
	case errors.As(err, &pe):
		code := api.CodeBundleInvalid
		if strings.HasPrefix(pe.Pointer, "/image/") || pe.Pointer == "/image" || pe.Pointer == "/volumes" {
			code = api.CodeImageInvalid
		}
		return refuseField(http.StatusBadRequest, code, pe.Pointer, "%s: %s", pe.Pointer, pe.Reason)
	}
	return err
}

// rewriteOptions are what the image of a package is rewritten with.
func (s *Service) rewriteOptions(p *Plugin) (pkgfile.RewriteOptions, error) {
	var prog []byte
	if s.o.Program != nil {
		var err error
		if prog, err = s.o.Program(); err != nil {
			return pkgfile.RewriteOptions{}, err
		}
	}
	pol := s.policy()
	o := pkgfile.RewriteOptions{Arch: p.Package.Arch, Plugin: p.Manifest.Name, PackageDigest: p.Package.Digest, MaxBytes: int64(pol.MaxImageMiB) << 20, MaxEntries: pol.MaxImageEntries,
		IDMapSize: IDMapSize, UID: PluginUID, GID: PluginUID, Program: prog}
	for _, v := range p.Manifest.Volumes {
		o.VolumePaths = append(o.VolumePaths, v.Path)
	}
	return o, nil
}

// RewriteImage writes the image of a third-party plugin as Incus is given it.
func (s *Service) RewriteImage(p *Plugin, dst io.Writer) error {
	o, err := s.rewriteOptions(p)
	if err != nil {
		return err
	}
	return pkgfile.RewriteImage(p.Package.OpenImage, dst, o)
}

// StagePackage stores a package a person gave, reads it with limits and checks it. Nothing of it runs, and Incus is asked nothing. The same bytes
// again are the same package (created is false).
func (s *Service) StagePackage(ctx context.Context, r io.Reader, sha, as, by string) (v api.PluginPackage, created bool, err error) {
	if s.pk != nil && !s.policy().HasSource("file") && s.policy().Mode != ThirdPartyOff {
		s.note("", "refuse", "package", by, api.OutcomeFailed, "the daemon takes no uploaded package (plugins.third_party.sources)")
		return v, false, refuseField(http.StatusForbidden, api.CodeSourceRefused, "/", "the daemon's configuration does not take a package that is uploaded (plugins.third_party.sources has no file)")
	}
	return s.stage(ctx, r, sha, as, by, "file")
}

// stage is StagePackage for any source: origin says where the bytes came from, for the change log ("file", or "address HOST").
func (s *Service) stage(ctx context.Context, r io.Reader, sha, as, by, origin string) (v api.PluginPackage, created bool, err error) {
	if s.pk == nil {
		return v, false, refuse(http.StatusConflict, api.CodePluginsUnavailable, "this daemon keeps no packages of third-party plugins")
	}
	pol := s.policy()
	if pol.Mode == ThirdPartyOff {
		s.note("", "refuse", "package", by, api.OutcomeFailed, "third-party plugins are turned off (plugins.third_party.mode)")
		return v, false, refuse(http.StatusForbidden, api.CodeThirdPartyDisabled, "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)")
	}
	if as != "" {
		if e := CheckThirdPartyName(as, Reserved(s.o.Registry.BuiltinNames())); e != nil {
			s.note("", "refuse", "package", by, api.OutcomeFailed, "the name "+clipText(as)+": "+e.Reason)
			return v, false, manifestRefusal(&ManifestError{Pointer: "/as", Reason: e.Reason, Code: e.Code})
		}
	}
	s.pk.mu.Lock()
	defer s.pk.mu.Unlock()
	max := int64(pol.MaxPackageMiB) << 20
	digest, size, perr := s.pk.store.Put(r, sha, max)
	if perr != nil {
		var mm *pkgfile.ErrMismatch
		var tl *pkgfile.ErrTooLarge
		switch {
		case errors.As(perr, &mm):
			s.note("", "refuse", "package", by, api.OutcomeFailed, "the bytes hash to "+shortDigest(mm.Got)+", not to "+shortDigest(mm.Want))
			return v, false, refuseField(http.StatusBadRequest, api.CodeDigestMismatch, "/sha256", "the package hashes to %s, and the digest given is %s", mm.Got, mm.Want)
		case errors.As(perr, &tl):
			return v, false, refuseField(http.StatusRequestEntityTooLarge, api.CodeBundleInvalid, "/", "the package is larger than %d MiB (plugins.third_party.max_package_mib)", pol.MaxPackageMiB)
		}
		return v, false, perr // (a fetch that failed while its bytes arrived comes out here as it went in: FetchPackage says it)
	}
	_, existed := s.pk.idx.Packages[digest]
	fail := func(err error, why string) (api.PluginPackage, bool, error) {
		if !existed {
			_ = s.pk.store.Delete(digest)
		}
		s.note("", "refuse", "package", by, api.OutcomeFailed, shortDigest(digest)+": "+oneLine(why, 200))
		return api.PluginPackage{}, false, manifestRefusal(err)
	}
	if existed {
		rec := s.pk.idx.Packages[digest]
		if as != "" && as != rec.Local {
			return v, false, refuseField(http.StatusConflict, api.CodeNameConflict, "/as", "this package is installed as %s already", rec.Local)
		}
		p := s.o.Registry.ByPackage(digest)
		if p == nil {
			return v, false, refuse(http.StatusConflict, api.CodeNameConflict, "the package is stored and its plugin is not offered by this daemon (see its log)")
		}
		return s.packageView(ctx, p), false, nil
	}
	f, err := s.pk.store.Open(digest)
	if err != nil {
		return v, false, err
	}
	c, serr := pkgfile.Scan(f, pkgfile.Limits{MaxBytes: max})
	_ = f.Close()
	if serr != nil {
		return fail(serr, serr.Error())
	}
	parsed, err := ParseManifest(c.Manifest, ParseOptions{Local: as, Arch: s.hostArch(), Policy: pol, Reserved: Reserved(s.o.Registry.BuiltinNames()), Skills: c.Skills})
	if err != nil {
		return fail(err, err.Error())
	}
	// The signature is checked against the package as it is, and then the policy is asked about the package and its signer.
	signer, serr := manifest.VerifySignature(c)
	if serr != nil {
		return fail(serr, serr.Error())
	}
	if a := s.admit(pol, digest, signer); a != nil {
		if !existed {
			_ = s.pk.store.Delete(digest)
		}
		s.note("", "refuse", "package", by, api.OutcomeFailed, shortDigest(digest)+": "+oneLine(a.Reason, 200))
		return api.PluginPackage{}, false, admissionRefusal(a)
	}
	for arch, want := range parsed.Images {
		got, ok := c.Images[arch]
		if !ok {
			return fail(&ManifestError{Code: api.CodeBundleInvalid, Pointer: "/images/" + arch, Reason: "the manifest names an image the package does not have"}, "no image for "+arch)
		}
		if got.SHA256 != want {
			return fail(&ManifestError{Code: api.CodeDigestMismatch, Pointer: "/images/" + arch + "/sha256", Reason: fmt.Sprintf("the image hashes to %s, and the manifest says %s", got.SHA256, want)}, "an image does not match the manifest")
		}
	}
	for arch := range c.Images {
		if _, ok := parsed.Images[arch]; !ok {
			return fail(&ManifestError{Code: api.CodeBundleInvalid, Pointer: "/images/" + arch, Reason: "the package has an image the manifest does not name"}, "an image the manifest does not name")
		}
	}
	local := parsed.Manifest.Name
	if o := s.o.Registry.Get(local); o != nil && o.Package == nil {
		return fail(&ManifestError{Code: api.CodeNameConflict, Pointer: "/name", Reason: fmt.Sprintf("%s is a plugin the daemon ships: install this one with another name (as)", local)}, "the name is taken")
	}
	arch := s.hostArch()
	rec := &pkgRec{Digest: digest, Local: local, Size: size, StagedAt: s.now().UTC(), Manifest: string(c.Manifest), Readme: cleanReadme(c.Readme), Signer: signer, Skills: skillTextOf(c.Skills)}
	p, err := s.pluginOf(rec)
	if err != nil {
		return fail(err, err.Error())
	}
	_ = arch
	// The image goes through the rewrite now, to nowhere: a package whose image the daemon would refuse is refused before anyone reads its review.
	if err := s.RewriteImage(p, io.Discard); err != nil {
		var pe *pkgfile.Error
		if !errors.As(err, &pe) {
			return fail(err, err.Error())
		}
		return fail(err, pe.Pointer+": "+pe.Reason)
	}
	if err := s.o.Registry.Add(p); err != nil {
		return fail(&ManifestError{Code: api.CodeNameConflict, Pointer: "/name", Reason: err.Error()}, err.Error())
	}
	s.pk.idx.Packages[digest] = rec
	if err := s.pk.save(); err != nil {
		s.o.Registry.RemovePackage(digest)
		delete(s.pk.idx.Packages, digest)
		_ = s.pk.store.Delete(digest)
		return v, false, err
	}
	s.note("", "stage", local, by, api.OutcomeOK, fmt.Sprintf("package %s, version %s, publisher %s (claimed), %s, from %s, %d permission(s)%s", shortDigest(digest), p.Package.Version, p.Package.Publisher,
		signerNote(s.signatureOf(p.Package)), origin, len(p.Manifest.Permissions), s.versionNote(p)))
	s.notify()
	return s.packageView(ctx, p), true, nil
}

// packageView is a stored package as the API says it.
func (s *Service) packageView(ctx context.Context, p *Plugin) api.PluginPackage {
	enforced := s.diskEnforced(ctx)
	src := p.Package
	m := p.Manifest.Normalize()
	pv := api.PluginPackage{Digest: src.Digest, Size: src.Size, LocalName: m.Name, Name: src.Suggested, Version: src.Version, Publisher: src.Publisher, Title: m.Title,
		Description: m.Description, Readme: src.Readme, Architecture: src.Arch, StagedAt: src.StagedAt, Manifest: p.View(), Review: m.Review(enforced, ""), EnabledIn: []string{},
		Signature: s.signatureOf(src)}
	s.mu.Lock()
	for env, ps := range s.data.Plugins {
		if ps[m.Name] != nil && ps[m.Name].Package == src.Digest {
			pv.EnabledIn = append(pv.EnabledIn, env)
		}
	}
	s.mu.Unlock()
	sort.Strings(pv.EnabledIn)
	return pv
}

// ListPackages lists the stored packages that the daemon offers.
func (s *Service) ListPackages(ctx context.Context) []api.PluginPackage {
	out := []api.PluginPackage{}
	for _, p := range s.o.Registry.Packages() {
		out = append(out, s.packageView(ctx, p))
	}
	return out
}

// versionNote says, in a line of the change log, that a staged package is another version of a plugin that is installed.
func (s *Service) versionNote(p *Plugin) string {
	var others []string
	for _, o := range s.o.Registry.Packages() {
		if o.Manifest.Name == p.Manifest.Name && o != p {
			others = append(others, o.Package.Version)
		}
	}
	if len(others) == 0 {
		return ""
	}
	return "; another version of " + p.Manifest.Name + " (also installed: " + strings.Join(others, ", ") + ")"
}

// GetPackage returns one stored package.
func (s *Service) GetPackage(ctx context.Context, digest string) (api.PluginPackage, error) {
	if p := s.o.Registry.ByPackage(digest); p != nil {
		return s.packageView(ctx, p), nil
	}
	return api.PluginPackage{}, refuse(http.StatusNotFound, api.CodePackageUnknown, "the daemon has no package with that digest")
}

// Uninstall removes a package: refused while any environment has the plugin enabled from it; the stored file and the image the daemon imported go, and the
// plugin's data stays unless deleteData says it goes in every environment that had it (refused while another package of the name is installed: the
// data is the same volumes). A package that an environment keeps beside the one it runs (a staged update, the one to roll back to) is let go of there.
func (s *Service) Uninstall(ctx context.Context, digest string, deleteData bool, by string) error {
	if s.pk == nil {
		return refuse(http.StatusConflict, api.CodePluginsUnavailable, "this daemon keeps no packages of third-party plugins")
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.pk.mu.Lock()
	defer s.pk.mu.Unlock()
	rec := s.pk.idx.Packages[digest]
	if rec == nil {
		return refuse(http.StatusNotFound, api.CodePackageUnknown, "the daemon has no package with that digest")
	}
	var envs []string
	s.mu.Lock()
	for env, ps := range s.data.Plugins {
		if r := ps[rec.Local]; r != nil && r.Package == digest {
			envs = append(envs, env)
		}
	}
	s.mu.Unlock()
	if len(envs) > 0 {
		sort.Strings(envs)
		return refuse(http.StatusConflict, api.CodePluginInUse, "the plugin %s is turned on in %s: turn it off there first", rec.Local, strings.Join(envs, ", "))
	}
	p := s.o.Registry.ByPackage(digest)
	others := 0
	for _, o := range s.o.Registry.Packages() {
		if o.Manifest.Name == rec.Local && o.Package.Digest != digest {
			others++
		}
	}
	if deleteData && others > 0 {
		return refuseField(http.StatusConflict, api.CodePluginInUse, "/delete_data", "another version of %s is installed, and its data is the same volumes: uninstall every version to delete the data", rec.Local)
	}
	if deleteData && p != nil && s.o.Specs != nil {
		envsAll, err := s.o.Specs.ListEnvironments(ctx)
		if err != nil {
			return err
		}
		for _, e := range envsAll {
			for _, v := range p.Manifest.Normalize().Volumes {
				if err := s.o.Volumes.RemovePluginVolume(ctx, string(e.Name), p.Manifest.VolumeName(v), rec.Local); err != nil {
					return fmt.Errorf("the plugin's data in %s could not be removed: %w", e.Name, err)
				}
			}
		}
	}
	// What the environments kept of it beside what they run goes first, so that nothing points at a package that is not there.
	s.mu.Lock()
	var let []string
	for env, ps := range s.data.Plugins {
		if r := ps[rec.Local]; r != nil {
			if r.Update != nil && r.Update.Package == digest {
				r.Update = nil
				let = append(let, env+" (staged update)")
			}
			if r.Previous != nil && r.Previous.Package == digest {
				r.Previous = nil
				let = append(let, env+" (to roll back to)")
			}
		}
	}
	if len(let) > 0 {
		_ = s.data.save(s.o.Dir)
	}
	s.mu.Unlock()
	if p != nil {
		s.o.Registry.RemovePackage(digest)
		if s.o.Engine != nil {
			if g, ok := s.o.Engine.(interface {
				PluginImageForget(ctx context.Context, alias string) error
			}); ok {
				_ = g.PluginImageForget(ctx, imageAlias(p))
			}
		}
	}
	delete(s.pk.idx.Packages, digest)
	if err := s.pk.save(); err != nil {
		return err
	}
	_ = s.pk.store.Delete(digest)
	detail := "its data was kept"
	if deleteData {
		detail = "its data was deleted"
	}
	if len(let) > 0 {
		sort.Strings(let)
		detail += "; no longer kept in " + strings.Join(let, ", ")
	}
	s.note("", "uninstall", rec.Local, by, api.OutcomeOK, "package "+shortDigest(digest)+"; "+detail)
	s.notify()
	return nil
}

// imageAlias is the alias the plugin's imported image has in Incus.
func imageAlias(p *Plugin) string {
	d := p.Package.Digest
	return "wei-plugin/" + p.Manifest.Name + "/" + shortDigest(d)
}

// signerNote says in a line of the change log who signed a package: the key (and the name the trust list has for it), or that it is not signed.
func signerNote(sig api.PluginSignature) string {
	switch sig.State {
	case api.PluginSignatureTrusted:
		return "signed by " + sig.Fingerprint + " (" + clipText(sig.Name) + ", on the trust list)"
	case api.PluginSignatureUnknown:
		return "signed by " + sig.Fingerprint + " (not on the trust list)"
	}
	return "not signed"
}

// skillTreeOf is the index's text of a package's skills as bytes.
func skillTreeOf(in map[string]map[string]string) SkillTree {
	if len(in) == 0 {
		return nil
	}
	out := make(SkillTree, len(in))
	for sk, files := range in {
		out[sk] = make(map[string][]byte, len(files))
		for f, t := range files {
			out[sk][f] = []byte(t)
		}
	}
	return out
}

// skillTextOf is skillTreeOf the other way: the text the index keeps (a skill's files are text, checked as UTF-8 when the package is read).
func skillTextOf(in map[string]map[string][]byte) map[string]map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for sk, files := range in {
		out[sk] = make(map[string]string, len(files))
		for f, b := range files {
			out[sk][f] = string(b)
		}
	}
	return out
}

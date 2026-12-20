package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/fetch"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
	"github.com/moriyoshi/wei/internal/plugin/urlpattern"
)

// Signatures, the trust list and the daemon's own fetch (.agents/docs/design/third-party-plugins.md, "As built: T3").
//
// A package may carry plugin.sig, an SSH signature (namespace wei-plugin) over what pkgfile.PayloadOf says. The daemon checks it when the package is
// staged; a signature that does not verify refuses the package. Whose key it is, is the trust list's to say: a key a person added (never a package, a
// Vagrantfile or a guest), from somewhere other than the package it signs. A signature by a key that is not listed is shown as what it is and is no
// better than none for the policy; for an update, the key that signed the package that runs is the publisher (manifest.Compare).

// trustRec is a key on the trust list as it is kept.
type trustRec struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Key         string    `json:"key"`
	Fingerprint string    `json:"fingerprint"`
	KeyType     string    `json:"key_type"`
	Comment     string    `json:"comment,omitempty"`
	AddedAt     time.Time `json:"added_at"`
}

type trustList struct {
	mu   sync.Mutex
	path string
	keys []trustRec
}

const trustFile = "plugin-trust.json"

func (s *Service) initTrust() error {
	s.trust = &trustList{}
	if s.o.Dir == "" {
		return nil
	}
	s.trust.path = filepath.Join(s.o.Dir, trustFile)
	b, err := os.ReadFile(s.trust.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Version int        `json:"version"`
		Keys    []trustRec `json:"keys"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("%s: %w", trustFile, err)
	}
	for _, k := range f.Keys {
		// What a file holds is read again as a key: a record that is not one is left out and said, not trusted.
		key, _, err := sshsig.ParseKey(k.Key)
		if err != nil || sshsig.KeyID(key) != k.ID {
			s.log.Warn("plugins: a key of the trust list is not what it says and is left out", "id", clipText(k.ID))
			continue
		}
		k.Fingerprint, k.KeyType = sshsig.Fingerprint(key), key.Type()
		s.trust.keys = append(s.trust.keys, k)
	}
	return nil
}

func (t *trustList) saveLocked() error {
	if t.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(struct {
		Version int        `json:"version"`
		Keys    []trustRec `json:"keys"`
	}{1, t.keys}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(t.path), trustFile+".*")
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
	return os.Rename(tmp.Name(), t.path)
}

func (r trustRec) view() api.PluginTrustKey {
	return api.PluginTrustKey{ID: r.ID, Name: r.Name, Fingerprint: r.Fingerprint, KeyType: r.KeyType, Comment: r.Comment, Key: r.Key, AddedAt: r.AddedAt}
}

// TrustList lists the publishers' keys a person trusts.
func (s *Service) TrustList() []api.PluginTrustKey {
	out := []api.PluginTrustKey{}
	if s.trust == nil {
		return out
	}
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	for _, k := range s.trust.keys {
		out = append(out, k.view())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// trusted finds a key of the trust list by its id, nil when it is not listed.
func (s *Service) trusted(id string) *trustRec {
	if s.trust == nil || id == "" {
		return nil
	}
	s.trust.mu.Lock()
	defer s.trust.mu.Unlock()
	for _, k := range s.trust.keys {
		if k.ID == id {
			k := k
			return &k
		}
	}
	return nil
}

// TrustAdd puts a publisher's key on the trust list. The key is one public key line (Ed25519); it never comes from a package.
func (s *Service) TrustAdd(ctx context.Context, req api.PluginTrustRequest, by string) (api.PluginTrustKey, error) {
	if errs := req.Validate(); len(errs) > 0 {
		return api.PluginTrustKey{}, &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
	}
	key, comment, err := sshsig.ParseKey(req.Key)
	if err != nil {
		return api.PluginTrustKey{}, &FieldError{Pointer: "/key", Reason: "the public key " + err.Error()}
	}
	t := s.trust
	t.mu.Lock()
	defer t.mu.Unlock()
	id := sshsig.KeyID(key)
	for _, k := range t.keys {
		switch {
		case k.ID == id:
			return api.PluginTrustKey{}, refuseField(http.StatusConflict, api.CodeTrustKeyExists, "/key", "the key %s is on the trust list already, as %q", k.Fingerprint, k.Name)
		case k.Name == req.Name:
			return api.PluginTrustKey{}, refuseField(http.StatusConflict, api.CodeTrustKeyExists, "/name", "a key of that name is on the trust list already (%s)", k.Fingerprint)
		}
	}
	if len(t.keys) >= api.MaxTrustKeys {
		return api.PluginTrustKey{}, refuseField(http.StatusConflict, api.CodeTrustListFull, "/key", "the trust list has %d keys, which is the most: remove one first", api.MaxTrustKeys)
	}
	rec := trustRec{ID: id, Name: req.Name, Key: sshsig.AuthorizedKey(key), Fingerprint: sshsig.Fingerprint(key), KeyType: key.Type(), Comment: comment, AddedAt: s.now().UTC()}
	t.keys = append(t.keys, rec)
	if err := t.saveLocked(); err != nil {
		t.keys = t.keys[:len(t.keys)-1]
		return api.PluginTrustKey{}, err
	}
	s.note("", "trust-add", rec.Name, by, api.OutcomeOK, "key "+rec.Fingerprint+" ("+rec.KeyType+")")
	s.notify()
	return rec.view(), nil
}

// TrustRemove takes a key off the list. Packages it signed stay installed and show an unknown key; what the policy no longer lets in is not run again
// until it lets it in.
func (s *Service) TrustRemove(ctx context.Context, id, by string) error {
	t := s.trust
	t.mu.Lock()
	i := slices.IndexFunc(t.keys, func(k trustRec) bool { return k.ID == id })
	if i < 0 {
		t.mu.Unlock()
		return refuse(http.StatusNotFound, api.CodeTrustKeyUnknown, "the trust list has no key with that id")
	}
	rec := t.keys[i]
	t.keys = slices.Delete(slices.Clone(t.keys), i, i+1)
	if err := t.saveLocked(); err != nil {
		t.keys = slices.Insert(t.keys, i, rec)
		t.mu.Unlock()
		return err
	}
	t.mu.Unlock()
	s.note("", "trust-remove", rec.Name, by, api.OutcomeOK, "key "+rec.Fingerprint+" ("+rec.KeyType+")")
	s.notify()
	return nil
}

// signatureOf says who signed a package, as the API shows it.
func (s *Service) signatureOf(src *PackageSource) api.PluginSignature {
	if src == nil || src.Signer == nil {
		return api.PluginSignature{State: api.PluginSignatureNone}
	}
	sig := api.PluginSignature{State: api.PluginSignatureUnknown, Fingerprint: src.Signer.Fingerprint, KeyType: src.Signer.KeyType}
	if k := s.trusted(src.Signer.ID); k != nil {
		sig.State, sig.Name, sig.Comment = api.PluginSignatureTrusted, k.Name, k.Comment
	}
	return sig
}

// signerName is what the trust list calls the key that signed a package ("" when it is not signed or the key is not listed), for the diff of an update.
func (s *Service) signerName(src *PackageSource) string {
	if src == nil || src.Signer == nil {
		return ""
	}
	if k := s.trusted(src.Signer.ID); k != nil {
		return k.Name
	}
	return ""
}

// admit holds a package to the policy: nil when it is let in. Everything that stages, turns on, switches to or runs a package asks it.
func (s *Service) admit(pol ThirdParty, digest string, signer *manifest.Signer) *manifest.Admission {
	return pol.Admit(digest, signer, signer != nil && s.trusted(signer.ID) != nil)
}

func admissionRefusal(a *manifest.Admission) *Refusal {
	r := refuse(a.Status, a.Code, "%s", a.Reason)
	r.Pointer = a.Pointer
	return r
}

// policyParkPrefix begins the reason of a plugin that is not run because the policy no longer lets its package in.
const policyParkPrefix = "the daemon's policy no longer lets this package in: "

// policyWhy is why a package that is on may not run now ("" when it may): the mode is off, or require_signature and allowlist no longer let it in.
func (s *Service) policyWhy(p *Plugin) string {
	if p.Package == nil {
		return ""
	}
	pol := s.policy()
	if pol.Mode == ThirdPartyOff {
		return thirdPartyOffReason
	}
	if a := s.admit(pol, p.Package.Digest, p.Package.Signer); a != nil {
		return policyParkPrefix + a.Reason
	}
	return ""
}

// ---- the daemon's own fetch ----

// FetchPackage fetches a package from an address the configuration allows and stages it as StagePackage does. The digest is required and is checked
// against the bytes as they arrive, before anything is stored.
func (s *Service) FetchPackage(ctx context.Context, req api.PluginFetchRequest, by string) (api.PluginPackage, bool, error) {
	if errs := req.Validate(); len(errs) > 0 {
		return api.PluginPackage{}, false, &FieldError{Pointer: errs[0].Pointer, Reason: errs[0].Reason}
	}
	if s.pk == nil {
		return api.PluginPackage{}, false, refuse(http.StatusConflict, api.CodePluginsUnavailable, "this daemon keeps no packages of third-party plugins")
	}
	pol := s.policy()
	host := hostOfURL(req.URL)
	deny := func(r *Refusal) (api.PluginPackage, bool, error) {
		s.note("", "refuse", "package", by, api.OutcomeFailed, "fetch from "+host+": "+oneLine(r.Message, 200))
		return api.PluginPackage{}, false, r
	}
	switch {
	case pol.Mode == ThirdPartyOff:
		return deny(refuse(http.StatusForbidden, api.CodeThirdPartyDisabled, "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)"))
	case !pol.HasSource("url"):
		return deny(refuseField(http.StatusForbidden, api.CodeSourceRefused, "/url", "the daemon's configuration does not take packages from addresses (plugins.third_party.sources has no url)"))
	case len(pol.URLAllow) == 0:
		return deny(refuseField(http.StatusForbidden, api.CodeSourceRefused, "/url", "the daemon fetches no address: plugins.third_party.url_allow lists none"))
	case s.o.Fetcher == nil:
		return deny(refuseField(http.StatusForbidden, api.CodeSourceRefused, "/url", "this daemon can't fetch packages"))
	}
	allow, err := urlpattern.ParseAll(pol.URLAllow)
	if err != nil {
		return deny(refuseField(http.StatusConflict, api.CodeSourceRefused, "/url", "plugins.third_party.url_allow is not understood: %v", err))
	}
	body, err := s.o.Fetcher.Open(ctx, req.URL, allow, int64(pol.MaxPackageMiB)<<20)
	if err != nil {
		var fe *fetch.Error
		if errors.As(err, &fe) {
			r := &Refusal{Status: fe.Status, Code: fe.Code, Message: fe.Reason, Pointer: fe.Pointer}
			return deny(r)
		}
		return deny(refuseField(http.StatusBadGateway, api.CodeFetchFailed, "/url", "the package could not be fetched"))
	}
	defer body.Close()
	v, created, err := s.stage(ctx, body, req.SHA256, req.As, by, "address "+host)
	if err != nil {
		var fe *fetch.Error
		if errors.As(err, &fe) {
			// The body failed while it was read (too long, too slow, cut): the same answers as when it was opened.
			return deny(&Refusal{Status: fe.Status, Code: fe.Code, Message: fe.Reason, Pointer: fe.Pointer})
		}
	}
	return v, created, err
}

// hostOfURL is the host of an address as the change log says it: the host and nothing else (a path or query can carry a secret).
func hostOfURL(raw string) string {
	s := strings.TrimPrefix(raw, "https://")
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	return clipText(s)
}

var _ io.Reader

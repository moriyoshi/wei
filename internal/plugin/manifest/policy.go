package manifest

import (
	"net/http"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// Admission is a package or an install route that the daemon's policy refuses: the code, the field, the words, and the HTTP status.
type Admission struct {
	Code, Pointer, Reason string
	Status                int
}

func (a *Admission) Error() string { return a.Reason }

// HasSource says whether an install route (file or url) is on: no list means both.
func (p ThirdParty) HasSource(route string) bool {
	return len(p.Sources) == 0 || slices.Contains(p.Sources, route)
}

// Admit says whether the policy lets a package in: nil when it does. digest is the package's SHA-256, signer the key that signed it (nil when it is not
// signed or the signature did not verify) and trusted whether that key is on the trust list. A signature by a key that is not on the list counts for
// nothing: it is no better than none.
//
//   - off refuses everything.
//   - require_signature wants a trusted key's signature on every package.
//   - allowlist lets in a package whose digest `allow` lists, or one signed by a trusted key (when `allow` lists keys, only those).
//   - any lets in what a person installs.
func (p ThirdParty) Admit(digest string, signer *Signer, trusted bool) *Admission {
	switch p.Mode {
	case ThirdPartyOff:
		return &Admission{Code: api.CodeThirdPartyDisabled, Reason: "third-party plugins are turned off in the daemon's configuration (plugins.third_party.mode)", Status: http.StatusForbidden}
	}
	if p.RequireSignature {
		switch {
		case signer == nil:
			return &Admission{Code: api.CodeSignatureRequired, Pointer: "/plugin.sig", Status: http.StatusForbidden,
				Reason: "the package is not signed, and the daemon's configuration wants every package signed by a key on the trust list (plugins.third_party.require_signature)"}
		case !trusted:
			return &Admission{Code: api.CodeSignatureUnknown, Pointer: "/plugin.sig", Status: http.StatusForbidden,
				Reason: "the package is signed by " + signer.Fingerprint + ", which is not on the trust list, and the daemon's configuration wants a key on it (plugins.third_party.require_signature): add the key first (`plugin trust add`), from somewhere other than the package"}
		}
	}
	if p.Mode != ThirdPartyAllowlist {
		return nil
	}
	if slices.Contains(p.Allow, "sha256:"+digest) {
		return nil
	}
	if signer != nil && trusted && p.keyAllowed(signer.Fingerprint) {
		return nil
	}
	why := "the daemon's configuration lets in only the packages it lists (plugins.third_party.allow) and those signed by a key on the trust list (plugins.third_party.mode is allowlist), and this one is neither"
	switch {
	case signer != nil && trusted:
		why = "the package is signed by " + signer.Fingerprint + ", which is on the trust list, and plugins.third_party.allow narrows the keys that let a package in to others"
	case signer != nil:
		why = "the package is signed by " + signer.Fingerprint + ", which is not on the trust list, and it is not one plugins.third_party.allow lists (plugins.third_party.mode is allowlist)"
	}
	return &Admission{Code: api.CodeSourceRefused, Pointer: "/", Reason: why, Status: http.StatusForbidden}
}

// keyAllowed says whether a trusted key counts for allowlist: every one does, unless `allow` lists keys, and then those only.
func (p ThirdParty) keyAllowed(fingerprint string) bool {
	any := false
	for _, a := range p.Allow {
		if k, ok := strings.CutPrefix(a, "key:"); ok {
			any = true
			if k == fingerprint {
				return true
			}
		}
	}
	return !any
}

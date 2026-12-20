package api

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Signatures, the trust list of publishers' keys and the daemon's own fetch of a package (.agents/docs/design/third-party-plugins.md, T3;
// docs/plugins.md). Every field is described in openapi.yaml and api/plugin_contract_test.go compares the two.

// Codes of T3.
const (
	// CodeSignatureInvalid: plugin.sig is not a signature of this package: unreadable, made for another purpose (another namespace), by a key type that
	// is not accepted, or not verifying over the package as it is (400, naming /plugin.sig).
	CodeSignatureInvalid = "signature_invalid"
	// CodeSignatureRequired: plugins.third_party.require_signature is on and the package is not signed (403, naming /plugin.sig).
	CodeSignatureRequired = "signature_required"
	// CodeSignatureUnknown: the package is signed by a key that is not on the trust list, where a listed key is required (403, naming /plugin.sig).
	CodeSignatureUnknown = "signature_unknown"
	// CodeSourceRefused: the daemon's policy does not allow this: the install route (plugins.third_party.sources), a URL that url_allow does not list,
	// a package that mode allowlist does not list (403).
	CodeSourceRefused = "source_refused"
	// CodeAddressRefused: the daemon will not connect to the address the URL's host has: loopback, private, link-local, this computer's own or another
	// range that is never reachable (403, naming /url).
	CodeAddressRefused = "address_refused"
	// CodeFetchFailed: the daemon could not fetch the URL: it did not answer, answered an error, redirected where it may not go, took too long (502).
	CodeFetchFailed = "fetch_failed"
	// CodeTrustKeyUnknown: no key on the trust list has that id (404). CodeTrustKeyExists: the key or the name is on it already (409).
	CodeTrustKeyUnknown = "trust_key_unknown"
	CodeTrustKeyExists  = "trust_key_exists"
	// CodeTrustListFull: the trust list has the most keys it may (409).
	CodeTrustListFull = "trust_list_full"
)

// States of a package's signature.
const (
	// PluginSignatureNone: the package carries no signature.
	PluginSignatureNone = "none"
	// PluginSignatureTrusted: it carries a signature that verifies, made by a key on the trust list.
	PluginSignatureTrusted = "trusted"
	// PluginSignatureUnknown: it carries a signature that verifies, made by a key that is not on the trust list: no better than no signature, and
	// shown as what it is.
	PluginSignatureUnknown = "unknown"
)

// PluginSignature says who signed a package. A signature that does not verify never gets here: the package is refused.
type PluginSignature struct {
	State       string `json:"state"`
	Fingerprint string `json:"fingerprint,omitempty"`
	KeyType     string `json:"key_type,omitempty"`
	// Name and Comment are what the trust list says of a trusted key: the name the person gave it and the key's own comment. Both are text.
	Name    string `json:"name,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// PluginTrustKey is a publisher's key on the trust list.
type PluginTrustKey struct {
	// ID is the SHA-256 of the key's wire form in hexadecimal.
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	KeyType     string    `json:"key_type"`
	Comment     string    `json:"comment,omitempty"`
	Key         string    `json:"key"`
	AddedAt     time.Time `json:"added_at"`
}

// MaxTrustName bounds a trusted key's name.
const MaxTrustName = 40

// MaxTrustKeys bounds the trust list.
const MaxTrustKeys = 64

// PluginTrustRequest adds a key to the trust list.
type PluginTrustRequest struct {
	// Name is what the person calls the publisher (shown in the review as the signer, beside the fingerprint). Key is one OpenSSH public key line.
	Name string `json:"name"`
	Key  string `json:"key"`
}

// Validate checks the shape of the request; the key itself is read by the daemon.
func (r PluginTrustRequest) Validate() FieldErrors {
	var errs FieldErrors
	if strings.TrimSpace(r.Name) == "" || CleanClaim(r.Name, MaxTrustName) != r.Name || len(r.Name) > MaxTrustName {
		errs = append(errs, FieldError{Pointer: "/name", Reason: fmt.Sprintf("is a name of 1 to %d characters, on one line, with no control, format or direction character", MaxTrustName)})
	}
	if strings.TrimSpace(r.Key) == "" {
		errs = append(errs, FieldError{Pointer: "/key", Reason: "is empty: give one public key line (ssh-ed25519 AAAA... comment)"})
	} else if len(r.Key) > 2048 {
		errs = append(errs, FieldError{Pointer: "/key", Reason: "is longer than a public key line is"})
	}
	return errs
}

// PluginFetchRequest asks the daemon to fetch a package from an address (POST /plugin-packages/:fetch).
type PluginFetchRequest struct {
	// URL is an https address that plugins.third_party.url_allow lists. SHA256 is the digest the person expects: required, and checked before anything
	// is stored. As is the plugin's local name (the manifest's when absent).
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	As     string `json:"as,omitempty"`
}

// MaxFetchURL bounds the address.
const MaxFetchURL = 2048

// Validate checks the shape: an https URL with a host and no credentials, and a digest.
func (r PluginFetchRequest) Validate() FieldErrors {
	var errs FieldErrors
	if e := CheckPackageURL(r.URL); e != "" {
		errs = append(errs, FieldError{Pointer: "/url", Reason: e})
	}
	if len(r.SHA256) != 64 || strings.Trim(r.SHA256, "0123456789abcdef") != "" {
		errs = append(errs, FieldError{Pointer: "/sha256", Reason: "is required and is 64 lowercase hexadecimal digits: a package is never fetched without the digest the person expects"})
	}
	if r.As != "" && CheckPluginName(r.As) != nil {
		errs = append(errs, FieldError{Pointer: "/as", Reason: "is not a plugin name (lower-case letters, digits and hyphens, a letter first, at most 24)"})
	}
	return errs
}

// CheckPackageURL says what is wrong with the address of a package ("" when nothing is): only https, a host, no user name or password, no fragment, no
// control character, a bounded length. It does not decide whether the daemon may fetch it.
func CheckPackageURL(raw string) string {
	switch {
	case raw == "":
		return "is empty"
	case len(raw) > MaxFetchURL:
		return fmt.Sprintf("is longer than %d characters", MaxFetchURL)
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r > 0x7e {
			return "has a space, a control character or a character that is not ASCII (write it in its percent-encoded form)"
		}
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return "is not a URL"
	case u.Scheme != "https":
		return "must be an https address: a package is not fetched over plain http, whatever the scheme says it is"
	case u.User != nil:
		return "has a user name or password in it, which is never sent"
	case u.Hostname() == "":
		return "has no host"
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "has a fragment"
	case u.Opaque != "":
		return "is not a URL with a host"
	}
	return ""
}

package egress

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
)

// HTTPS inspection needs a certificate authority, and the daemon has none of its own: each environment's two are kept by its `certs` plugin
// (.agents/docs/design/cert-manager-plugin.md, "As built: phase 2" and "Phase 7"). The proxy asks it for a leaf for each name it has not got one for, and the
// machines are given the roots (the inspection CA while a rule inspects, the environment CA while the plugin is on). The daemon never holds a key of it; it holds the leaf key it makes for itself in memory (leafcache.go).

// AuthorityStatus is how the environment stands with its certificate manager: whether the plugin is turned on and what it is doing.
type AuthorityStatus struct {
	// Enabled: the `certs` plugin is turned on in the environment.
	Enabled bool
	// State is the plugin's (off, starting, running, stopped, error), Reason what it says of itself.
	State, Reason string
}

// Ready says that the plugin answers: inspection works.
func (s AuthorityStatus) Ready() bool { return s.Enabled && s.State == provapi.PluginRunning }

// Authority is the certificate manager as the egress service uses it. The daemon's implementation calls the plugin through the plugin service
// (plugin/certs.Client); the tests' is egresstest.Authority, which keeps the same authority in a folder.
type Authority interface {
	// Status says whether the environment has the plugin and whether it is running. It is cheap and never waits for the plugin.
	Status(env string) AuthorityStatus
	// Ensure returns the environment's authority, made first if it has none (and renewed if it is near its end); changed says that its root is
	// another than the last one the plugin served.
	Ensure(ctx context.Context, env string) (a provapi.CertAuthority, changed bool, err error)
	// Peek returns the authority without making one (Present false when there is none).
	Peek(ctx context.Context, env string) (provapi.CertAuthority, error)
	// Leaf asks for a leaf for a name and a public key made by the caller; machine is the machine whose connection caused it (for the log).
	Leaf(ctx context.Context, env, machine, name string, pub *ecdsa.PublicKey) (*certauth.Leaf, error)
	// Trust returns what the environment trusts of its upstreams.
	Trust(ctx context.Context, env string) (provapi.CertTrust, error)
	// Rotate makes one of the two CAs (provapi.CertCAEnvironment or CertCAInspection) and its issuer again, for a person; by says how the person came.
	Rotate(ctx context.Context, env, kind, by string) (provapi.CertAuthority, error)
	// AddAnchor makes an authority trusted for names, for a person.
	AddAnchor(ctx context.Context, env string, req provapi.CertAnchorRequest, by string) (provapi.CertAnchor, error)
	// Grants returns the machines of the environment that may hold certificates, with the names each grant adds (an alias is a name inside the
	// zone that resolves to the machine). The daemon asks for it for the zone's DNS and to know whether machines need the root.
	Grants(ctx context.Context, env string) ([]provapi.CertGrant, error)
}

// ErrAuthorityOff is what an Authority says when the environment has no certificate manager turned on; ErrAuthorityDown when it has and it does
// not answer. Both are about the plugin and not about the request.
var (
	ErrAuthorityOff  = errors.New("the certificate manager (the certs plugin) is not turned on in this environment: turn it on with `wei plugin enable certs` (it shows what the plugin requires and asks you to accept it), or with \"Turn on certs\" in the web UI")
	ErrAuthorityDown = errors.New("the certificate manager (the certs plugin) is not answering")
)

// AuthorityError says that the plugin refused a request, in its own words (400): the field and why. Code, when set, is the contract's code of
// the refusal (cert_name_taken is a 409, no_such_certificate a 404).
type AuthorityError struct{ Field, Why, Code string }

func (e *AuthorityError) Error() string { return e.Field + ": " + e.Why }

// authorityWhy is what a person is told when inspection can't work for want of the plugin: its state, and what to do.
func authorityWhy(st AuthorityStatus) string {
	switch {
	case !st.Enabled:
		return "the certificate manager (the certs plugin) is not turned on in this environment: inspection needs it. Turn it on with `wei plugin enable certs` (it shows what the plugin requires and asks you to accept it), or with \"Turn on certs\" in the web UI"
	case st.State == provapi.PluginError:
		return "the certificate manager (the certs plugin) has failed (" + orDefault(st.Reason, "no reason given") + "): turn it off and on again (`wei plugin enable certs`)"
	case st.State == provapi.PluginStopped:
		return "the certificate manager (the certs plugin) is stopped: it runs while a machine of the environment does"
	case st.State == provapi.PluginStarting:
		return "the certificate manager (the certs plugin) is starting" + reasonSuffix(st.Reason)
	}
	return fmt.Sprintf("the certificate manager (the certs plugin) is %s%s", orDefault(st.State, "not running"), reasonSuffix(st.Reason))
}

func reasonSuffix(r string) string {
	if r == "" {
		return ""
	}
	return " (" + r + ")"
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

package api

import (
	"fmt"
	"strings"
	"time"
)

// The objects of the certificate manager (.agents/docs/design/cert-manager-plugin.md, phase 2): the `certs` plugin keeps an environment's
// certificate authority in its volume and mints the leaves that HTTPS inspection shows to machines. The daemon reads and relays; it never holds
// a key of the authority. Every field is described in openapi.yaml, and api/certs_contract_test.go compares the two.

// Kinds of an entry of the issuance log.
const (
	// CertKindInspection is a leaf the egress proxy asked for, for a name that a rule inspects.
	CertKindInspection = "inspection"
	// CertKindCA is a change of the authority itself: made, an issuer renewed, rotated by a person.
	CertKindCA = "ca"
	// CertKindTrust is a change of what inspected upstreams are trusted by: an anchor or a pin added or removed.
	CertKindTrust = "trust"
	// CertKindInternal is a certificate for a machine's own names, issued under the internal issuer (phase 4): by the machine's agent, or for a
	// machine by a person. Revoking one, and a grant that is taken away, are lines of this kind too.
	CertKindInternal = "internal"
	// CertKindGrant is a change of what a machine may hold certificates for: a grant set, replaced or revoked.
	CertKindGrant = "grant"
)

// The people and programs that cause an internal certificate (CertIssued.By is these, with the person's way in for a person).
const (
	CertByAgent  = "agent"
	CertByPerson = "person"
	// CertByService is a plugin's own certificate for its name in the zone (`<plugin>.<zone>`, Gossip's), asked for through the daemon.
	CertByService = "service"
)

// Where a grant came from.
const (
	CertSourcePerson      = "person"
	CertSourceVagrantfile = "vagrantfile"
)

// The states of a proposal of a Vagrantfile's `certificates`.
const (
	CertProposalPending  = "pending"
	CertProposalDeclined = "declined"
)

// Limits of an environment's internal certificates (phase 4).
const (
	// MaxCertGrantNames is the most names a grant adds to a machine's own.
	MaxCertGrantNames = 16
	// MaxCertNames is the most names in one certificate.
	MaxCertNames = 16
	// MinCertLifetimeDays and MaxCertLifetimeDays bound the environment's policy; DefaultCertLifetimeDays is what it is until a person sets it.
	MinCertLifetimeDays     = 1
	MaxCertLifetimeDays     = 90
	DefaultCertLifetimeDays = 7
	// MaxCertCSR bounds a certificate request (PEM).
	MaxCertCSR = 8 << 10
	// MaxInternalCerts is the most live internal certificates an environment holds.
	MaxInternalCerts = 512
)

// The decisions on a request to trust an upstream.
const (
	CertDecisionTrust   = "trust"
	CertDecisionDismiss = "dismiss"
)

// The code of the certificate manager (a plugin that is off or down answers with plugin_off and plugin_down, as any plugin does).
const (
	// CodeNoSuchRequest: no request to trust an upstream has that id (404).
	CodeNoSuchRequest = "no_such_request"
	// CodeNoSuchCertificate: no internal certificate has that serial (404).
	CodeNoSuchCertificate = "no_such_certificate"
	// CodeCertNameTaken: another machine of the environment holds the name (409).
	CodeCertNameTaken = "cert_name_taken"
	// CodeNoSuchProposal: the machine's Vagrantfile asks for no certificates, or the question was answered (404).
	CodeNoSuchProposal = "no_such_proposal"
)

// Limits of what a person can add to an environment's trust.
const (
	MaxCertAnchors     = 32
	MaxCertPins        = 64
	MaxCertAnchorHosts = 16
	MaxCertPEM         = 8 << 10
	MaxCertNote        = 200
)

// CertIssuer is an issuer: a certificate under a root, either the inspection issuer (signs the leaves of HTTPS inspection) or the internal one
// (signs the certificates of the machines' own names).
type CertIssuer struct {
	Purpose     string    `json:"purpose"`
	Fingerprint string    `json:"fingerprint"`
	Subject     string    `json:"subject"`
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
	// Constraints are the issuer's own name constraints.
	Constraints *CertConstraints `json:"constraints,omitempty"`
}

// CertConstraints are the X.509 name constraints that a CA certificate carries.
type CertConstraints struct {
	PermittedDNS []string `json:"permitted_dns"`
	PermittedIP  []string `json:"permitted_ip"`
	ExcludedDNS  []string `json:"excluded_dns"`
	ExcludedIP   []string `json:"excluded_ip"`
}

// The two authorities of an environment (`kind` of the routes under .../certs/ca/).
const (
	CertCAEnvironment = "environment"
	CertCAInspection  = "inspection"
)

// CertRoot is one of the environment's two root authorities, without any key, with the issuer under it.
type CertRoot struct {
	// Purpose is `environment` (the machines' own names, name constrained to the zone) or `inspection` (HTTPS inspection, for the names outside it).
	Purpose     string          `json:"purpose" api:"enum=environment|inspection"`
	Fingerprint string          `json:"fingerprint"`
	Subject     string          `json:"subject"`
	NotBefore   time.Time       `json:"not_before"`
	NotAfter    time.Time       `json:"not_after"`
	Certificate string          `json:"certificate"`
	Constraints CertConstraints `json:"constraints"`
	// Issuer is the one issuer under this root: the internal issuer under the environment CA, the inspection issuer under the inspection CA.
	Issuer *CertIssuer `json:"issuer,omitempty"`
}

// CertAuthority is an environment's authorities, without any key: the environment CA and the inspection CA, each with its issuer.
type CertAuthority struct {
	Present bool `json:"present"`
	// Zone is the environment's zone of names (`<environment>.wei.internal`): the environment CA signs only names in it, the inspection CA none.
	Zone string `json:"zone,omitempty"`
	// PeerRange is the environment's peers range: the environment CA signs only addresses in it, the inspection CA none.
	PeerRange string `json:"peer_range,omitempty"`
	// Environment is the CA of the machines' own names, which the machines trust system-wide while the plugin is on.
	Environment *CertRoot `json:"environment,omitempty"`
	// Inspection is the CA of HTTPS inspection, which the machines trust only while a rule inspects.
	Inspection *CertRoot `json:"inspection,omitempty"`
}

// CertIssued is a line of the issuance log. It never holds a key, a certificate or a request: what was issued, for whom, when, until when.
type CertIssued struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind" api:"enum=inspection|ca|trust|internal|grant"`
	// Name is the name a leaf was made for (kind inspection), or what the entry is about; Names are all the names of an internal certificate.
	Name    string   `json:"name,omitempty"`
	Names   []string `json:"names,omitempty"`
	Machine string   `json:"machine,omitempty"`
	Serial  string   `json:"serial,omitempty"`
	// NotAfter is when the leaf ends.
	NotAfter *time.Time `json:"not_after,omitempty"`
	// By is who caused it: `egress` for a leaf, `agent` for a machine's own request, `person` for a rotation, a change of trust, a grant or an
	// issue for a machine, `plugin` for a renewal.
	By     string `json:"by,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// CertIssuedList is GET .../certs/issued.
type CertIssuedList struct {
	Entries []CertIssued `json:"entries"`
}

// CertAnchor is a certificate authority that a person made trusted for the upstream servers of some names of the environment: inspected
// connections to those names are verified against it as well as against the host's own roots.
type CertAnchor struct {
	ID          string    `json:"id"`
	Subject     string    `json:"subject"`
	Fingerprint string    `json:"fingerprint"`
	NotAfter    time.Time `json:"not_after"`
	// Hosts are the names it is trusted for: a name, or `*.name` (one label), never more.
	Hosts []string `json:"hosts"`
	// Certificate is the authority's certificate, PEM (public).
	Certificate string    `json:"certificate"`
	Note        string    `json:"note,omitempty"`
	AddedAt     time.Time `json:"added_at"`
	By          string    `json:"by"`
}

// CertPin is a public key that an upstream server's certificate chain must contain, for a name: the normal verification applies as well.
type CertPin struct {
	ID string `json:"id"`
	// Host is a name or `*.name`.
	Host string `json:"host"`
	// SPKISHA256 is the SHA-256 of the key's SubjectPublicKeyInfo (hex), of the server's certificate or of an authority above it.
	SPKISHA256 string    `json:"spki_sha256"`
	Note       string    `json:"note,omitempty"`
	AddedAt    time.Time `json:"added_at"`
	By         string    `json:"by"`
}

// CertTrust is what an environment trusts upstream beyond the host's roots.
type CertTrust struct {
	Anchors []CertAnchor `json:"anchors"`
	Pins    []CertPin    `json:"pins"`
}

// CertAnchorRequest is POST .../certs/trust/anchors.
type CertAnchorRequest struct {
	// Certificate is one PEM CA certificate.
	Certificate string   `json:"certificate" api:"required,maxlen=8192"`
	Hosts       []string `json:"hosts" api:"required"`
	Note        string   `json:"note,omitempty" api:"maxlen=200"`
}

// CertPinRequest is POST .../certs/trust/pins.
type CertPinRequest struct {
	Host       string `json:"host" api:"required,maxlen=253"`
	SPKISHA256 string `json:"spki_sha256" api:"required,maxlen=64"`
	Note       string `json:"note,omitempty" api:"maxlen=200"`
}

// CertUpstreamRequest is a card: an inspected connection's server presented a certificate that the host could not verify, and a person may
// trust the authority above it for that name. It says what the server showed, never what a machine says.
type CertUpstreamRequest struct {
	ID string `json:"id"`
	// Environment is the environment whose machines asked: the one to answer in.
	Environment string   `json:"environment"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Machines    []string `json:"machines"`
	// Error is why the verification failed, in the host's words.
	Error string `json:"error"`
	// Subject, Fingerprint and NotAfter are those of the topmost certificate the server sent (the one a person would trust);
	// Certificate is its PEM. Selfsigned says that it is its own issuer.
	Subject     string    `json:"subject"`
	Issuer      string    `json:"issuer"`
	Selfsigned  bool      `json:"self_signed"`
	Fingerprint string    `json:"fingerprint"`
	NotAfter    time.Time `json:"not_after"`
	// IsCA says that the certificate is a certificate authority: a leaf can be trusted too, but only for this one server.
	IsCA        bool      `json:"is_ca"`
	Certificate string    `json:"certificate"`
	Attempts    int       `json:"attempts"`
	FirstAt     time.Time `json:"first_at"`
	LastAt      time.Time `json:"last_at"`
}

// CertUpstreamDecision is POST .../certs/requests/{id}.
type CertUpstreamDecision struct {
	Decision string `json:"decision" api:"required,enum=trust|dismiss"`
	// Hosts overrides the names the authority is trusted for; absent: the one name of the request.
	Hosts []string `json:"hosts,omitempty"`
}

// CertsPlugin is the plugin's state as the certificate manager's page needs it.
type CertsPlugin struct {
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
}

// Limits of the client certificates an environment holds (phase 3).
const (
	MaxClientCerts    = 32
	MaxClientChain    = 8
	MaxClientCertPEM  = 24 << 10
	MaxClientKeyPEM   = 8 << 10
	ClientCertWarning = 14 * 24 * time.Hour
)

// ClientCertRule names a rule that uses a client certificate.
type ClientCertRule struct {
	ID      string `json:"id"`
	Host    string `json:"host"`
	Machine Name   `json:"machine,omitempty"`
}

// ClientCert is a client certificate that a person imported into an environment, as listed. The key is never in it.
type ClientCert struct {
	Name        Name      `json:"name"`
	Environment Name      `json:"environment"`
	Subject     string    `json:"subject"`
	Issuer      string    `json:"issuer"`
	Serial      string    `json:"serial"`
	Fingerprint string    `json:"fingerprint"`
	KeyType     string    `json:"key_type"`
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
	// Chain is how many certificates are held (the leaf and its intermediates).
	Chain       int              `json:"chain"`
	Expired     bool             `json:"expired"`
	ExpiresSoon bool             `json:"expires_soon"`
	Rules       []ClientCertRule `json:"rules"`
	LastUsed    *time.Time       `json:"last_used,omitempty"`
	AddedAt     time.Time        `json:"added_at"`
	By          string           `json:"by"`
	// Certificate is the chain in PEM (public); only in the answer to a GET of one certificate.
	Certificate string `json:"certificate,omitempty"`
}

// ClientCertRequest is POST .../certs/client. PrivateKey is write-only: nothing returns it.
type ClientCertRequest struct {
	Name        Name   `json:"name" api:"required"`
	Certificate string `json:"certificate" api:"required,maxlen=24576"`
	PrivateKey  string `json:"private_key" api:"required,maxlen=8192"`
}

// CertsOverview is GET /environments/{env}/certs.
type CertsOverview struct {
	Environment Name        `json:"environment"`
	Plugin      CertsPlugin `json:"plugin"`
	// Inspecting says that some rule of the environment inspects HTTPS, so the machines trust the authority's root.
	Inspecting bool                  `json:"inspecting"`
	Authority  CertAuthority         `json:"authority"`
	Trust      CertTrust             `json:"trust"`
	Requests   []CertUpstreamRequest `json:"requests"`
	// ClientCerts are the client certificates the host presents upstream (never a key).
	ClientCerts []ClientCert `json:"client_certs"`
	// Grants are the machines that may hold certificates for their own names, and Proposals what Vagrantfiles ask for and nobody has answered (phase 4);
	// Policy is the lifetime of the certificates the plugin issues. All three are empty while the plugin does not answer.
	Grants    []CertGrant         `json:"grants"`
	Proposals []CertGrantProposal `json:"proposals"`
	Policy    *CertPolicy         `json:"policy,omitempty"`
	// Internal says how many internal certificates are live, and how many of them are revoked.
	Internal CertInternalCount `json:"internal"`
}

// CertInternalCount counts the live internal certificates.
type CertInternalCount struct {
	Live    int `json:"live"`
	Revoked int `json:"revoked"`
}

// CertGrant says that a machine may hold certificates: for its own name and the names under it (`Own`, when its name is a DNS label), and for
// the names the grant adds. The plugin decides the names of a certificate from this, never from what the machine says.
type CertGrant struct {
	Machine Name `json:"machine"`
	// Own is `<machine>.<zone>`: the machine owns it and every name under it. Empty when the machine's name is not a lower-case DNS label (it
	// has only the names its grant adds).
	Own string `json:"own,omitempty"`
	// Names are what the grant adds: names inside the zone (an alias that resolves to the machine) or addresses of the environment's peers range.
	Names  []string  `json:"names"`
	Source string    `json:"source" api:"enum=person|vagrantfile"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// CertGrantRequest is PUT .../certs/grants/{machine}: what the grant adds. A name without a dot is a label under the zone (`api` is
// `api.<zone>`); any other name must end in the zone, or be an address of the peers range.
type CertGrantRequest struct {
	Names []string `json:"names" api:"required"`
}

// CertGrantProposal is what a machine's Vagrantfile asks for in `certificates`, which nobody has answered: a person adopts it (it becomes a grant of
// the same names) or declines it.
type CertGrantProposal struct {
	Machine Name     `json:"machine"`
	Names   []string `json:"names"`
	State   string   `json:"state" api:"enum=pending|declined"`
	// Problem says why it cannot be adopted as asked (a name outside the zone, another machine's name), and adopting is refused with the same words.
	Problem string `json:"problem,omitempty"`
}

// CertPolicy is what the plugin does with the lifetime of an internal certificate.
type CertPolicy struct {
	// LifetimeDays is how long a certificate lasts when it is issued (1 to 90).
	LifetimeDays int `json:"lifetime_days"`
}

// CertPolicyRequest is PUT .../certs/policy.
type CertPolicyRequest struct {
	LifetimeDays int `json:"lifetime_days" api:"required,min=1,max=90"`
}

// CertInternal is an internal certificate that is live, or ended within the last day, as the plugin records it. It holds no certificate and no key.
type CertInternal struct {
	Serial  string   `json:"serial"`
	Machine Name     `json:"machine"`
	Names   []string `json:"names"`
	// ClientAuth: the certificate may also be used as a client certificate.
	ClientAuth bool      `json:"client_auth"`
	NotBefore  time.Time `json:"not_before"`
	NotAfter   time.Time `json:"not_after"`
	// By is `agent` or `person`; Person says how the person came when it was one.
	By      string `json:"by"`
	Revoked bool   `json:"revoked"`
	// Rotated: it was revoked because the environment CA that signed it was made again. A machine's agent makes the certificate again (a revocation by
	// a person, or the loss of the grant, does not).
	Rotated bool `json:"rotated,omitempty"`
	// RevokedAt, RevokedBy and Reason say how it was revoked.
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	RevokedBy string     `json:"revoked_by,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

// CertInternalList is GET .../certs/internal.
type CertInternalList struct {
	Certificates []CertInternal `json:"certificates"`
}

// CertIssueRequest is POST .../certs/issue: a person has a certificate made for a machine. With a `csr` the machine's key stays where it is and
// the answer holds the certificate alone; without one the plugin makes a key pair, and the answer holds the private key once (nothing keeps it).
type CertIssueRequest struct {
	Machine Name `json:"machine" api:"required"`
	// Names default to the machine's own name. Each must be the machine's own name (or under it), or a name its grant adds.
	Names []string `json:"names,omitempty"`
	// CSR is a PEM certificate request whose key the person holds. Its names are checked against Names (or, absent, taken from it).
	CSR string `json:"csr,omitempty" api:"maxlen=8192"`
	// ClientAuth asks for the client authentication use as well (a request's own extension asks the same).
	ClientAuth bool `json:"client_auth,omitempty"`
	// LifetimeDays asks for fewer days than the policy gives; more is refused.
	LifetimeDays int `json:"lifetime_days,omitempty" api:"min=1,max=90"`
}

// CertIssueResult is what an issue answers.
type CertIssueResult struct {
	Serial    string    `json:"serial"`
	Names     []string  `json:"names"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	// Certificate is the certificate, PEM; Chain the issuer's certificate; Root the root that machines trust.
	Certificate string `json:"certificate"`
	Chain       string `json:"chain"`
	Root        string `json:"root,omitempty"`
	// PrivateKey is the key the plugin made, PEM (PKCS#8), only when the request had no `csr`. It is shown here once and kept nowhere.
	PrivateKey string `json:"private_key,omitempty"`
}

// CertMine is what the plugin tells a machine's agent of the machine itself (GET /v1/internal/mine, which only a machine calls and which answers
// for the machine the daemon says is calling): whether it has a grant, what names it owns and what its grant adds, how long a certificate lasts
// and the certificates it holds with whether each is revoked. The agent uses it to stop using what was revoked and to know what to ask for.
type CertMine struct {
	Machine      Name           `json:"machine"`
	Granted      bool           `json:"granted"`
	Zone         string         `json:"zone"`
	Own          string         `json:"own,omitempty"`
	Names        []string       `json:"names"`
	LifetimeDays int            `json:"lifetime_days"`
	Certificates []CertInternal `json:"certificates"`
}

// CertGrants is GET .../certs/grants: the machines that may hold certificates, and what Vagrantfiles ask for and nobody has answered.
type CertGrants struct {
	Grants    []CertGrant         `json:"grants"`
	Proposals []CertGrantProposal `json:"proposals"`
}

// CertificatesSpec is what a machine's Vagrantfile says of certificates (`certificates` of the provider block): that it wants to hold certificates for the
// names it owns, and the names it wants besides (a label under the zone, a name that ends in the zone, an address of the peers range). It is a
// proposal for a person to adopt, never a grant.
type CertificatesSpec struct {
	Names []string `json:"names,omitempty"`
}

// validateCertificates checks the syntax of what a machine's Vagrantfile asks for; whether a name is inside the environment's zone is the daemon's
// to say (it knows the environment), when it makes the proposal.
func (m *MachineSpec) validateCertificates(c *collector, mp string) {
	cs := m.Certificates
	if cs == nil {
		return
	}
	if len(cs.Names) > MaxCertGrantNames {
		c.add(mp+"/certificates/names", "at most %d names", MaxCertGrantNames)
		return
	}
	for i, n := range cs.Names {
		p := fmt.Sprintf("%s/certificates/names/%d", mp, i)
		switch {
		case n == "" || len(n) > 253:
			c.add(p, "is a name of 1 to 253 characters")
		case strings.ContainsAny(n, "*/@ \t\r\n\x00"):
			c.add(p, "%q is not a name: no wildcard, path, space or @", n)
		}
	}
}

// Package certauth is an environment's certificate authorities, as the `certs` plugin keeps them (.agents/docs/design/cert-manager-plugin.md,
// "As built: phase 2" and "Phase 7"): two roots, each with one issuer under it. The environment CA is a root that can sign only the names of the
// environment's zone and the addresses of its peers range (name constraints on the root itself, and the plugin signs nothing else), and signs the
// internal issuer; machines trust it system-wide while the plugin is on. The inspection CA is a separate root that signs the inspection issuer, for the
// names outside the zone; machines trust it only while a rule inspects. The keys are made and kept here, in the plugin's volume, and never leave it:
// what goes out is certificates. The package has no network and no daemon in it, so the plugin, the tests of the egress proxy and the fakes use the
// same code.
package certauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/machine"
)

// Lifetimes, all proposed (cert-manager-plugin.md, "As built: phase 2"): a root that outlives any environment's use of it, an issuer that
// is replaced every few months without the machines noticing (they trust the root), and leaves of a day, like the ones the proxy always made.
const (
	RootValidity      = 5 * 365 * 24 * time.Hour
	RootRenewBefore   = 30 * 24 * time.Hour
	IssuerValidity    = 90 * 24 * time.Hour
	IssuerRenewBefore = 30 * 24 * time.Hour
	// A machine's clock may be behind: a leaf is valid from a little before it is made.
	LeafBefore   = 6 * time.Hour
	LeafValidity = 24 * time.Hour
	// MaxNameLen bounds a name a leaf is made for.
	MaxNameLen = 253
	fileName   = "ca.json"
	// fileVer 2 is the file with two roots; a file of version 1 (one root for both jobs, from before the split) is made again on the next ask.
	fileVer = 2
)

// Tag is the short label of an environment that is in the root's name and that the machine's agent keeps the certificate under. It is the one
// the egress proxy's own CA had (a hash of the environment's name), so that a machine that has that CA gets this root in its place.
func Tag(env string) string {
	h := sha256.Sum256([]byte("wei-egress-ca\x00" + env))
	return hex.EncodeToString(h[:4])
}

// RootName is the common name of the environment CA: it ends in the environment's tag, which is what the agent checks.
func RootName(env string) string { return "wei environment CA " + Tag(env) }

// InspectionRootName is the common name of the inspection CA (it also ends in the tag).
func InspectionRootName(env string) string { return "wei inspection CA " + Tag(env) }

// IssuerName is the common name of the inspection issuer.
func IssuerName(env string) string { return "wei inspection issuer " + Tag(env) }

// The two authorities of an environment, as a person names them (the API's `kind`).
const (
	CAEnvironment = "environment"
	CAInspection  = "inspection"
)

// ZoneOf is the zone of names of an environment: no leaf of inspection is ever made for a name in it.
func ZoneOf(env string) string { return machine.Zone(env) }

// InZone says whether a name is the zone or under it.
func InZone(name, zone string) bool {
	return name == zone || strings.HasSuffix(name, "."+zone)
}

// Refusal is a request the authority will not serve, naming the field. Code, when set, is the contract's code of the refusal (409).
type Refusal struct{ Field, Why, Code string }

func (r *Refusal) Error() string { return r.Field + ": " + r.Why }

func refuse(field, format string, args ...any) error {
	return &Refusal{Field: field, Why: fmt.Sprintf(format, args...)}
}

type pair struct {
	cert *x509.Certificate
	pem  []byte
	key  *ecdsa.PrivateKey
}

func (p *pair) fingerprint() string {
	h := sha256.Sum256(p.cert.Raw)
	return hex.EncodeToString(h[:])
}

type fileData struct {
	Version     int       `json:"version"`
	Environment string    `json:"environment"`
	CreatedAt   time.Time `json:"created_at"`
	// The environment CA and the internal issuer under it.
	EnvCert      string `json:"env_cert,omitempty"`
	EnvKey       string `json:"env_key,omitempty"`
	InternalCert string `json:"internal_cert,omitempty"`
	InternalKey  string `json:"internal_key,omitempty"`
	// The inspection CA and the inspection issuer under it.
	InspectionCert string `json:"inspection_cert,omitempty"`
	InspectionKey  string `json:"inspection_key,omitempty"`
	IssuerCert     string `json:"issuer_cert,omitempty"`
	IssuerKey      string `json:"issuer_key,omitempty"`
}

// Authority is one environment's authority, kept in a folder (the plugin's volume).
type Authority struct {
	dir string
	now func() time.Time
	log *Log

	mu      sync.Mutex
	env     string
	created time.Time
	// envRoot is the environment CA; internal is the issuer of the machines' own certificates under it (internal.go).
	envRoot  *pair
	internal *pair
	// inspRoot is the inspection CA; issuer is the inspection issuer under it.
	inspRoot *pair
	issuer   *pair
	// legacy: the folder held a file of version 1 (one root for both jobs): everything is made again on the next ask.
	legacy bool

	grants *Grants
	certs  *Certs
	policy *Policy
}

// Open reads the authority in dir (it need not have one yet). A file that can't be read is an error that names it, never a new authority
// made over it: what it signed would stop being trusted without anybody asking. The one exception is a file of version 1, from before the two
// authorities were split: nothing was released with it, and it is made again (both CAs, every certificate on record revoked) on the next ask.
func Open(dir string, now func() time.Time) (*Authority, error) {
	if now == nil {
		now = time.Now
	}
	a := &Authority{dir: dir, now: now}
	lg, err := OpenLog(dir, now)
	if err != nil {
		return nil, err
	}
	a.log = lg
	if a.grants, err = OpenGrants(dir, lg, now); err != nil {
		return nil, err
	}
	if a.certs, err = OpenCerts(dir, now); err != nil {
		return nil, err
	}
	if a.policy, err = OpenPolicy(dir, lg, now); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileData
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): it is left as it is, and nothing is issued", filepath.Join(dir, fileName), err)
	}
	if f.Version > fileVer {
		return nil, fmt.Errorf("%s is from a newer version of the plugin (version %d)", filepath.Join(dir, fileName), f.Version)
	}
	if f.Version < fileVer {
		a.env, a.created, a.legacy = f.Environment, f.CreatedAt, true
		return a, nil
	}
	envRoot, err := loadPair(f.EnvCert, f.EnvKey)
	if err != nil {
		return nil, fmt.Errorf("the environment CA in %s: %w", fileName, err)
	}
	internal, err := loadPair(f.InternalCert, f.InternalKey)
	if err != nil {
		return nil, fmt.Errorf("the internal issuer in %s: %w", fileName, err)
	}
	if err := internal.cert.CheckSignatureFrom(envRoot.cert); err != nil {
		return nil, fmt.Errorf("the internal issuer in %s is not signed by the environment CA", fileName)
	}
	inspRoot, err := loadPair(f.InspectionCert, f.InspectionKey)
	if err != nil {
		return nil, fmt.Errorf("the inspection CA in %s: %w", fileName, err)
	}
	issuer, err := loadPair(f.IssuerCert, f.IssuerKey)
	if err != nil {
		return nil, fmt.Errorf("the inspection issuer in %s: %w", fileName, err)
	}
	if err := issuer.cert.CheckSignatureFrom(inspRoot.cert); err != nil {
		return nil, fmt.Errorf("the inspection issuer in %s is not signed by the inspection CA", fileName)
	}
	a.env, a.created, a.envRoot, a.internal, a.inspRoot, a.issuer = f.Environment, f.CreatedAt, envRoot, internal, inspRoot, issuer
	return a, nil
}

func loadPair(certPEM, keyPEM string) (*pair, error) {
	cb, _ := pem.Decode([]byte(certPEM))
	kb, _ := pem.Decode([]byte(keyPEM))
	if cb == nil || kb == nil || cb.Type != "CERTIFICATE" {
		return nil, errors.New("the certificate or the key can't be read")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA || !cert.BasicConstraintsValid {
		return nil, errors.New("it is not a CA")
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("the key is not an ECDSA key")
	}
	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("the key does not go with the certificate")
	}
	return &pair{cert: cert, pem: pem.EncodeToMemory(cb), key: key}, nil
}

// Log is the issuance log of the authority.
func (a *Authority) Log() *Log { return a.log }

func randSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
}

// signCA makes a CA certificate: tmpl signed by parent (itself when parent is nil), for a new P-256 key. A certificate of an issuer ends no later
// than the root that signs it.
func (a *Authority) signCA(tmpl *x509.Certificate, parent *pair) (*pair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	if tmpl.SerialNumber, err = randSerial(); err != nil {
		return nil, err
	}
	var der []byte
	if parent == nil {
		der, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	} else {
		if tmpl.NotAfter.After(parent.cert.NotAfter) {
			tmpl.NotAfter = parent.cert.NotAfter
		}
		der, err = x509.CreateCertificate(rand.Reader, tmpl, parent.cert, &key.PublicKey, parent.key)
	}
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &pair{cert: cert, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), key: key}, nil
}

// newEnvRoot makes the environment CA: a root that can sign no name but the zone's and no address but the peers range's. The constraints are on the
// root itself and are critical, so a client that does not understand them refuses the chain and one that does enforces them; the plugin's own
// issuance enforces them as well (the real guarantee, for clients that ignore a trust anchor's constraints).
func (a *Authority) newEnvRoot(env string) (*pair, error) {
	t := a.now()
	return a.signCA(&x509.Certificate{
		Subject:   pkix.Name{CommonName: RootName(env), Organization: []string{"wei"}},
		NotBefore: t.Add(-LeafBefore * 4), NotAfter: t.Add(RootValidity),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 1,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomains:         []string{ZoneOf(env)},
		PermittedIPRanges:           []*net.IPNet{peerNet(env)},
		PermittedDNSDomainsCritical: true,
	}, nil)
}

// newInspectionRoot makes the inspection CA: a root that signs the inspection issuer and never a name of the zone or an address of the peers range
// (those belong to the environment CA), as constraints on the root itself.
func (a *Authority) newInspectionRoot(env string) (*pair, error) {
	t := a.now()
	return a.signCA(&x509.Certificate{
		Subject:   pkix.Name{CommonName: InspectionRootName(env), Organization: []string{"wei"}},
		NotBefore: t.Add(-LeafBefore * 4), NotAfter: t.Add(RootValidity),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 1,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExcludedDNSDomains:          []string{ZoneOf(env)},
		ExcludedIPRanges:            []*net.IPNet{peerNet(env)},
		PermittedDNSDomainsCritical: true,
	}, nil)
}

// newIssuer makes the inspection issuer under the inspection CA: a CA that signs no more than leaves (path length 0) and never a name of the zone or
// an address of the peers range (the constraint is critical, so a client that does not understand it refuses the chain, and one that does enforces
// it).
func (a *Authority) newIssuer(env string, root *pair) (*pair, error) {
	t := a.now()
	return a.signCA(&x509.Certificate{
		Subject:   pkix.Name{CommonName: IssuerName(env), Organization: []string{"wei"}},
		NotBefore: t.Add(-LeafBefore * 4), NotAfter: t.Add(IssuerValidity),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExcludedDNSDomains:          []string{ZoneOf(env)},
		ExcludedIPRanges:            []*net.IPNet{peerNet(env)},
		PermittedDNSDomainsCritical: true,
	}, root)
}

func keyPEM(k *ecdsa.PrivateKey) (string, error) {
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})), nil
}

// saveLocked writes the authority atomically, 0600.
func (a *Authority) saveLocked() error {
	fd := fileData{Version: fileVer, Environment: a.env, CreatedAt: a.created}
	var err error
	for _, e := range []struct {
		p        *pair
		cert, kp *string
	}{
		{a.envRoot, &fd.EnvCert, &fd.EnvKey}, {a.internal, &fd.InternalCert, &fd.InternalKey},
		{a.inspRoot, &fd.InspectionCert, &fd.InspectionKey}, {a.issuer, &fd.IssuerCert, &fd.IssuerKey},
	} {
		if e.p == nil {
			return errors.New("the authority is not whole")
		}
		if *e.kp, err = keyPEM(e.p.key); err != nil {
			return err
		}
		*e.cert = string(e.p.pem)
	}
	b, err := json.MarshalIndent(fd, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(a.dir, fileName+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(a.dir, fileName))
}

// CheckEnv refuses an environment other than the one the authority was made for: a volume that was attached to another environment's plugin
// must not sign for it.
func (a *Authority) checkEnvLocked(env string) error {
	if env == "" {
		return errors.New("the daemon did not say which environment this is")
	}
	if a.env != "" && a.env != env {
		return fmt.Errorf("this authority was made for another environment (%s)", a.env)
	}
	return nil
}

// Changed says which CA an Ensure or a rotation made again: the machines that trust it must be given the new one.
type Changed struct{ Environment, Inspection bool }

// Any says that some CA changed.
func (c Changed) Any() bool { return c.Environment || c.Inspection }

// Ensure makes the authority when there is none, and replaces what is near its end: an issuer when it has under 30 days left, and a root (with its
// issuer) when the root has. It says which root changed, which is what the machines must be told.
func (a *Authority) Ensure(env string) (Changed, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ensureLocked(env)
}

func (a *Authority) ensureLocked(env string) (Changed, error) {
	if err := a.checkEnvLocked(env); err != nil {
		return Changed{}, err
	}
	now := a.now()
	switch {
	case a.envRoot == nil && a.legacy:
		return Changed{true, true}, a.makeLocked(env, "plugin", "the authority was from before the environment CA and the inspection CA were two: both were made again")
	case a.envRoot == nil:
		return Changed{true, true}, a.makeLocked(env, "plugin", "the environment's authorities were made")
	}
	var ch Changed
	if a.envRoot.cert.NotAfter.Sub(now) <= RootRenewBefore {
		if err := a.remakeEnvLocked(env, "plugin", "the environment CA had under 30 days left: a new one and a new internal issuer were made"); err != nil {
			return ch, err
		}
		ch.Environment = true
	}
	if a.inspRoot.cert.NotAfter.Sub(now) <= RootRenewBefore {
		if err := a.remakeInspectionLocked(env, "plugin", "the inspection CA had under 30 days left: a new one and a new inspection issuer were made"); err != nil {
			return ch, err
		}
		ch.Inspection = true
	}
	return ch, a.ensureIssuersLocked(env, now)
}

// ensureIssuersLocked renews what is near its end: the inspection issuer and the internal issuer (under 30 days), each signed by its own root.
func (a *Authority) ensureIssuersLocked(env string, now time.Time) error {
	if a.issuer.cert.NotAfter.Sub(now) <= IssuerRenewBefore {
		iss, err := a.newIssuer(env, a.inspRoot)
		if err != nil {
			return err
		}
		old := a.issuer
		a.issuer = iss
		if err := a.saveLocked(); err != nil {
			a.issuer = old
			return fmt.Errorf("keep the issuer: %w", err)
		}
		_ = a.log.Add(Entry{Kind: KindCA, By: "plugin", Name: IssuerName(env), Detail: "the inspection issuer had under 30 days left: a new one was made, signed by the same inspection CA"})
	}
	if a.internal.cert.NotAfter.Sub(now) <= IssuerRenewBefore {
		iss, err := a.newInternalIssuer(env, a.envRoot)
		if err != nil {
			return err
		}
		old := a.internal
		a.internal = iss
		if err := a.saveLocked(); err != nil {
			a.internal = old
			return fmt.Errorf("keep the internal issuer: %w", err)
		}
		_ = a.log.Add(Entry{Kind: KindCA, By: "plugin", Name: InternalIssuerName(env), Detail: "the internal issuer had under 30 days left: a new one was made, signed by the same environment CA"})
	}
	return nil
}

// makeLocked makes both CAs and their issuers (there was none, or the file was an old one).
func (a *Authority) makeLocked(env, by, detail string) error {
	envRoot, err := a.newEnvRoot(env)
	if err != nil {
		return err
	}
	internal, err := a.newInternalIssuer(env, envRoot)
	if err != nil {
		return err
	}
	inspRoot, err := a.newInspectionRoot(env)
	if err != nil {
		return err
	}
	issuer, err := a.newIssuer(env, inspRoot)
	if err != nil {
		return err
	}
	oldEnv, oldCreated, oldEnvRoot, oldInternal, oldInspRoot, oldIssuer := a.env, a.created, a.envRoot, a.internal, a.inspRoot, a.issuer
	a.env, a.created, a.envRoot, a.internal, a.inspRoot, a.issuer = env, a.now(), envRoot, internal, inspRoot, issuer
	if err := a.saveLocked(); err != nil {
		a.env, a.created, a.envRoot, a.internal, a.inspRoot, a.issuer = oldEnv, oldCreated, oldEnvRoot, oldInternal, oldInspRoot, oldIssuer
		return fmt.Errorf("keep the authority: %w", err)
	}
	if oldEnvRoot != nil || a.legacy {
		// What the old environment CA signed is not trusted by a machine that has only the new one: the records say so, and a machine's agent makes it again.
		a.certs.RevokeAll("the environment CA was made again", "plugin", true)
	}
	a.legacy = false
	_ = a.log.Add(Entry{Kind: KindCA, By: by, Name: RootName(env), Detail: detail, Serial: serialHex(envRoot.cert)})
	_ = a.log.Add(Entry{Kind: KindCA, By: by, Name: InspectionRootName(env), Detail: detail, Serial: serialHex(inspRoot.cert)})
	return nil
}

// remakeEnvLocked makes the environment CA and the internal issuer again. What the old one signed is revoked, with the mark that tells an agent to make it again.
func (a *Authority) remakeEnvLocked(env, by, detail string) error {
	root, err := a.newEnvRoot(env)
	if err != nil {
		return err
	}
	internal, err := a.newInternalIssuer(env, root)
	if err != nil {
		return err
	}
	oldRoot, oldInternal := a.envRoot, a.internal
	a.envRoot, a.internal = root, internal
	if err := a.saveLocked(); err != nil {
		a.envRoot, a.internal = oldRoot, oldInternal
		return fmt.Errorf("keep the authority: %w", err)
	}
	a.certs.RevokeAll("the environment CA was made again", by, true)
	_ = a.log.Add(Entry{Kind: KindCA, By: by, Name: RootName(env), Detail: detail, Serial: serialHex(root.cert)})
	return nil
}

// remakeInspectionLocked makes the inspection CA and its issuer again. Nothing of the machines' own names depends on it.
func (a *Authority) remakeInspectionLocked(env, by, detail string) error {
	root, err := a.newInspectionRoot(env)
	if err != nil {
		return err
	}
	issuer, err := a.newIssuer(env, root)
	if err != nil {
		return err
	}
	oldRoot, oldIssuer := a.inspRoot, a.issuer
	a.inspRoot, a.issuer = root, issuer
	if err := a.saveLocked(); err != nil {
		a.inspRoot, a.issuer = oldRoot, oldIssuer
		return fmt.Errorf("keep the authority: %w", err)
	}
	_ = a.log.Add(Entry{Kind: KindCA, By: by, Name: InspectionRootName(env), Detail: detail, Serial: serialHex(root.cert)})
	return nil
}

// Rotate makes one CA and its issuer again, as a person asked (kind is CAEnvironment or CAInspection): every machine that trusts the old one must be
// given the new one. Rotating the environment CA revokes what it signed (agents make their certificates again); rotating the inspection CA touches
// nothing of the machines' own names. The authority is made first when there is none.
func (a *Authority) Rotate(env, kind, by string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkEnvLocked(env); err != nil {
		return err
	}
	switch kind {
	case CAEnvironment, CAInspection:
	default:
		return refuse("kind", "is environment or inspection")
	}
	if a.envRoot == nil {
		return a.makeLocked(env, "person", "the authority was made when "+orPerson(by)+" asked for a new "+kind+" CA")
	}
	if kind == CAEnvironment {
		return a.remakeEnvLocked(env, "person", "the environment CA and the internal issuer were made again, at the request of "+orPerson(by))
	}
	return a.remakeInspectionLocked(env, "person", "the inspection CA and the inspection issuer were made again, at the request of "+orPerson(by))
}

func orPerson(by string) string {
	if by == "" {
		return "a person"
	}
	return by
}

func serialHex(c *x509.Certificate) string { return c.SerialNumber.Text(16) }

// Constraints are the name constraints of a CA certificate, as text.
type Constraints struct {
	PermittedDNS, PermittedIP, ExcludedDNS, ExcludedIP []string
}

// Info is the authority as people see it: no key.
type Info struct {
	Present     bool
	Environment string
	Zone        string
	Tag         string
	PeerRange   string
	// EnvCA is the environment CA and Internal the issuer under it; InspectionCA is the inspection CA and Issuer the inspection issuer under it.
	EnvCA        CertInfo
	Internal     CertInfo
	InspectionCA CertInfo
	Issuer       CertInfo
}

// CertInfo describes one certificate.
type CertInfo struct {
	Fingerprint string
	Subject     string
	NotBefore   time.Time
	NotAfter    time.Time
	PEM         string
	Constraints Constraints
}

func constraintsOf(c *x509.Certificate) Constraints {
	out := Constraints{PermittedDNS: append([]string{}, c.PermittedDNSDomains...), ExcludedDNS: append([]string{}, c.ExcludedDNSDomains...), PermittedIP: []string{}, ExcludedIP: []string{}}
	for _, n := range c.PermittedIPRanges {
		out.PermittedIP = append(out.PermittedIP, n.String())
	}
	for _, n := range c.ExcludedIPRanges {
		out.ExcludedIP = append(out.ExcludedIP, n.String())
	}
	return out
}

func infoOf(p *pair) CertInfo {
	return CertInfo{Fingerprint: p.fingerprint(), Subject: p.cert.Subject.CommonName, NotBefore: p.cert.NotBefore, NotAfter: p.cert.NotAfter, PEM: string(p.pem), Constraints: constraintsOf(p.cert)}
}

// Info says what the authority is. It makes it first when env is given and there is none (and renews what is near its end).
func (a *Authority) Info(env string, create bool) (Info, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if create {
		if _, err := a.ensureLocked(env); err != nil {
			return Info{}, err
		}
	} else if err := a.checkEnvLocked(env); err != nil {
		return Info{}, err
	}
	if a.envRoot == nil {
		return Info{}, nil
	}
	return Info{Present: true, Environment: a.env, Zone: ZoneOf(a.env), Tag: Tag(a.env), PeerRange: PeerRange(a.env).String(),
		EnvCA: infoOf(a.envRoot), Internal: infoOf(a.internal), InspectionCA: infoOf(a.inspRoot), Issuer: infoOf(a.issuer)}, nil
}

// LeafRequest is what a leaf is asked for.
type LeafRequest struct {
	// Name is a host name or an IP address in text.
	Name string `json:"name"`
	// PublicKey is the leaf's key: a P-256 key in PKIX form, base64. The key pair is the caller's; it never reaches the authority.
	PublicKey string `json:"public_key"`
	// Machine is the machine whose connection caused it (for the log).
	Machine string `json:"machine,omitempty"`
}

// Leaf is a certificate the authority made.
type Leaf struct {
	// Certificates are the leaf and then the issuer, in PEM.
	Certificates    []string  `json:"certificates"`
	Serial          string    `json:"serial"`
	NotBefore       time.Time `json:"not_before"`
	NotAfter        time.Time `json:"not_after"`
	RootFingerprint string    `json:"root_fingerprint"`
}

// CleanName says what name a leaf is for, or why it is refused: lower case, no final dot; an address is written in full.
func CleanName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if name == "" {
		return "", refuse("name", "no name to make a certificate for")
	}
	if len(name) > MaxNameLen {
		return "", refuse("name", "longer than %d characters", MaxNameLen)
	}
	if a, err := netip.ParseAddr(name); err == nil {
		if a.Zone() != "" {
			return "", refuse("name", "an address with a zone")
		}
		return a.Unmap().String(), nil
	}
	if strings.ContainsAny(name, "*/@ \t\r\n\x00") {
		return "", refuse("name", "not a host name: a wildcard, a path or a space can't be in it")
	}
	for _, l := range strings.Split(name, ".") {
		if l == "" || len(l) > 63 {
			return "", refuse("name", "a label of the name is empty or longer than 63 characters")
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", refuse("name", "the name has a character other than letters, digits, hyphens, underscores and dots (a name is asked for in its ASCII form)")
			}
		}
	}
	return name, nil
}

// Leaf makes a leaf for a name and a key: valid for that name only, for serverAuth only, for a day. The names of the environment's zone are
// refused (the issuer is constrained against them too).
func (a *Authority) Leaf(env string, req LeafRequest) (*Leaf, error) {
	name, err := CleanName(req.Name)
	if err != nil {
		return nil, err
	}
	der, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || len(der) == 0 || len(der) > 512 {
		return nil, refuse("public_key", "not a base64 PKIX public key")
	}
	pk, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, refuse("public_key", "not a PKIX public key: %v", err)
	}
	pub, ok := pk.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, refuse("public_key", "only an ECDSA P-256 key is signed")
	}
	// x509.ParsePKIXPublicKey has checked that the point is on the curve.
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.ensureLocked(env); err != nil {
		return nil, err
	}
	if addr, err := netip.ParseAddr(name); err != nil && InZone(name, ZoneOf(env)) {
		return nil, refuse("name", "%s is a name of the environment's own zone (%s): the machines' own certificates are the internal issuer's, and an inspected connection never impersonates them", name, ZoneOf(env))
	} else if err == nil && PeerRange(env).Contains(addr) {
		return nil, refuse("name", "%s is an address of the environment's peers range (%s): the machines' own certificates are the internal issuer's, and an inspected connection never impersonates them", name, PeerRange(env))
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	now := a.now()
	notBefore, notAfter := now.Add(-LeafBefore), now.Add(LeafValidity)
	if notAfter.After(a.issuer.cert.NotAfter) {
		notAfter = a.issuer.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if addr, err := netip.ParseAddr(name); err == nil {
		tmpl.IPAddresses = []net.IP{addr.AsSlice()}
		tmpl.Subject.CommonName = addr.String()
	} else {
		tmpl.DNSNames = []string{name}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, tmpl, a.issuer.cert, pub, a.issuer.key)
	if err != nil {
		return nil, err
	}
	// What was signed is verified against the inspection CA before it is handed out, which applies the constraints of the issuer and of the root: a
	// name of the zone or an address of the peers range would not verify, whatever a caller got past the checks above.
	if err := verifyUnder(leafDER, a.inspRoot, a.issuer, now); err != nil {
		return nil, fmt.Errorf("the certificate that was made does not verify against the inspection CA (it is not handed out): %w", err)
	}
	leafPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))
	machineName := req.Machine
	if len(machineName) > 128 {
		machineName = machineName[:128]
	}
	// A leaf that can't be recorded is not handed out: the log is what says which names the environment's authority stood in for.
	if err := a.log.AddLeaf(Entry{Kind: KindInspection, By: "egress", Name: name, Machine: machineName, Serial: serial.Text(16), NotAfter: notAfter}); err != nil {
		return nil, fmt.Errorf("the issuance log can't be written, so nothing is issued: %w", err)
	}
	return &Leaf{Certificates: []string{leafPEM, string(a.issuer.pem)}, Serial: serial.Text(16), NotBefore: notBefore, NotAfter: notAfter, RootFingerprint: a.inspRoot.fingerprint()}, nil
}

// verifyUnder checks that a certificate (DER) verifies against root through issuer at time t, with the constraints of both applied (Go's verifier
// applies those of a trust anchor too).
func verifyUnder(der []byte, root, issuer *pair, t time.Time) error {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root.cert)
	inter.AddCert(issuer.cert)
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: t, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err
}

// Env is the environment the authority was made for ("" before it has been).
func (a *Authority) Env() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.env
}

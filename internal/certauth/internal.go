package certauth

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// The machines' own certificates (.agents/docs/design/cert-manager-plugin.md, "As built: phase 4"): a second issuer under the same root, name
// constrained to the environment's zone and its peers range, signs the certificates of the names a machine owns (`<machine>.<zone>` and under it)
// and the names its grant adds. The plugin decides the names from the grant and from the machine the daemon says is calling, never from what the
// machine's request says; it re-parses the request and refuses what it does not take, naming the field.

// InternalIssuerName is the common name of the internal issuer.
func InternalIssuerName(env string) string { return "wei internal issuer " + Tag(env) }

// PeerRange is the peers range of an environment (10.99.h.0/24): the addresses of its isolated machines.
func PeerRange(env string) netip.Prefix { return machine.IsolatedSubnet(env) }

func peerNet(env string) *net.IPNet {
	p := PeerRange(env)
	return &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), 32)}
}

// newInternalIssuer makes the internal issuer under the environment CA: a CA that signs no more than leaves (path length 0), only for the zone's names
// and the peers range's addresses (the same constraints as the root's), for server authentication and client authentication.
func (a *Authority) newInternalIssuer(env string, root *pair) (*pair, error) {
	t := a.now()
	return a.signCA(&x509.Certificate{
		Subject:   pkix.Name{CommonName: InternalIssuerName(env), Organization: []string{"wei"}},
		NotBefore: t.Add(-LeafBefore * 4), NotAfter: t.Add(IssuerValidity),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:                 []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		PermittedDNSDomains:         []string{ZoneOf(env)},
		PermittedIPRanges:           []*net.IPNet{peerNet(env)},
		PermittedDNSDomainsCritical: true,
	}, root)
}

// ---- names ----

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// MachineLabel is the label a machine's own name has in the zone: its name when that is already a lower-case DNS label (letters, digits and
// hyphens), and "" otherwise. A name with a capital, an underscore or a dot would fold into the same label as another machine's, so such a machine
// owns no name of its own and gets names through its grant.
func MachineLabel(name string) string {
	if labelRe.MatchString(name) {
		return name
	}
	return ""
}

// OwnName is `<machine>.<zone>`, the name a machine owns (and every name under it); "" when the machine's name is not a label.
func OwnName(env, machine string) string {
	l := MachineLabel(machine)
	if l == "" {
		return ""
	}
	return l + "." + ZoneOf(env)
}

// Owns says whether a name is a machine's own: its own name, or a name under it.
func Owns(env, machine, name string) bool {
	own := OwnName(env, machine)
	return own != "" && InZone(name, own)
}

// CleanGrantName says what a name of a grant is, or why it is refused. A name with no dot is a label under the zone; any other name must be inside
// the zone (not the zone itself), or be an address of the environment's peers range. Wildcards are refused.
func CleanGrantName(env, s string) (string, error) {
	name, err := CleanName(s)
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			return "", refuse("names", "%q: %s", clipText(s), ref.Why)
		}
		return "", err
	}
	if addr, err := netip.ParseAddr(name); err == nil {
		if !addr.Is4() || !PeerRange(env).Contains(addr) {
			return "", refuse("names", "%s is not an address of the environment's peers range (%s)", name, PeerRange(env))
		}
		return name, nil
	}
	zone := ZoneOf(env)
	if !strings.Contains(name, ".") {
		name += "." + zone
	}
	if name == zone || !strings.HasSuffix(name, "."+zone) {
		return "", refuse("names", "%s is not a name inside the environment's zone (%s): write a label (`api` is api.%s), a name that ends in %s, or an address of the peers range", name, zone, zone, zone)
	}
	return name, nil
}

func clipText(s string) string {
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// CleanGrantNames cleans a list of grant names: at most api.MaxCertGrantNames, no duplicate (a duplicate is dropped), and the machine's own name
// is left out (it is owned already). Each refusal names the name's place in the list.
func CleanGrantNames(env, machine string, names []string) ([]string, error) {
	if len(names) > api.MaxCertGrantNames {
		return nil, refuse("names", "at most %d names", api.MaxCertGrantNames)
	}
	out := []string{}
	for i, n := range names {
		c, err := CleanGrantName(env, n)
		if err != nil {
			var ref *Refusal
			if errors.As(err, &ref) {
				return nil, refuse(fmt.Sprintf("names/%d", i), "%s", ref.Why)
			}
			return nil, err
		}
		if own := OwnName(env, machine); own != "" && c == own {
			continue
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out, nil
}

// RequestHash identifies what a Vagrantfile asked for, so that a decline holds only for that request: the cleaned names, sorted.
func RequestHash(names []string) string {
	l := slices.Clone(names)
	slices.Sort(l)
	h := sha256.Sum256([]byte(strings.Join(l, "\n")))
	return hex.EncodeToString(h[:8])
}

// ---- grants ----

// Grants keeps what machines may hold certificates for.
type Grants struct {
	dir string
	log *Log
	now func() time.Time

	mu   sync.Mutex
	data grantsData
}

type grantRec struct {
	Machine string    `json:"machine"`
	Names   []string  `json:"names"`
	Source  string    `json:"source"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

type declineRec struct {
	Machine string `json:"machine"`
	Hash    string `json:"hash"`
}

type grantsData struct {
	Version  int          `json:"version"`
	Grants   []grantRec   `json:"grants"`
	Declined []declineRec `json:"declined,omitempty"`
}

const (
	grantsFile = "grants.json"
	// MaxGrants is the most machines an environment gives a grant.
	MaxGrants = 256
)

// OpenGrants reads the grants in dir (they need not exist).
func OpenGrants(dir string, lg *Log, now func() time.Time) (*Grants, error) {
	if now == nil {
		now = time.Now
	}
	g := &Grants{dir: dir, log: lg, now: now, data: grantsData{Version: 1, Grants: []grantRec{}}}
	b, err := os.ReadFile(filepath.Join(dir, grantsFile))
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &g.data); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): it is left as it is, and no certificate is issued", filepath.Join(dir, grantsFile), err)
	}
	if g.data.Grants == nil {
		g.data.Grants = []grantRec{}
	}
	return g, nil
}

func writeJSONFile(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

func (g *Grants) saveLocked() error { return writeJSONFile(g.dir, grantsFile, g.data) }

func (g *Grants) indexLocked(machine string) int {
	return slices.IndexFunc(g.data.Grants, func(r grantRec) bool { return r.Machine == machine })
}

func grantView(env string, r grantRec) api.CertGrant {
	return api.CertGrant{Machine: api.Name(r.Machine), Own: OwnName(env, r.Machine), Names: slices.Clone(r.Names), Source: r.Source, By: r.By, At: r.At}
}

// List returns every grant, by machine.
func (g *Grants) List(env string) []api.CertGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]api.CertGrant, 0, len(g.data.Grants))
	for _, r := range g.data.Grants {
		out = append(out, grantView(env, r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Machine < out[j].Machine })
	return out
}

// Get returns a machine's grant.
func (g *Grants) Get(machine string) (api.CertGrant, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.indexLocked(machine)
	if i < 0 {
		return api.CertGrant{}, false
	}
	return grantView("", g.data.Grants[i]), true
}

// Declined lists the requests that a person declined, by machine.
func (g *Grants) Declined() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]string{}
	for _, d := range g.data.Declined {
		out[d.Machine] = d.Hash
	}
	return out
}

// GrantSet is a grant as it is asked for.
type GrantSet struct {
	Machine string   `json:"machine"`
	Names   []string `json:"names"`
	Source  string   `json:"source"`
	By      string   `json:"by"`
}

// SetGrant makes the machine's grant what the request says (it replaces an earlier one), and revokes the certificates that the new grant no
// longer covers. A name that another machine's grant holds is refused (Code cert_name_taken).
func (a *Authority) SetGrant(env string, req GrantSet) (api.CertGrant, error) {
	if !api.ValidName(req.Machine) {
		return api.CertGrant{}, refuse("machine", "%q is not a machine name", clipText(req.Machine))
	}
	names, err := CleanGrantNames(env, req.Machine, req.Names)
	if err != nil {
		return api.CertGrant{}, err
	}
	switch req.Source {
	case api.CertSourcePerson, api.CertSourceVagrantfile:
	default:
		return api.CertGrant{}, refuse("source", "is person or vagrantfile")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.ensureLocked(env); err != nil {
		return api.CertGrant{}, err
	}
	g := a.grants
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, n := range names {
		for _, o := range g.data.Grants {
			if o.Machine != req.Machine && slices.Contains(o.Names, n) {
				return api.CertGrant{}, &Refusal{Field: fmt.Sprintf("names/%d", i), Why: fmt.Sprintf("%s is a name of the machine %s's grant already", n, o.Machine), Code: api.CodeCertNameTaken}
			}
		}
	}
	i := g.indexLocked(req.Machine)
	if i < 0 && len(g.data.Grants) >= MaxGrants {
		return api.CertGrant{}, refuse("machine", "the environment has the most grants allowed (%d)", MaxGrants)
	}
	rec := grantRec{Machine: req.Machine, Names: names, Source: req.Source, By: req.By, At: g.now().UTC()}
	prev := slices.Clone(g.data.Grants)
	prevDeclined := slices.Clone(g.data.Declined)
	if i < 0 {
		g.data.Grants = append(g.data.Grants, rec)
	} else {
		g.data.Grants[i] = rec
	}
	g.data.Declined = slices.DeleteFunc(g.data.Declined, func(d declineRec) bool { return d.Machine == req.Machine })
	if err := g.saveLocked(); err != nil {
		g.data.Grants, g.data.Declined = prev, prevDeclined
		return api.CertGrant{}, fmt.Errorf("keep the grant: %w", err)
	}
	by := orPerson(req.By)
	_ = a.log.Add(Entry{Kind: KindGrant, By: by, Machine: req.Machine, Names: names, Detail: "the machine may hold certificates for its own names and these: " + strings.Join(names, ", ")})
	// What the narrower grant no longer covers is revoked.
	for _, c := range a.certs.ForMachine(req.Machine) {
		if c.Revoked || !c.NotAfter.After(a.now()) {
			continue
		}
		covered := true
		for _, n := range c.Names {
			if !Owns(env, req.Machine, n) && !slices.Contains(names, n) {
				covered = false
			}
		}
		if !covered {
			a.revokeRecordLocked(c.Serial, by, "the grant no longer covers its names")
		}
	}
	return grantView(env, rec), nil
}

// RevokeGrant takes a machine's grant away and revokes every certificate the machine holds. It says whether there was a grant.
func (a *Authority) RevokeGrant(env, machine, by string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkEnvLocked(env); err != nil {
		return false, err
	}
	g := a.grants
	g.mu.Lock()
	i := g.indexLocked(machine)
	if i < 0 {
		g.mu.Unlock()
		return false, nil
	}
	prev := slices.Clone(g.data.Grants)
	g.data.Grants = slices.Delete(g.data.Grants, i, i+1)
	if err := g.saveLocked(); err != nil {
		g.data.Grants = prev
		g.mu.Unlock()
		return false, fmt.Errorf("keep the grant: %w", err)
	}
	g.mu.Unlock()
	by = orPerson(by)
	_ = a.log.Add(Entry{Kind: KindGrant, By: by, Machine: machine, Detail: "the grant was taken away"})
	for _, c := range a.certs.ForMachine(machine) {
		if !c.Revoked && c.NotAfter.After(a.now()) {
			a.revokeRecordLocked(c.Serial, by, "the machine's grant was taken away")
		}
	}
	return true, nil
}

// Decline remembers that a person declined what a Vagrantfile asked for (identified by RequestHash), until the machine gets a grant.
func (a *Authority) Decline(machine, hash, by string) error {
	if !api.ValidName(machine) {
		return refuse("machine", "%q is not a machine name", clipText(machine))
	}
	if len(hash) < 8 || len(hash) > 64 || strings.Trim(hash, "0123456789abcdef") != "" {
		return refuse("hash", "is the hex of the request")
	}
	g := a.grants
	g.mu.Lock()
	defer g.mu.Unlock()
	prev := slices.Clone(g.data.Declined)
	g.data.Declined = slices.DeleteFunc(g.data.Declined, func(d declineRec) bool { return d.Machine == machine })
	if len(g.data.Declined) >= MaxGrants {
		g.data.Declined = g.data.Declined[1:]
	}
	g.data.Declined = append(g.data.Declined, declineRec{Machine: machine, Hash: hash})
	if err := g.saveLocked(); err != nil {
		g.data.Declined = prev
		return fmt.Errorf("keep the decision: %w", err)
	}
	_ = a.log.Add(Entry{Kind: KindGrant, By: orPerson(by), Machine: machine, Detail: "the request of the machine's Vagrantfile was declined"})
	return nil
}

// Grants returns the grants of the environment (the daemon reads them for the zone's names and for its overview).
func (a *Authority) Grants(env string) []api.CertGrant { return a.grants.List(env) }

// Declined returns the declined requests, by machine.
func (a *Authority) Declined() map[string]string { return a.grants.Declined() }

// ---- the records of what was issued ----

// Certs is the plugin's record of the internal certificates that are live or ended within the last day: what the revocation list is made of. It
// holds no certificate and no key.
type Certs struct {
	dir string
	now func() time.Time

	mu   sync.Mutex
	data certsData
}

type certsData struct {
	Version int                `json:"version"`
	Certs   []api.CertInternal `json:"certs"`
}

const (
	certsFile = "internal.json"
	// keepEnded is how long a certificate that has ended stays in the records.
	keepEnded = 24 * time.Hour
	// MaxPerMachine is the most live certificates one machine holds: a machine that renews on time has two for a moment.
	MaxPerMachine = 64
)

// OpenCerts reads the records in dir (they need not exist).
func OpenCerts(dir string, now func() time.Time) (*Certs, error) {
	if now == nil {
		now = time.Now
	}
	c := &Certs{dir: dir, now: now, data: certsData{Version: 1, Certs: []api.CertInternal{}}}
	b, err := os.ReadFile(filepath.Join(dir, certsFile))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &c.data); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): it is left as it is, and no certificate is issued", filepath.Join(dir, certsFile), err)
	}
	if c.data.Certs == nil {
		c.data.Certs = []api.CertInternal{}
	}
	return c, nil
}

func (c *Certs) pruneLocked() {
	cut := c.now().Add(-keepEnded)
	c.data.Certs = slices.DeleteFunc(c.data.Certs, func(r api.CertInternal) bool { return r.NotAfter.Before(cut) })
}

func (c *Certs) saveLocked() error { return writeJSONFile(c.dir, certsFile, c.data) }

// Add records a certificate that was issued. It refuses when the environment or the machine holds as many as allowed.
func (c *Certs) Add(r api.CertInternal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked()
	now := c.now()
	live, mine := 0, 0
	for _, o := range c.data.Certs {
		if o.NotAfter.After(now) && !o.Revoked {
			live++
			if o.Machine == r.Machine {
				mine++
			}
		}
	}
	if live >= api.MaxInternalCerts {
		return refuse("machine", "the environment holds the most live certificates allowed (%d): revoke some", api.MaxInternalCerts)
	}
	if mine >= MaxPerMachine {
		return refuse("machine", "the machine holds the most live certificates allowed (%d): revoke some, or wait for them to end", MaxPerMachine)
	}
	prev := slices.Clone(c.data.Certs)
	c.data.Certs = append(c.data.Certs, r)
	if err := c.saveLocked(); err != nil {
		c.data.Certs = prev
		return fmt.Errorf("keep the record of the certificate: %w", err)
	}
	return nil
}

// ForMachine returns a machine's records, newest first.
func (c *Certs) ForMachine(machine string) []api.CertInternal {
	return c.list(machine)
}

func (c *Certs) list(machine string) []api.CertInternal {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked()
	out := []api.CertInternal{}
	for i := len(c.data.Certs) - 1; i >= 0; i-- {
		r := c.data.Certs[i]
		if machine != "" && string(r.Machine) != machine {
			continue
		}
		r.Names = slices.Clone(r.Names)
		out = append(out, r)
	}
	return out
}

// List returns the records (a machine's, or every machine's with ""), newest first, at most 500.
func (c *Certs) List(machine string) []api.CertInternal {
	l := c.list(machine)
	if len(l) > 500 {
		l = l[:500]
	}
	return l
}

// Count returns how many certificates are live and how many of those are revoked.
func (c *Certs) Count() (live, revoked int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for _, r := range c.data.Certs {
		if r.NotAfter.After(now) {
			live++
			if r.Revoked {
				revoked++
			}
		}
	}
	return live, revoked
}

// revokeLocked marks a serial revoked; it returns the record and whether it was there and not revoked already.
func (c *Certs) revoke(serial, by, reason string) (api.CertInternal, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.data.Certs {
		if c.data.Certs[i].Serial != serial {
			continue
		}
		if c.data.Certs[i].Revoked {
			return c.data.Certs[i], false, nil
		}
		prev := c.data.Certs[i]
		t := c.now().UTC()
		c.data.Certs[i].Revoked, c.data.Certs[i].RevokedAt, c.data.Certs[i].RevokedBy, c.data.Certs[i].Reason = true, &t, by, reason
		if err := c.saveLocked(); err != nil {
			c.data.Certs[i] = prev
			return prev, false, fmt.Errorf("keep the revocation: %w", err)
		}
		return c.data.Certs[i], true, nil
	}
	return api.CertInternal{}, false, nil
}

// RevokeAll revokes every live certificate (the environment CA was made again, so none is trusted by a machine that has the new root alone). rotated marks
// them for the agents to make again.
func (c *Certs) RevokeAll(reason, by string, rotated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	t := now.UTC()
	for i := range c.data.Certs {
		if !c.data.Certs[i].Revoked && c.data.Certs[i].NotAfter.After(now) {
			c.data.Certs[i].Revoked, c.data.Certs[i].RevokedAt, c.data.Certs[i].RevokedBy, c.data.Certs[i].Reason = true, &t, by, reason
			c.data.Certs[i].Rotated = rotated
		}
	}
	_ = c.saveLocked()
}

// revokeRecordLocked revokes one record and logs it (the caller holds a.mu).
func (a *Authority) revokeRecordLocked(serial, by, reason string) {
	r, did, err := a.certs.revoke(serial, by, reason)
	if err != nil || !did {
		return
	}
	_ = a.log.Add(Entry{Kind: KindInternal, By: by, Machine: string(r.Machine), Name: firstOf(r.Names), Names: r.Names, Serial: r.Serial, NotAfter: r.NotAfter, Detail: "revoked: " + reason})
}

func firstOf(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// RevokeSerial revokes the certificate with the serial, for a person. found says whether the plugin has a record of it.
func (a *Authority) RevokeSerial(env, serial, by string) (found bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkEnvLocked(env); err != nil {
		return false, err
	}
	serial = strings.ToLower(strings.TrimSpace(serial))
	if serial == "" || len(serial) > 40 || strings.Trim(serial, "0123456789abcdef") != "" {
		return false, refuse("serial", "is the serial of a certificate, in hex")
	}
	for _, r := range a.certs.List("") {
		if r.Serial == serial {
			if !r.Revoked {
				a.revokeRecordLocked(serial, orPerson(by), "revoked by a person")
			}
			return true, nil
		}
	}
	return false, nil
}

// InternalList returns the records of certificates, for a machine or all.
func (a *Authority) InternalList(machine string) []api.CertInternal { return a.certs.List(machine) }

// InternalCount says how many certificates are live and how many of them are revoked.
func (a *Authority) InternalCount() (live, revoked int) { return a.certs.Count() }

// ---- the policy ----

// Policy is what the environment decides about the lifetime of its internal certificates.
type Policy struct {
	dir string
	log *Log
	now func() time.Time

	mu   sync.Mutex
	days int
}

type policyData struct {
	Version      int `json:"version"`
	LifetimeDays int `json:"lifetime_days"`
}

const policyFile = "policy.json"

// OpenPolicy reads the policy in dir (the default is api.DefaultCertLifetimeDays).
func OpenPolicy(dir string, lg *Log, now func() time.Time) (*Policy, error) {
	if now == nil {
		now = time.Now
	}
	p := &Policy{dir: dir, log: lg, now: now, days: api.DefaultCertLifetimeDays}
	b, err := os.ReadFile(filepath.Join(dir, policyFile))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var d policyData
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): it is left as it is, and no certificate is issued", filepath.Join(dir, policyFile), err)
	}
	if d.LifetimeDays < api.MinCertLifetimeDays || d.LifetimeDays > api.MaxCertLifetimeDays {
		return nil, fmt.Errorf("%s says %d days: a lifetime is from %d to %d days; it is left as it is, and no certificate is issued", filepath.Join(dir, policyFile), d.LifetimeDays, api.MinCertLifetimeDays, api.MaxCertLifetimeDays)
	}
	p.days = d.LifetimeDays
	return p, nil
}

// Get returns the policy.
func (p *Policy) Get() api.CertPolicy {
	p.mu.Lock()
	defer p.mu.Unlock()
	return api.CertPolicy{LifetimeDays: p.days}
}

// SetPolicy changes the lifetime of the certificates issued from now on (what was issued keeps its lifetime).
func (a *Authority) SetPolicy(days int, by string) (api.CertPolicy, error) {
	if days < api.MinCertLifetimeDays || days > api.MaxCertLifetimeDays {
		return api.CertPolicy{}, refuse("lifetime_days", "is from %d to %d days", api.MinCertLifetimeDays, api.MaxCertLifetimeDays)
	}
	p := a.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.days
	p.days = days
	if err := writeJSONFile(p.dir, policyFile, policyData{Version: 1, LifetimeDays: days}); err != nil {
		p.days = prev
		return api.CertPolicy{}, fmt.Errorf("keep the policy: %w", err)
	}
	_ = a.log.Add(Entry{Kind: KindInternal, By: orPerson(by), Detail: fmt.Sprintf("the lifetime of internal certificates was set to %d days (it was %d)", days, prev)})
	return api.CertPolicy{LifetimeDays: days}, nil
}

// Policy returns the policy.
func (a *Authority) Policy() api.CertPolicy { return a.policy.Get() }

// ---- issuing ----

// InternalRequest is what an internal certificate is asked for.
type InternalRequest struct {
	Machine string `json:"machine"`
	// CSR is a PEM certificate request. Absent (a person only): the plugin makes the key pair and hands the key back once.
	CSR string `json:"csr,omitempty"`
	// Names are a person's: the names to put in the certificate (default: the machine's own). With a CSR they must be the CSR's own.
	Names        []string `json:"names,omitempty"`
	ClientAuth   bool     `json:"client_auth,omitempty"`
	LifetimeDays int      `json:"lifetime_days,omitempty"`
	// By is api.CertByAgent (the machine asked for itself: it needs a grant) or api.CertByPerson; Person says how the person came.
	By     string `json:"by"`
	Person string `json:"person,omitempty"`
}

// InternalResult is an internal certificate that was issued.
type InternalResult = api.CertIssueResult

type csrFacts struct {
	names      []string
	pub        any
	clientAuth bool
}

var (
	oidSAN         = asn1.ObjectIdentifier{2, 5, 29, 17}
	oidBasic       = asn1.ObjectIdentifier{2, 5, 29, 19}
	oidKeyUsage    = asn1.ObjectIdentifier{2, 5, 29, 15}
	oidExtKeyUsage = asn1.ObjectIdentifier{2, 5, 29, 37}
	oidServerAuth  = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}
	oidClientAuth  = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 2}
)

// ParseCSR reads a certificate request and checks everything in it that a certificate could carry: the signature (the machine has the key), the
// key, the names (DNS names and addresses only), and the extensions it asks for (nothing but names, a certificate that is not a CA, a use for
// digital signature or key encipherment, and server or client authentication). It refuses the rest, naming the field.
func ParseCSR(text string) (*x509.CertificateRequest, *csrFacts, error) {
	if text == "" {
		return nil, nil, refuse("csr", "is a PEM certificate request")
	}
	if len(text) > api.MaxCertCSR {
		return nil, nil, refuse("csr", "is longer than %d bytes", api.MaxCertCSR)
	}
	blk, rest := pem.Decode([]byte(text))
	if blk == nil || (blk.Type != "CERTIFICATE REQUEST" && blk.Type != "NEW CERTIFICATE REQUEST") || strings.TrimSpace(string(rest)) != "" {
		return nil, nil, refuse("csr", "is exactly one PEM CERTIFICATE REQUEST")
	}
	csr, err := x509.ParseCertificateRequest(blk.Bytes)
	if err != nil {
		return nil, nil, refuse("csr", "can't be read: %v", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, refuse("csr", "its signature does not verify (the request must be signed by the key it names): %v", err)
	}
	f := &csrFacts{pub: csr.PublicKey}
	switch k := csr.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() {
			return nil, nil, refuse("csr/public_key", "an ECDSA key must be on P-256 or P-384")
		}
	case ed25519.PublicKey:
	case *rsa.PublicKey:
		if b := k.N.BitLen(); b < 2048 || b > 8192 {
			return nil, nil, refuse("csr/public_key", "an RSA key is from 2048 to 8192 bits, this one is %d", b)
		}
	default:
		return nil, nil, refuse("csr/public_key", "only ECDSA (P-256, P-384), Ed25519 and RSA keys are signed")
	}
	if len(csr.EmailAddresses) > 0 {
		return nil, nil, refuse("csr/email_addresses", "an email address is not a name a machine has a certificate for")
	}
	if len(csr.URIs) > 0 {
		return nil, nil, refuse("csr/uris", "a URI is not a name a machine has a certificate for")
	}
	if len(csr.DNSNames)+len(csr.IPAddresses) > api.MaxCertNames {
		return nil, nil, refuse("csr/dns_names", "at most %d names", api.MaxCertNames)
	}
	for _, d := range csr.DNSNames {
		n, err := CleanName(d)
		if err != nil {
			var ref *Refusal
			if errors.As(err, &ref) {
				return nil, nil, refuse("csr/dns_names", "%q: %s", clipText(d), ref.Why)
			}
			return nil, nil, err
		}
		if _, err := netip.ParseAddr(n); err == nil {
			return nil, nil, refuse("csr/dns_names", "%q is an address: it belongs in the IP addresses of the request", clipText(d))
		}
		if !slices.Contains(f.names, n) {
			f.names = append(f.names, n)
		}
	}
	for _, ip := range csr.IPAddresses {
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			return nil, nil, refuse("csr/ip_addresses", "not an address")
		}
		n := a.Unmap().String()
		if !slices.Contains(f.names, n) {
			f.names = append(f.names, n)
		}
	}
	for _, e := range csr.Extensions {
		switch {
		case e.Id.Equal(oidSAN):
		case e.Id.Equal(oidBasic):
			var bc struct {
				IsCA       bool `asn1:"optional"`
				MaxPathLen int  `asn1:"optional,default:-1"`
			}
			if rest, err := asn1.Unmarshal(e.Value, &bc); err != nil || len(rest) != 0 {
				return nil, nil, refuse("csr/basic_constraints", "can't be read")
			}
			if bc.IsCA {
				return nil, nil, refuse("csr/basic_constraints", "the request asks for a certificate authority: only certificates that are not a CA are issued")
			}
		case e.Id.Equal(oidKeyUsage):
			var bs asn1.BitString
			if rest, err := asn1.Unmarshal(e.Value, &bs); err != nil || len(rest) != 0 {
				return nil, nil, refuse("csr/key_usage", "can't be read")
			}
			// Bits: 0 digitalSignature, 1 nonRepudiation, 2 keyEncipherment, 3 dataEncipherment, 4 keyAgreement, 5 keyCertSign, 6 cRLSign.
			for i := 0; i < bs.BitLength; i++ {
				if bs.At(i) == 0 {
					continue
				}
				if i != 0 && i != 2 && i != 4 {
					return nil, nil, refuse("csr/key_usage", "the request asks for a key usage (bit %d) that is not digital signature, key encipherment or key agreement", i)
				}
			}
		case e.Id.Equal(oidExtKeyUsage):
			var oids []asn1.ObjectIdentifier
			if rest, err := asn1.Unmarshal(e.Value, &oids); err != nil || len(rest) != 0 {
				return nil, nil, refuse("csr/ext_key_usage", "can't be read")
			}
			for _, o := range oids {
				switch {
				case o.Equal(oidServerAuth):
				case o.Equal(oidClientAuth):
					f.clientAuth = true
				default:
					return nil, nil, refuse("csr/ext_key_usage", "the request asks for the use %s: only server authentication and client authentication are issued", o)
				}
			}
		default:
			return nil, nil, refuse("csr/extensions", "the request asks for the extension %s, which is not issued", e.Id)
		}
	}
	return csr, f, nil
}

// IssueInternal issues a certificate for a machine: the names are decided here, from the grant and the machine's identity (the daemon's
// `Wei-Machine`), never from what the request claims; the request is parsed again and every field checked. The issuance is logged before the
// certificate is handed out.
func (a *Authority) IssueInternal(env string, req InternalRequest) (*InternalResult, error) {
	if !api.ValidName(req.Machine) {
		return nil, refuse("machine", "%q is not a machine name", clipText(req.Machine))
	}
	if req.By != api.CertByAgent && req.By != api.CertByPerson && req.By != api.CertByService {
		return nil, refuse("by", "is agent, person or service")
	}
	if req.By == api.CertByService && MachineLabel(req.Machine) == "" {
		return nil, refuse("machine", "%q is not the name of a service (a lower-case DNS label)", clipText(req.Machine))
	}
	var (
		names   []string
		pub     any
		genKey  *ecdsa.PrivateKey
		clients = req.ClientAuth
	)
	if req.CSR != "" {
		_, f, err := ParseCSR(req.CSR)
		if err != nil {
			return nil, err
		}
		names, pub = f.names, f.pub
		clients = clients || f.clientAuth
		if req.By == api.CertByService {
			// A service has one name, `<service>.<zone>`, which the daemon fixed from the plugin that asked: the request has to say that and nothing else.
			if want := ServiceName(env, req.Machine); len(names) != 1 || names[0] != want {
				return nil, refuse("csr/dns_names", "a service's certificate is for %s alone, and the request names %s", want, strings.Join(names, ", "))
			}
			if clients {
				return nil, refuse("csr/ext_key_usage", "a service's certificate is for server authentication only")
			}
		}
		if req.By == api.CertByPerson && len(req.Names) > 0 {
			want, err := a.cleanIssueNames(env, req.Machine, req.Names)
			if err != nil {
				return nil, err
			}
			if !sameSet(want, names) {
				return nil, refuse("names", "the request names %s and the certificate request %s: they must be the same", strings.Join(want, ", "), strings.Join(names, ", "))
			}
		}
		if len(names) == 0 {
			return nil, refuse("csr/dns_names", "the request names nothing: put each name in its subject alternative names")
		}
	} else {
		if req.By != api.CertByPerson {
			return nil, refuse("csr", "is needed: a machine or a service keeps its key and sends a request")
		}
		var err error
		if names, err = a.cleanIssueNames(env, req.Machine, req.Names); err != nil {
			return nil, err
		}
		if len(names) == 0 {
			return nil, refuse("names", "the machine has no name of its own (its name is not a lower-case DNS label): name the names the certificate is for")
		}
		if genKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, err
		}
		pub = &genKey.PublicKey
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.By == api.CertByAgent {
		if _, ok := a.grants.Get(req.Machine); !ok {
			return nil, refuse("machine", "%s has no grant for certificates: a person grants it (`wei certs grant`), or adopts what its Vagrantfile asks for", req.Machine)
		}
	}
	if _, err := a.ensureLocked(env); err != nil {
		return nil, err
	}
	// The environment CA signs the zone's names and the peers range's addresses and nothing else: whoever asks, and whatever a grant says.
	for i, n := range names {
		if why := outsideZone(env, n); why != "" {
			if req.CSR != "" {
				return nil, refuse(fmt.Sprintf("csr/dns_names/%d", i), "%s", why)
			}
			return nil, refuse(fmt.Sprintf("names/%d", i), "%s", why)
		}
	}
	for i, n := range names {
		if req.By == api.CertByService {
			break // the name was fixed above
		}
		if !a.allowedLocked(env, req.Machine, n) {
			own := OwnName(env, req.Machine)
			why := "it is not a name %s owns (%s and the names under it) or one its grant adds"
			if own == "" {
				why = "it is not a name %s owns (its name is not a lower-case DNS label, so it owns none) or one its grant adds"
			}
			if req.CSR != "" {
				return nil, refuse(fmt.Sprintf("csr/dns_names/%d", i), "%s: "+why, n, req.Machine, own)
			}
			return nil, refuse(fmt.Sprintf("names/%d", i), "%s: "+why, n, req.Machine, own)
		}
	}
	days := a.policy.Get().LifetimeDays
	if req.LifetimeDays != 0 {
		if req.LifetimeDays < api.MinCertLifetimeDays || req.LifetimeDays > days {
			return nil, refuse("lifetime_days", "is from %d to %d days, which the environment's policy allows", api.MinCertLifetimeDays, days)
		}
		days = req.LifetimeDays
	}
	if a.internal == nil {
		return nil, errors.New("the internal issuer is not there")
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	now := a.now()
	notBefore, notAfter := now.Add(-LeafBefore), now.Add(time.Duration(days)*24*time.Hour)
	if notAfter.After(a.internal.cert.NotAfter) {
		notAfter = a.internal.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]},
		NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if _, ok := pub.(*rsa.PublicKey); ok {
		tmpl.KeyUsage |= x509.KeyUsageKeyEncipherment
	}
	if clients {
		tmpl.ExtKeyUsage = append(tmpl.ExtKeyUsage, x509.ExtKeyUsageClientAuth)
	}
	for _, n := range names {
		if addr, err := netip.ParseAddr(n); err == nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, addr.AsSlice())
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	if ip, err := netip.ParseAddr(names[0]); err == nil {
		tmpl.Subject.CommonName = ip.String()
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.internal.cert, pub, a.internal.key)
	if err != nil {
		return nil, err
	}
	// The certificate is parsed again and verified against the root before it is handed out: what is issued is what the machines will accept.
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(a.envRoot.cert)
	inter := x509.NewCertPool()
	inter.AddCert(a.internal.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return nil, fmt.Errorf("the certificate that was made does not verify against the environment's root (it is not handed out): %w", err)
	}
	rec := api.CertInternal{Serial: serial.Text(16), Machine: api.Name(req.Machine), Names: names, ClientAuth: clients, NotBefore: notBefore.UTC(), NotAfter: notAfter.UTC(), By: req.By}
	if err := a.certs.Add(rec); err != nil {
		return nil, err
	}
	by := req.By
	if req.By == api.CertByPerson {
		by = "person"
		if req.Person != "" {
			by += " (" + req.Person + ")"
		}
	}
	detail := fmt.Sprintf("%d days", days)
	if clients {
		detail += ", with client authentication"
	}
	if err := a.log.Add(Entry{Kind: KindInternal, By: by, Machine: req.Machine, Name: names[0], Names: names, Serial: rec.Serial, NotAfter: notAfter, Detail: detail}); err != nil {
		// A certificate that can't be recorded is not handed out: it is revoked at once (the record made for it).
		_, _, _ = a.certs.revoke(rec.Serial, "plugin", "the issuance log can't be written")
		return nil, fmt.Errorf("the issuance log can't be written, so nothing is issued: %w", err)
	}
	res := &InternalResult{Serial: rec.Serial, Names: names, NotBefore: notBefore.UTC(), NotAfter: notAfter.UTC(),
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), Chain: string(a.internal.pem), Root: string(a.envRoot.pem)}
	if genKey != nil {
		kb, err := x509.MarshalPKCS8PrivateKey(genKey)
		if err != nil {
			return nil, err
		}
		res.PrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))
	}
	return res, nil
}

// ServiceName is the name a plugin's service has in the environment's zone: `<plugin>.<zone>`. The daemon decides it from the plugin that asked.
func ServiceName(env, service string) string { return service + "." + ZoneOf(env) }

// cleanIssueNames cleans the names of a person's request: each is a full name (a label is the machine's own subdomain: `api` is api.<machine>.<zone>),
// and when there are none, the machine's own name.
func (a *Authority) cleanIssueNames(env, machine string, in []string) ([]string, error) {
	if len(in) > api.MaxCertNames {
		return nil, refuse("names", "at most %d names", api.MaxCertNames)
	}
	if len(in) == 0 {
		if own := OwnName(env, machine); own != "" {
			return []string{own}, nil
		}
		return nil, nil
	}
	var out []string
	for i, s := range in {
		n, err := CleanName(s)
		if err != nil {
			var ref *Refusal
			if errors.As(err, &ref) {
				return nil, refuse(fmt.Sprintf("names/%d", i), "%q: %s", clipText(s), ref.Why)
			}
			return nil, err
		}
		if !strings.Contains(n, ".") {
			n += "." + ZoneOf(env)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// outsideZone says why a name can't be in a certificate of the environment CA ("" when it can): it is neither a name of the zone nor an address of the
// peers range. The CA's own name constraints say the same, for clients that apply them; this is the check that does not depend on the client.
func outsideZone(env, name string) string {
	if addr, err := netip.ParseAddr(name); err == nil {
		if !addr.Is4() || !PeerRange(env).Contains(addr) {
			return fmt.Sprintf("%s is outside what the environment CA signs: an address must be in the environment's peers range (%s)", name, PeerRange(env))
		}
		return ""
	}
	if zone := ZoneOf(env); !InZone(name, zone) {
		return fmt.Sprintf("%s is outside what the environment CA signs: a name must be in the environment's zone (%s)", name, zone)
	}
	return ""
}

// allowedLocked says whether a machine may hold a certificate for a name: a name it owns, or one its grant adds.
func (a *Authority) allowedLocked(env, machine, name string) bool {
	if Owns(env, machine, name) {
		return true
	}
	g, ok := a.grants.Get(machine)
	return ok && slices.Contains(g.Names, name)
}

// Mine says what a machine may do and holds, for its own agent: the grant it has, the names it owns, the lifetime that is issued, and its
// certificates (with whether each is revoked).
func (a *Authority) Mine(env, machine string) (api.CertMine, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkEnvLocked(env); err != nil {
		return api.CertMine{}, err
	}
	m := api.CertMine{Machine: api.Name(machine), Zone: ZoneOf(env), Own: OwnName(env, machine), Names: []string{}, LifetimeDays: a.policy.Get().LifetimeDays, Certificates: []api.CertInternal{}}
	if g, ok := a.grants.Get(machine); ok {
		m.Granted, m.Names = true, g.Names
	}
	m.Certificates = a.certs.ForMachine(machine)
	return m, nil
}

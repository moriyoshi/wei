package certauth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// What an environment trusts of its inspected upstreams, beyond the roots of the host: authorities that a person made trusted for some names
// (anchors), and keys that a name's certificate chain must contain (pins). Both are a person's decision; the daemon relays it and holds none.

const trustFile = "trust.json"

type trustData struct {
	Version int              `json:"version"`
	Anchors []api.CertAnchor `json:"anchors"`
	Pins    []api.CertPin    `json:"pins"`
}

// Trust is the store of anchors and pins.
type Trust struct {
	dir string
	log *Log
	now func() time.Time

	mu   sync.Mutex
	data trustData
}

// OpenTrust reads the store in dir (it need not exist).
func OpenTrust(dir string, lg *Log, now func() time.Time) (*Trust, error) {
	if now == nil {
		now = time.Now
	}
	t := &Trust{dir: dir, log: lg, now: now, data: trustData{Version: 1, Anchors: []api.CertAnchor{}, Pins: []api.CertPin{}}}
	b, err := os.ReadFile(filepath.Join(dir, trustFile))
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &t.data); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): it is left as it is", filepath.Join(dir, trustFile), err)
	}
	if t.data.Anchors == nil {
		t.data.Anchors = []api.CertAnchor{}
	}
	if t.data.Pins == nil {
		t.data.Pins = []api.CertPin{}
	}
	return t, nil
}

func (t *Trust) saveLocked() error {
	b, err := json.MarshalIndent(t.data, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(t.dir, trustFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(t.dir, trustFile))
}

// List returns everything that is trusted.
func (t *Trust) List() api.CertTrust {
	t.mu.Lock()
	defer t.mu.Unlock()
	return api.CertTrust{Anchors: slices.Clone(t.data.Anchors), Pins: slices.Clone(t.data.Pins)}
}

func newID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CheckHost says whether a host is what an anchor or a pin may name: a name, or `*.name` with one label. It returns the canonical form.
func CheckHost(field, h string) (string, error) {
	p, err := dest.ParsePattern(h)
	if err != nil {
		return "", refuse(field, "%q is not a name or *.name: %v", h, err)
	}
	if p.Kind != dest.KindName && p.Kind != dest.KindWild {
		return "", refuse(field, "%q: only a name or *.name (one label) can be trusted here, never an address, a range, ** or *", h)
	}
	return p.String(), nil
}

// ParseAnchor reads the one PEM certificate of an anchor.
func ParseAnchor(pemText string, now time.Time) (*x509.Certificate, error) {
	if pemText == "" || len(pemText) > api.MaxCertPEM {
		return nil, refuse("certificate", "one PEM certificate of at most %d bytes is needed", api.MaxCertPEM)
	}
	blk, rest := pem.Decode([]byte(pemText))
	if blk == nil || blk.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, refuse("certificate", "exactly one PEM CERTIFICATE is needed")
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, refuse("certificate", "%v", err)
	}
	if now.After(c.NotAfter) {
		return nil, refuse("certificate", "it has expired")
	}
	return c, nil
}

// Fingerprint is the SHA-256 of a certificate, in hex.
func Fingerprint(c *x509.Certificate) string {
	h := sha256.Sum256(c.Raw)
	return hex.EncodeToString(h[:])
}

// SPKIHash is the SHA-256 of a certificate's SubjectPublicKeyInfo, in hex: what a pin names.
func SPKIHash(c *x509.Certificate) string {
	h := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(h[:])
}

// AddAnchor makes an authority trusted for names. An authority that is already there gets the names added to it.
func (t *Trust) AddAnchor(req api.CertAnchorRequest, by string) (api.CertAnchor, error) {
	c, err := ParseAnchor(req.Certificate, t.now())
	if err != nil {
		return api.CertAnchor{}, err
	}
	if len(req.Hosts) == 0 || len(req.Hosts) > api.MaxCertAnchorHosts {
		return api.CertAnchor{}, refuse("hosts", "between 1 and %d names are needed: an anchor is trusted for names, never for everything", api.MaxCertAnchorHosts)
	}
	if len(req.Note) > api.MaxCertNote || strings.ContainsAny(req.Note, "\r\n\x00") {
		return api.CertAnchor{}, refuse("note", "at most %d characters on one line", api.MaxCertNote)
	}
	var hosts []string
	for i, h := range req.Hosts {
		ch, err := CheckHost(fmt.Sprintf("hosts/%d", i), h)
		if err != nil {
			return api.CertAnchor{}, err
		}
		if !slices.Contains(hosts, ch) {
			hosts = append(hosts, ch)
		}
	}
	slices.Sort(hosts)
	fp := Fingerprint(c)
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, a := range t.data.Anchors {
		if a.Fingerprint != fp {
			continue
		}
		merged := slices.Clone(a.Hosts)
		for _, h := range hosts {
			if !slices.Contains(merged, h) {
				merged = append(merged, h)
			}
		}
		slices.Sort(merged)
		if len(merged) > api.MaxCertAnchorHosts {
			return api.CertAnchor{}, refuse("hosts", "the authority would be trusted for more than %d names", api.MaxCertAnchorHosts)
		}
		old := t.data.Anchors[i]
		t.data.Anchors[i].Hosts = merged
		if err := t.saveLocked(); err != nil {
			t.data.Anchors[i] = old
			return api.CertAnchor{}, err
		}
		_ = t.log.Add(Entry{Kind: KindTrust, By: by, Name: strings.Join(hosts, ","), Detail: fmt.Sprintf("%q (%s) is trusted for more names", a.Subject, fp[:12])})
		return t.data.Anchors[i], nil
	}
	if len(t.data.Anchors) >= api.MaxCertAnchors {
		return api.CertAnchor{}, refuse("certificate", "the environment already trusts %d authorities: remove one first", api.MaxCertAnchors)
	}
	a := api.CertAnchor{ID: newID(), Subject: c.Subject.String(), Fingerprint: fp, NotAfter: c.NotAfter.UTC(), Hosts: hosts, Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})),
		Note: req.Note, AddedAt: t.now().UTC(), By: by}
	if a.Subject == "" {
		a.Subject = "(no name)"
	}
	t.data.Anchors = append(t.data.Anchors, a)
	if err := t.saveLocked(); err != nil {
		t.data.Anchors = t.data.Anchors[:len(t.data.Anchors)-1]
		return api.CertAnchor{}, err
	}
	_ = t.log.Add(Entry{Kind: KindTrust, By: by, Name: strings.Join(hosts, ","), Detail: fmt.Sprintf("%q (%s) is trusted for inspected connections to these names", a.Subject, fp[:12])})
	return a, nil
}

// AddPin requires a key in the chain of a name's certificate.
func (t *Trust) AddPin(req api.CertPinRequest, by string) (api.CertPin, error) {
	host, err := CheckHost("host", req.Host)
	if err != nil {
		return api.CertPin{}, err
	}
	h := strings.ToLower(strings.ReplaceAll(req.SPKISHA256, ":", ""))
	if b, err := hex.DecodeString(h); err != nil || len(b) != sha256.Size {
		return api.CertPin{}, refuse("spki_sha256", "the SHA-256 of a key's SubjectPublicKeyInfo is 64 hexadecimal characters")
	}
	if len(req.Note) > api.MaxCertNote || strings.ContainsAny(req.Note, "\r\n\x00") {
		return api.CertPin{}, refuse("note", "at most %d characters on one line", api.MaxCertNote)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.data.Pins {
		if p.Host == host && p.SPKISHA256 == h {
			return p, nil
		}
	}
	if len(t.data.Pins) >= api.MaxCertPins {
		return api.CertPin{}, refuse("host", "the environment already has %d pins: remove one first", api.MaxCertPins)
	}
	p := api.CertPin{ID: newID(), Host: host, SPKISHA256: h, Note: req.Note, AddedAt: t.now().UTC(), By: by}
	t.data.Pins = append(t.data.Pins, p)
	if err := t.saveLocked(); err != nil {
		t.data.Pins = t.data.Pins[:len(t.data.Pins)-1]
		return api.CertPin{}, err
	}
	_ = t.log.Add(Entry{Kind: KindTrust, By: by, Name: host, Detail: fmt.Sprintf("the key %s is required of the certificate of %s", h[:12], host)})
	return p, nil
}

// Remove takes an anchor or a pin away; one that is not there is not an error (false).
func (t *Trust) Remove(id, by string) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	before := t.data
	for i, a := range t.data.Anchors {
		if a.ID == id {
			t.data.Anchors = slices.Delete(slices.Clone(before.Anchors), i, i+1)
			if err := t.saveLocked(); err != nil {
				t.data = before
				return false, err
			}
			_ = t.log.Add(Entry{Kind: KindTrust, By: by, Name: strings.Join(a.Hosts, ","), Detail: fmt.Sprintf("%q (%s) is no longer trusted", a.Subject, a.Fingerprint[:12])})
			return true, nil
		}
	}
	for i, p := range t.data.Pins {
		if p.ID == id {
			t.data.Pins = slices.Delete(slices.Clone(before.Pins), i, i+1)
			if err := t.saveLocked(); err != nil {
				t.data = before
				return false, err
			}
			_ = t.log.Add(Entry{Kind: KindTrust, By: by, Name: p.Host, Detail: fmt.Sprintf("the key %s is no longer required of %s", p.SPKISHA256[:12], p.Host)})
			return true, nil
		}
	}
	return false, nil
}

// ---- what the proxy does with it ----

// Verifier is a snapshot of an environment's trust, made for verifying one upstream connection after another.
type Verifier struct {
	anchors []verifierAnchor
	pins    []verifierPin
}

type verifierAnchor struct {
	cert  *x509.Certificate
	hosts []dest.Pattern
}

type verifierPin struct {
	host dest.Pattern
	spki string
}

// NewVerifier reads a trust list. An entry that does not read is left out (the plugin checked it when it was added; a damaged one must not
// widen what is trusted).
func NewVerifier(t api.CertTrust) *Verifier {
	v := &Verifier{}
	for _, a := range t.Anchors {
		blk, _ := pem.Decode([]byte(a.Certificate))
		if blk == nil {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			continue
		}
		va := verifierAnchor{cert: c}
		for _, h := range a.Hosts {
			if p, err := dest.ParsePattern(h); err == nil && (p.Kind == dest.KindName || p.Kind == dest.KindWild) {
				va.hosts = append(va.hosts, p)
			}
		}
		if len(va.hosts) > 0 {
			v.anchors = append(v.anchors, va)
		}
	}
	for _, p := range t.Pins {
		if h, err := dest.ParsePattern(p.Host); err == nil && (h.Kind == dest.KindName || h.Kind == dest.KindWild) {
			v.pins = append(v.pins, verifierPin{host: h, spki: p.SPKISHA256})
		}
	}
	return v
}

// Roots returns what a server named host is verified against: base (nil means the host's own roots) and the anchors trusted for the name. With
// no anchor for it, base is returned as it is.
func (v *Verifier) Roots(host string, base *x509.CertPool) (*x509.CertPool, error) {
	if v == nil {
		return base, nil
	}
	var extra []*x509.Certificate
	for _, a := range v.anchors {
		if slices.ContainsFunc(a.hosts, func(p dest.Pattern) bool { return p.MatchName(host) }) {
			extra = append(extra, a.cert)
		}
	}
	if len(extra) == 0 {
		return base, nil
	}
	pool := base
	if pool == nil {
		sys, err := x509.SystemCertPool()
		if err != nil || sys == nil {
			sys = x509.NewCertPool()
		}
		pool = sys
	}
	pool = pool.Clone()
	for _, c := range extra {
		pool.AddCert(c)
	}
	return pool, nil
}

// CheckPins says whether the verified chain of host holds every key that a pin of the name needs: a name with pins needs one of them in the
// chain (a name with several pins may be served by any of them: that is how a key is replaced). A name with no pin needs nothing.
func (v *Verifier) CheckPins(host string, chains [][]*x509.Certificate) error {
	if v == nil {
		return nil
	}
	var want []string
	for _, p := range v.pins {
		if p.host.MatchName(host) {
			want = append(want, p.spki)
		}
	}
	if len(want) == 0 {
		return nil
	}
	for _, chain := range chains {
		for _, c := range chain {
			if slices.Contains(want, SPKIHash(c)) {
				return nil
			}
		}
	}
	return fmt.Errorf("none of the keys of the certificate chain of %s is one that a pin of the environment requires for it", host)
}

// HasPins says whether any pin applies to the host.
func (v *Verifier) HasPins(host string) bool {
	if v == nil {
		return false
	}
	return slices.ContainsFunc(v.pins, func(p verifierPin) bool { return p.host.MatchName(host) })
}

// Check reads the trust file again from disk, as the plugin would at its next start, and counts what is in it. A file that is not there is an
// empty list; one that can't be read or parsed is the error (the plugin keeps working with what it has in memory, and says so in its health).
func (t *Trust) Check() (anchors, pins int, err error) {
	b, err := os.ReadFile(filepath.Join(t.dir, trustFile))
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	var d trustData
	if err := json.Unmarshal(b, &d); err != nil {
		return 0, 0, fmt.Errorf("%s is not readable: %v", trustFile, err)
	}
	return len(d.Anchors), len(d.Pins), nil
}

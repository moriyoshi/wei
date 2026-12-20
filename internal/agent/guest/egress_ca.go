package guest

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The CAs of the environment (api/egress.go, capabilities egress-ca/1 and egress-env-ca/1, docs/egress.md). A machine may have two, each trusted
// system-wide: the **inspection CA**, which the host puts in the trust store while some rule of the environment inspects (the host's HTTPS inspection
// shows certificates it signs) and takes out when none does, and the **environment CA**, the root that can sign only the environment's own names, which the
// host puts in while the environment's `certs` plugin is on. The certificates are public: the keys never leave the plugin's volume. What is here is the same
// on every system: what is accepted, the record of what was put, and that a machine has the CA of one environment for each kind. Where the certificate goes
// is the system's own (egress_ca_unix.go, egress_ca_windows.go).

// caStore puts a certificate in the machine's trust store, and takes it out.
type caStore interface {
	// Install makes the certificate trusted by the programs that use the system's store. name names the file that is written (`wei-egress-<tag>` for
	// the inspection CA, `wei-env-<tag>` for the environment CA: one machine has one of each). It says where the certificate went and what could not
	// be done, and is idempotent.
	Install(name string, cert *x509.Certificate, certPEM []byte) (stores, warnings []string, err error)
	// Remove takes out what Install put under name. cert is the certificate that was installed, nil when the agent has no record of it (then name is a
	// pattern that ends in `*`, and everything of the agent's of that kind is taken out).
	Remove(name string, cert *x509.Certificate) error
}

// coverCA is a CA as the coverage of programs with a store of their own sees it.
type coverCA struct {
	Kind  string
	Label string
	Cert  *x509.Certificate
	PEM   []byte
}

// coverer is what a store may also do: make programs that do not read the system's store (Node.js, Python's requests, Java) trust the
// certificates where that can be done safely, and say what it did and what it could not. The report is for a person to read; nothing on the
// host acts on it.
type coverer interface {
	// Cover makes those programs trust every CA in cas (at least one: both kinds when the machine has both) and takes away what was made for the CAs in
	// gone. It is called after Install and after Remove while a CA is left, and is idempotent.
	Cover(cas, gone []coverCA) []api.EgressCACoverage
	// Uncover takes away everything made for the CAs in gone and the files shared by all (no CA is left).
	Uncover(gone []coverCA) error
}

// caNames says which CAs a coverage is about: "the environment CA", "the inspection CA" or both.
func caNames(cas []coverCA) string {
	var env, insp bool
	for _, c := range cas {
		env = env || c.Kind == api.EgressCAEnvironment
		insp = insp || c.Kind == api.EgressCAInspection
	}
	switch {
	case env && insp:
		return "the environment CA and the inspection CA"
	case env:
		return "the environment CA"
	}
	return "the inspection CA"
}

// errCANoStore is the answer of a machine whose trust store the agent does not know how to write.
type errCANoStore struct{ msg string }

func (e errCANoStore) Error() string { return e.msg }

type egressCARecord struct {
	Environment string                 `json:"environment"`
	Fingerprint string                 `json:"fingerprint"`
	Certificate string                 `json:"certificate"`
	Stores      []string               `json:"stores,omitempty"`
	Warnings    []string               `json:"warnings,omitempty"`
	At          time.Time              `json:"at"`
	Coverage    []api.EgressCACoverage `json:"coverage,omitempty"`
}

type egressCAManager struct {
	kind   string // api.EgressCAInspection or api.EgressCAEnvironment
	prefix string // the start of the name of the file in the trust store
	path   string
	log    *log.Logger
	store  caStore // nil: this system can't have it

	// mu is shared with the other kind's manager: the coverage of programs is made over both.
	mu   *sync.Mutex
	rec  *egressCARecord
	peer *egressCAManager
}

var caLabel = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// newEgressCAManagers makes the managers of the two CAs of a machine, which know each other (the coverage of programs with a store of their own is made
// over both, and a CA is replaced or removed without taking away what the other one needs).
func newEgressCAManagers(stateDir string, lg *log.Logger, store caStore) (inspection, environment *egressCAManager) {
	mu := &sync.Mutex{}
	mk := func(kind, prefix, file string) *egressCAManager {
		m := &egressCAManager{kind: kind, prefix: prefix, path: filepath.Join(stateDir, file), log: lg, store: store, mu: mu}
		if b, err := os.ReadFile(m.path); err == nil {
			var r egressCARecord
			if json.Unmarshal(b, &r) == nil && r.Environment != "" {
				m.rec = &r
			}
		}
		return m
	}
	inspection = mk(api.EgressCAInspection, "wei-egress-", "egress-ca.json")
	environment = mk(api.EgressCAEnvironment, "wei-env-", "egress-env-ca.json")
	inspection.peer, environment.peer = environment, inspection
	return inspection, environment
}

// stem is the name of the file a certificate of the label has in the trust store.
func (m *egressCAManager) stem(label string) string { return m.prefix + label }

// coverCA is the certificate of the record, as the coverage sees it (nil when there is none, or it can't be read).
func (m *egressCAManager) coverCA() *coverCA {
	if m.rec == nil {
		return nil
	}
	blk, _ := pem.Decode([]byte(m.rec.Certificate))
	if blk == nil {
		return nil
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil
	}
	return &coverCA{Kind: m.kind, Label: m.rec.Environment, Cert: c, PEM: []byte(m.rec.Certificate)}
}

func (m *egressCAManager) status() api.EgressCAStatus {
	if m.rec == nil {
		return api.EgressCAStatus{}
	}
	return api.EgressCAStatus{Installed: true, Kind: m.kind, Environment: m.rec.Environment, Fingerprint: m.rec.Fingerprint, Stores: m.rec.Stores, Warnings: m.rec.Warnings, Coverage: m.rec.Coverage}
}

// parseCA checks what the host sent: exactly one certificate, a self-signed CA that has not expired.
func parseCA(c api.EgressCAConfig, now time.Time) (*x509.Certificate, []byte, error) {
	if !caLabel.MatchString(c.Environment) {
		return nil, nil, badf("environment: must be 1 to 32 characters of a-z, 0-9 and -")
	}
	if c.Certificate == "" || len(c.Certificate) > api.MaxEgressCA {
		return nil, nil, badf("certificate: one PEM certificate of at most %d bytes is needed", api.MaxEgressCA)
	}
	blk, rest := pem.Decode([]byte(c.Certificate))
	if blk == nil || blk.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, nil, badf("certificate: exactly one PEM CERTIFICATE is needed")
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, nil, badf("certificate: %v", err)
	}
	if !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, nil, badf("certificate: it is not a CA certificate")
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return nil, nil, badf("certificate: it is not self-signed")
	}
	if now.After(cert.NotAfter) {
		return nil, nil, badf("certificate: it has expired")
	}
	if !strings.HasSuffix(cert.Subject.CommonName, " "+c.Environment) {
		return nil, nil, badf("certificate: its name does not carry the environment label")
	}
	return cert, pem.EncodeToMemory(blk), nil
}

func fingerprintOf(c *x509.Certificate) string {
	h := sha256.Sum256(c.Raw)
	return hex.EncodeToString(h[:])
}

func (m *egressCAManager) put(c api.EgressCAConfig) (api.EgressCAStatus, error) {
	cert, certPEM, err := parseCA(c, time.Now())
	if err != nil {
		return api.EgressCAStatus{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return m.status(), errCANoStore{"this machine's trust store is not one the agent can write"}
	}
	if m.rec != nil && m.rec.Environment != c.Environment {
		return m.status(), errCoded{status: 409, code: api.CodeConflict, msg: "this machine trusts the CA of another environment (" + m.rec.Environment + "): take it out first"}
	}
	var gone []coverCA
	if m.rec != nil && m.rec.Fingerprint != fingerprintOf(cert) {
		// The CA was made again: the old certificate stops being trusted (a store that names files by label overwrites it; the Windows store keeps
		// certificates by their own hash and needs it taken out).
		var old *x509.Certificate
		if blk, _ := pem.Decode([]byte(m.rec.Certificate)); blk != nil {
			old, _ = x509.ParseCertificate(blk.Bytes)
		}
		if err := m.store.Remove(m.stem(m.rec.Environment), old); err != nil {
			return m.status(), fmt.Errorf("take the old CA out of the trust store: %w", err)
		}
		if cc := m.coverCA(); cc != nil {
			gone = append(gone, *cc)
		}
	}
	stores, warn, err := m.store.Install(m.stem(c.Environment), cert, certPEM)
	if err != nil {
		var ns errCANoStore
		if errors.As(err, &ns) {
			return m.status(), err
		}
		return m.status(), fmt.Errorf("put the CA in the trust store: %w", err)
	}
	rec := &egressCARecord{Environment: c.Environment, Fingerprint: fingerprintOf(cert), Certificate: string(certPEM), Stores: stores, Warnings: warn, At: time.Now().UTC()}
	prev := m.rec
	m.rec = rec
	if cv, ok := m.store.(coverer); ok {
		cas := []coverCA{*m.coverCA()}
		if pc := m.peer.coverCA(); pc != nil {
			cas = append(cas, *pc)
		}
		rec.Coverage = cleanCoverage(cv.Cover(cas, gone))
		m.shareCoverage(rec.Coverage)
	}
	b, _ := json.Marshal(rec)
	if err := writeFileAtomic(m.path, b, 0o600); err != nil {
		m.rec = prev
		return m.status(), fmt.Errorf("keep the record of the CA: %w", err)
	}
	if m.log != nil {
		m.log.Printf("egress: the %s CA (%s) is in the trust store: %s", m.kind, rec.Fingerprint[:12], strings.Join(stores, ", "))
	}
	return m.status(), nil
}

// shareCoverage gives the other CA's record the report just made (the report covers both), and keeps it.
func (m *egressCAManager) shareCoverage(cov []api.EgressCACoverage) {
	if m.peer == nil || m.peer.rec == nil {
		return
	}
	m.peer.rec.Coverage = cov
	if b, err := json.Marshal(m.peer.rec); err == nil {
		_ = writeFileAtomic(m.peer.path, b, 0o600)
	}
}

// cleanCoverage bounds what a store reported: at most api.MaxEgressCoverage lines of known states, text with no control characters.
func cleanCoverage(in []api.EgressCACoverage) []api.EgressCACoverage {
	var out []api.EgressCACoverage
	for _, c := range in {
		if len(out) == api.MaxEgressCoverage {
			break
		}
		switch c.State {
		case api.CoverageCovered, api.CoverageNot, api.CoverageUnknown:
		default:
			c.State = api.CoverageUnknown
		}
		c.Target, c.Detail = cleanText(c.Target, 80), cleanText(c.Detail, 240)
		out = append(out, c)
	}
	return out
}

func cleanText(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func (m *egressCAManager) get() api.EgressCAStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status()
}

// remove takes the CA out. Nothing installed is not an error.
func (m *egressCAManager) remove() (api.EgressCAStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return api.EgressCAStatus{}, nil
	}
	var cert *x509.Certificate
	name := m.prefix + "*"
	var gone []coverCA
	if m.rec != nil {
		name = m.stem(m.rec.Environment)
		if blk, _ := pem.Decode([]byte(m.rec.Certificate)); blk != nil {
			cert, _ = x509.ParseCertificate(blk.Bytes)
		}
		if cc := m.coverCA(); cc != nil {
			gone = append(gone, *cc)
		}
	}
	var left []coverCA
	if pc := m.peer.coverCA(); pc != nil {
		left = append(left, *pc)
	}
	if cv, ok := m.store.(coverer); ok {
		if len(left) > 0 {
			// The other CA stays: what programs with a store of their own read is made over it alone.
			cov := cleanCoverage(cv.Cover(left, gone))
			m.shareCoverage(cov)
		} else if err := cv.Uncover(gone); err != nil && m.log != nil {
			m.log.Printf("egress: what the agent set up for programs with their own trust store could not all be taken away: %v", err)
		}
	}
	if err := m.store.Remove(name, cert); err != nil {
		return m.status(), fmt.Errorf("take the CA out of the trust store: %w", err)
	}
	m.rec = nil
	if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return api.EgressCAStatus{}, err
	}
	if m.log != nil {
		m.log.Printf("egress: the %s CA is out of the trust store", m.kind)
	}
	return api.EgressCAStatus{}, nil
}

// ---- the API ----

func (s *Server) hEgressCAPut(w http.ResponseWriter, r *http.Request) {
	s.egressCAPut(w, r, s.egressCA)
}
func (s *Server) hEgressCAGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.egressCAGet(s.egressCA))
}
func (s *Server) hEgressCADelete(w http.ResponseWriter, r *http.Request) {
	s.egressCADelete(w, s.egressCA)
}
func (s *Server) hEgressEnvCAPut(w http.ResponseWriter, r *http.Request) {
	s.egressCAPut(w, r, s.egressEnvCA)
}
func (s *Server) hEgressEnvCAGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.egressCAGet(s.egressEnvCA))
}
func (s *Server) hEgressEnvCADelete(w http.ResponseWriter, r *http.Request) {
	s.egressCADelete(w, s.egressEnvCA)
}

func (s *Server) egressCAPut(w http.ResponseWriter, r *http.Request, m *egressCAManager) {
	var c api.EgressCAConfig
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxJSONBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			fail(w, badf("the CA has no field %s", name))
		} else {
			fail(w, badf("invalid JSON: %v", err))
		}
		return
	}
	st, err := m.put(c)
	if err != nil {
		egressCAFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) egressCAGet(m *egressCAManager) api.EgressCAStatus { return m.get() }

func (s *Server) egressCADelete(w http.ResponseWriter, m *egressCAManager) {
	st, err := m.remove()
	if err != nil {
		egressCAFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func egressCAFail(w http.ResponseWriter, err error) {
	var ns errCANoStore
	if errors.As(err, &ns) {
		writeErr(w, 409, api.CodeUnsupported, ns.msg)
		return
	}
	fail(w, err)
}

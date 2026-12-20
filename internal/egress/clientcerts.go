package egress

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
)

// Client certificates that the host presents upstream (cert-manager-plugin.md, "As built: phase 3"). An inspect rule may name one (`client_cert`);
// when the server of an inspected connection asks for a certificate, the host's TLS client presents it. The certificate and its private key act with
// a person's authority, so they are held by the daemon, like the values of the headers that rules add: in egress-clientcerts.json (0600), beside
// the rules and never in them, never in an API answer, an event, the audit log or a log line, and never in a machine. The key is written once
// (import) and read in one place only: the handshake with the upstream server (Lookup).

// ClientCertCaps is what an environment may hold.
const (
	maxClientCertsPerEnv = provapi.MaxClientCerts
	maxClientChain       = provapi.MaxClientChain
	clientCertsVersion   = 1
)

// ErrNoClientCert says that the environment has no client certificate of that name.
var ErrNoClientCert = errors.New("no such client certificate")

type clientCertRecord struct {
	Env     string    `json:"env"`
	Name    string    `json:"name"`
	Chain   [][]byte  `json:"chain"` // DER, the leaf first
	Key     []byte    `json:"key"`   // PKCS#8, DER
	AddedAt time.Time `json:"added_at"`
	By      string    `json:"by,omitempty"`

	leaf *x509.Certificate
	cert *tls.Certificate
}

type clientCertsFile struct {
	Version int                `json:"version"`
	Certs   []clientCertRecord `json:"certs"`
}

// ClientCerts holds the client certificates and keys that people imported.
type ClientCerts struct {
	mu   sync.Mutex
	path string
	m    map[string]*clientCertRecord // env/name
	// used is when each was last presented, and noted the UTC day a use was written to the audit log for a certificate and a host: memory only.
	used  map[string]time.Time
	noted map[string]string
}

func ccKey(env, name string) string { return env + "/" + name }

// OpenClientCerts reads the file at path (it need not exist). "" keeps nothing on disk (tests). A record that does not parse, or whose key does
// not match its certificate, is left out and reported; the others are kept.
func OpenClientCerts(path string) (*ClientCerts, error) {
	c := &ClientCerts{path: path, m: map[string]*clientCertRecord{}, used: map[string]time.Time{}, noted: map[string]string{}}
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	var f clientCertsFile
	if err := json.Unmarshal(b, &f); err != nil {
		_ = os.Rename(path, path+".damaged")
		// The error never carries the file's text.
		return c, fmt.Errorf("%s is damaged and was moved to %s.damaged", path, path)
	}
	if f.Version > clientCertsVersion {
		return c, fmt.Errorf("%s is from a newer version of the daemon (version %d)", path, f.Version)
	}
	var bad []string
	for i := range f.Certs {
		r := f.Certs[i]
		if err := r.load(); err != nil {
			bad = append(bad, r.Env+"/"+r.Name)
			continue
		}
		c.m[ccKey(r.Env, r.Name)] = &r
	}
	if len(bad) > 0 {
		return c, fmt.Errorf("%s: client certificate(s) %s could not be read and are left out", path, strings.Join(bad, ", "))
	}
	return c, nil
}

// load parses the DER of a record and checks that the key suits the certificate.
func (r *clientCertRecord) load() error {
	if len(r.Chain) == 0 {
		return errors.New("no certificate")
	}
	leaf, err := x509.ParseCertificate(r.Chain[0])
	if err != nil {
		return err
	}
	k, err := x509.ParsePKCS8PrivateKey(r.Key)
	if err != nil {
		return errors.New("the key can't be read")
	}
	signer, ok := k.(crypto.Signer)
	if !ok || !samePublic(leaf.PublicKey, signer.Public()) {
		return errors.New("the key does not match the certificate")
	}
	r.leaf = leaf
	r.cert = &tls.Certificate{Certificate: r.Chain, PrivateKey: signer, Leaf: leaf}
	return nil
}

func samePublic(a, b crypto.PublicKey) bool {
	e, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && e.Equal(b)
}

func (c *ClientCerts) saveLocked() error {
	if c.path == "" {
		return nil
	}
	f := clientCertsFile{Version: clientCertsVersion, Certs: []clientCertRecord{}}
	for _, r := range c.m {
		f.Certs = append(f.Certs, *r)
	}
	sort.Slice(f.Certs, func(i, j int) bool {
		return ccKey(f.Certs[i].Env, f.Certs[i].Name) < ccKey(f.Certs[j].Env, f.Certs[j].Name)
	})
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// Has says whether the environment has a certificate of that name.
func (c *ClientCerts) Has(env, name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.m[ccKey(env, name)]
	return ok
}

// Lookup is the one read of a key: the handshake with a server that asked for a certificate.
func (c *ClientCerts) Lookup(env, name string) (*tls.Certificate, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[ccKey(env, name)]
	if !ok {
		return nil, false
	}
	return r.cert, true
}

// put stores a parsed certificate under a name (replacing one); a new name over the environment's cap is refused.
func (c *ClientCerts) put(env, name string, p *parsedClientCert, by string, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := ccKey(env, name)
	old, had := c.m[k]
	if !had {
		n := 0
		for _, r := range c.m {
			if r.Env == env {
				n++
			}
		}
		if n >= maxClientCertsPerEnv {
			return &RefusedError{Code: CodeTooManyClientCerts, Why: fmt.Sprintf("environment %q has %d client certificates, the most there can be: remove one first", env, n)}
		}
	}
	c.m[k] = &clientCertRecord{Env: env, Name: name, Chain: p.chain, Key: p.keyDER, AddedAt: now.UTC(), By: by, leaf: p.leaf, cert: p.cert}
	if err := c.saveLocked(); err != nil {
		if had {
			c.m[k] = old
		} else {
			delete(c.m, k)
		}
		return fmt.Errorf("keep the client certificate: %w", err)
	}
	delete(c.used, k)
	return nil
}

// remove forgets a certificate and its key (and says whether it had it).
func (c *ClientCerts) remove(env, name string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := ccKey(env, name)
	old, had := c.m[k]
	if !had {
		return false, nil
	}
	delete(c.m, k)
	if err := c.saveLocked(); err != nil {
		c.m[k] = old
		return false, fmt.Errorf("remove the client certificate: %w", err)
	}
	delete(c.used, k)
	return true, nil
}

// dropEnv forgets every certificate of an environment that is gone.
func (c *ClientCerts) dropEnv(env string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, r := range c.m {
		if r.Env == env {
			delete(c.m, k)
			delete(c.used, k)
			n++
		}
	}
	for k := range c.noted {
		if strings.HasPrefix(k, env+"/") {
			delete(c.noted, k)
		}
	}
	if n > 0 {
		_ = c.saveLocked()
	}
	return n
}

// record is a copy of what the listing needs (never the key).
type clientCertView struct {
	rec      clientCertRecord
	lastUsed time.Time
}

func (c *ClientCerts) view(env, name string) (clientCertView, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[ccKey(env, name)]
	if !ok {
		return clientCertView{}, false
	}
	v := clientCertView{rec: *r, lastUsed: c.used[ccKey(env, name)]}
	v.rec.Key = nil
	return v, true
}

func (c *ClientCerts) views(env string) []clientCertView {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []clientCertView
	for k, r := range c.m {
		if r.Env == env {
			v := clientCertView{rec: *r, lastUsed: c.used[k]}
			v.rec.Key = nil
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rec.Name < out[j].rec.Name })
	return out
}

// markUsed notes that the certificate was presented to host, and says whether this is the first time today for that host (the audit log has one
// line for a certificate, a host and a UTC day).
func (c *ClientCerts) markUsed(env, name, host string, now time.Time) (first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := ccKey(env, name)
	c.used[k] = now.UTC()
	day := now.UTC().Format("2006-01-02")
	nk := k + "/" + host
	if c.noted[nk] == day {
		return false
	}
	if len(c.noted) > 2048 { // a flood of names must not make the map grow without end
		c.noted = map[string]string{}
	}
	c.noted[nk] = day
	return true
}

// ---- parsing what a person gave ----

type parsedClientCert struct {
	chain   [][]byte
	keyDER  []byte
	leaf    *x509.Certificate
	cert    *tls.Certificate
	keyType string
}

// parseClientCert checks a certificate chain and a private key, both PEM, as a client certificate: it returns what is kept, or a FieldError that
// names `certificate` or `private_key`. The key is never repeated in an error.
func parseClientCert(certPEM, keyPEM string, now time.Time) (*parsedClientCert, error) {
	var chain []*x509.Certificate
	rest := []byte(certPEM)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if strings.Contains(b.Type, "PRIVATE KEY") {
			return nil, fieldErr("certificate", "holds a private key: give the key in private_key, and only certificates here")
		}
		if b.Type != "CERTIFICATE" {
			return nil, fieldErr("certificate", fmt.Sprintf("holds a %q block: only CERTIFICATE blocks are taken", cleanLog(b.Type, 40)))
		}
		if len(chain) >= maxClientChain {
			return nil, fieldErr("certificate", fmt.Sprintf("has more than %d certificates: send the leaf and the intermediates it needs, not the whole store", maxClientChain))
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, fieldErr("certificate", fmt.Sprintf("certificate %d is not a valid X.509 certificate", len(chain)+1))
		}
		chain = append(chain, cert)
	}
	if len(chain) == 0 {
		return nil, fieldErr("certificate", "is not PEM (-----BEGIN CERTIFICATE-----): a PKCS#12 file (.p12, .pfx) is not taken; convert it with `openssl pkcs12 -in file.p12 -clcerts -nokeys -out cert.pem` and `openssl pkcs12 -in file.p12 -nocerts -nodes -out key.pem`")
	}
	leaf := chain[0]
	if leaf.IsCA {
		return nil, fieldErr("certificate", "the first certificate is a certificate authority: a client certificate is a leaf; put it first, and the certificates that issued it after")
	}
	if now.After(leaf.NotAfter) {
		return nil, fieldErr("certificate", "has expired on "+leaf.NotAfter.UTC().Format("2006-01-02"))
	}
	if len(leaf.ExtKeyUsage)+len(leaf.UnknownExtKeyUsage) > 0 {
		ok := false
		for _, u := range leaf.ExtKeyUsage {
			if u == x509.ExtKeyUsageClientAuth || u == x509.ExtKeyUsageAny {
				ok = true
			}
		}
		if !ok {
			return nil, fieldErr("certificate", "lists extended key usages that do not include clientAuth: a server would refuse it as a client certificate")
		}
	}
	if leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return nil, fieldErr("certificate", "its key usage does not include digitalSignature, which a TLS client needs")
	}
	for i := 1; i < len(chain); i++ {
		if now.After(chain[i].NotAfter) {
			return nil, fieldErr("certificate", fmt.Sprintf("certificate %d has expired on %s", i+1, chain[i].NotAfter.UTC().Format("2006-01-02")))
		}
		if err := chain[i-1].CheckSignatureFrom(chain[i]); err != nil {
			return nil, fieldErr("certificate", fmt.Sprintf("certificate %d did not issue certificate %d: the chain is the leaf first and then each certificate that issued the one before it", i+1, i))
		}
	}

	signer, err := parseClientKey(keyPEM)
	if err != nil {
		return nil, err
	}
	if !samePublic(leaf.PublicKey, signer.Public()) {
		return nil, fieldErr("private_key", "does not match the first certificate: its public key is another")
	}
	keyType, err := keyDescription(signer)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(signer)
	if err != nil {
		return nil, fieldErr("private_key", "can't be kept")
	}
	out := &parsedClientCert{leaf: leaf, keyDER: der, keyType: keyType}
	for _, c := range chain {
		out.chain = append(out.chain, c.Raw)
	}
	out.cert = &tls.Certificate{Certificate: out.chain, PrivateKey: signer, Leaf: leaf}
	return out, nil
}

// parseClientKey reads one unencrypted private key in PEM: PKCS#8, PKCS#1 (RSA) or SEC1 (EC).
func parseClientKey(keyPEM string) (crypto.Signer, error) {
	b, rest := pem.Decode([]byte(keyPEM))
	if b == nil {
		return nil, fieldErr("private_key", "is not PEM (-----BEGIN PRIVATE KEY-----): a PKCS#12 file (.p12, .pfx) is not taken; convert it with `openssl pkcs12 -in file.p12 -nocerts -nodes -out key.pem`")
	}
	if more, _ := pem.Decode(rest); more != nil {
		return nil, fieldErr("private_key", "holds more than one PEM block: send the one key that matches the certificate")
	}
	if b.Type == "ENCRYPTED PRIVATE KEY" || b.Headers["Proc-Type"] != "" || b.Headers["DEK-Info"] != "" {
		return nil, fieldErr("private_key", "is encrypted: the daemon keeps it in its own protected file and has no way to ask for a passphrase; decrypt it first (`openssl pkey -in key.pem -out key-plain.pem`)")
	}
	var k any
	var err error
	switch b.Type {
	case "PRIVATE KEY":
		k, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	case "RSA PRIVATE KEY":
		k, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		k, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		return nil, fieldErr("private_key", fmt.Sprintf("is a %q block: PRIVATE KEY (PKCS#8), RSA PRIVATE KEY (PKCS#1) and EC PRIVATE KEY (SEC1) are taken", cleanLog(b.Type, 40)))
	}
	if err != nil {
		return nil, fieldErr("private_key", "can't be read as a "+strings.ToLower(b.Type)) // no word of the error: it might quote the key's bytes
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, fieldErr("private_key", "is a kind of key that can't sign: ECDSA, RSA and Ed25519 keys are taken")
	}
	return s, nil
}

// keyDescription names the key's type and size, or refuses what a client certificate may not use.
func keyDescription(s crypto.Signer) (string, error) {
	switch k := s.(type) {
	case *ecdsa.PrivateKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return "ecdsa " + k.Curve.Params().Name, nil
		}
		return "", fieldErr("private_key", "is an ECDSA key on a curve that is not P-256, P-384 or P-521")
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return "", fieldErr("private_key", fmt.Sprintf("is an RSA key of %d bits: at least 2048 are taken", k.N.BitLen()))
		}
		return fmt.Sprintf("rsa %d", k.N.BitLen()), nil
	case ed25519.PrivateKey:
		return "ed25519", nil
	}
	return "", fieldErr("private_key", "is not an ECDSA, RSA or Ed25519 key")
}

// ---- the service's side ----

func (r *clientCertRecord) apiView(env string, lastUsed time.Time, now time.Time, rules []provapi.ClientCertRule, withPEM bool) provapi.ClientCert {
	leaf := r.leaf
	sum := sha256.Sum256(leaf.Raw)
	kt := ""
	switch k := leaf.PublicKey.(type) {
	case *ecdsa.PublicKey:
		kt = "ecdsa " + k.Curve.Params().Name
	case *rsa.PublicKey:
		kt = fmt.Sprintf("rsa %d", k.N.BitLen())
	case ed25519.PublicKey:
		kt = "ed25519"
	}
	out := provapi.ClientCert{Name: provapi.Name(r.Name), Environment: provapi.Name(env), Subject: cleanLog(leaf.Subject.String(), 300), Issuer: cleanLog(leaf.Issuer.String(), 300),
		Serial: leaf.SerialNumber.Text(16), Fingerprint: hex.EncodeToString(sum[:]), KeyType: kt, NotBefore: leaf.NotBefore.UTC(), NotAfter: leaf.NotAfter.UTC(), Chain: len(r.Chain),
		Expired: now.After(leaf.NotAfter), ExpiresSoon: leaf.NotAfter.Sub(now) < provapi.ClientCertWarning, Rules: rules, AddedAt: r.AddedAt, By: r.By}
	if out.Rules == nil {
		out.Rules = []provapi.ClientCertRule{}
	}
	if !lastUsed.IsZero() {
		t := lastUsed
		out.LastUsed = &t
	}
	if withPEM {
		var b strings.Builder
		for _, der := range r.Chain {
			_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
		}
		out.Certificate = b.String()
	}
	return out
}

func (s *Service) clientCertRules(env, name string) []provapi.ClientCertRule {
	var out []provapi.ClientCertRule
	for _, r := range s.policy.List(env) {
		if r.ClientCert == name {
			out = append(out, provapi.ClientCertRule{ID: r.ID, Host: r.Host, Machine: provapi.Name(r.Machine)})
		}
	}
	return out
}

// ClientCerts lists the environment's client certificates (never a key, no PEM), by name.
func (s *Service) ClientCerts(env string) []provapi.ClientCert {
	now := s.now()
	out := []provapi.ClientCert{}
	for _, v := range s.clients.views(env) {
		out = append(out, v.rec.apiView(env, v.lastUsed, now, s.clientCertRules(env, v.rec.Name), false))
	}
	return out
}

// ClientCert returns one, with its certificate chain in PEM (public).
func (s *Service) ClientCert(env, name string) (provapi.ClientCert, error) {
	v, ok := s.clients.view(env, name)
	if !ok {
		return provapi.ClientCert{}, ErrNoClientCert
	}
	return v.rec.apiView(env, v.lastUsed, s.now(), s.clientCertRules(env, name), true), nil
}

// ImportClientCert checks and keeps a certificate and its key under a name (replacing one of that name). The caller has checked who is asking.
func (s *Service) ImportClientCert(env string, req provapi.ClientCertRequest, by string) (provapi.ClientCert, error) {
	name := string(req.Name)
	if !provapi.ValidName(name) {
		return provapi.ClientCert{}, fieldErr("name", "is a name of letters, digits, `_`, `.` and `-`, up to 63 characters")
	}
	if len(req.Certificate) > provapi.MaxClientCertPEM {
		return provapi.ClientCert{}, fieldErr("certificate", fmt.Sprintf("is longer than %d bytes", provapi.MaxClientCertPEM))
	}
	if len(req.PrivateKey) > provapi.MaxClientKeyPEM {
		return provapi.ClientCert{}, fieldErr("private_key", fmt.Sprintf("is longer than %d bytes", provapi.MaxClientKeyPEM))
	}
	now := s.now()
	p, err := parseClientCert(req.Certificate, req.PrivateKey, now)
	if err != nil {
		return provapi.ClientCert{}, err
	}
	replaced := s.clients.Has(env, name)
	if err := s.clients.put(env, name, p, by, now); err != nil {
		return provapi.ClientCert{}, err
	}
	v, _ := s.clients.view(env, name)
	out := v.rec.apiView(env, v.lastUsed, now, s.clientCertRules(env, name), false)
	verb := "imported"
	if replaced {
		verb = "replaced"
	}
	s.audit.Change(env, "client_cert_import", name, "", by, provapi.OutcomeOK, fmt.Sprintf("client certificate %s %s: %s, %s key, ends %s, SHA-256 %s", name, verb, out.Subject, out.KeyType, out.NotAfter.Format("2006-01-02"), out.Fingerprint[:16]))
	s.rulesChanged()
	return out, nil
}

// DeleteClientCert removes a certificate and its key. Rules that name it refuse it unless force (then they keep the name, and their inspected
// connections are refused until a certificate of that name is imported). A name that is not there is not an error.
func (s *Service) DeleteClientCert(env, name string, force bool, by string) error {
	if !s.clients.Has(env, name) {
		return nil
	}
	rules := s.clientCertRules(env, name)
	if len(rules) > 0 && !force {
		var parts []string
		for i, r := range rules {
			if i == 5 {
				parts = append(parts, fmt.Sprintf("and %d more", len(rules)-5))
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%s)", cleanLog(r.Host, 80), r.ID))
		}
		return &RefusedError{Code: CodeClientCertInUse, Why: fmt.Sprintf("%d rule(s) present client certificate %s: %s. Change or remove them first, or remove the certificate anyway (their inspected connections are then refused until one of that name is imported)", len(rules), name, strings.Join(parts, ", "))}
	}
	ok, err := s.clients.remove(env, name)
	if err != nil {
		return err
	}
	if ok {
		detail := fmt.Sprintf("client certificate %s removed, and its key erased", name)
		if len(rules) > 0 {
			detail += fmt.Sprintf("; %d rule(s) still name it, and their inspected connections are refused", len(rules))
		}
		s.audit.Change(env, "client_cert_delete", name, "", by, provapi.OutcomeOK, detail)
		s.rulesChanged()
	}
	return nil
}

// clientCertUsed notes that the host presented a certificate to a server: when it was, and (once a day for each host) a line in the audit log. The
// line has the certificate's name and the start of its fingerprint, nothing else of it.
func (s *Service) clientCertUsed(env, machine, name, host string, port int) {
	now := s.now()
	if !s.clients.markUsed(env, name, host, now) {
		return
	}
	detail := "presented client certificate " + cleanLog(name, 63)
	if v, ok := s.clients.view(env, name); ok {
		sum := sha256.Sum256(v.rec.leaf.Raw)
		detail += " (SHA-256 " + hex.EncodeToString(sum[:8]) + ")"
	}
	s.audit.Note(Entry{Kind: LogClient, Env: env, Machine: machine, Destination: host, Port: port, Proto: "tcp", Detail: detail})
}

// clientCertName is the certificate that the rules that let a request through name (the first rule that names one), or "" for none.
func clientCertName(ok []Rule) string {
	for _, r := range ok {
		if r.ClientCert != "" {
			return r.ClientCert
		}
	}
	return ""
}

package egress_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/testtls"
)

// Client certificates that the host presents upstream (cert-manager-plugin.md, "As built: phase 3").

// peerLog is what a server that asks for client certificates saw.
type peerLog struct {
	mu    sync.Mutex
	names []string // the common name of the client certificate of each request ("" for none)
}

func (p *peerLog) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cn := ""
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			cn = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		p.mu.Lock()
		p.names = append(p.names, cn)
		p.mu.Unlock()
		fmt.Fprintf(w, "hello %q", cn)
	})
}

func (p *peerLog) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.names...)
}

// mtlsRig has two servers that ask for client certificates besides the rig's own api.example.org: mtls.example.org requires one that its CA issued,
// optional.example.org asks and goes on without one.
type mtlsRig struct {
	*irig
	ca       *testtls.CA
	required *peerLog
	optional *peerLog
	logs     *strings.Builder
}

type syncWriter struct {
	mu sync.Mutex
	b  *strings.Builder
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func newMTLSRig(t *testing.T) *mtlsRig {
	t.Helper()
	logs := &strings.Builder{}
	lg := slog.New(slog.NewTextHandler(&syncWriter{b: logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := newIRig(t, true, func(o *egress.Options) { o.Log = lg })
	m := &mtlsRig{irig: r, ca: testtls.NewCA(t, "wei test client CA"), required: &peerLog{}, optional: &peerLog{}, logs: logs}
	for _, s := range []struct {
		name, addr string
		auth       tls.ClientAuthType
		log        *peerLog
	}{{"mtls.example.org", "8.8.8.8", tls.RequireAndVerifyClientCert, m.required}, {"optional.example.org", "8.8.9.9", tls.VerifyClientCertIfGiven, m.optional}} {
		cert := testtls.Cert(t, s.name)
		leaf, _ := x509.ParseCertificate(cert.Certificate[0])
		r.roots.AddCert(leaf)
		r.net.Name(s.name, s.addr)
		r.net.HTTPSClientAuth(s.addr, 443, cert, m.ca.Pool, s.auth, s.log.handler())
	}
	return m
}

func (m *mtlsRig) importCert(name string, o testtls.ClientOpts, ca *testtls.CA) (provapi.ClientCert, testtls.ClientCert) {
	m.t.Helper()
	if ca == nil {
		ca = m.ca
	}
	if o.Lifetime == 0 {
		o.Lifetime = 90 * 24 * time.Hour
	}
	c := ca.Issue(m.t, o)
	got, err := m.svc.ImportClientCert("e", provapi.ClientCertRequest{Name: provapi.Name(name), Certificate: c.CertPEM, PrivateKey: c.KeyPEM}, "test")
	if err != nil {
		m.t.Fatal(err)
	}
	return got, c
}

func fieldOf(err error) string {
	var fe *egress.FieldError
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestAClientCertificateIsPresentedByTheRuleThatNamesItAndOnlyWhenTheServerAsks(t *testing.T) {
	m := newMTLSRig(t)
	info, _ := m.importCert("corp", testtls.ClientOpts{Name: "corp-client"}, nil)
	if info.Name != "corp" || info.Subject == "" || info.Fingerprint == "" || info.Chain != 1 || info.Expired || info.ExpiresSoon || info.LastUsed != nil {
		t.Fatalf("%+v", info)
	}
	// Two rules for two servers: the one for mtls names the certificate, the one for optional (which asks, and goes on without) names none.
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: "corp"})
	m.inspectRule(provapi.EgressRuleRequest{Host: "optional.example.org"})
	m.inspectRule(provapi.EgressRuleRequest{Host: "api.example.org", ClientCert: "corp"}) // a server that never asks
	c := m.client()
	st, body, _ := read(t, c, "GET", "https://mtls.example.org/x", nil)
	if st != 200 || body != `hello "corp-client"` {
		t.Fatalf("%d %q", st, body)
	}
	if st, body, _ = read(t, c, "GET", "https://optional.example.org/x", nil); st != 200 || body != `hello ""` {
		t.Fatalf("a rule that names no certificate presented one: %d %q", st, body)
	}
	if st, _, _ = read(t, c, "GET", "https://api.example.org/x", nil); st != 200 {
		t.Fatalf("%d", st)
	}
	if got := m.optional.seen(); len(got) != 1 || got[0] != "" {
		t.Fatalf("the optional server saw %q", got)
	}
	// The certificate was presented once, to the server that asked: it is the last use, and one line of the audit log says so.
	certs := m.svc.ClientCerts("e")
	if len(certs) != 1 || certs[0].LastUsed == nil || len(certs[0].Rules) != 2 {
		t.Fatalf("%+v", certs)
	}
	read(t, c, "GET", "https://mtls.example.org/y", nil)
	read(t, c, "GET", "https://mtls.example.org/z", nil)
	n := 0
	for _, e := range m.svc.Log("e", time.Time{}, 500) {
		if e.Kind == egress.LogClient {
			n++
			if e.Destination != "mtls.example.org" || !strings.Contains(e.Detail, "corp") || strings.Contains(e.Detail, "PRIVATE") {
				t.Errorf("%+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d audit lines for the certificate, want one for a host and a day", n)
	}
}

func TestAServerThatRefusesTheClientCertificateIsAReadableBadGatewayAndAnAuditLine(t *testing.T) {
	m := newMTLSRig(t)
	other := testtls.NewCA(t, "another CA")
	m.importCert("wrong", testtls.ClientOpts{Name: "stranger"}, other)
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: "wrong"})
	m.inspectRule(provapi.EgressRuleRequest{Host: "optional.example.org", ClientCert: "wrong"})
	c := m.client()
	st, body, _ := read(t, c, "GET", "https://mtls.example.org/x", nil)
	if st != http.StatusBadGateway || !strings.Contains(body, "did not accept the client certificate wrong") {
		t.Fatalf("%d %q", st, body)
	}
	if got := m.required.seen(); len(got) != 0 {
		t.Fatalf("the server went on with %q", got)
	}
	waitFor(t, "an audit line about the refused certificate", func() bool {
		for _, e := range m.svc.Log("e", time.Time{}, 500) {
			if e.Kind == egress.LogRestrict && strings.Contains(e.Detail, "did not accept the client certificate wrong") {
				return true
			}
		}
		return false
	})
}

func TestAServerThatAsksAndARuleThatNamesNoCertificateSaysSo(t *testing.T) {
	m := newMTLSRig(t)
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org"})
	st, body, _ := read(t, m.client(), "GET", "https://mtls.example.org/x", nil)
	if st != http.StatusBadGateway || !strings.Contains(body, "asked for a client certificate") || !strings.Contains(body, "client_cert") {
		t.Fatalf("%d %q", st, body)
	}
}

func TestACertificateThatIsNotImportedRefusesTheRulesConnectionsUntilItIs(t *testing.T) {
	m := newMTLSRig(t)
	// From the API a rule must name a certificate that exists, naming the field.
	_, err := m.svc.AddRule("e", provapi.EgressRuleRequest{Host: "mtls.example.org", Ports: []int{443}, Inspect: true, ClientCert: "later"}, "test")
	var re *egress.RefusedError
	if !errors.As(err, &re) || re.Code != provapi.CodeNoSuchClientCert || re.Field != "client_cert" {
		t.Fatalf("%v", err)
	}
	// A Vagrantfile names what it needs, and a person imports it: the rule is kept, and says so.
	errs := m.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{"web": {{Host: "mtls.example.org", Ports: []int{443}, Inspect: true, ClientCert: "later"}}}, nil)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	rules := m.svc.Rules("e")
	if len(rules) != 1 || rules[0].ClientCert != "later" || !rules[0].ClientCertMissing {
		t.Fatalf("%+v", rules)
	}
	m.waitInspection("ok")
	c := m.client()
	st, body, h := read(t, c, "GET", "https://mtls.example.org/x", nil)
	if st != http.StatusServiceUnavailable || h.Get("X-Wei-Egress") != "client_cert_missing" || !strings.Contains(body, "later") || !strings.Contains(body, "not imported") {
		t.Fatalf("%d %v %q", st, h, body)
	}
	if len(m.required.seen()) != 0 {
		t.Fatal("the request went to the server without the certificate")
	}
	m.importCert("later", testtls.ClientOpts{Name: "late-client"}, nil)
	if rules = m.svc.Rules("e"); rules[0].ClientCertMissing {
		t.Fatalf("%+v", rules)
	}
	if st, body, _ = read(t, c, "GET", "https://mtls.example.org/x", nil); st != 200 || body != `hello "late-client"` {
		t.Fatalf("%d %q", st, body)
	}
}

func TestRemovingACertificateThatRulesUseIsRefusedUnlessForced(t *testing.T) {
	m := newMTLSRig(t)
	m.importCert("corp", testtls.ClientOpts{}, nil)
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: "corp"})
	err := m.svc.DeleteClientCert("e", "corp", false, "test")
	var re *egress.RefusedError
	if !errors.As(err, &re) || re.Code != provapi.CodeClientCertInUse || !strings.Contains(re.Why, "mtls.example.org") {
		t.Fatalf("%v", err)
	}
	if len(m.svc.ClientCerts("e")) != 1 {
		t.Fatal("it was removed")
	}
	if err := m.svc.DeleteClientCert("e", "corp", true, "test"); err != nil {
		t.Fatal(err)
	}
	rules := m.svc.Rules("e")
	if len(m.svc.ClientCerts("e")) != 0 || len(rules) != 1 || rules[0].ClientCert != "corp" || !rules[0].ClientCertMissing {
		t.Fatalf("%+v %+v", m.svc.ClientCerts("e"), rules)
	}
	// A name that is not there is not an error, and a name that no rule uses goes without force.
	if err := m.svc.DeleteClientCert("e", "corp", false, "test"); err != nil {
		t.Fatal(err)
	}
	m.importCert("spare", testtls.ClientOpts{}, nil)
	if err := m.svc.DeleteClientCert("e", "spare", false, "test"); err != nil || len(m.svc.ClientCerts("e")) != 0 {
		t.Fatal(err)
	}
}

func TestOnConnectionKeepsTheIdentityItWasMadeWith(t *testing.T) {
	m := newMTLSRig(t)
	m.importCert("corp", testtls.ClientOpts{Name: "corp-client"}, nil)
	// Two rules for one name whose paths differ: /a presents the certificate, /b none. A kept-alive connection was authenticated by the first
	// request's rule, so the second may not go over it.
	m.inspectRule(provapi.EgressRuleRequest{Host: "optional.example.org", PathPrefixes: []string{"/a"}, ClientCert: "corp"})
	m.inspectRule(provapi.EgressRuleRequest{Host: "optional.example.org", PathPrefixes: []string{"/b"}})
	c := m.client()
	if st, body, _ := read(t, c, "GET", "https://optional.example.org/a", nil); st != 200 || body != `hello "corp-client"` {
		t.Fatalf("%d %q", st, body)
	}
	if st, body, h := read(t, c, "GET", "https://optional.example.org/b", nil); st != http.StatusMisdirectedRequest || !strings.Contains(body, "another client certificate") || h.Get("X-Wei-Egress") != "denied" {
		t.Fatalf("a request of the rule that names no certificate went over the connection that was made with one: %d %q", st, body)
	}
	// The refusal ended that connection: the same request on a new one is made as the rule that allows it says, with no certificate.
	if st, body, _ := read(t, c, "GET", "https://optional.example.org/b", nil); st != 200 || body != `hello ""` {
		t.Fatalf("%d %q", st, body)
	}
	if got := m.optional.seen(); len(got) != 2 || got[0] != "corp-client" || got[1] != "" {
		t.Fatalf("%q", got)
	}
}

func TestTheKeyOfAClientCertificateIsWriteOnly(t *testing.T) {
	m := newMTLSRig(t)
	c := m.ca.Issue(t, testtls.ClientOpts{Name: "secret-client"})
	b, _ := pem.Decode([]byte(c.KeyPEM))
	body := base64.StdEncoding.EncodeToString(b.Bytes)
	// Anything that holds a long enough run of the key's base64 holds the key.
	needle := body[20:60]
	if _, err := m.svc.ImportClientCert("e", provapi.ClientCertRequest{Name: "corp", Certificate: c.CertPEM, PrivateKey: c.KeyPEM}, "test"); err != nil {
		t.Fatal(err)
	}
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: "corp"})
	// The key is used, and a refusal and a replacement happen, before everything is looked at.
	read(t, m.client(), "GET", "https://mtls.example.org/x", nil)
	_, _ = m.svc.ImportClientCert("e", provapi.ClientCertRequest{Name: "corp", Certificate: c.CertPEM, PrivateKey: strings.Replace(c.KeyPEM, "PRIVATE KEY", "ENCRYPTED PRIVATE KEY", 2)}, "test")
	one, err := m.svc.ClientCert("e", "corp")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]any{"list": m.svc.ClientCerts("e"), "one": one, "rules": m.svc.Rules("e"), "environment": m.svc.Environment("e"), "overview": m.svc.Overview(),
		"log": m.svc.Log("e", time.Time{}, 500), "pending": m.svc.PendingOf("e"), "ca": m.svc.CA("e")}
	for name, v := range sources {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), needle) || strings.Contains(string(raw), "PRIVATE KEY") {
			t.Errorf("%s has the key: %s", name, raw)
		}
	}
	if !strings.Contains(one.Certificate, "BEGIN CERTIFICATE") {
		t.Fatalf("the certificate (public) is not there to download: %+v", one)
	}
	if s := m.logs.String(); strings.Contains(s, needle) || strings.Contains(s, "PRIVATE KEY") {
		t.Errorf("the daemon's log has the key: %s", s)
	}
	m.svc.Close() // writes what is waiting
	_ = filepath.WalkDir(m.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, _ := os.ReadFile(p)
		has := strings.Contains(string(raw), needle)
		if filepath.Base(p) == "egress-clientcerts.json" {
			if !has {
				t.Errorf("the key is not in %s", p)
			}
			if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
				t.Errorf("%s is %v", p, st.Mode())
			}
		} else if has {
			t.Errorf("the key is in %s", p)
		}
		return nil
	})
	_ = filepath.WalkDir(m.guest.Root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if raw, _ := os.ReadFile(p); strings.Contains(string(raw), needle) {
				t.Errorf("the key reached the machine: %s", p)
			}
		}
		return nil
	})
	// A restart of the daemon keeps it, an environment that is gone takes it away.
	s2, err := egress.OpenClientCerts(filepath.Join(m.dir, "egress-clientcerts.json"))
	if err != nil || !s2.Has("e", "corp") {
		t.Fatalf("%v", err)
	}
	if _, ok := s2.Lookup("e", "corp"); !ok {
		t.Fatal("the key can't be read after a restart")
	}
}

func TestAnEnvironmentThatIsGoneTakesItsClientCertificatesWithIt(t *testing.T) {
	m := newMTLSRig(t)
	m.importCert("corp", testtls.ClientOpts{}, nil)
	m.svc.ForgetEnvironment("e")
	m.svc.Close()
	raw, _ := os.ReadFile(filepath.Join(m.dir, "egress-clientcerts.json"))
	if strings.Contains(string(raw), "corp") || strings.Contains(string(raw), "\"key\": \"M") {
		t.Fatalf("%s", raw)
	}
}

func TestClientCertificatesAreCheckedFieldByField(t *testing.T) {
	m := newMTLSRig(t)
	good := m.ca.Issue(t, testtls.ClientOpts{})
	other := m.ca.Issue(t, testtls.ClientOpts{})
	enc := strings.Replace(strings.Replace(good.KeyPEM, "BEGIN PRIVATE KEY", "BEGIN ENCRYPTED PRIVATE KEY", 1), "END PRIVATE KEY", "END ENCRYPTED PRIVATE KEY", 1)
	legacyEnc := "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF0123456789ABCDEF\n\nAAAA\n-----END RSA PRIVATE KEY-----\n"
	chain := func(cs ...testtls.ClientCert) string {
		var b strings.Builder
		for _, c := range cs {
			b.WriteString(c.CertPEM)
		}
		return b.String()
	}
	ca := m.ca.Issue(t, testtls.ClientOpts{IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature})
	for _, c := range []struct {
		what        string
		name        string
		cert, key   string
		field       string
		mustContain string
	}{
		{"a bad name", "no way", good.CertPEM, good.KeyPEM, "name", ""},
		{"no certificate", "x", "", good.KeyPEM, "certificate", "PKCS#12"},
		{"junk for a certificate (a PKCS#12 file, say)", "x", "PK\x03\x04binary", good.KeyPEM, "certificate", "PKCS#12"},
		{"the key as the certificate", "x", good.KeyPEM, good.KeyPEM, "certificate", "private key"},
		{"a CA as the leaf", "x", ca.CertPEM, ca.KeyPEM, "certificate", "certificate authority"},
		{"an expired certificate", "x", m.ca.Issue(t, testtls.ClientOpts{Expired: true}).CertPEM, good.KeyPEM, "certificate", "expired"},
		{"a server-only certificate", "x", m.ca.Issue(t, testtls.ClientOpts{EKU: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}).CertPEM, good.KeyPEM, "certificate", "clientAuth"},
		{"a certificate that cannot sign", "x", m.ca.Issue(t, testtls.ClientOpts{KeyUsage: x509.KeyUsageKeyEncipherment}).CertPEM, good.KeyPEM, "certificate", "digitalSignature"},
		{"a chain that does not link", "x", chain(good, other), good.KeyPEM, "certificate", "did not issue"},
		{"too many certificates", "x", strings.Repeat(good.CertPEM, 9), good.KeyPEM, "certificate", "more than 8"},
		{"no key", "x", good.CertPEM, "", "private_key", "PKCS#12"},
		{"an encrypted key", "x", good.CertPEM, enc, "private_key", "encrypted"},
		{"an old style encrypted key", "x", good.CertPEM, legacyEnc, "private_key", "encrypted"},
		{"a certificate as the key", "x", good.CertPEM, good.CertPEM, "private_key", "CERTIFICATE"},
		{"two keys", "x", good.CertPEM, good.KeyPEM + other.KeyPEM, "private_key", "more than one"},
		{"a key that does not match", "x", good.CertPEM, other.KeyPEM, "private_key", "does not match"},
		{"a small RSA key", "x", m.ca.Issue(t, testtls.ClientOpts{Key: "rsa1024"}).CertPEM, m.ca.Issue(t, testtls.ClientOpts{Key: "rsa1024"}).KeyPEM, "private_key", ""},
		{"a damaged key", "x", good.CertPEM, "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n", "private_key", "can't be read"},
	} {
		_, err := m.svc.ImportClientCert("e", provapi.ClientCertRequest{Name: provapi.Name(c.name), Certificate: c.cert, PrivateKey: c.key}, "test")
		if err == nil {
			t.Errorf("%s: taken", c.what)
			continue
		}
		if fieldOf(err) != c.field || !strings.Contains(err.Error(), c.mustContain) {
			t.Errorf("%s: %v (field %q)", c.what, err, fieldOf(err))
		}
		if strings.Contains(err.Error(), "AAAA") || strings.Contains(err.Error(), "PK\x03") {
			t.Errorf("%s: the error repeats what was sent: %v", c.what, err)
		}
	}
	if n := len(m.svc.ClientCerts("e")); n != 0 {
		t.Fatalf("%d were kept after the refusals", n)
	}
}

func TestEveryKindOfKeyAPersonHasIsTaken(t *testing.T) {
	m := newMTLSRig(t)
	for i, o := range []testtls.ClientOpts{{}, {Format: "sec1"}, {Key: "ecdsa384"}, {Key: "rsa"}, {Key: "rsa", Format: "pkcs1"}, {Key: "ed25519"}} {
		name := fmt.Sprintf("k%d", i)
		info, c := m.importCert(name, o, nil)
		if info.KeyType == "" || info.Serial != c.Leaf.SerialNumber.Text(16) {
			t.Errorf("%+v", info)
		}
		// A certificate (and key) can be used by a client: the host's TLS stack takes it.
		m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: provapi.Name(name)})
		if st, body, _ := read(t, m.client(), "GET", "https://mtls.example.org/x", nil); st != 200 || body != `hello "wei-client"` {
			t.Errorf("%s: %d %q", name, st, body)
		}
		for _, r := range m.svc.Rules("e") {
			_ = m.svc.DeleteRule("e", r.ID, "test")
		}
	}
}

func TestAnIntermediateComesWithTheLeafAndTheServerGetsTheChain(t *testing.T) {
	m := newMTLSRig(t)
	inter := m.ca.Sub(t, "intermediate")
	leaf := inter.Issue(t, testtls.ClientOpts{Name: "deep-client"})
	// The server trusts only the root: it accepts the leaf because the host sends the intermediate with it.
	info, err := m.svc.ImportClientCert("e", provapi.ClientCertRequest{Name: "deep", Certificate: leaf.CertPEM + inter.PEM, PrivateKey: leaf.KeyPEM}, "test")
	if err != nil || info.Chain != 2 {
		t.Fatalf("%v %+v", err, info)
	}
	m.inspectRule(provapi.EgressRuleRequest{Host: "mtls.example.org", ClientCert: "deep"})
	if st, body, _ := read(t, m.client(), "GET", "https://mtls.example.org/x", nil); st != 200 || body != `hello "deep-client"` {
		t.Fatalf("%d %q", st, body)
	}
	one, _ := m.svc.ClientCert("e", "deep")
	if strings.Count(one.Certificate, "BEGIN CERTIFICATE") != 2 {
		t.Fatalf("%s", one.Certificate)
	}
}

func TestExpiryWithinTwoWeeksIsAWarning(t *testing.T) {
	m := newMTLSRig(t)
	soon, _ := m.importCert("soon", testtls.ClientOpts{Lifetime: 5 * 24 * time.Hour}, nil)
	fresh, _ := m.importCert("fresh", testtls.ClientOpts{Lifetime: 90 * 24 * time.Hour}, nil)
	if !soon.ExpiresSoon || soon.Expired || fresh.ExpiresSoon || fresh.Expired {
		t.Fatalf("%+v %+v", soon, fresh)
	}
}

func TestASpecRuleNamesACertificateAndNeverCarriesOne(t *testing.T) {
	// The spec's rule has a name and nothing else of a certificate: no member for a key, a PEM or a PKCS#12 (the API refuses unknown fields).
	b, _ := json.Marshal(provapi.EgressRuleSpec{Host: "h", Inspect: true, ClientCert: "corp"})
	if !strings.Contains(string(b), `"client_cert":"corp"`) {
		t.Fatalf("%s", b)
	}
	for _, field := range []string{"key", "pem", "pkcs12", "private_key", "certificate"} {
		spec := `{"machines":[{"name":"web","box":"x","egress":{"isolation":"alone","allow":[{"host":"h.example.org","inspect":true,"client_cert":"corp","` + field + `":"x"}]}}]}`
		_, errs := provapi.DecodeEnvironmentSpec([]byte(spec), provapi.SpecOptions{})
		if len(errs) == 0 || !strings.Contains(errs[0].Pointer+errs[0].Reason, field) {
			t.Errorf("%s: %+v", field, errs)
		}
	}
	// A name without inspect is refused where it is.
	spec := `{"machines":[{"name":"web","box":"x","egress":{"isolation":"alone","allow":[{"host":"h.example.org","client_cert":"corp"}]}}]}`
	_, errs := provapi.DecodeEnvironmentSpec([]byte(spec), provapi.SpecOptions{})
	if len(errs) != 1 || !strings.HasSuffix(errs[0].Pointer, "/client_cert") {
		t.Fatalf("%+v", errs)
	}
	var _ io.Reader
}

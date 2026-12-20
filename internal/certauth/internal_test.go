package certauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func csrFor(t *testing.T, tmpl *x509.CertificateRequest) (string, *ecdsa.PrivateKey) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})), k
}

func wantRefusal(t *testing.T, err error, field string) *Refusal {
	t.Helper()
	var ref *Refusal
	if !errors.As(err, &ref) {
		t.Fatalf("want a refusal naming %q, got %v", field, err)
	}
	if !strings.HasPrefix(ref.Field, field) {
		t.Fatalf("the refusal names %q, want %q (%s)", ref.Field, field, ref.Why)
	}
	return ref
}

func parsePEM(t *testing.T, s string) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		t.Fatal("not PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// verify checks a chain from the root the authority serves, for a name (or an address) and a use.
func verify(t *testing.T, a *Authority, c *x509.Certificate, chain string, dns string, use x509.ExtKeyUsage) error {
	t.Helper()
	info, err := a.Info(a.Env(), false)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsePEM(t, info.EnvCA.PEM))
	inter := x509.NewCertPool()
	if chain != "" {
		inter.AddCert(parsePEM(t, chain))
	}
	_, err = c.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: dns, KeyUsages: []x509.ExtKeyUsage{use}, CurrentTime: a.now()})
	return err
}

func granted(t *testing.T, a *Authority, env, machine string, names ...string) {
	t.Helper()
	if _, err := a.SetGrant(env, GrantSet{Machine: machine, Names: names, Source: api.CertSourcePerson, By: "person (test)"}); err != nil {
		t.Fatal(err)
	}
}

func TestTheInternalIssuerIsConstrainedToTheZoneAndThePeersRange(t *testing.T) {
	a, _, _ := newAuth(t)
	info, err := a.Info("shop", true)
	if err != nil {
		t.Fatal(err)
	}
	c := parsePEM(t, info.Internal.PEM)
	if !c.IsCA || !c.MaxPathLenZero || c.MaxPathLen != 0 {
		t.Fatalf("the internal issuer signs leaves only: %+v", c)
	}
	if len(c.PermittedDNSDomains) != 1 || c.PermittedDNSDomains[0] != ZoneOf("shop") || !c.PermittedDNSDomainsCritical {
		t.Fatalf("permitted DNS: %v critical %v", c.PermittedDNSDomains, c.PermittedDNSDomainsCritical)
	}
	if len(c.PermittedIPRanges) != 1 || c.PermittedIPRanges[0].String() != PeerRange("shop").String() {
		t.Fatalf("permitted IP: %v", c.PermittedIPRanges)
	}
	if len(c.ExtKeyUsage) != 2 || c.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || c.ExtKeyUsage[1] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("a use of serverAuth and clientAuth: %v", c.ExtKeyUsage)
	}
	// The inspection issuer excludes both what the internal issuer permits.
	i := parsePEM(t, info.Issuer.PEM)
	if len(i.ExcludedDNSDomains) != 1 || i.ExcludedDNSDomains[0] != ZoneOf("shop") || len(i.ExcludedIPRanges) != 1 || i.ExcludedIPRanges[0].String() != PeerRange("shop").String() {
		t.Fatalf("the inspection issuer excludes the zone and the range: %v %v", i.ExcludedDNSDomains, i.ExcludedIPRanges)
	}
	if info.PeerRange != PeerRange("shop").String() {
		t.Fatalf("the range: %q", info.PeerRange)
	}
}

func TestAMachineGetsACertificateForItsOwnNameAndItVerifiesAgainstTheRoot(t *testing.T) {
	a, c, _ := newAuth(t)
	granted(t, a, "shop", "web")
	csr, key := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop"), "admin.web." + ZoneOf("shop")}})
	res, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	leaf := parsePEM(t, res.Certificate)
	if !leaf.PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) {
		t.Fatal("the certificate is for another key than the request's")
	}
	if res.PrivateKey != "" {
		t.Fatal("a machine's key is never in the answer")
	}
	for _, n := range []string{"web." + ZoneOf("shop"), "admin.web." + ZoneOf("shop")} {
		if err := verify(t, a, leaf, res.Chain, n, x509.ExtKeyUsageServerAuth); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if err := verify(t, a, leaf, res.Chain, "web."+ZoneOf("shop"), x509.ExtKeyUsageClientAuth); err == nil {
		t.Fatal("a certificate that did not ask for client authentication is not one")
	}
	if got := leaf.NotAfter.Sub(c.t); got != 7*24*time.Hour {
		t.Fatalf("the default lifetime is a week: %v", got)
	}
	if leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 {
		t.Fatal("never a CA")
	}
	if len(leaf.EmailAddresses)+len(leaf.URIs) != 0 {
		t.Fatal("names only")
	}
	// The log has the line, and the record holds it.
	e := a.Log().Read(Filter{Kind: KindInternal})
	if len(e) != 1 || e[0].Machine != "web" || e[0].Serial != res.Serial || e[0].By != "agent" || len(e[0].Names) != 2 {
		t.Fatalf("log: %+v", e)
	}
	live, revoked := a.InternalCount()
	if live != 1 || revoked != 0 {
		t.Fatal(live, revoked)
	}
}

func TestForgedRequestsAreRefusedNamingTheField(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web", "api")
	granted(t, a, "shop", "db")
	zone := ZoneOf("shop")
	good := func(t *testing.T, names ...string) string {
		s, _ := csrFor(t, &x509.CertificateRequest{DNSNames: names})
		return s
	}
	asWeb := func(csr string) error {
		_, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
		return err
	}
	for _, c := range []struct {
		what  string
		csr   string
		field string
	}{
		{"a public name", good(t, "example.com"), "csr/dns_names/0"},
		{"a public name among good ones", good(t, "web."+zone, "www.example.com"), "csr/dns_names/1"},
		{"another machine's name", good(t, "db."+zone), "csr/dns_names/0"},
		{"under another machine's name", good(t, "x.db."+zone), "csr/dns_names/0"},
		{"the zone itself", good(t, zone), "csr/dns_names/0"},
		{"another environment's zone", good(t, "web."+ZoneOf("other")), "csr/dns_names/0"},
		{"an address outside the peers range", func() string {
			s, _ := csrFor(t, &x509.CertificateRequest{IPAddresses: []net.IP{net.ParseIP("203.0.113.9")}})
			return s
		}(), "csr/dns_names/0"},
		{"an address in the range that no grant names", func() string {
			ip := PeerRange("shop").Addr().Next().Next()
			s, _ := csrFor(t, &x509.CertificateRequest{IPAddresses: []net.IP{ip.AsSlice()}})
			return s
		}(), "csr/dns_names/0"},
		{"an email address", func() string {
			s, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}, EmailAddresses: []string{"a@b.example"}})
			return s
		}(), "csr/email_addresses"},
		{"a URI", func() string {
			s, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}, URIs: nil})
			return s
		}(), ""},
		{"no name at all", good(t), "csr/dns_names"},
		{"a wildcard", good(t, "*.web."+zone), "csr/dns_names"},
		{"nothing PEM", "not a request", "csr"},
		{"a certificate where a request is wanted", func() string {
			return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}}))
		}(), "csr"},
	} {
		t.Run(c.what, func(t *testing.T) {
			err := asWeb(c.csr)
			if c.field == "" {
				if err != nil {
					t.Fatalf("a request with no URI is fine: %v", err)
				}
				return
			}
			wantRefusal(t, err, c.field)
		})
	}

	ext := func(id asn1.ObjectIdentifier, val any) pkix.Extension {
		v, err := asn1.Marshal(val)
		if err != nil {
			t.Fatal(err)
		}
		return pkix.Extension{Id: id, Value: v}
	}
	type bc struct {
		IsCA bool `asn1:"optional"`
	}
	for _, c := range []struct {
		what  string
		ext   pkix.Extension
		field string
	}{
		{"it asks to be a CA", ext(oidBasic, bc{IsCA: true}), "csr/basic_constraints"},
		{"it asks to sign certificates", ext(oidKeyUsage, asn1.BitString{Bytes: []byte{0x04}, BitLength: 6}), "csr/key_usage"},
		{"it asks for code signing", ext(oidExtKeyUsage, []asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 3}}), "csr/ext_key_usage"},
		{"it asks for any use", ext(oidExtKeyUsage, []asn1.ObjectIdentifier{{2, 5, 29, 37, 0}}), "csr/ext_key_usage"},
		{"it asks for name constraints", pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 30}, Value: []byte{0x30, 0}}, "csr/extensions"},
	} {
		t.Run(c.what, func(t *testing.T) {
			s, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}, ExtraExtensions: []pkix.Extension{c.ext}})
			wantRefusal(t, asWeb(s), c.field)
		})
	}
	t.Run("a request whose signature is not its key's", func(t *testing.T) {
		s := good(t, "web."+zone)
		b, _ := pem.Decode([]byte(s))
		b.Bytes[len(b.Bytes)-3] ^= 0xff
		wantRefusal(t, asWeb(string(pem.EncodeToMemory(b))), "csr")
	})
	t.Run("a key that is too small", func(t *testing.T) {
		wantRefusal(t, asWeb(rsaCSR(t, 1024, "web."+zone)), "csr/public_key")
	})
	// What is allowed.
	for _, n := range []string{"web." + zone, "x.y.web." + zone, "api." + zone} {
		if err := asWeb(good(t, n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if err := asWeb(rsaCSR(t, 2048, "web."+zone)); err != nil {
		t.Errorf("rsa: %v", err)
	}
	// Nothing was issued for a refused request.
	for _, e := range a.Log().Read(Filter{Kind: KindInternal}) {
		for _, n := range e.Names {
			if n == "example.com" || n == "www.example.com" || strings.HasPrefix(n, "db.") {
				t.Errorf("logged a refused name: %v", e)
			}
		}
	}
}

func TestAMachineWithoutAGrantGetsNothing(t *testing.T) {
	a, _, _ := newAuth(t)
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	_, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	wantRefusal(t, err, "machine")
	if a.envRoot != nil {
		t.Fatal("a refused machine does not make an authority")
	}
	// A machine whose name is not a label owns no name of its own, and has what its grant adds.
	granted(t, a, "shop", "Web_1", "web1")
	csr, _ = csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web_1." + ZoneOf("shop")}})
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "Web_1", CSR: csr, By: api.CertByAgent})
	wantRefusal(t, err, "csr/dns_names/0")
	csr, _ = csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web1." + ZoneOf("shop")}})
	if _, err = a.IssueInternal("shop", InternalRequest{Machine: "Web_1", CSR: csr, By: api.CertByAgent}); err != nil {
		t.Fatal(err)
	}
}

func TestEachIssuerCannotSignWhatBelongsToTheOther(t *testing.T) {
	a, _, _ := newAuth(t)
	if _, err := a.Info("shop", true); err != nil {
		t.Fatal(err)
	}
	zone := ZoneOf("shop")
	peer := PeerRange("shop").Addr().Next().Next()
	mint := func(p *pair, dns string, ip net.IP) *x509.Certificate {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{SerialNumber: randBig(t), Subject: pkix.Name{CommonName: "x"}, NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
		if dns != "" {
			tmpl.DNSNames = []string{dns}
		}
		if ip != nil {
			tmpl.IPAddresses = []net.IP{ip}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, p.cert, &k.PublicKey, p.key)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c
	}
	cases := []struct {
		what   string
		issuer *pair
		dns    string
		ip     net.IP
		ok     bool
	}{
		{"the internal issuer signs a name of the zone", a.internal, "web." + zone, nil, true},
		{"the internal issuer signs an address of the range", a.internal, "", peer.AsSlice(), true},
		{"the internal issuer signs a public name", a.internal, "example.com", nil, false},
		{"the internal issuer signs another environment's zone", a.internal, "web." + ZoneOf("other"), nil, false},
		{"the internal issuer signs the zone's parent", a.internal, "wei.internal", nil, false},
		{"the internal issuer signs a public address", a.internal, "", net.ParseIP("203.0.113.9"), false},
		{"the internal issuer signs a private address of another range", a.internal, "", net.ParseIP("10.1.2.3"), false},
		{"the inspection issuer signs a public name", a.issuer, "example.com", nil, true},
		{"the inspection issuer signs a public address", a.issuer, "", net.ParseIP("203.0.113.9"), true},
		{"the inspection issuer signs a name of the zone", a.issuer, "web." + zone, nil, false},
		{"the inspection issuer signs the zone itself", a.issuer, zone, nil, false},
		{"the inspection issuer signs an address of the range", a.issuer, "", peer.AsSlice(), false},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			leaf := mint(c.issuer, c.dns, c.ip)
			roots := x509.NewCertPool()
			if c.issuer == a.internal {
				roots.AddCert(a.envRoot.cert)
			} else {
				roots.AddCert(a.inspRoot.cert)
			}
			inter := x509.NewCertPool()
			inter.AddCert(c.issuer.cert)
			opts := x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: a.now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			_, err := leaf.Verify(opts)
			if c.ok && err != nil {
				t.Fatalf("it should verify: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatal("a client that checks constraints must refuse it")
			}
		})
	}
	// And the authority itself does not make them: the inspection side refuses the zone and the range.
	_, pub := leafKey(t)
	for _, n := range []string{"web." + zone, zone, peer.String()} {
		if _, err := a.Leaf("shop", LeafRequest{Name: n, PublicKey: pub}); err == nil {
			t.Errorf("inspection leaf for %s", n)
		} else {
			wantRefusal(t, err, "name")
		}
	}
}

func TestAPersonIssuesForAMachine(t *testing.T) {
	a, _, _ := newAuth(t)
	zone := ZoneOf("shop")
	// No grant is needed for a person; the names must still be the machine's.
	res, err := a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByPerson, Person: "web", ClientAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrivateKey == "" || !strings.Contains(res.PrivateKey, "PRIVATE KEY") {
		t.Fatal("the key is handed back once")
	}
	leaf := parsePEM(t, res.Certificate)
	b, _ := pem.Decode([]byte(res.PrivateKey))
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil || !k.(*ecdsa.PrivateKey).PublicKey.Equal(leaf.PublicKey) {
		t.Fatal("the key goes with the certificate")
	}
	if err := verify(t, a, leaf, res.Chain, "web."+zone, x509.ExtKeyUsageClientAuth); err != nil {
		t.Fatal(err)
	}
	if e := a.Log().Read(Filter{Kind: KindInternal}); len(e) != 1 || e[0].By != "person (web)" {
		t.Fatalf("%+v", e)
	}
	// Nothing keeps the key: the records and the log have none of it.
	if raw, _ := os.ReadFile(filepath.Join(a.dir, "internal.json")); strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), b.Type) {
		t.Fatal("the record holds a key")
	}
	if raw, _ := os.ReadFile(filepath.Join(a.dir, "issued.jsonl")); strings.Contains(string(raw), "PRIVATE") {
		t.Fatal("the log holds a key")
	}
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByPerson, Names: []string{"db." + zone}})
	wantRefusal(t, err, "names/0")
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "Web_1", By: api.CertByPerson})
	wantRefusal(t, err, "names")
	// A label is a subdomain of the zone, and refused when it is not the machine's.
	if _, err := a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByPerson, Names: []string{"web." + zone, "x.web." + zone}}); err != nil {
		t.Fatal(err)
	}
	// A machine may not ask without a request: the key is the machine's.
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByAgent})
	wantRefusal(t, err, "csr")
	// A request with names that the CSR does not carry.
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}})
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByPerson, CSR: csr, Names: []string{"x.web." + zone}})
	wantRefusal(t, err, "names")
	res, err = a.IssueInternal("shop", InternalRequest{Machine: "web", By: api.CertByPerson, CSR: csr})
	if err != nil || res.PrivateKey != "" {
		t.Fatal("with a request the key is the person's", err)
	}
}

func TestGrantsAreCheckedAndNarrowingOrRevokingRevokesWhatIsHeld(t *testing.T) {
	a, _, _ := newAuth(t)
	zone := ZoneOf("shop")
	peer := PeerRange("shop").Addr().Next().Next().String()
	g, err := a.SetGrant("shop", GrantSet{Machine: "web", Names: []string{"API", "db." + zone, peer, "web", "api"}, Source: api.CertSourcePerson, By: "person (web)"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Own != "web."+zone || len(g.Names) != 3 || !slices.Contains(g.Names, "api."+zone) {
		t.Fatalf("the labels are under the zone, the machine's own name is left out and duplicates dropped: %+v", g)
	}
	for _, c := range []struct {
		what, name, field string
	}{
		{"a public name", "example.com", "names/0"},
		{"the zone", zone, "names/0"},
		{"another environment's zone", "x." + ZoneOf("other"), "names/0"},
		{"a wildcard", "*." + zone, "names/0"},
		{"an address outside the range", "192.168.1.5", "names/0"},
		{"an IPv6 address", "fd00::1", "names/0"},
		{"a label that is not one", "a b", "names/0"},
	} {
		t.Run(c.what, func(t *testing.T) {
			_, err := a.SetGrant("shop", GrantSet{Machine: "web", Names: []string{c.name}, Source: api.CertSourcePerson})
			wantRefusal(t, err, c.field)
		})
	}
	// Another machine can't have a name that is held.
	_, err = a.SetGrant("shop", GrantSet{Machine: "worker", Names: []string{"api"}, Source: api.CertSourcePerson})
	ref := wantRefusal(t, err, "names/0")
	if ref.Code != api.CodeCertNameTaken {
		t.Fatalf("the code: %q", ref.Code)
	}
	if _, err := a.SetGrant("shop", GrantSet{Machine: "web", Names: make([]string, 17), Source: api.CertSourcePerson}); err == nil {
		t.Fatal("too many names")
	}
	// A certificate for a name the grant adds, and one for the machine's own.
	csr1, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"api." + zone}})
	r1, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr1, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	csr2, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}})
	r2, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr2, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	// Narrowing the grant revokes what it no longer covers (the own name stays).
	if _, err := a.SetGrant("shop", GrantSet{Machine: "web", Names: []string{"db"}, Source: api.CertSourcePerson}); err != nil {
		t.Fatal(err)
	}
	m, _ := a.Mine("shop", "web")
	revoked := map[string]bool{}
	for _, c := range m.Certificates {
		revoked[c.Serial] = c.Revoked
	}
	if !revoked[r1.Serial] || revoked[r2.Serial] {
		t.Fatalf("narrowing revokes api and keeps the own name: %v", revoked)
	}
	// Revoking the grant revokes the rest; a new request is refused.
	ok, err := a.RevokeGrant("shop", "web", "person (web)")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	m, _ = a.Mine("shop", "web")
	if m.Granted || len(m.Certificates) != 2 || !m.Certificates[0].Revoked || !m.Certificates[1].Revoked {
		t.Fatalf("%+v", m)
	}
	if m.Certificates[0].RevokedBy == "" || m.Certificates[0].Reason == "" || m.Certificates[0].RevokedAt == nil {
		t.Fatalf("who and why: %+v", m.Certificates[0])
	}
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr2, By: api.CertByAgent})
	wantRefusal(t, err, "machine")
	if ok, _ := a.RevokeGrant("shop", "web", ""); ok {
		t.Fatal("it was revoked already")
	}
	// The name is free again.
	if _, err := a.SetGrant("shop", GrantSet{Machine: "worker", Names: []string{"api"}, Source: api.CertSourceVagrantfile}); err != nil {
		t.Fatal(err)
	}
	if lines := a.Log().Read(Filter{Kind: KindGrant}); len(lines) < 4 {
		t.Fatalf("the grants are in the log: %+v", lines)
	}
}

func TestRevocationBySerialAndThePolicy(t *testing.T) {
	a, c, _ := newAuth(t)
	granted(t, a, "shop", "web")
	zone := ZoneOf("shop")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone}})
	r, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	found, err := a.RevokeSerial("shop", r.Serial, "person (web)")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	m, _ := a.Mine("shop", "web")
	if len(m.Certificates) != 1 || !m.Certificates[0].Revoked || m.Certificates[0].RevokedBy != "person (web)" {
		t.Fatalf("%+v", m.Certificates)
	}
	if found, _ := a.RevokeSerial("shop", "deadbeef", "x"); found {
		t.Fatal("no such serial")
	}
	_, err = a.RevokeSerial("shop", "not hex", "x")
	wantRefusal(t, err, "serial")
	if live, rev := a.InternalCount(); live != 1 || rev != 1 {
		t.Fatal(live, rev)
	}

	// Policy: 1 to 90 days; a request may ask for less and never more.
	if _, err := a.SetPolicy(0, "x"); err == nil {
		t.Fatal("0")
	}
	if _, err := a.SetPolicy(91, "x"); err == nil {
		t.Fatal("91")
	}
	if p, err := a.SetPolicy(30, "person (web)"); err != nil || p.LifetimeDays != 30 {
		t.Fatal(p, err)
	}
	r, err = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.NotAfter.Sub(c.t); got != 30*24*time.Hour {
		t.Fatalf("%v", got)
	}
	r, err = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByPerson, LifetimeDays: 2})
	if err != nil || r.NotAfter.Sub(c.t) != 48*time.Hour {
		t.Fatal(err)
	}
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByPerson, LifetimeDays: 31})
	wantRefusal(t, err, "lifetime_days")
	// The policy survives a restart, and a certificate never outlives its issuer.
	b, err := Open(a.dir, c.now)
	if err != nil || b.Policy().LifetimeDays != 30 {
		t.Fatal(err)
	}
	if _, err := b.SetPolicy(90, "x"); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(70 * 24 * time.Hour) // the issuer has 20 days left: it is renewed on the next ask
	if _, err := b.Ensure("shop"); err != nil {
		t.Fatal(err)
	}
	r, err = b.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	if issuer := parsePEM(t, r.Chain); r.NotAfter.After(issuer.NotAfter) {
		t.Fatal("a certificate ends with its issuer at the latest")
	}
	// Ended certificates leave the records a day after they end.
	c.t = c.t.Add(100 * 24 * time.Hour)
	if got := b.InternalList("web"); len(got) != 0 {
		t.Fatalf("%d records are left", len(got))
	}
}

func TestRotatingTheRootRevokesWhatIsLive(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	if _, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent}); err != nil {
		t.Fatal(err)
	}
	if err := a.Rotate("shop", CAEnvironment, "person (web)"); err != nil {
		t.Fatal(err)
	}
	if live, rev := a.InternalCount(); live != 1 || rev != 1 {
		t.Fatalf("what the old root's issuer signed is not trusted any more: %d live, %d revoked", live, rev)
	}
	// A new certificate is under the new root.
	r, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(t, a, parsePEM(t, r.Certificate), r.Chain, "web."+ZoneOf("shop"), x509.ExtKeyUsageServerAuth); err != nil {
		t.Fatal(err)
	}
}

func TestLimitsOfTheRecords(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	var last error
	for i := 0; i <= MaxPerMachine; i++ {
		_, last = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	}
	wantRefusal(t, last, "machine")
}

func TestARequestForAnotherEnvironmentIsRefused(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	if _, err := a.IssueInternal("other", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent}); err == nil {
		t.Fatal("an authority made for one environment does not sign for another")
	}
}

func TestACertificateRequestOfOtherKeyKindsAndNameForms(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web", PeerRange("shop").Addr().Next().Next().String())
	// An address in the grant, in a request with an IP SAN; upper case in a name is folded.
	ip := PeerRange("shop").Addr().Next().Next()
	s, _ := csrFor(t, &x509.CertificateRequest{IPAddresses: []net.IP{ip.AsSlice()}, DNSNames: []string{"WEB." + ZoneOf("shop")}})
	r, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: s, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	leaf := parsePEM(t, r.Certificate)
	if len(leaf.IPAddresses) != 1 || !leaf.IPAddresses[0].Equal(ip.AsSlice()) || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "web."+ZoneOf("shop") {
		t.Fatalf("%v %v", leaf.IPAddresses, leaf.DNSNames)
	}
	if err := verify(t, a, leaf, r.Chain, "web."+ZoneOf("shop"), x509.ExtKeyUsageServerAuth); err != nil {
		t.Fatal(err)
	}
}

func randBig(t *testing.T) *big.Int {
	t.Helper()
	n, err := randSerial()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func rsaCSR(t *testing.T, bits int, name string) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{name}}, k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

// A service of the environment (a first-party plugin: the daemon fixes who it is) gets a certificate for its one name in the zone, `<service>.<zone>`,
// and nothing else: not another name, not a second, not a client's use. It needs no grant, and the log says it was a service.
func TestAServiceGetsACertificateForItsOneName(t *testing.T) {
	a, _, _ := newAuth(t)
	name := ServiceName("shop", "gossip")
	if name != "gossip."+ZoneOf("shop") {
		t.Fatalf("the name is %s", name)
	}
	csr, key := csrFor(t, &x509.CertificateRequest{DNSNames: []string{name}})
	res, err := a.IssueInternal("shop", InternalRequest{Machine: "gossip", CSR: csr, By: api.CertByService})
	if err != nil {
		t.Fatal(err)
	}
	leaf := parsePEM(t, res.Certificate)
	if !leaf.PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) || res.PrivateKey != "" {
		t.Fatal("the key is the service's own, and is never in the answer")
	}
	if err := verify(t, a, leaf, res.Chain, name, x509.ExtKeyUsageServerAuth); err != nil {
		t.Fatal(err)
	}
	if err := verify(t, a, leaf, res.Chain, "web."+ZoneOf("shop"), x509.ExtKeyUsageServerAuth); err == nil {
		t.Fatal("the certificate is good for another name")
	}
	e := a.Log().Read(Filter{Kind: KindInternal})
	if len(e) != 1 || e[0].Machine != "gossip" || e[0].By != "service" || len(e[0].Names) != 1 {
		t.Fatalf("the log: %+v", e)
	}
}

func TestAServiceIsRefusedWhatItDidNotAskFor(t *testing.T) {
	a, _, _ := newAuth(t)
	zone := ZoneOf("shop")
	for _, c := range []struct {
		what    string
		service string
		tmpl    *x509.CertificateRequest
		field   string
	}{
		{"another name", "gossip", &x509.CertificateRequest{DNSNames: []string{"web." + zone}}, "csr/dns_names"},
		{"a machine's name with an own sub-name", "gossip", &x509.CertificateRequest{DNSNames: []string{"x.gossip." + zone}}, "csr/dns_names"},
		{"two names", "gossip", &x509.CertificateRequest{DNSNames: []string{"gossip." + zone, "web." + zone}}, "csr/dns_names"},
		{"a name in another zone", "gossip", &x509.CertificateRequest{DNSNames: []string{"gossip.other.wei.internal"}}, "csr/dns_names"},
		{"a name outside the zone", "gossip", &x509.CertificateRequest{DNSNames: []string{"gossip.example.com"}}, "csr/dns_names"},
		{"an address", "gossip", &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}, IPAddresses: []net.IP{net.ParseIP("10.0.0.1")}}, "csr"},
		{"the name of another service", "certs", &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}}, "csr/dns_names"},
		{"a service that is not a label", "Bad Name", &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}}, "machine"},
	} {
		csr, _ := csrFor(t, c.tmpl)
		_, err := a.IssueInternal("shop", InternalRequest{Machine: c.service, CSR: csr, By: api.CertByService})
		if err == nil {
			t.Errorf("%s: issued", c.what)
			continue
		}
		wantRefusal(t, err, c.field)
	}
	// No request: a service keeps its key.
	_, err := a.IssueInternal("shop", InternalRequest{Machine: "gossip", Names: []string{"gossip." + zone}, By: api.CertByService})
	wantRefusal(t, err, "csr")
	// Client authentication is not for a service.
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}, ExtraExtensions: []pkix.Extension{clientAuthExt(t)}})
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "gossip", CSR: csr, By: api.CertByService})
	wantRefusal(t, err, "csr/ext_key_usage")
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "gossip", ClientAuth: true, CSR: func() string {
		c, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}})
		return c
	}(), By: api.CertByService})
	wantRefusal(t, err, "csr/ext_key_usage")
	if n := len(a.Log().Read(Filter{Kind: KindInternal})); n != 0 {
		t.Fatalf("refused requests were logged as issued: %d", n)
	}
}

func clientAuthExt(t *testing.T) pkix.Extension {
	t.Helper()
	v, err := asn1.Marshal([]asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 2}})
	if err != nil {
		t.Fatal(err)
	}
	return pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 37}, Value: v}
}

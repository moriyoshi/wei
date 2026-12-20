package certauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The environment CA and the inspection CA are two roots (cert-manager-plugin.md, "Phase 7"): what each carries, what each signs, and what a verifier
// makes of it.

func poolOf(cs ...*x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range cs {
		p.AddCert(c)
	}
	return p
}

func TestTheEnvironmentCAIsNameConstrainedOnTheRootItself(t *testing.T) {
	a, _, _ := newAuth(t)
	info, err := a.Info("shop", true)
	if err != nil {
		t.Fatal(err)
	}
	root := parsePEM(t, info.EnvCA.PEM)
	if !root.IsCA || root.MaxPathLen != 1 || root.MaxPathLenZero {
		t.Fatalf("the environment CA signs one issuer: %+v", root)
	}
	if !slices.Equal(root.PermittedDNSDomains, []string{ZoneOf("shop")}) || !root.PermittedDNSDomainsCritical {
		t.Fatalf("permitted DNS %v, critical %v", root.PermittedDNSDomains, root.PermittedDNSDomainsCritical)
	}
	if len(root.PermittedIPRanges) != 1 || root.PermittedIPRanges[0].String() != PeerRange("shop").String() {
		t.Fatalf("permitted IP %v", root.PermittedIPRanges)
	}
	if len(root.ExcludedDNSDomains)+len(root.ExcludedIPRanges) != 0 {
		t.Fatal("the environment CA excludes nothing: it permits only the zone")
	}
	if root.Subject.CommonName != RootName("shop") || !strings.HasSuffix(root.Subject.CommonName, " "+Tag("shop")) {
		t.Fatalf("the name %q", root.Subject.CommonName)
	}
	if root.NotAfter.Sub(root.NotBefore) < RootValidity {
		t.Fatalf("lifetime %v", root.NotAfter.Sub(root.NotBefore))
	}
	if pub, ok := root.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Fatalf("key %T", root.PublicKey)
	}
	// What the API shows of it.
	v := a.viewForTest(t)
	if v.Environment == nil || !slices.Equal(v.Environment.Constraints.PermittedDNS, []string{ZoneOf("shop")}) || !slices.Equal(v.Environment.Constraints.PermittedIP, []string{PeerRange("shop").String()}) ||
		len(v.Environment.Constraints.ExcludedDNS) != 0 || v.Environment.Purpose != api.CertCAEnvironment || v.Environment.Issuer == nil || v.Environment.Issuer.Purpose != "internal" {
		t.Fatalf("%+v", v.Environment)
	}
	// The internal issuer keeps the same constraints as the root (belt and braces).
	in := parsePEM(t, info.Internal.PEM)
	if !slices.Equal(in.PermittedDNSDomains, root.PermittedDNSDomains) || len(in.PermittedIPRanges) != 1 {
		t.Fatalf("the internal issuer: %v %v", in.PermittedDNSDomains, in.PermittedIPRanges)
	}
	if err := in.CheckSignatureFrom(root); err != nil {
		t.Fatal(err)
	}
}

func (a *Authority) viewForTest(t *testing.T) api.CertAuthority {
	t.Helper()
	i, err := a.Info(a.Env(), false)
	if err != nil {
		t.Fatal(err)
	}
	return View(i)
}

func TestTheInspectionCAIsAnotherRootThatExcludesTheZone(t *testing.T) {
	a, _, _ := newAuth(t)
	info, _ := a.Info("shop", true)
	env, insp := parsePEM(t, info.EnvCA.PEM), parsePEM(t, info.InspectionCA.PEM)
	if env.Equal(insp) || env.SerialNumber.Cmp(insp.SerialNumber) == 0 || string(env.RawSubjectPublicKeyInfo) == string(insp.RawSubjectPublicKeyInfo) {
		t.Fatal("two roots must be two certificates with two keys")
	}
	if insp.Subject.CommonName != InspectionRootName("shop") || !strings.HasSuffix(insp.Subject.CommonName, " "+Tag("shop")) {
		t.Fatalf("the name %q", insp.Subject.CommonName)
	}
	if !insp.IsCA || insp.MaxPathLen != 1 {
		t.Fatalf("the inspection CA signs one issuer: %+v", insp)
	}
	if !slices.Equal(insp.ExcludedDNSDomains, []string{ZoneOf("shop")}) || len(insp.ExcludedIPRanges) != 1 || insp.ExcludedIPRanges[0].String() != PeerRange("shop").String() || !insp.PermittedDNSDomainsCritical {
		t.Fatalf("excluded %v %v", insp.ExcludedDNSDomains, insp.ExcludedIPRanges)
	}
	if len(insp.PermittedDNSDomains) != 0 {
		t.Fatal("the inspection CA permits no subtree: it may sign any name outside the zone")
	}
	iss := parsePEM(t, info.Issuer.PEM)
	if err := iss.CheckSignatureFrom(insp); err != nil {
		t.Fatal(err)
	}
	if err := iss.CheckSignatureFrom(env); err == nil {
		t.Fatal("the inspection issuer is signed by the environment CA")
	}
	in := parsePEM(t, info.Internal.PEM)
	if err := in.CheckSignatureFrom(env); err != nil {
		t.Fatal(err)
	}
	if err := in.CheckSignatureFrom(insp); err == nil {
		t.Fatal("the internal issuer is signed by the inspection CA")
	}
}

func TestAnInspectionLeafChainsOnlyToTheInspectionCA(t *testing.T) {
	a, c, _ := newAuth(t)
	info, _ := a.Info("shop", true)
	_, pub := leafKey(t)
	l, err := a.Leaf("shop", LeafRequest{Name: "api.example.org", PublicKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	leaf, inter := parseChain(t, l)
	opts := func(root *x509.Certificate) x509.VerifyOptions {
		return x509.VerifyOptions{Roots: poolOf(root), Intermediates: inter, DNSName: "api.example.org", CurrentTime: c.t, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	}
	if _, err := leaf.Verify(opts(parsePEM(t, info.InspectionCA.PEM))); err != nil {
		t.Fatalf("it must verify against the inspection CA: %v", err)
	}
	if _, err := leaf.Verify(opts(parsePEM(t, info.EnvCA.PEM))); err == nil {
		t.Fatal("a certificate signed by the inspection CA verified against the environment CA's pool")
	}
	if l.RootFingerprint != info.InspectionCA.Fingerprint {
		t.Fatal("the leaf names the wrong root")
	}
	// The other way: a machine's certificate does not verify against the inspection CA.
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	res, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	mine := parsePEM(t, res.Certificate)
	mo := x509.VerifyOptions{Intermediates: poolOf(parsePEM(t, res.Chain)), DNSName: "web." + ZoneOf("shop"), CurrentTime: c.t, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	mo.Roots = poolOf(parsePEM(t, info.EnvCA.PEM))
	if _, err := mine.Verify(mo); err != nil {
		t.Fatalf("a machine's certificate verifies against the environment CA: %v", err)
	}
	mo.Roots = poolOf(parsePEM(t, info.InspectionCA.PEM))
	if _, err := mine.Verify(mo); err == nil {
		t.Fatal("a machine's certificate verified against the inspection CA")
	}
	if res.Root != info.EnvCA.PEM {
		t.Fatal("the root that comes with a certificate is the environment CA")
	}
}

// mintUnder signs a leaf with a key as a bug or a stolen key would, past every check of ours.
func mintUnder(t *testing.T, a *Authority, parent *x509.Certificate, key *ecdsa.PrivateKey, dns string, ip net.IP) *x509.Certificate {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: randBig(t), Subject: pkix.Name{CommonName: "x"}, NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	if dns != "" {
		tmpl.DNSNames = []string{dns}
	}
	if ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &k.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c
}

// A name outside the zone under the environment root fails verification because of the root's own constraints: an issuer made with the root's key but
// with no constraints of its own (a stolen root key, a bug) gets nowhere.
func TestTheRootsOwnConstraintsStopANameOutsideTheZone(t *testing.T) {
	a, _, _ := newAuth(t)
	if _, err := a.Info("shop", true); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rogue, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: randBig(t), Subject: pkix.Name{CommonName: "rogue issuer"}, NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.envRoot.cert, &rogue.PublicKey, a.envRoot.key)
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := x509.ParseCertificate(der)
	zone := ZoneOf("shop")
	peer := PeerRange("shop").Addr().Next().Next().AsSlice()
	for _, c := range []struct {
		what string
		dns  string
		ip   net.IP
		ok   bool
	}{
		{"a name of the zone", "web." + zone, nil, true},
		{"an address of the peers range", "", peer, true},
		{"a public name", "example.org", nil, false},
		{"a public address", "", net.ParseIP("203.0.113.9"), false},
		{"another environment's zone", "web." + ZoneOf("other"), nil, false},
		{"a name that ends like the zone", "evil" + zone, nil, false},
	} {
		leaf := mintUnder(t, a, rc, rogue, c.dns, c.ip)
		_, err := leaf.Verify(x509.VerifyOptions{Roots: poolOf(a.envRoot.cert), Intermediates: poolOf(rc), CurrentTime: a.now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
		if c.ok != (err == nil) {
			t.Errorf("%s: verifies=%v (%v)", c.what, err == nil, err)
		}
	}
}

func TestTheEnvironmentCASignsNothingOutsideTheZoneNamingTheField(t *testing.T) {
	a, _, _ := newAuth(t)
	granted(t, a, "shop", "web")
	zone := ZoneOf("shop")
	// A person: a name outside the zone, an address outside the range, another environment's zone.
	for _, n := range []string{"example.org", "api.web.example.org", "web." + ZoneOf("other"), "203.0.113.9", "10.1.2.3", "evil" + zone} {
		_, err := a.IssueInternal("shop", InternalRequest{Machine: "web", Names: []string{n}, By: api.CertByPerson})
		ref := wantRefusal(t, err, "names/0")
		if ref.Code != "" {
			t.Errorf("%s: %+v", n, ref)
		}
	}
	// A machine's own request.
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + zone, "example.org"}})
	_, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	ref := wantRefusal(t, err, "csr/dns_names/1")
	if !strings.Contains(ref.Why, "outside") || !strings.Contains(ref.Why, zone) {
		t.Fatalf("the refusal names the zone: %q", ref.Why)
	}
	csr, _ = csrFor(t, &x509.CertificateRequest{IPAddresses: []net.IP{net.ParseIP("203.0.113.9")}})
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	wantRefusal(t, err, "csr/dns_names/0")
	// A service (Gossip): its one name is fixed by the daemon, and a request for another is refused.
	csr, _ = csrFor(t, &x509.CertificateRequest{DNSNames: []string{"example.org"}})
	_, err = a.IssueInternal("shop", InternalRequest{Machine: "gossip", CSR: csr, By: api.CertByService})
	wantRefusal(t, err, "csr/dns_names")
	csr, _ = csrFor(t, &x509.CertificateRequest{DNSNames: []string{"gossip." + zone}})
	if _, err := a.IssueInternal("shop", InternalRequest{Machine: "gossip", CSR: csr, By: api.CertByService}); err != nil {
		t.Fatal(err)
	}
	// And nothing was issued for the refused names.
	for _, r := range a.InternalList("web") {
		for _, n := range r.Names {
			if !InZone(n, zone) {
				t.Errorf("recorded %s", n)
			}
		}
	}
}

func TestRotatingTheEnvironmentCAMarksWhatItSignedForReissue(t *testing.T) {
	a, c, _ := newAuth(t)
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	res, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if err != nil {
		t.Fatal(err)
	}
	// Rotating the inspection CA leaves the machine's certificate alone.
	if err := a.Rotate("shop", CAInspection, "person"); err != nil {
		t.Fatal(err)
	}
	if r := a.InternalList("web")[0]; r.Revoked {
		t.Fatalf("rotating the inspection CA revoked a machine's certificate: %+v", r)
	}
	if err := a.Rotate("shop", CAEnvironment, "person (web)"); err != nil {
		t.Fatal(err)
	}
	r := a.InternalList("web")[0]
	if r.Serial != res.Serial || !r.Revoked || !r.Rotated || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
	// A revocation by a person is not a rotation: the agent removes the files and does not make it again.
	csr, _ = csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	res2, _ := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent})
	if _, err := a.RevokeSerial("shop", res2.Serial, "person"); err != nil {
		t.Fatal(err)
	}
	for _, r := range a.InternalList("web") {
		if r.Serial == res2.Serial && (!r.Revoked || r.Rotated) {
			t.Fatalf("%+v", r)
		}
	}
	// What was signed by the old environment CA does not verify against the new one.
	info, _ := a.Info("shop", false)
	_, err = parsePEM(t, res.Certificate).Verify(x509.VerifyOptions{Roots: poolOf(parsePEM(t, info.EnvCA.PEM)), Intermediates: poolOf(parsePEM(t, res.Chain)), CurrentTime: c.t})
	if err == nil {
		t.Fatal("a certificate of the old environment CA verifies against the new one")
	}
}

func TestAFileFromBeforeTheSplitIsMadeAgainOnTheNextAsk(t *testing.T) {
	a, c, dir := newAuth(t)
	granted(t, a, "shop", "web")
	csr, _ := csrFor(t, &x509.CertificateRequest{DNSNames: []string{"web." + ZoneOf("shop")}})
	if _, err := a.IssueInternal("shop", InternalRequest{Machine: "web", CSR: csr, By: api.CertByAgent}); err != nil {
		t.Fatal(err)
	}
	// A file as version 1 wrote it: one root.
	old, _ := json.Marshal(map[string]any{"version": 1, "environment": "shop", "created_at": c.t, "root_cert": "x", "root_key": "x", "issuer_cert": "x", "issuer_key": "x"})
	if err := os.WriteFile(filepath.Join(dir, "ca.json"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir, c.now)
	if err != nil {
		t.Fatalf("an old file is not an error: %v", err)
	}
	if info, err := b.Info("shop", false); err != nil || info.Present {
		t.Fatalf("an old file has no authority until it is made again: %+v %v", info, err)
	}
	if _, err := b.Info("other", false); err == nil {
		t.Fatal("an old file answered for another environment")
	}
	ch, err := b.Ensure("shop")
	if err != nil || !ch.Environment || !ch.Inspection {
		t.Fatalf("%v %v", ch, err)
	}
	if r := b.InternalList("web"); len(r) != 1 || !r[0].Revoked || !r[0].Rotated {
		t.Fatalf("the certificates of the old root are revoked for reissue: %+v", r)
	}
	if g := b.Grants("shop"); len(g) != 1 {
		t.Fatal("the grants stay")
	}
	d, err := Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := d.Info("shop", false); !info.Present || info.EnvCA.Fingerprint == info.InspectionCA.Fingerprint {
		t.Fatalf("%+v", info)
	}
}

// OpenSSL applies the constraints of a trust anchor too (X509_verify_cert checks every certificate of the chain, the anchor included). Skipped where there is
// no openssl.
func TestOpenSSLAppliesTheEnvironmentRootsConstraints(t *testing.T) {
	bin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("no openssl")
	}
	a, _, _ := newAuth(t)
	if _, err := a.Info("shop", true); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, c *x509.Certificate) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a.mu.Lock()
	rogue, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: randBig(t), Subject: pkix.Name{CommonName: "rogue issuer"}, NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, a.envRoot.cert, &rogue.PublicKey, a.envRoot.key)
	rc, _ := x509.ParseCertificate(der)
	good := mintUnder(t, a, rc, rogue, "web."+ZoneOf("shop"), nil)
	bad := mintUnder(t, a, rc, rogue, "example.org", nil)
	rootPath, issuerPath := write("root.pem", a.envRoot.cert), write("issuer.pem", rc)
	goodPath, badPath := write("good.pem", good), write("bad.pem", bad)
	now := a.now()
	a.mu.Unlock()
	verify := func(leaf string) error {
		out, err := exec.Command(bin, "verify", "-attime", strconv.FormatInt(now.Unix(), 10), "-CAfile", rootPath, "-untrusted", issuerPath, leaf).CombinedOutput()
		if err != nil {
			return &exec.ExitError{Stderr: out}
		}
		return nil
	}
	if err := verify(goodPath); err != nil {
		t.Fatalf("a name of the zone: %v", err)
	}
	if err := verify(badPath); err == nil {
		t.Fatal("openssl accepted example.org under the environment root")
	}
}

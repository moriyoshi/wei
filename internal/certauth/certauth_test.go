package certauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newAuth(t *testing.T) (*Authority, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	c := &clock{time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)}
	a, err := Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	return a, c, dir
}

func leafKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	return k, base64.StdEncoding.EncodeToString(der)
}

func parseChain(t *testing.T, l *Leaf) (*x509.Certificate, *x509.CertPool) {
	t.Helper()
	var leaf *x509.Certificate
	inter := x509.NewCertPool()
	for i, p := range l.Certificates {
		b, _ := pem.Decode([]byte(p))
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			leaf = c
		} else {
			inter.AddCert(c)
		}
	}
	return leaf, inter
}

func TestALeafVerifiesAgainstTheRootAndOnlyForItsName(t *testing.T) {
	a, c, _ := newAuth(t)
	info, err := a.Info("shop", true)
	if err != nil || !info.Present {
		t.Fatal(info, err)
	}
	if !strings.HasSuffix(info.InspectionCA.Subject, " "+Tag("shop")) {
		t.Fatalf("the agent wants the environment's tag at the end of the root's name: %q", info.InspectionCA.Subject)
	}
	_, pub := leafKey(t)
	l, err := a.Leaf("shop", LeafRequest{Name: "API.Example.org.", PublicKey: pub, Machine: "web"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, inter := parseChain(t, l)
	roots := x509.NewCertPool()
	blk, _ := pem.Decode([]byte(info.InspectionCA.PEM))
	rc, _ := x509.ParseCertificate(blk.Bytes)
	roots.AddCert(rc)
	opts := x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: "api.example.org", CurrentTime: c.t, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if _, err := leaf.Verify(opts); err != nil {
		t.Fatal(err)
	}
	opts.DNSName = "other.example.org"
	if _, err := leaf.Verify(opts); err == nil {
		t.Fatal("a leaf for api.example.org verified for another name")
	}
	if l.RootFingerprint != info.InspectionCA.Fingerprint {
		t.Fatal("the leaf says another root")
	}
	if leaf.NotAfter.Sub(c.t) != LeafValidity || c.t.Sub(leaf.NotBefore) != LeafBefore {
		t.Fatalf("lifetime %v..%v", leaf.NotBefore, leaf.NotAfter)
	}
	if leaf.IsCA {
		t.Fatal("a leaf is a CA")
	}
}

func TestAnAddressGetsAnAddressCertificate(t *testing.T) {
	a, c, _ := newAuth(t)
	_, pub := leafKey(t)
	l, err := a.Leaf("shop", LeafRequest{Name: "8.8.4.10", PublicKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	leaf, inter := parseChain(t, l)
	info, _ := a.Info("shop", false)
	roots := x509.NewCertPool()
	blk, _ := pem.Decode([]byte(info.InspectionCA.PEM))
	rc, _ := x509.ParseCertificate(blk.Bytes)
	roots.AddCert(rc)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: "8.8.4.10", CurrentTime: c.t}); err != nil {
		t.Fatal(err)
	}
}

func TestTheZoneIsNeverImpersonatedNotByTheRequestNorByTheIssuersConstraint(t *testing.T) {
	a, c, _ := newAuth(t)
	_, pub := leafKey(t)
	for _, n := range []string{"shop.wei.internal", "web.shop.wei.internal", "A.B.SHOP.wei.internal."} {
		_, err := a.Leaf("shop", LeafRequest{Name: n, PublicKey: pub})
		var r *Refusal
		if !errors.As(err, &r) || r.Field != "name" {
			t.Errorf("%s: %v", n, err)
		}
	}
	// Another environment's zone is a name like any other for this one (it has its own, and answers only there).
	if _, err := a.Leaf("shop", LeafRequest{Name: "web.other.wei.internal", PublicKey: pub}); err != nil {
		t.Errorf("another zone: %v", err)
	}
	// What the request check does not catch, the issuer's own constraint does: a certificate for a name of the zone that the issuer's key
	// signed (as a bug or a stolen key would make) does not verify.
	k, _ := leafKey(t)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "x"}, NotBefore: c.t.Add(-time.Hour), NotAfter: c.t.Add(time.Hour),
		DNSNames: []string{"web.shop.wei.internal"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	a.mu.Lock()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.issuer.cert, &k.PublicKey, a.issuer.key)
	roots := x509.NewCertPool()
	roots.AddCert(a.inspRoot.cert)
	inter := x509.NewCertPool()
	inter.AddCert(a.issuer.cert)
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: c.t, DNSName: "web.shop.wei.internal"}); err == nil {
		t.Fatal("a name of the zone verified under the inspection issuer")
	}
	tmpl.DNSNames = []string{"public.example.org"}
	der, _ = x509.CreateCertificate(rand.Reader, tmpl, a.issuer.cert, &k.PublicKey, a.issuer.key)
	leaf, _ = x509.ParseCertificate(der)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: c.t, DNSName: "public.example.org"}); err != nil {
		t.Fatalf("a name outside the zone should verify: %v", err)
	}
}

func TestOnlyAP256KeyIsSignedAndNamesAreChecked(t *testing.T) {
	a, _, _ := newAuth(t)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	rder, _ := x509.MarshalPKIXPublicKey(&rk.PublicKey)
	_, good := leafKey(t)
	for _, c := range []struct{ name, key, field string }{
		{"a.example.org", base64.StdEncoding.EncodeToString(rder), "public_key"},
		{"a.example.org", "not base64!", "public_key"},
		{"a.example.org", "", "public_key"},
		{"*.example.org", good, "name"},
		{"", good, "name"},
		{strings.Repeat("a", 64) + ".org", good, "name"},
		{"a b.org", good, "name"},
		{"a.example.org/x", good, "name"},
		{strings.Repeat("a.", 130) + "org", good, "name"},
		{"münchen.example", good, "name"},
	} {
		_, err := a.Leaf("shop", LeafRequest{Name: c.name, PublicKey: c.key})
		var r *Refusal
		if !errors.As(err, &r) || r.Field != c.field {
			t.Errorf("%q: %v, want a refusal of %s", c.name, err, c.field)
		}
	}
}

func TestTheAuthorityIsKeptAndIsOnlyForItsEnvironment(t *testing.T) {
	a, c, dir := newAuth(t)
	first, _ := a.Info("shop", true)
	fi, err := os.Stat(filepath.Join(dir, "ca.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", err, fi)
	}
	b, err := Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	again, err := b.Info("shop", true)
	if err != nil || again.EnvCA.Fingerprint != first.EnvCA.Fingerprint || again.InspectionCA.Fingerprint != first.InspectionCA.Fingerprint {
		t.Fatalf("the authority did not survive a restart: %v %v", again.EnvCA.Fingerprint, err)
	}
	if _, err := b.Info("other", true); err == nil {
		t.Fatal("an authority that was made for one environment answered for another")
	}
	_, pub := leafKey(t)
	if _, err := b.Leaf("other", LeafRequest{Name: "a.example.org", PublicKey: pub}); err == nil {
		t.Fatal("a leaf for another environment")
	}
	// A file that can't be read is not replaced by a new authority.
	if err := os.WriteFile(filepath.Join(dir, "ca.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, c.now); err == nil {
		t.Fatal("a damaged authority was opened")
	}
	got, _ := os.ReadFile(filepath.Join(dir, "ca.json"))
	if string(got) != "{broken" {
		t.Fatal("the damaged file was touched")
	}
}

func TestRenewalAndRotation(t *testing.T) {
	a, c, _ := newAuth(t)
	first, _ := a.Info("shop", true)
	// The issuers are replaced under the same roots, and nobody has to trust anything again.
	c.t = c.t.Add(IssuerValidity - 10*24*time.Hour)
	ch, err := a.Ensure("shop")
	if err != nil || ch.Any() {
		t.Fatalf("changed=%v %v", ch, err)
	}
	second, _ := a.Info("shop", false)
	if second.EnvCA.Fingerprint != first.EnvCA.Fingerprint || second.InspectionCA.Fingerprint != first.InspectionCA.Fingerprint ||
		second.Issuer.Fingerprint == first.Issuer.Fingerprint || second.Internal.Fingerprint == first.Internal.Fingerprint {
		t.Fatal("the issuers were not replaced under the same roots")
	}
	// A person rotates the inspection CA: it changes, and the environment CA does not.
	if err := a.Rotate("shop", CAInspection, "person"); err != nil {
		t.Fatal(err)
	}
	third, _ := a.Info("shop", false)
	if third.InspectionCA.Fingerprint == first.InspectionCA.Fingerprint || third.Issuer.Fingerprint == second.Issuer.Fingerprint {
		t.Fatal("the inspection CA is the same after its rotation")
	}
	if third.EnvCA.Fingerprint != first.EnvCA.Fingerprint || third.Internal.Fingerprint != second.Internal.Fingerprint {
		t.Fatal("rotating the inspection CA touched the environment CA")
	}
	// And the environment CA, the other way round.
	if err := a.Rotate("shop", CAEnvironment, "person"); err != nil {
		t.Fatal(err)
	}
	fourth, _ := a.Info("shop", false)
	if fourth.EnvCA.Fingerprint == third.EnvCA.Fingerprint || fourth.Internal.Fingerprint == third.Internal.Fingerprint {
		t.Fatal("the environment CA is the same after its rotation")
	}
	if fourth.InspectionCA.Fingerprint != third.InspectionCA.Fingerprint || fourth.Issuer.Fingerprint != third.Issuer.Fingerprint {
		t.Fatal("rotating the environment CA touched the inspection CA")
	}
	var ref *Refusal
	if err := a.Rotate("shop", "nothing", "person"); !errors.As(err, &ref) || ref.Field != "kind" {
		t.Fatalf("an unknown kind: %v", err)
	}
	// A root that is near its end is replaced: each by itself.
	c.t = c.t.Add(RootValidity - 10*24*time.Hour)
	ch, err = a.Ensure("shop")
	if err != nil || !ch.Environment || !ch.Inspection {
		t.Fatalf("changed=%v %v", ch, err)
	}
	log := a.Log().Read(Filter{Kind: KindCA})
	if len(log) < 6 {
		t.Fatalf("the log of the authority's changes: %+v", log)
	}
}

func TestTheLogRecordsANamePerDayAndNeverAKey(t *testing.T) {
	a, c, dir := newAuth(t)
	k, pub := leafKey(t)
	for i := 0; i < 3; i++ {
		if _, err := a.Leaf("shop", LeafRequest{Name: "a.example.org", PublicKey: pub, Machine: "web"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Leaf("shop", LeafRequest{Name: "b.example.org", PublicKey: pub, Machine: "db"}); err != nil {
		t.Fatal(err)
	}
	got := a.Log().Read(Filter{Kind: KindInspection})
	if len(got) != 2 || got[0].Name != "b.example.org" || got[1].Name != "a.example.org" || got[1].Machine != "web" {
		t.Fatalf("%+v", got)
	}
	// The next day the name is recorded again; a restart does not record it twice in the same day.
	c.t = c.t.Add(24 * time.Hour)
	_, _ = a.Leaf("shop", LeafRequest{Name: "a.example.org", PublicKey: pub})
	b, err := Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = b.Leaf("shop", LeafRequest{Name: "a.example.org", PublicKey: pub})
	if n := len(b.Log().Read(Filter{Kind: KindInspection, Name: "a.example.org"})); n != 2 {
		t.Fatalf("%d entries for the name", n)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "issued.jsonl"))
	for _, bad := range []string{"PRIVATE", "BEGIN", pub} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("the log holds %q", bad)
		}
	}
	_ = k
	if fi, _ := os.Stat(filepath.Join(dir, "issued.jsonl")); fi.Mode().Perm() != 0o600 {
		t.Fatal("the log is not private")
	}
}

func TestALeafThatCannotBeLoggedIsNotHandedOut(t *testing.T) {
	a, _, dir := newAuth(t)
	_, pub := leafKey(t)
	if _, err := a.Leaf("shop", LeafRequest{Name: "a.example.org", PublicKey: pub}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "issued.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "issued.jsonl"), 0o700); err != nil { // a place the log can't be written
		t.Fatal(err)
	}
	if _, err := a.Leaf("shop", LeafRequest{Name: "c.example.org", PublicKey: pub}); err == nil {
		t.Fatal("a leaf was handed out that the log could not record")
	}
}

func TestTheLogIsCompacted(t *testing.T) {
	a, _, dir := newAuth(t)
	l := a.Log()
	big := strings.Repeat("x", 300)
	for i := 0; i < maxLogSize/300+keepLines; i++ {
		if err := l.Add(Entry{Kind: KindTrust, Detail: big}); err != nil {
			t.Fatal(err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "issued.jsonl")); fi.Size() > maxLogSize+(1<<20) {
		t.Fatalf("the log is %d bytes", fi.Size())
	}
}

func testAnchor(t *testing.T, name string) (*x509.Certificate, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	c, _ := x509.ParseCertificate(der)
	return c, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestAnAnchorIsTrustedForItsNamesAndNothingElse(t *testing.T) {
	a, c, dir := newAuth(t)
	tr, err := OpenTrust(dir, a.Log(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	root, pemText := testAnchor(t, "Corp Root")
	for _, bad := range []api.CertAnchorRequest{
		{Certificate: pemText},
		{Certificate: pemText, Hosts: []string{"*"}},
		{Certificate: pemText, Hosts: []string{"**.corp.example"}},
		{Certificate: pemText, Hosts: []string{"10.0.0.0/8"}},
		{Certificate: pemText, Hosts: []string{"a b"}},
		{Certificate: "junk", Hosts: []string{"registry.corp.example"}},
		{Certificate: pemText + pemText, Hosts: []string{"registry.corp.example"}},
	} {
		var r *Refusal
		if _, err := tr.AddAnchor(bad, "person"); !errors.As(err, &r) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	an, err := tr.AddAnchor(api.CertAnchorRequest{Certificate: pemText, Hosts: []string{"Registry.Corp.Example", "*.dev.corp.example"}, Note: "ours"}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if an.Fingerprint != Fingerprint(root) || len(an.Hosts) != 2 {
		t.Fatalf("%+v", an)
	}
	v := NewVerifier(tr.List())
	base := x509.NewCertPool()
	for host, want := range map[string]bool{"registry.corp.example": true, "x.dev.corp.example": true, "a.b.dev.corp.example": false, "example.org": false, "corp.example": false} {
		pool, _ := v.Roots(host, base)
		if got := pool != base; got != want {
			t.Errorf("%s: anchored=%v, want %v", host, got, want)
		}
	}
	// The same authority again adds names to it, and is still one anchor.
	if _, err := tr.AddAnchor(api.CertAnchorRequest{Certificate: pemText, Hosts: []string{"other.corp.example"}}, "person"); err != nil {
		t.Fatal(err)
	}
	if l := tr.List(); len(l.Anchors) != 1 || len(l.Anchors[0].Hosts) != 3 {
		t.Fatalf("%+v", l)
	}
	again, err := OpenTrust(dir, a.Log(), c.now)
	if err != nil || len(again.List().Anchors) != 1 {
		t.Fatalf("not kept: %v", err)
	}
	if ok, err := again.Remove(an.ID, "person"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := again.Remove(an.ID, "person"); ok {
		t.Fatal("removed twice")
	}
	if n := len(a.Log().Read(Filter{Kind: KindTrust})); n != 3 {
		t.Fatalf("%d trust entries", n)
	}
}

func TestAPinNeedsItsKeyInTheChain(t *testing.T) {
	a, c, dir := newAuth(t)
	tr, _ := OpenTrust(dir, a.Log(), c.now)
	good, _ := testAnchor(t, "Good")
	other, _ := testAnchor(t, "Other")
	for _, bad := range []api.CertPinRequest{{Host: "*", SPKISHA256: SPKIHash(good)}, {Host: "a.example", SPKISHA256: "abc"}, {Host: "a.example", SPKISHA256: strings.Repeat("g", 64)}} {
		var r *Refusal
		if _, err := tr.AddPin(bad, "person"); !errors.As(err, &r) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := tr.AddPin(api.CertPinRequest{Host: "api.example.org", SPKISHA256: strings.ToUpper(SPKIHash(good))}, "person"); err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(tr.List())
	if err := v.CheckPins("api.example.org", [][]*x509.Certificate{{other, good}}); err != nil {
		t.Fatalf("a chain with the pinned key: %v", err)
	}
	if err := v.CheckPins("api.example.org", [][]*x509.Certificate{{other}}); err == nil {
		t.Fatal("a chain without the pinned key passed")
	}
	if err := v.CheckPins("www.example.org", [][]*x509.Certificate{{other}}); err != nil {
		t.Fatalf("a name with no pin: %v", err)
	}
	if !v.HasPins("api.example.org") || v.HasPins("www.example.org") {
		t.Fatal("HasPins")
	}
}

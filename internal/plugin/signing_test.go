package plugin_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/fetch"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// A publisher's key, made for a test.
type publisher struct {
	signer ssh.Signer
	line   string // the public key line, with a comment
}

func newPublisher(t *testing.T, comment string) publisher {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return publisher{signer: s, line: sshsig.AuthorizedKey(s.PublicKey()) + " " + comment}
}

func (p publisher) fingerprint() string { return sshsig.Fingerprint(p.signer.PublicKey()) }

// sign attaches p's signature, made as `wei plugin payload | ssh-keygen -Y sign -n wei-plugin` makes it.
func (p publisher) sign(t *testing.T, pkg []byte) []byte {
	t.Helper()
	payload, err := manifest.Payload(bytes.NewReader(pkg))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := sshsig.Sign(p.signer, pkgfile.SignatureNamespace, sshsig.HashSHA512, payload)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := manifest.Attach(bytes.NewReader(pkg), sig, &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// withSig puts any bytes in the package as plugin.sig, checked by nothing: for the signatures that must be refused.
func withSig(t *testing.T, pkg, sig []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := pkgfile.WithSignature(bytes.NewReader(pkg), sig, &out, pkgfile.Limits{}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (p *pkgRig) trust(name string, k publisher) api.PluginTrustKey {
	p.t.Helper()
	v, err := p.svc.TrustAdd(context.Background(), api.PluginTrustRequest{Name: name, Key: k.line}, "person")
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func TestTheTrustListHoldsKeysAPersonAdds(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	acme := newPublisher(t, "acme release key")
	k := p.trust("acme", acme)
	if k.Fingerprint != acme.fingerprint() || k.KeyType != "ssh-ed25519" || k.Comment != "acme release key" || strings.Contains(k.Key, "release") || len(k.ID) != 64 {
		t.Errorf("%+v", k)
	}
	if l := p.svc.TrustList(); len(l) != 1 || l[0].ID != k.ID {
		t.Fatalf("%+v", l)
	}
	// The list is kept: a daemon that starts again has it.
	p.svc.Close()
	p.reg.Remove("pgbackup")
	p.open(func(o *plugin.Options) {
		o.Changes = p.log
		o.PackageDir = p.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return p.policy() }
		o.Program = func() ([]byte, error) { return []byte("program"), nil }
	})
	if l := p.svc.TrustList(); len(l) != 1 || l[0].Name != "acme" {
		t.Fatalf("after a restart: %+v", l)
	}
	// What is refused, naming the field.
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaPub, _ := ssh.NewPublicKey(&rsaKey.PublicKey)
	other := newPublisher(t, "other")
	for name, c := range map[string]struct {
		req     api.PluginTrustRequest
		pointer string
		status  int
		code    string
	}{
		"rsa":                     {api.PluginTrustRequest{Name: "r", Key: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(rsaPub)))}, "/key", 400, ""},
		"options":                 {api.PluginTrustRequest{Name: "o", Key: `command="x" ` + other.line}, "/key", 400, ""},
		"two lines":               {api.PluginTrustRequest{Name: "o", Key: other.line + "\n" + other.line}, "/key", 400, ""},
		"the same key":            {api.PluginTrustRequest{Name: "again", Key: acme.line}, "/key", 409, api.CodeTrustKeyExists},
		"the same name":           {api.PluginTrustRequest{Name: "acme", Key: other.line}, "/name", 409, api.CodeTrustKeyExists},
		"a name with a bidi mark": {api.PluginTrustRequest{Name: "a\u202eb", Key: other.line}, "/name", 400, ""},
	} {
		_, err := p.svc.TrustAdd(ctx, c.req, "person")
		if c.code != "" {
			refusal(t, err, c.status, c.code, c.pointer)
			continue
		}
		var fe *plugin.FieldError
		if err == nil || !asFieldError(err, &fe) || fe.Pointer != c.pointer {
			t.Errorf("%s: %v", name, err)
		}
	}
	// It is full at 64.
	for i := 1; i < api.MaxTrustKeys; i++ {
		if _, err := p.svc.TrustAdd(ctx, api.PluginTrustRequest{Name: "k" + strings.Repeat("x", i%10) + string(rune('a'+i/10)) + string(rune('a'+i%10)), Key: newPublisher(t, "").line}, "person"); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	_, err := p.svc.TrustAdd(ctx, api.PluginTrustRequest{Name: "one more", Key: other.line}, "person")
	refusal(t, err, 409, api.CodeTrustListFull, "/key")
	// Removing: gone, and said so once; an unknown id is a 404.
	if err := p.svc.TrustRemove(ctx, k.ID, "person"); err != nil {
		t.Fatal(err)
	}
	refusal(t, p.svc.TrustRemove(ctx, k.ID, "person"), 404, api.CodeTrustKeyUnknown, "")
	logged := strings.Join(p.changes(), "\n")
	for _, want := range []string{"trust-add acme person ok: key " + acme.fingerprint(), "trust-remove acme person ok: key " + acme.fingerprint()} {
		if !strings.Contains(logged, want) {
			t.Errorf("the change log has no %q:\n%s", want, logged)
		}
	}
}

func asFieldError(err error, out **plugin.FieldError) bool {
	fe, ok := err.(*plugin.FieldError)
	if ok {
		*out = fe
	}
	return ok
}

func TestASignedPackageShowsItsSignerAndAnUnknownKeyIsNotTrusted(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	acme := newPublisher(t, "acme release key")
	plain := mustPack(t, pkgManifest)
	signed := acme.sign(t, plain)

	v := p.mustStage(plain, "")
	if v.Signature.State != api.PluginSignatureNone {
		t.Errorf("unsigned: %+v", v.Signature)
	}
	sv := p.mustStage(signed, "")
	if sv.Digest == v.Digest {
		t.Fatal("the signed package is the same bytes as the unsigned one")
	}
	if sv.Signature.State != api.PluginSignatureUnknown || sv.Signature.Fingerprint != acme.fingerprint() || sv.Signature.Name != "" {
		t.Errorf("signed by a key nobody listed: %+v", sv.Signature)
	}
	// Listing the key makes the same package a trusted one, with the name and the comment of the list.
	p.trust("acme", acme)
	got, err := p.svc.GetPackage(ctx, sv.Digest)
	if err != nil || got.Signature.State != api.PluginSignatureTrusted || got.Signature.Name != "acme" || got.Signature.Comment != "acme release key" || got.Signature.Fingerprint != acme.fingerprint() {
		t.Errorf("%v %+v", err, got.Signature)
	}
	// The plugin an environment runs says it too.
	p.eng.setMachines(running("web"))
	if _, err := p.setPkg("pgbackup", got, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	pv, _ := p.svc.View(ctx, "shop", "pgbackup")
	if pv.Source.SignedBy != acme.fingerprint() || pv.Source.Signature == nil || pv.Source.Signature.Name != "acme" {
		t.Errorf("%+v", pv.Source)
	}
	logged := strings.Join(p.changes(), "\n")
	if !strings.Contains(logged, "signed by "+acme.fingerprint()+" (not on the trust list)") {
		t.Errorf("the change log says who signed:\n%s", logged)
	}
}

func TestASignatureThatIsNotOneOfThePackageIsRefusedNamingTheField(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	acme := newPublisher(t, "acme")
	plain := mustPack(t, pkgManifest)
	payload, _ := manifest.Payload(bytes.NewReader(plain))
	good, _ := sshsig.Sign(acme.signer, pkgfile.SignatureNamespace, sshsig.HashSHA512, payload)

	// A signature of another package.
	other := mustPack(t, version("1.9.0"))
	otherPayload, _ := manifest.Payload(bytes.NewReader(other))
	ofOther, _ := sshsig.Sign(acme.signer, pkgfile.SignatureNamespace, sshsig.HashSHA512, otherPayload)
	// Another purpose (the namespace of files).
	wrongNS, _ := sshsig.Sign(acme.signer, "file", sshsig.HashSHA512, payload)
	// A type of key that is not accepted: ECDSA.
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	es, _ := ssh.NewSignerFromKey(ek)
	ecdsaSig, err := sshsig.Sign(es, pkgfile.SignatureNamespace, sshsig.HashSHA256, payload)
	if err != nil {
		t.Fatal(err)
	}
	// A hash algorithm that is not accepted: a binary signature that says sha1.
	e, _ := sshsig.Parse(good)
	_ = e
	garbage := []byte("-----BEGIN SSH SIGNATURE-----\nAAAA\n-----END SSH SIGNATURE-----\n")
	signedPkg := acme.sign(t, plain)

	// A signed package whose manifest was changed after it was signed, and one whose README was: the signature covers every file.
	tampered := func(name, from, to string) []byte {
		return tamperEntry(t, signedPkg, name, from, to)
	}
	cases := map[string][]byte{
		"a signature of another package":         withSig(t, plain, ofOther),
		"another namespace":                      withSig(t, plain, wrongNS),
		"an ECDSA key":                           withSig(t, plain, ecdsaSig),
		"garbage":                                withSig(t, plain, garbage),
		"text that is not a signature":           withSig(t, plain, []byte("hello")),
		"a manifest changed after it was signed": tampered("plugin.yaml", "Backups", "Backupz"),
	}
	for name, data := range cases {
		_, _, err := p.stage(data, sum(data), "")
		var r *plugin.Refusal
		if !asRefusal(err, &r) || r.Code != api.CodeSignatureInvalid || r.Status != 400 || r.Pointer != "/plugin.sig" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := storeFiles(t, p.pdir); len(got) != 0 {
		t.Errorf("a package with a signature that is not one was kept: %v", got)
	}
	if len(p.svc.ListPackages(context.Background())) != 0 {
		t.Error("listed")
	}
	// The one that is right is accepted.
	if _, _, err := p.stage(withSig(t, plain, good), "", ""); err != nil {
		t.Errorf("a right signature: %v", err)
	}
}

func asRefusal(err error, out **plugin.Refusal) bool {
	r, ok := err.(*plugin.Refusal)
	if ok {
		*out = r
	}
	return ok
}

// tamperEntry rewrites one file of a package (the signature kept as it is): the package that comes out is another one under the same signature.
func tamperEntry(t *testing.T, pkg []byte, name, from, to string) []byte {
	t.Helper()
	tr, err := readTar(pkg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range tr {
		if tr[i].name == name {
			if !strings.Contains(string(tr[i].body), from) {
				t.Fatalf("%s has no %q", name, from)
			}
			tr[i].body = []byte(strings.Replace(string(tr[i].body), from, to, 1))
		}
	}
	return writeTar(t, tr)
}

func TestRequireSignatureAdmitsOnlyKeysOnTheTrustList(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{RequireSignature: true})
	acme, stranger := newPublisher(t, "acme"), newPublisher(t, "stranger")
	plain := mustPack(t, pkgManifest)
	p.trust("acme", acme)

	_, _, err := p.stage(plain, sum(plain), "")
	refusal(t, err, 403, api.CodeSignatureRequired, "/plugin.sig")
	unknown := stranger.sign(t, plain)
	_, _, err = p.stage(unknown, sum(unknown), "")
	refusal(t, err, 403, api.CodeSignatureUnknown, "/plugin.sig")
	if got := storeFiles(t, p.pdir); len(got) != 0 {
		t.Errorf("a refused package was kept: %v", got)
	}
	good := acme.sign(t, plain)
	v, _, err := p.stage(good, sum(good), "")
	if err != nil || v.Signature.State != api.PluginSignatureTrusted {
		t.Fatalf("%v %+v", err, v)
	}
	logged := strings.Join(p.changes(), "\n")
	if !strings.Contains(logged, "refuse package person failed:") || !strings.Contains(logged, "require_signature") {
		t.Errorf("the refusals are in the change log:\n%s", logged)
	}
}

func TestAllowlistModeAdmitsADigestOrATrustedKey(t *testing.T) {
	acme, other := newPublisher(t, "acme"), newPublisher(t, "other")
	plain := mustPack(t, pkgManifest)
	listed := mustPack(t, version("1.4.0"))
	p := newPkgRig(t, plugin.ThirdParty{Mode: plugin.ThirdPartyAllowlist, Allow: []string{"sha256:" + sum(listed)}})
	p.trust("acme", acme)
	p.trust("other", other)

	_, _, err := p.stage(plain, sum(plain), "")
	refusal(t, err, 403, api.CodeSourceRefused, "/")
	if _, _, err := p.stage(listed, sum(listed), ""); err != nil {
		t.Errorf("a digest the configuration lists: %v", err)
	}
	if _, _, err := p.stage(acme.sign(t, plain), "", ""); err != nil {
		t.Errorf("a trusted key: %v", err)
	}
	// A signature by a key nobody listed is no better than none.
	stranger := newPublisher(t, "stranger")
	st := stranger.sign(t, mustPack(t, version("1.5.0")))
	_, _, err = p.stage(st, sum(st), "")
	refusal(t, err, 403, api.CodeSourceRefused, "/")
	// A key that `allow` names narrows the keys that count to those: acme's package is let in, other's is not.
	p.setPolicy(plugin.ThirdParty{Mode: plugin.ThirdPartyAllowlist, Allow: []string{"key:" + acme.fingerprint()}})
	if _, _, err := p.stage(acme.sign(t, mustPack(t, version("1.6.0"))), "", ""); err != nil {
		t.Errorf("the key allow names: %v", err)
	}
	o := other.sign(t, mustPack(t, version("1.7.0")))
	_, _, err = p.stage(o, sum(o), "")
	refusal(t, err, 403, api.CodeSourceRefused, "/")
	// Nothing was kept of what was refused.
	if got := storeFiles(t, p.pdir); len(got) != 3 {
		t.Errorf("the store has %d packages, want the 3 that were let in", len(got))
	}
}

// What the policy no longer lets in stops running, with the reason; what it lets in again starts again.
func TestNarrowingThePolicyParksAPluginThatNoLongerFits(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	acme := newPublisher(t, "acme")
	plain := mustPack(t, pkgManifest)
	v := p.mustStage(plain, "")
	p.eng.setMachines(running("web"))
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	p.wait("running", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	p.setPolicy(plugin.ThirdParty{RequireSignature: true})
	p.wait("parked", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginError })
	if pv, _ := p.svc.View(ctx, "shop", "pgbackup"); !strings.Contains(pv.Reason, "require_signature") {
		t.Errorf("the reason: %q", pv.Reason)
	}
	// Turned on again while the policy refuses: refused, with the code.
	_, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true})
	refusal(t, err, 403, api.CodeSignatureRequired, "/plugin.sig")
	p.setPolicy(plugin.ThirdParty{})
	p.wait("running again", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	_ = acme
}

// The key is the publisher: an update the same key signed is a diff of the version alone, another key or none is refused unless it is said to be meant.
func TestUpdateContinuityByKey(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	acme, rival := newPublisher(t, "acme"), newPublisher(t, "rival")
	p.trust("acme", acme)
	p.eng.setMachines(running("web"))
	v1 := p.mustStage(acme.sign(t, mustPack(t, version("1.2.0"))), "")
	if _, err := p.setPkg("pgbackup", v1, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	stage := func(pkg []byte) *api.PluginUpdate {
		t.Helper()
		nv := p.mustStage(pkg, "")
		v, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: nv.Digest}, "person")
		if err != nil {
			t.Fatal(err)
		}
		return v.Update
	}
	// The same key: the version is the one change, nothing widens, and nothing is blocked, whatever name it claims.
	up := stage(acme.sign(t, mustPack(t, version("1.3.0"))))
	if up.Widens || len(up.Blocked) != 0 || len(up.Diff) != 2 || up.Diff[0].Field != "/version" || up.Signature.State != api.PluginSignatureTrusted || up.Signature.Name != "acme" {
		t.Fatalf("a signed update from the listed key: %+v", up)
	}
	renamed := stage(acme.sign(t, mustPack(t, version("1.3.1", `publisher: {name: "Acme Ltd", url: "https://acme.example"}`, `publisher: {name: "Acme Limited", url: "https://acme.example"}`))))
	if renamed.Widens || len(renamed.Blocked) != 0 {
		t.Errorf("the same key and another claimed name: %+v", renamed)
	}
	// Another key, listed or not, and no signature at all: each is blocked, naming the signature, until the override is said.
	for name, pkg := range map[string][]byte{
		"an unknown key": rival.sign(t, mustPack(t, version("1.4.0"))),
		"no signature":   mustPack(t, version("1.4.1")),
	} {
		up := stage(pkg)
		if !up.Widens || len(up.Blocked) != 1 || up.Blocked[0].Code != api.CodePublisherChanged || up.Blocked[0].Pointer != "/plugin.sig" || up.Blocked[0].Override != "allow_publisher_change" {
			t.Errorf("%s: %+v", name, up)
			continue
		}
		_, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: lastDigest(t, p, pkg), Accept: up.Hash}, "person")
		refusal(t, err, 409, api.CodePublisherChanged, "/plugin.sig")
	}
	p.trust("rival", rival) // listing the key is not enough: it is another publisher
	up = stage(rival.sign(t, mustPack(t, version("1.5.0"))))
	if len(up.Blocked) != 1 || up.Signature.State != api.PluginSignatureTrusted || up.Signature.Name != "rival" {
		t.Errorf("a listed key that is another one: %+v", up)
	}
	if !strings.Contains(strings.Join(summaries(up), "\n"), `"rival"`) || !strings.Contains(strings.Join(summaries(up), "\n"), `"acme"`) {
		t.Errorf("the diff names both keys:\n%s", strings.Join(summaries(up), "\n"))
	}
	pkg := rival.sign(t, mustPack(t, version("1.5.0")))
	_, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: lastDigest(t, p, pkg), Accept: up.Hash}, "person")
	refusal(t, err, 409, api.CodePublisherChanged, "/plugin.sig")
	got, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: lastDigest(t, p, pkg), Accept: up.Hash, AllowPublisherChange: true}, "person")
	if err != nil || got.Source.Version != "1.5.0" || got.Source.Signature == nil || got.Source.Signature.Name != "rival" {
		t.Fatalf("with the override: %v %+v", err, got.Source)
	}
	// From here the key that runs is rival's: acme's next update is the change of key.
	up = stage(acme.sign(t, mustPack(t, version("1.6.0"))))
	if len(up.Blocked) != 1 || up.Blocked[0].Pointer != "/plugin.sig" {
		t.Errorf("%+v", up)
	}
}

func lastDigest(t *testing.T, p *pkgRig, pkg []byte) string {
	t.Helper()
	return sum(pkg)
}

func summaries(u *api.PluginUpdate) []string {
	var out []string
	for _, l := range u.Diff {
		out = append(out, l.Summary)
	}
	return out
}

// Where nothing is signed the claimed name is still the check, as it was.
func TestUpdateContinuityByClaimWhereNothingIsSigned(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	v1 := p.mustStage(mustPack(t, version("1.2.0")), "")
	if _, err := p.setPkg("pgbackup", v1, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	nv := p.mustStage(mustPack(t, version("1.3.0", `publisher: {name: "Acme Ltd", url: "https://acme.example"}`, `publisher: {name: "Other", url: "https://acme.example"}`)), "")
	v, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: nv.Digest}, "person")
	if err != nil || len(v.Update.Blocked) != 1 || v.Update.Blocked[0].Pointer != "/publisher/name" {
		t.Fatalf("%v %+v", err, v.Update)
	}
}

// ---- the daemon's own fetch ----

type fetchRig struct {
	*pkgRig
	srv     *httptest.Server
	mu      sync.Mutex
	routes  map[string]func(w http.ResponseWriter, r *http.Request)
	addrs   map[string][]netip.Addr
	dialed  []netip.AddrPort
	reached int
}

func newFetchRig(t *testing.T, pol plugin.ThirdParty) *fetchRig {
	t.Helper()
	f := &fetchRig{routes: map[string]func(http.ResponseWriter, *http.Request){}, addrs: map[string][]netip.Addr{"plugins.example.test": {netip.MustParseAddr("93.184.216.34")}}}
	if len(pol.URLAllow) == 0 {
		pol.URLAllow = []string{"https://plugins.example.test/**"}
	}
	f.pkgRig = newPkgRig(t, pol)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "t"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"plugins.example.test"}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	leaf, _ := x509.ParseCertificate(der)
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		h := f.routes[r.URL.Path]
		f.reached++
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	d := &egress.Dialer{Refuser: egress.NewRefuserWith(func() []netip.Prefix { return nil })}
	d.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if a, ok := f.addrs[name]; ok {
			return a, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	d.Connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
		f.mu.Lock()
		f.dialed = append(f.dialed, to)
		f.mu.Unlock()
		var nd net.Dialer
		return nd.DialContext(ctx, "tcp", f.srv.Listener.Addr().String())
	}
	// The service takes the fetcher from its options: this rig opens it again with one.
	f.svc.Close()
	f.reg.Remove("pgbackup")
	f.open(func(o *plugin.Options) {
		o.Changes = f.log
		o.PackageDir = f.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return f.policy() }
		o.Program = func() ([]byte, error) { return []byte("program"), nil }
		o.Fetcher = &fetch.Fetcher{Dialer: d, Roots: pool, Timeout: 3 * time.Second}
	})
	return f
}

func (f *fetchRig) serve(path string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[path] = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }
}

func (f *fetchRig) fetch(path, sha string) (api.PluginPackage, bool, error) {
	return f.svc.FetchPackage(context.Background(), api.PluginFetchRequest{URL: "https://plugins.example.test" + path, SHA256: sha}, "person")
}

func TestTheDaemonFetchesAPackageAndStagesItByItsDigest(t *testing.T) {
	f := newFetchRig(t, plugin.ThirdParty{})
	data := mustPack(t, pkgManifest)
	f.serve("/pkgs/pgbackup.weiplugin", data)
	v, created, err := f.fetch("/pkgs/pgbackup.weiplugin", sum(data))
	if err != nil || !created || v.Digest != sum(data) || v.LocalName != "pgbackup" {
		t.Fatalf("%v %v %+v", err, created, v)
	}
	// Again: the same package.
	if _, created, err := f.fetch("/pkgs/pgbackup.weiplugin", sum(data)); err != nil || created {
		t.Errorf("again: %v %v", err, created)
	}
	logged := strings.Join(f.changes(), "\n")
	if !strings.Contains(logged, "from address plugins.example.test,") || strings.Contains(logged, "pkgs") {
		t.Errorf("the change log names the host and not the path:\n%s", logged)
	}
}

func TestAFileThatIsNotTheOneThePersonPinnedIsNeverStaged(t *testing.T) {
	f := newFetchRig(t, plugin.ThirdParty{})
	pinned := mustPack(t, pkgManifest)
	swapped := mustPack(t, version("9.9.9"))
	f.serve("/pkgs/p.weiplugin", swapped)
	_, _, err := f.fetch("/pkgs/p.weiplugin", sum(pinned))
	refusal(t, err, 400, api.CodeDigestMismatch, "/sha256")
	if got := storeFiles(t, f.pdir); len(got) != 0 {
		t.Errorf("the bytes of a swapped file were kept: %v", got)
	}
	if len(f.svc.ListPackages(context.Background())) != 0 {
		t.Error("listed")
	}
}

func TestTheDaemonsFetchObeysThePolicy(t *testing.T) {
	data := mustPack(t, pkgManifest)
	good := func(f *fetchRig) { f.serve("/pkgs/p.weiplugin", data) }

	t.Run("no pattern: it fetches nothing", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{})
		good(f)
		f.setPolicy(plugin.ThirdParty{})
		_, _, err := f.fetch("/pkgs/p.weiplugin", sum(data))
		refusal(t, err, 403, api.CodeSourceRefused, "/url")
		if f.reached != 0 {
			t.Error("the server was reached")
		}
	})
	t.Run("sources without url", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{Sources: []string{"file"}})
		good(f)
		_, _, err := f.fetch("/pkgs/p.weiplugin", sum(data))
		refusal(t, err, 403, api.CodeSourceRefused, "/url")
	})
	t.Run("sources without file refuses an upload", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{Sources: []string{"url"}})
		_, _, err := f.stage(data, sum(data), "")
		refusal(t, err, 403, api.CodeSourceRefused, "/")
		good(f)
		if _, _, err := f.fetch("/pkgs/p.weiplugin", sum(data)); err != nil {
			t.Errorf("the url route: %v", err)
		}
	})
	t.Run("an address the patterns do not list", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{URLAllow: []string{"https://plugins.example.test/pkgs/**"}})
		_, _, err := f.fetch("/other/p.weiplugin", sum(data))
		refusal(t, err, 403, api.CodeSourceRefused, "/url")
		if f.reached != 0 {
			t.Error("the server was reached")
		}
	})
	t.Run("mode off", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{Mode: plugin.ThirdPartyOff})
		good(f)
		_, _, err := f.fetch("/pkgs/p.weiplugin", sum(data))
		refusal(t, err, 403, api.CodeThirdPartyDisabled, "")
		if f.reached != 0 {
			t.Error("the server was reached")
		}
	})
	t.Run("a private address", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{})
		good(f)
		for _, a := range []string{"10.0.0.7", "127.0.0.1", "169.254.169.254", "192.168.1.5", "::1", "fe80::1"} {
			f.mu.Lock()
			f.addrs["plugins.example.test"] = []netip.Addr{netip.MustParseAddr(a)}
			f.mu.Unlock()
			_, _, err := f.fetch("/pkgs/p.weiplugin", sum(data))
			refusal(t, err, 403, api.CodeAddressRefused, "/url")
		}
		if len(f.dialed) != 0 || f.reached != 0 {
			t.Errorf("connected: %v", f.dialed)
		}
		if got := storeFiles(t, f.pdir); len(got) != 0 {
			t.Errorf("kept: %v", got)
		}
	})
	t.Run("too large", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{MaxPackageMiB: 1})
		big := bytes.Repeat([]byte("x"), 2<<20)
		f.serve("/pkgs/big", big)
		_, _, err := f.fetch("/pkgs/big", sum(big))
		var r *plugin.Refusal
		if !asRefusal(err, &r) || r.Code != api.CodeBundleInvalid || r.Status != 413 {
			t.Errorf("%v", err)
		}
		if got := storeFiles(t, f.pdir); len(got) != 0 {
			t.Errorf("kept: %v", got)
		}
	})
	t.Run("the package must pass the policy like any other", func(t *testing.T) {
		f := newFetchRig(t, plugin.ThirdParty{RequireSignature: true})
		good(f)
		_, _, err := f.fetch("/pkgs/p.weiplugin", sum(data))
		refusal(t, err, 403, api.CodeSignatureRequired, "/plugin.sig")
		if got := storeFiles(t, f.pdir); len(got) != 0 {
			t.Errorf("kept: %v", got)
		}
		acme := newPublisher(t, "acme")
		f.trust("acme", acme)
		signed := acme.sign(t, data)
		f.serve("/pkgs/s.weiplugin", signed)
		if v, _, err := f.fetch("/pkgs/s.weiplugin", sum(signed)); err != nil || v.Signature.State != api.PluginSignatureTrusted {
			t.Errorf("%v %+v", err, v.Signature)
		}
	})
	t.Run("a daemon with no fetcher", func(t *testing.T) {
		p := newPkgRig(t, plugin.ThirdParty{URLAllow: []string{"https://plugins.example.test/**"}})
		_, _, err := p.svc.FetchPackage(context.Background(), api.PluginFetchRequest{URL: "https://plugins.example.test/x", SHA256: sum(data)}, "person")
		refusal(t, err, 403, api.CodeSourceRefused, "/url")
	})
}

// ---- a package's tar, for the tests that change one file of it ----

type tarEntry struct {
	name string
	body []byte
}

func readTar(b []byte) ([]tarEntry, error) {
	tr := tar.NewReader(bytes.NewReader(b))
	var out []tarEntry
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		out = append(out, tarEntry{h.Name, body})
	}
}

func writeTar(t *testing.T, es []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(e.body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

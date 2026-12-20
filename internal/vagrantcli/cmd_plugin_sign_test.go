package vagrantcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// A package at an https address: the command downloads it, and what it hands the daemon is the bytes whose digest the person pinned.
func TestPluginInstallFromAnAddress(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	file, digest := makeWeiPlugin(t, pkgPluginYAML)
	data, _ := os.ReadFile(file)
	other, _ := makeWeiPlugin(t, strings.Replace(pkgPluginYAML, "version: 1.2.0", "version: 9.9.9", 1))
	swapped, _ := os.ReadFile(other)

	far := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer far.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/p.weiplugin", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) })
	mux.HandleFunc("/swapped.weiplugin", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(swapped) })
	mux.HandleFunc("/same-host", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/p.weiplugin", http.StatusFound)
	})
	mux.HandleFunc("/other-host", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, far.URL+"/p.weiplugin", http.StatusFound)
	})
	mux.HandleFunc("/to-http", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "http://127.0.0.1:1/p.weiplugin", http.StatusFound)
	})
	mux.HandleFunc("/gone", http.NotFound)
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bytes.Repeat([]byte("x"), 4096)) })
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	// Both servers' certificates are trusted by the test's client, as a person's own would be.
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.tweak = func(a *App) {
		a.HTTP = srv.Client()
		tr := a.HTTP.Transport.(*http.Transport)
		tr.TLSClientConfig.RootCAs.AddCert(far.Certificate())
	}
	staged := func() int { pk, _ := r.cl.PluginPackages(context.Background()); return len(pk) }

	// The digest is required, and so is https.
	bad := p.do("plugin", "install", srv.URL+"/p.weiplugin")
	if bad.code == 0 || !strings.Contains(bad.errOut, "--sha256") {
		t.Errorf("no digest: %d %q", bad.code, bad.errOut)
	}
	bad = p.do("plugin", "install", "http://example.test/p.weiplugin", "--sha256", digest)
	if bad.code == 0 || !strings.Contains(bad.errOut, "only https") {
		t.Errorf("http: %d %q", bad.code, bad.errOut)
	}
	bad = p.do("plugin", "install", "https://user:secret@example.test/p.weiplugin", "--sha256", digest)
	if bad.code == 0 || !strings.Contains(bad.errOut, "user name or password") || strings.Contains(bad.errOut, "secret") {
		t.Errorf("a password in the address: %d %q", bad.code, bad.errOut)
	}
	if bad := p.do("plugin", "install", srv.URL+"/p.weiplugin", "--sha256", digest, "--daemon-fetch", "--follow"); bad.code == 0 || !strings.Contains(bad.errOut, "--follow") {
		t.Errorf("--follow with --daemon-fetch: %d %q", bad.code, bad.errOut)
	}

	// A file that is not the pinned one is dropped before the daemon is asked anything.
	bad = p.do("plugin", "install", srv.URL+"/swapped.weiplugin", "--sha256", digest)
	if bad.code == 0 || !strings.Contains(bad.errOut, "--sha256") || !strings.Contains(bad.errOut, digest) || !strings.Contains(bad.errOut, "dropped") {
		t.Errorf("a swapped file: %d %q", bad.code, bad.errOut)
	}
	// Not found, and too large.
	if bad := p.do("plugin", "install", srv.URL+"/gone", "--sha256", digest); bad.code == 0 || !strings.Contains(bad.errOut, "404") {
		t.Errorf("not found: %d %q", bad.code, bad.errOut)
	}
	old := maxDownload
	maxDownload = 1024
	bad = p.do("plugin", "install", srv.URL+"/big", "--sha256", digest)
	maxDownload = old
	if bad.code == 0 || !strings.Contains(bad.errOut, "larger than") {
		t.Errorf("too large: %d %q", bad.code, bad.errOut)
	}
	// Redirects: inside the host is fine, to another host is refused unless --follow, to http never.
	bad = p.do("plugin", "install", srv.URL+"/other-host", "--sha256", digest)
	if bad.code == 0 || !strings.Contains(bad.errOut, "another host") || !strings.Contains(bad.errOut, "--follow") {
		t.Errorf("a redirect to another host: %d %q", bad.code, bad.errOut)
	}
	bad = p.do("plugin", "install", srv.URL+"/to-http", "--sha256", digest, "--follow")
	if bad.code == 0 || !strings.Contains(bad.errOut, "not https") {
		t.Errorf("a redirect to http: %d %q", bad.code, bad.errOut)
	}
	if staged() != 0 {
		t.Fatalf("a refused install staged something")
	}
	// The ones that work.
	res := p.must("plugin", "install", srv.URL+"/same-host", "--sha256", "sha256:"+digest)
	contains(t, "install", res.out, "pgbackup 1.2.0", "Signed: no", "sha256:"+digest[:12], "Staged.")
	if staged() != 1 {
		t.Fatalf("staged %d", staged())
	}
	res = p.must("plugin", "install", srv.URL+"/other-host", "--sha256", digest, "--follow")
	contains(t, "install again", res.out, "The daemon had this package already")
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "wei-plugin-*.tmp")); len(left) != 0 {
		t.Errorf("downloads stay: %v", left)
	}
}

// The daemon's own fetch: refused unless its configuration lists the address, and never from a private address. (The test's server is on the
// loopback, which is exactly what must be refused.)
func TestPluginInstallByTheDaemonRefusesWhatItsConfigurationDoesNot(t *testing.T) {
	t.Parallel()
	file, digest := makeWeiPlugin(t, pkgPluginYAML)
	data, _ := os.ReadFile(file)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	for name, allow := range map[string][]string{"no pattern": nil, "a pattern that lists it": {"https://" + strings.TrimPrefix(srv.URL, "https://") + "/**"}} {
		r := startRigWith(t, func(o *daemon.Options) {
			o.Config.Plugins.ThirdParty.URLAllow = allow
		})
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
		p.tweak = func(a *App) { a.HTTP = srv.Client() }
		bad := p.do("plugin", "install", srv.URL+"/p.weiplugin", "--sha256", digest, "--daemon-fetch")
		if bad.code == 0 || !strings.Contains(bad.errOut, "/url") {
			t.Errorf("%s: %d %q", name, bad.code, bad.errOut)
		}
		if name == "no pattern" && !strings.Contains(bad.errOut, "url_allow") {
			t.Errorf("%s: it does not say which setting: %q", name, bad.errOut)
		}
		if pk, _ := r.cl.PluginPackages(context.Background()); len(pk) != 0 {
			t.Errorf("%s: staged %v", name, pk)
		}
	}
}

// keygen makes an Ed25519 key with ssh-keygen and returns its path (the public key is path + ".pub").
func keygen(t *testing.T, comment string) string {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	key := filepath.Join(t.TempDir(), "id")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return key
}

// sshSign signs payload as the documentation says: ssh-keygen -Y sign -n wei-plugin, from the standard input.
func sshSign(t *testing.T, key string, payload string) string {
	t.Helper()
	cmd := exec.Command("ssh-keygen", "-Y", "sign", "-n", "wei-plugin", "-f", key)
	cmd.Stdin = strings.NewReader(payload)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, errOut.String())
	}
	return out.String()
}

// A publisher signs with ssh-keygen and `plugin sign`; a person trusts the key; the review says who signed, by the name they gave and the fingerprint.
func TestPluginSignTrustAndTheReviewsOfASignedPackage(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	p := noDaemon(t)
	file, digest := makeWeiPlugin(t, pkgPluginYAML)
	key := keygen(t, "acme release \x1b[2J key")
	pub, _ := os.ReadFile(key + ".pub")
	dir := t.TempDir()
	sigFile := filepath.Join(dir, "p.sig")

	// What is signed is the payload: the same whatever the signature, so it can be signed again.
	payload := p.must("plugin", "payload", file).out
	if !strings.HasPrefix(payload, "wei-plugin-package 1\n") || !strings.Contains(payload, "\nplugin.yaml sha256:") {
		t.Fatalf("the payload:\n%s", payload)
	}
	if err := os.WriteFile(sigFile, []byte(sshSign(t, key, payload)), 0o600); err != nil {
		t.Fatal(err)
	}
	signed := filepath.Join(dir, "signed.weiplugin")
	res := p.must("plugin", "sign", file, sigFile, "-o", signed)
	contains(t, "sign", res.out, "Signed "+signed, "ssh-ed25519 SHA256:", "sha256:")
	if got := p.must("plugin", "payload", signed).out; got != payload {
		t.Errorf("the payload changed with the signature:\n%s\n%s", payload, got)
	}
	if bad := p.do("plugin", "sign", file, sigFile, "-o", signed); bad.code == 0 || !strings.Contains(bad.errOut, "--force") {
		t.Errorf("overwrote: %d %q", bad.code, bad.errOut)
	}
	// A signature of other bytes, or of another purpose, is refused naming the signature, and nothing is written.
	otherPkg, _ := makeWeiPlugin(t, strings.Replace(pkgPluginYAML, "version: 1.2.0", "version: 1.2.1", 1))
	if bad := p.do("plugin", "sign", otherPkg, sigFile, "-o", filepath.Join(dir, "x.weiplugin")); bad.code == 0 || !strings.Contains(bad.errOut, "/plugin.sig") {
		t.Errorf("a signature of another package: %d %q", bad.code, bad.errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.weiplugin")); err == nil {
		t.Error("a refused signature wrote a file")
	}
	cmd := exec.Command("ssh-keygen", "-Y", "sign", "-n", "file", "-f", key)
	cmd.Stdin = strings.NewReader(payload)
	wrongNS, _ := cmd.Output()
	wrongFile := filepath.Join(dir, "ns.sig")
	_ = os.WriteFile(wrongFile, wrongNS, 0o600)
	if bad := p.do("plugin", "sign", file, wrongFile, "-o", filepath.Join(dir, "x.weiplugin")); bad.code == 0 || !strings.Contains(bad.errOut, "/plugin.sig") {
		t.Errorf("a signature for another purpose: %d %q", bad.code, bad.errOut)
	}
	// Without a daemon the key is known and its owner is not.
	contains(t, "inspect", p.must("plugin", "inspect", signed).out, "Signed by a key that is not on your trust list: ssh-ed25519 SHA256:", "whether you trust the key is for the daemon's trust list")

	// With a daemon: the review of the same package says the key is not listed; trusting it names it.
	p = r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	res = p.must("plugin", "install", signed)
	contains(t, "unlisted", res.out, "Signed by a key that is not on your trust list", "counts for no more than an unsigned package", "signed by a key you have not listed")
	if bad := p.do("plugin", "trust", "add", key+".pub", "--name", "acme"); bad.code == 0 {
		t.Error("trusted without a yes")
	}
	res = p.must("plugin", "trust", "add", key+".pub", "--name", "acme", "-y")
	contains(t, "trust add", res.out, "Key: ssh-ed25519 SHA256:", "Key comment (the key's own text): acme release", "Trusted acme")
	lacks(t, "the key comment", res.out, "\x1b")
	if bad := p.do("plugin", "trust", "add", key+".pub", "--name", "again", "-y"); bad.code == 0 || !strings.Contains(bad.errOut, "/key") {
		t.Errorf("the same key twice: %d %q", bad.code, bad.errOut)
	}
	res = p.must("plugin", "trust", "list")
	contains(t, "trust list", res.out, "acme", "ssh-ed25519", "SHA256:")
	lacks(t, "trust list", res.out, "\x1b")
	contains(t, "trust list as machine-readable", p.must("--machine-readable", "plugin", "trust", "list").out, "plugin-trust")
	res = p.must("plugin", "install", signed)
	contains(t, "trusted", res.out, "Signed by: acme   ssh-ed25519 SHA256:", "The key is on your trust list", "signed by: acme SHA256:")
	contains(t, "packages", p.must("plugin", "packages").out, "signed by acme")
	// Another name for the key is another entry; a pipe cannot ask a question, so the key from the standard input needs -y.
	p.stdin = string(pub)
	if bad := p.do("plugin", "trust", "add", "-", "--name", "x"); bad.code == 0 || !strings.Contains(bad.errOut, "--yes") {
		t.Errorf("a key on the standard input: %d %q", bad.code, bad.errOut)
	}
	// Removing it: by name; the package then shows an unlisted key.
	res = p.must("plugin", "trust", "remove", "acme")
	contains(t, "remove", res.out, "No longer trusted: acme")
	if bad := p.do("plugin", "trust", "remove", "acme"); bad.code == 0 || !strings.Contains(bad.errOut, "no key") {
		t.Errorf("removed twice: %d %q", bad.code, bad.errOut)
	}
	contains(t, "packages", p.must("plugin", "packages").out, "signed by an unlisted key")
	_ = digest
}

// With require_signature on, an unsigned package is refused at the install naming /plugin.sig, and a package signed by a key that is not listed is too.
func TestPluginInstallUnderRequireSignature(t *testing.T) {
	t.Parallel()
	r := startRigWith(t, func(o *daemon.Options) { o.Config.Plugins.ThirdParty.RequireSignature = true })
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	file, _ := makeWeiPlugin(t, pkgPluginYAML)
	bad := p.do("plugin", "install", file)
	if bad.code == 0 || !strings.Contains(bad.errOut, "/plugin.sig") || !strings.Contains(bad.errOut, "require_signature") {
		t.Errorf("unsigned: %d %q", bad.code, bad.errOut)
	}
	key := keygen(t, "stranger")
	payload := p.must("plugin", "payload", file).out
	sig := filepath.Join(t.TempDir(), "s.sig")
	_ = os.WriteFile(sig, []byte(sshSign(t, key, payload)), 0o600)
	signed := filepath.Join(t.TempDir(), "s.weiplugin")
	p.must("plugin", "sign", file, sig, "-o", signed)
	bad = p.do("plugin", "install", signed)
	if bad.code == 0 || !strings.Contains(bad.errOut, "/plugin.sig") || !strings.Contains(bad.errOut, "trust list") {
		t.Errorf("an unlisted key: %d %q", bad.code, bad.errOut)
	}
	p.must("plugin", "trust", "add", key+".pub", "--name", "stranger", "-y")
	contains(t, "listed", p.must("plugin", "install", signed).out, "Signed by: stranger")
}

// An update is continuous by key: the key that signed what runs signs the next one; another key is refused until the person says --allow-publisher-change.
func TestPluginUpdateIsContinuousByKey(t *testing.T) {
	t.Parallel()
	serveProbe(t)
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	acme, rival := keygen(t, "acme"), keygen(t, "rival")
	dir := t.TempDir()
	signWith := func(key, yaml, name string) string {
		file, _ := makeWeiPlugin(t, yaml)
		payload := p.must("plugin", "payload", file).out
		sig := filepath.Join(dir, name+".sig")
		_ = os.WriteFile(sig, []byte(sshSign(t, key, payload)), 0o600)
		out := filepath.Join(dir, name+".weiplugin")
		p.must("plugin", "sign", file, sig, "-o", out)
		return out
	}
	p.must("plugin", "trust", "add", acme+".pub", "--name", "acme", "-y")
	v1 := signWith(acme, pkgPluginYAML, "v1")
	p.must("plugin", "install", v1, "--enable", "-y", "--machines", "all", "--env", env)
	v2 := signWith(acme, strings.Replace(pkgPluginYAML, "version: 1.2.0", "version: 1.3.0", 1), "v2")
	res := p.must("plugin", "update", "pgbackup", v2, "--env", env, "-y")
	contains(t, "a signed update by the same key", res.out, "Signed by: acme", "now runs version 1.3.0")
	lacks(t, "a signed update by the same key", res.out, "REFUSED")

	v3 := signWith(rival, strings.Replace(pkgPluginYAML, "version: 1.2.0", "version: 1.4.0", 1), "v3")
	bad := p.do("plugin", "update", "pgbackup", v3, "--env", env, "-y")
	if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "/plugin.sig") || !strings.Contains(bad.errOut, "--allow-publisher-change") {
		t.Errorf("another key: %d %q %q", bad.code, bad.out, bad.errOut)
	}
	contains(t, "the diff", bad.out, "Signed by a key that is not on your trust list", "REFUSED unless you mean it: /plugin.sig")
	res = p.must("plugin", "update", "pgbackup", "--package", sha(t, v3), "--env", env, "-y", "--allow-publisher-change")
	contains(t, "with the override", res.out, "now runs version 1.4.0")
}

func sha(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return sumHex(b)
}

func sumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

//go:build !windows

package guest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/certauth"
)

// certRig is a machine "web" of the environment "lab" with the plugin's own authority behind the relay's socket: what the agent asks goes
// through the real request, the real checks and the real signing, and nothing but the daemon's identification of the machine is made up.
type certRig struct {
	t      *testing.T
	auth   *certauth.Authority
	opts   CertOptions
	now    time.Time
	mu     sync.Mutex
	down   bool
	bodies []string // what the agent sent
}

func newCertRig(t *testing.T) *certRig {
	t.Helper()
	r := &certRig{t: t, now: time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)}
	auth, err := certauth.Open(t.TempDir(), func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now })
	if err != nil {
		t.Fatal(err)
	}
	r.auth = auth
	if _, err := auth.Ensure("lab"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "certs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "certs.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(r.serve)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	r.opts = CertOptions{StateDir: t.TempDir(), RunDir: filepath.Join(t.TempDir(), "certs"), RelayRoot: root, NotRoot: true, Now: func() time.Time { return r.clock() }}
	return r
}

func (r *certRig) clock() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
func (r *certRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}
func (r *certRig) setDown(v bool) { r.mu.Lock(); r.down = v; r.mu.Unlock() }

// serve is the plugin's machine endpoints, as the daemon would put them in front of it: the machine is the one the daemon says.
func (r *certRig) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	down := r.down
	r.mu.Unlock()
	if down {
		http.Error(w, `{"error":"the plugin is not running"}`, http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.bodies = append(r.bodies, string(body))
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch req.Method + " " + req.URL.Path {
	case "GET " + api.CertsPathMine:
		m, err := r.auth.Mine("lab", "web")
		if err != nil {
			http.Error(w, `{"error":"x"}`, 500)
			return
		}
		_ = json.NewEncoder(w).Encode(m)
	case "POST " + api.CertsPathIssue:
		var in struct{ CSR string }
		_ = json.Unmarshal(body, &in)
		res, err := r.auth.IssueInternal("lab", certauth.InternalRequest{Machine: "web", CSR: in.CSR, By: provapi.CertByAgent})
		if err != nil {
			var ref *certauth.Refusal
			if errors.As(err, &ref) {
				w.WriteHeader(400)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": ref.Why, "field": ref.Field})
				return
			}
			http.Error(w, `{"error":"x"}`, 500)
			return
		}
		_ = json.NewEncoder(w).Encode(res)
	default:
		http.Error(w, `{"error":"no such endpoint"}`, 404)
	}
}

func (r *certRig) grant(names ...string) {
	r.t.Helper()
	if _, err := r.auth.SetGrant("lab", certauth.GrantSet{Machine: "web", Names: names, Source: provapi.CertSourcePerson, By: "test"}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *certRig) cert(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := CertMain(args, &out, &errb, r.opts)
	return code, out.String(), errb.String()
}

func (r *certRig) manager() (*certManager, *[]string) {
	m := r.opts.manager()
	var ran []string
	m.hook = func(_ context.Context, script string, env []string) (string, error) {
		ran = append(ran, script+" "+strings.Join(env, " "))
		return "", nil
	}
	return m, &ran
}

func (r *certRig) verify(dir, name string, at time.Time) *x509.Certificate {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "cert.pem"))
	if err != nil {
		r.t.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	leaf, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		r.t.Fatal(err)
	}
	info, _ := r.auth.Info("lab", false)
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(info.EnvCA.PEM))
	chain, _ := os.ReadFile(filepath.Join(dir, "chain.pem"))
	inter.AppendCertsFromPEM(chain)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: inter, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		r.t.Fatalf("the certificate does not verify for %s against the root: %v", name, err)
	}
	// and the key is the certificate's
	kb, _ := os.ReadFile(filepath.Join(dir, "key.pem"))
	if _, err := tls.X509KeyPair(b, kb); err != nil {
		r.t.Fatalf("the key is not the certificate's: %v", err)
	}
	return leaf
}

func TestCertGetMakesTheKeyHereAndNeverSendsIt(t *testing.T) {
	r := newCertRig(t)
	r.grant("api")
	code, out, errs := r.cert("get", "web", "--name", "api", "--reload", "systemctl reload nginx")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	dir := filepath.Join(r.opts.RunDir, "web")
	leaf := r.verify(dir, "web.lab.wei.internal", r.clock())
	if len(leaf.DNSNames) != 2 || leaf.DNSNames[0] != "web.lab.wei.internal" || leaf.DNSNames[1] != "api.lab.wei.internal" {
		t.Errorf("names %v", leaf.DNSNames)
	}
	r.verify(dir, "api.lab.wei.internal", r.clock())
	for _, f := range []string{"cert.pem", "chain.pem", "fullchain.pem", "root.pem", "key.pem"} {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		want := os.FileMode(0o644)
		if f == "key.pem" {
			want = 0o600
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", f, fi.Mode().Perm(), want)
		}
	}
	// What was sent is a request and no key: nothing of the key leaves the machine.
	kb, _ := os.ReadFile(filepath.Join(dir, "key.pem"))
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bodies {
		if strings.Contains(b, "PRIVATE KEY") || strings.Contains(b, strings.TrimSpace(strings.Split(string(kb), "\n")[1])) {
			t.Errorf("the key went to the plugin: %.80s", b)
		}
	}
	// The record says what the agent will keep up to date.
	code, out, _ = func() (int, string, string) { r.mu.Unlock(); defer r.mu.Lock(); return r.cert("list") }()
	if code != 0 || !strings.Contains(out, "web.lab.wei.internal,api.lab.wei.internal") || !strings.Contains(out, "ok") {
		t.Errorf("list: %d %s", code, out)
	}
}

func TestCertGetWithoutAGrantSaysSo(t *testing.T) {
	r := newCertRig(t)
	code, _, errs := r.cert("get", "web")
	if code == 0 || !strings.Contains(errs, "no grant") || !strings.Contains(errs, "wei certs grant web") {
		t.Errorf("%d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(r.opts.RunDir, "web")); err == nil {
		t.Error("files were made without a grant")
	}
}

func TestCertGetRefusalsNameTheField(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	// A name the grant does not cover: the plugin refuses, and its words reach the person.
	code, _, errs := r.cert("get", "web", "--name", "other")
	if code == 0 || !strings.Contains(errs, "dns_names") {
		t.Errorf("another machine's name: %d %s", code, errs)
	}
	for _, args := range [][]string{{"get", "Web!"}, {"get", "web", "--dir", "relative/x"}, {"get", "web", "--dir", "/"}, {"get"}, {"get", "a", "b"}, {"rm"}, {"bogus"}} {
		if code, _, errs := r.cert(args...); code == 0 || errs == "" {
			t.Errorf("%v: %d %s", args, code, errs)
		}
	}
	if code, _, errs := r.cert("get", "web", "--name", "*.lab.wei.internal"); code == 0 || errs == "" {
		t.Errorf("a wildcard: %d %s", code, errs)
	}
}

// The agent renews at 2/3 of the life, by its clock, and runs the reload command then and not before.
func TestCertRenewalAtTwoThirdsOfTheLife(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	if code, _, errs := r.cert("get", "web", "--reload", "reload-it"); code != 0 {
		t.Fatal(errs)
	}
	m, ran := r.manager()
	ctx := context.Background()
	recs, _ := m.load()
	first := recs[0]
	life := first.NotAfter.Sub(first.NotBefore)
	if want := 7*24*time.Hour + 6*time.Hour; life != want {
		t.Fatalf("a certificate lasts %v, want %v (a week and the 6 hours it is dated back)", life, want)
	}
	// Until 2/3 of its life has gone: nothing is made, nothing reloads.
	r.advance(first.renewAt().Sub(r.clock()) - time.Minute)
	m.tick(ctx)
	recs, _ = m.load()
	if recs[0].Serial != first.Serial || len(*ran) != 0 {
		t.Fatalf("renewed too early: %s %v", recs[0].Serial, *ran)
	}
	// Past it: a new certificate (another key), the reload command once.
	r.advance(2 * time.Minute)
	oldKey, _ := os.ReadFile(filepath.Join(first.Dir, "key.pem"))
	m.tick(ctx)
	recs, _ = m.load()
	if recs[0].Serial == first.Serial || recs[0].Error != "" {
		t.Fatalf("not renewed: %+v", recs[0])
	}
	if len(*ran) != 1 || !strings.Contains((*ran)[0], "reload-it") || !strings.Contains((*ran)[0], "WEI_CERT_NAME=web") {
		t.Fatalf("the reload command: %v", *ran)
	}
	if k, _ := os.ReadFile(filepath.Join(first.Dir, "key.pem")); bytes.Equal(k, oldKey) {
		t.Error("the key was kept")
	}
	r.verify(first.Dir, "web.lab.wei.internal", r.clock())
	if !recs[0].renewAt().After(r.clock()) {
		t.Errorf("the new certificate is due at once: %v", recs[0].renewAt())
	}
	// Ticks that follow do nothing.
	m.tick(ctx)
	if len(*ran) != 1 {
		t.Errorf("a reload without a renewal: %v", *ran)
	}
}

// With a policy of other days the certificate's life, and so the renewal, follows it.
func TestCertRenewalFollowsThePolicy(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	if _, err := r.auth.SetPolicy(30, "test"); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := r.cert("get", "web"); code != 0 {
		t.Fatal(errs)
	}
	m, _ := r.manager()
	recs, _ := m.load()
	if got, want := recs[0].renewAt().Sub(recs[0].NotBefore), (30*24*time.Hour+6*time.Hour)*2/3; got != want {
		t.Errorf("renewal at %v of the life, want %v", got, want)
	}
}

// A failing reload command leaves the new certificate in place and says why in the record.
func TestCertReloadFailureIsKeptAndUndoesNothing(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	r.cert("get", "web", "--reload", "false")
	m, _ := r.manager()
	m.hook = func(context.Context, string, []string) (string, error) { return "boom", errors.New("exit status 1") }
	recs, _ := m.load()
	r.advance(recs[0].renewAt().Sub(r.clock()) + time.Minute)
	m.tick(context.Background())
	recs, _ = m.load()
	if !strings.Contains(recs[0].Error, "reload command failed") || !recs[0].filesThere() || !recs[0].NotAfter.After(r.clock()) {
		t.Errorf("%+v", recs[0])
	}
	r.verify(recs[0].Dir, "web.lab.wei.internal", r.clock())
}

// The default folder is on tmpfs: after a reboot the files are gone, and the agent makes them again (and reloads).
func TestCertFilesLostAtRebootAreMadeAgain(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	r.cert("get", "web", "--reload", "r")
	m, ran := r.manager()
	recs, _ := m.load()
	if err := os.RemoveAll(recs[0].Dir); err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	r.verify(recs[0].Dir, "web.lab.wei.internal", r.clock())
	if len(*ran) != 1 {
		t.Errorf("reload after the files came back: %v", *ran)
	}
}

// What the plugin says was revoked, or that is no longer granted, is taken out of the machine, and the reload command does not run: the
// certificate must not stay in use.
func TestCertRevokedOrUngrantedIsRemovedAndNotReloaded(t *testing.T) {
	r := newCertRig(t)
	r.grant("second")
	r.cert("get", "web", "--reload", "r")
	if code, _, errs := r.cert("get", "second", "--name", "web", "--reload", "r"); code != 0 {
		t.Fatal(errs)
	}
	m, ran := r.manager()
	recs, _ := m.load()
	if len(recs) != 2 {
		t.Fatalf("%d records", len(recs))
	}
	var web *certRecord
	for _, x := range recs {
		if x.Name == "web" {
			web = x
		}
	}
	found, err := r.auth.RevokeSerial("lab", web.Serial, "person")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	m.tick(context.Background())
	if _, err := os.Stat(filepath.Join(web.Dir, "cert.pem")); err == nil {
		t.Error("a revoked certificate is still in the machine")
	}
	if _, err := os.Stat(m.path("web")); err == nil {
		t.Error("the record of a revoked certificate stays")
	}
	if len(*ran) != 0 {
		t.Errorf("reload ran for a revoked certificate: %v", *ran)
	}
	recs, _ = m.load()
	if len(recs) != 1 || recs[0].Name != "second" || !recs[0].filesThere() {
		t.Fatalf("the other certificate went too: %+v", recs)
	}
	// The grant goes: everything the machine holds is revoked, and goes.
	if _, err := r.auth.RevokeGrant("lab", "web", "person"); err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	if recs, _ = m.load(); len(recs) != 0 {
		t.Errorf("%+v", recs)
	}
	if len(*ran) != 0 {
		t.Errorf("reload ran: %v", *ran)
	}
}

// When the environment CA is made again its certificates are revoked for reissue: the agent makes the certificate again at once (a new key, the new
// chain) and runs the reload command; the inspection CA made again changes nothing of the machine's certificates.
func TestCertRevokedByARotationIsMadeAgainAndReloaded(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	if code, _, errs := r.cert("get", "web", "--reload", "r"); code != 0 {
		t.Fatal(errs)
	}
	m, ran := r.manager()
	recs, _ := m.load()
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	old := recs[0]
	oldSerial, dir := old.Serial, old.Dir
	// The inspection CA made again: nothing happens to the certificate.
	if err := r.auth.Rotate("lab", certauth.CAInspection, "person"); err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	if recs, _ = m.load(); len(recs) != 1 || recs[0].Serial != oldSerial || len(*ran) != 0 {
		t.Fatalf("the inspection rotation touched the machine: %+v %v", recs, *ran)
	}
	if err := r.auth.Rotate("lab", certauth.CAEnvironment, "person"); err != nil {
		t.Fatal(err)
	}
	m.tick(context.Background())
	recs, _ = m.load()
	if len(recs) != 1 || recs[0].Serial == oldSerial || !recs[0].filesThere() {
		t.Fatalf("the certificate was not made again: %+v", recs)
	}
	if len(*ran) != 1 {
		t.Fatalf("the reload command ran %d times: %v", len(*ran), *ran)
	}
	r.verify(dir, "web.lab.wei.internal", r.clock()) // against the new root
}

// A plugin that does not answer takes nothing away and the certificate stays in use until it ends.
func TestCertPluginDownChangesNothing(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	r.cert("get", "web")
	m, ran := r.manager()
	recs, _ := m.load()
	r.setDown(true)
	r.advance(recs[0].renewAt().Sub(r.clock()) + time.Minute)
	m.tick(context.Background())
	recs, _ = m.load()
	if !recs[0].filesThere() || recs[0].Error == "" || len(*ran) != 0 {
		t.Fatalf("%+v %v", recs[0], *ran)
	}
	// It tries again after a while, and not before.
	failedAt, serial := recs[0].Tried, recs[0].Serial
	r.setDown(false)
	r.advance(time.Minute)
	m.tick(context.Background())
	if recs, _ = m.load(); !recs[0].Tried.Equal(failedAt) {
		t.Error("it tried again at once")
	}
	r.advance(certsRetry)
	m.tick(context.Background())
	if recs, _ = m.load(); recs[0].Error != "" || recs[0].Serial == serial {
		t.Errorf("%+v", recs[0])
	}
}

func TestCertRemoveDeletesTheFilesAndTheRecord(t *testing.T) {
	r := newCertRig(t)
	r.grant()
	r.cert("get", "web", "--dir", filepath.Join(t.TempDir(), "mine"))
	m, _ := r.manager()
	recs, _ := m.load()
	if code, out, errs := r.cert("rm", "web"); code != 0 {
		t.Fatalf("%s %s", out, errs)
	}
	if _, err := os.Stat(recs[0].Dir); err == nil {
		t.Error("the folder is still there")
	}
	if code, _, _ := r.cert("rm", "web"); code == 0 {
		t.Error("removing what is not there succeeded")
	}
	if recs, _ = m.load(); len(recs) != 0 {
		t.Errorf("%+v", recs)
	}
}

func TestCertCommandIsRootsAndWindowsRefuses(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	var out, errb bytes.Buffer
	if code := CertMain([]string{"list"}, &out, &errb, CertOptions{StateDir: t.TempDir()}); code == 0 || !strings.Contains(errb.String(), "run as root") {
		t.Errorf("%d %s", code, errb.String())
	}
}

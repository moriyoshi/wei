//go:build !windows

package guest

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func coverRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"usr/local/share/ca-certificates", "etc/ssl/certs", "etc/profile.d", "usr/lib/jvm/java-17/lib/security"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(root, "etc/ssl/certs/ca-certificates.crt"), []byte("-----BEGIN CERTIFICATE-----\nSYSTEM-BUNDLE-ENTRY\n-----END CERTIFICATE-----\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "usr/lib/jvm/java-17/lib/security/cacerts"), []byte("jks"), 0o644)
	return root
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// The environment CA and the inspection CA are two certificates of one machine: each has its file in the trust store, and the programs with a store
// of their own are covered for both; taking one out leaves the other trusted and covered.
func TestTheEnvironmentCAAndTheInspectionCALiveSideBySideInAMachine(t *testing.T) {
	root := coverRoot(t)
	st, ran := rootedStore(root, "update-ca-certificates", "keytool")
	insp, env := newEgressCAManagers(t.TempDir(), nil, st)
	e := testCA(t, "abcd1234")
	i := testCA(t, "abcd1234")
	store := filepath.Join(root, "usr/local/share/ca-certificates")

	if _, err := env.put(e); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(store, "wei-env-abcd1234.crt")) || exists(filepath.Join(store, "wei-egress-abcd1234.crt")) {
		t.Fatalf("one CA, one file: %v", ran.got)
	}
	got, err := insp.put(i)
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(store, "wei-env-abcd1234.crt")) || !exists(filepath.Join(store, "wei-egress-abcd1234.crt")) {
		t.Fatal("both CAs have their own file")
	}
	// The coverage is made over both and says so.
	if c := coverOf(got, "Programs that use the system"); c == nil || !strings.Contains(c.Detail, "the environment CA and the inspection CA") {
		t.Fatalf("%+v", got.Coverage)
	}
	pemAll, _ := os.ReadFile(filepath.Join(root, "usr/local/share/wei-egress/ca.pem"))
	if !strings.Contains(string(pemAll), e.Certificate) || !strings.Contains(string(pemAll), i.Certificate) {
		t.Fatalf("the Node file lacks a CA: %q", pemAll)
	}
	bundle, _ := os.ReadFile(filepath.Join(root, "usr/local/share/wei-egress/ca-bundle.pem"))
	if !strings.Contains(string(bundle), "SYSTEM-BUNDLE-ENTRY") || !strings.Contains(string(bundle), e.Certificate) || !strings.Contains(string(bundle), i.Certificate) {
		t.Fatal("the Python bundle lacks a CA")
	}
	var aliases []string
	for _, c := range ran.got {
		if strings.HasPrefix(c, "keytool -importcert") {
			for _, a := range []string{"wei-env-abcd1234", "wei-egress-abcd1234"} {
				if strings.Contains(c, "-alias "+a+" ") {
					aliases = append(aliases, a)
				}
			}
		}
	}
	if len(aliases) < 2 {
		t.Fatalf("Java got %v: %v", aliases, ran.got)
	}

	// The inspection CA goes (no rule inspects any more): the environment CA stays trusted and covered.
	if _, err := insp.remove(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(store, "wei-egress-abcd1234.crt")) || !exists(filepath.Join(store, "wei-env-abcd1234.crt")) {
		t.Fatal("removing the inspection CA touched the environment CA")
	}
	pemAll, _ = os.ReadFile(filepath.Join(root, "usr/local/share/wei-egress/ca.pem"))
	if !strings.Contains(string(pemAll), e.Certificate) || strings.Contains(string(pemAll), i.Certificate) {
		t.Fatalf("the Node file after the inspection CA left: %q", pemAll)
	}
	if st := env.get(); !st.Installed || coverOf(st, "Programs that use the system") == nil || !strings.Contains(coverOf(st, "Programs that use the system").Detail, "the environment CA") ||
		strings.Contains(coverOf(st, "Programs that use the system").Detail, "inspection") {
		t.Fatalf("%+v", st)
	}
	var deleted bool
	for _, c := range ran.got {
		deleted = deleted || strings.HasPrefix(c, "keytool -delete -alias wei-egress-abcd1234")
	}
	if !deleted {
		t.Fatal("the inspection CA's Java alias stays")
	}

	// The environment CA goes (the plugin is turned off): nothing of the agent's is left.
	if _, err := env.remove(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"usr/local/share/ca-certificates/wei-env-abcd1234.crt", "usr/local/share/wei-egress/ca.pem", "usr/local/share/wei-egress/ca-bundle.pem", "etc/profile.d/wei-egress-ca.sh"} {
		if exists(filepath.Join(root, f)) {
			t.Errorf("%s stays", f)
		}
	}
	if env.get().Installed || insp.get().Installed {
		t.Fatal("a record stays")
	}
}

// The environment CA made again replaces the old one in place, and a machine that has one of another environment is told so.
func TestAnEnvironmentCAMadeAgainReplacesTheOldOne(t *testing.T) {
	root := coverRoot(t)
	st, _ := rootedStore(root, "update-ca-certificates")
	_, env := newEgressCAManagers(t.TempDir(), nil, st)
	a, b := testCA(t, "abcd1234"), testCA(t, "abcd1234")
	if _, err := env.put(a); err != nil {
		t.Fatal(err)
	}
	if _, err := env.put(b); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(root, "usr/local/share/ca-certificates/wei-env-abcd1234.crt"))
	if string(got) != b.Certificate {
		t.Fatal("the old environment CA is still the trusted one")
	}
	var ce errCoded
	if _, err := env.put(testCA(t, "ffff0000")); !errors.As(err, &ce) || ce.status != 409 {
		t.Fatalf("another environment: %v", err)
	}
}

func TestTheEnvironmentCAHasItsOwnRouteAndCapability(t *testing.T) {
	root := coverRoot(t)
	s, err := NewServer(Options{StateDir: t.TempDir(), EgressRoot: root, EgressListen: func(int) []string { return []string{"127.0.0.1:0"} }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	var env, insp bool
	for _, c := range Capabilities() {
		env, insp = env || c == api.CapEgressEnvCA, insp || c == api.CapEgressCA
	}
	if !env || !insp {
		t.Fatalf("capabilities: %v", Capabilities())
	}
	ca := testCA(t, "aaaa1111")
	body := `{"environment":"aaaa1111","certificate":` + jsonString(ca.Certificate) + `}`
	if st, b := do("PUT", api.PathEgressEnvCA, body); st != 200 || !strings.Contains(b, `"installed":true`) || !strings.Contains(b, `"kind":"environment"`) {
		t.Fatalf("%d %s", st, b)
	}
	// The inspection route does not see it, and the file has the environment CA's name.
	if st, b := do("GET", api.PathEgressCA, ""); st != 200 || strings.Contains(b, `"installed":true`) {
		t.Fatalf("%d %s", st, b)
	}
	if !exists(filepath.Join(root, "usr/local/share/ca-certificates/wei-env-aaaa1111.crt")) {
		t.Fatal("no file for the environment CA")
	}
	if st, _ := do("PUT", api.PathEgressEnvCA, `{"environment":"aaaa1111","certificate":"x","admin":true}`); st != 400 {
		t.Fatalf("an unknown field: %d", st)
	}
	// A restart of the agent remembers it, and a removal takes the file out.
	s2, err := NewServer(Options{StateDir: s.opts.StateDir, EgressRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if st := s2.egressEnvCA.get(); !st.Installed || st.Environment != "aaaa1111" {
		t.Fatalf("%+v", st)
	}
	if st, b := do("DELETE", api.PathEgressEnvCA, ""); st != 200 || strings.Contains(b, `"installed":true`) {
		t.Fatalf("%d %s", st, b)
	}
	if exists(filepath.Join(root, "usr/local/share/ca-certificates/wei-env-aaaa1111.crt")) {
		t.Fatal("the file stays")
	}
	// Removing when there is none is not an error.
	if st, _ := do("DELETE", api.PathEgressEnvCA, ""); st != 200 {
		t.Fatalf("%d", st)
	}
}

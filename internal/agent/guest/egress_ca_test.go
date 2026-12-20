//go:build !windows

package guest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func testCA(t *testing.T, label string, mod ...func(*x509.Certificate)) api.EgressCAConfig {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "wei egress CA " + label},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	for _, m := range mod {
		m(tmpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return api.EgressCAConfig{Environment: label, Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

type ranCmds struct{ got []string }

func (r *ranCmds) run(name string, args ...string) (string, error) {
	r.got = append(r.got, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	return "", nil
}

func rootedStore(root string, tools ...string) (*unixCAStore, *ranCmds) {
	r := &ranCmds{}
	return &unixCAStore{root: root, run: r.run, have: func(n string) bool {
		for _, t := range tools {
			if t == n {
				return true
			}
		}
		return false
	}}, r
}

func TestCAIsPutWhereEachFamilyOfDistributionsReadsIt(t *testing.T) {
	for _, c := range []struct {
		name, dir, file, cmd string
		tools                []string
	}{
		{"Debian and Ubuntu", "usr/local/share/ca-certificates", "wei-egress-abcd1234.crt", "update-ca-certificates", []string{"update-ca-certificates"}},
		{"Alpine", "usr/local/share/ca-certificates", "wei-egress-abcd1234.crt", "update-ca-certificates", []string{"update-ca-certificates"}},
		{"Fedora and RHEL", "etc/pki/ca-trust/source/anchors", "wei-egress-abcd1234.pem", "update-ca-trust extract", []string{"update-ca-trust"}},
		{"Arch", "etc/ca-certificates/trust-source/anchors", "wei-egress-abcd1234.crt", "update-ca-trust extract", []string{"update-ca-trust", "update-ca-certificates"}},
		{"SUSE", "etc/pki/trust/anchors", "wei-egress-abcd1234.pem", "update-ca-certificates", []string{"update-ca-certificates"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, c.dir), 0o755); err != nil {
				t.Fatal(err)
			}
			st, ran := rootedStore(root, c.tools...)
			cfg := testCA(t, "abcd1234")
			cert, pemb, err := parseCA(cfg, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			stores, _, err := st.Install("wei-egress-abcd1234", cert, pemb)
			if err != nil || len(stores) != 1 {
				t.Fatalf("%v %v", stores, err)
			}
			b, err := os.ReadFile(filepath.Join(root, c.dir, c.file))
			if err != nil || string(b) != cfg.Certificate {
				t.Fatalf("%v %q", err, b)
			}
			if len(ran.got) != 1 || ran.got[0] != c.cmd {
				t.Fatalf("ran %v, want %s", ran.got, c.cmd)
			}
			// Again: nothing changes, and the program does not run again.
			if _, _, err := st.Install("wei-egress-abcd1234", cert, pemb); err != nil || len(ran.got) != 1 {
				t.Fatalf("%v %v", err, ran.got)
			}
			if err := st.Remove("wei-egress-abcd1234", cert); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, c.dir, c.file)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the file stays: %v", err)
			}
			if len(ran.got) != 2 || ran.got[1] != c.cmd {
				t.Fatalf("ran %v", ran.got)
			}
			// Nothing to remove: not an error, nothing run.
			if err := st.Remove("wei-egress-abcd1234", cert); err != nil || len(ran.got) != 2 {
				t.Fatalf("%v %v", err, ran.got)
			}
		})
	}
}

func TestAMachineWithoutTheToolsIsToldItCannot(t *testing.T) {
	st, _ := rootedStore(t.TempDir())
	cfg := testCA(t, "abcd1234")
	cert, pemb, _ := parseCA(cfg, time.Now())
	_, _, err := st.Install("wei-egress-abcd1234", cert, pemb)
	var ns errCANoStore
	if !errors.As(err, &ns) || !strings.Contains(err.Error(), "update-ca-certificates") {
		t.Fatalf("%v", err)
	}
}

func TestAFileThatIsNotTheAgentsIsNotOverwrittenAndOnlyTheAgentsFilesAreRemoved(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "usr/local/share/ca-certificates")
	_ = os.MkdirAll(dir, 0o755)
	theirs := filepath.Join(dir, "wei-egress-abcd1234.crt")
	if err := os.WriteFile(theirs, []byte("not a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "corp-root.crt")
	if err := os.WriteFile(other, []byte("corp"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := rootedStore(root, "update-ca-certificates")
	cfg := testCA(t, "abcd1234")
	cert, pemb, _ := parseCA(cfg, time.Now())
	if _, _, err := st.Install("wei-egress-abcd1234", cert, pemb); err == nil {
		t.Fatal("a file that is not a certificate was replaced")
	}
	if b, _ := os.ReadFile(theirs); string(b) != "not a certificate" {
		t.Fatal("changed")
	}
	_ = os.Remove(theirs)
	if _, _, err := st.Install("wei-egress-abcd1234", cert, pemb); err != nil {
		t.Fatal(err)
	}
	if err := st.Remove("wei-egress-*", nil); err != nil { // no record: everything with the agent's name goes
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "corp" {
		t.Fatal("somebody else's certificate was touched")
	}
	if _, err := os.Stat(theirs); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the agent's own file stays")
	}
}

func TestParseCARefusesWhatIsNotAnEnvironmentsSelfSignedCA(t *testing.T) {
	good := testCA(t, "abcd1234")
	two := good
	two.Certificate += good.Certificate
	leaf := testCA(t, "abcd1234", func(c *x509.Certificate) {
		c.IsCA, c.MaxPathLenZero, c.KeyUsage = false, false, x509.KeyUsageDigitalSignature
	})
	expired := testCA(t, "abcd1234", func(c *x509.Certificate) {
		c.NotAfter = time.Now().Add(-time.Minute)
		c.NotBefore = time.Now().Add(-time.Hour)
	})
	for name, c := range map[string]api.EgressCAConfig{
		"two certificates":     two,
		"not a certificate":    {Environment: "abcd1234", Certificate: "hello"},
		"empty":                {Environment: "abcd1234"},
		"a key":                {Environment: "abcd1234", Certificate: "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"},
		"not a CA":             leaf,
		"expired":              expired,
		"a label of another":   {Environment: "ffff0000", Certificate: good.Certificate},
		"a label that is path": {Environment: "../../etc", Certificate: good.Certificate},
		"too long":             {Environment: "abcd1234", Certificate: strings.Repeat("A", api.MaxEgressCA+1)},
	} {
		if _, _, err := parseCA(c, time.Now()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := parseCA(good, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestCAHTTPRoutesKeepOneEnvironmentsCAAndTakeItOut(t *testing.T) {
	root := t.TempDir()
	s, err := NewServer(Options{StateDir: t.TempDir(), EgressRoot: root, EgressListen: func(int) []string { return []string{"127.0.0.1:0"} }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	do := func(method string, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+api.PathEgressCA, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	has := false
	for _, c := range Capabilities() {
		has = has || c == api.CapEgressCA
	}
	if !has {
		t.Fatalf("the agent does not say egress-ca/1: %v", Capabilities())
	}
	put := func(c api.EgressCAConfig) (int, string) {
		return do("PUT", `{"environment":"`+c.Environment+`","certificate":`+jsonString(c.Certificate)+`}`)
	}
	a := testCA(t, "aaaa1111")
	if st, b := put(a); st != 200 || !strings.Contains(b, `"installed":true`) || !strings.Contains(b, `"environment":"aaaa1111"`) {
		t.Fatalf("%d %s", st, b)
	}
	if st, b := put(a); st != 200 {
		t.Fatalf("again: %d %s", st, b)
	}
	if st, b := do("GET", ""); st != 200 || !strings.Contains(b, `"installed":true`) {
		t.Fatalf("%d %s", st, b)
	}
	// The certificate is in the trust store the agent was given, and the record of it is private.
	if m, _ := filepath.Glob(filepath.Join(root, "usr/local/share/ca-certificates", "wei-egress-aaaa1111.crt")); len(m) != 1 {
		t.Fatalf("not in the store: %v", m)
	}
	// Another environment's CA is refused while this one is there.
	if st, _ := put(testCA(t, "bbbb2222")); st != 409 {
		t.Fatalf("another environment's CA: %d", st)
	}
	// The same environment made it again: the new one replaces the old.
	b2 := testCA(t, "aaaa1111")
	if st, body := put(b2); st != 200 {
		t.Fatalf("%d %s", st, body)
	}
	got, _ := os.ReadFile(filepath.Join(root, "usr/local/share/ca-certificates", "wei-egress-aaaa1111.crt"))
	if string(got) != b2.Certificate {
		t.Fatal("the old certificate is still the one that is trusted")
	}
	// A restart of the agent remembers it (and a removal then works).
	s2, err := NewServer(Options{StateDir: s.opts.StateDir, EgressRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if st := s2.egressCA.get(); !st.Installed || st.Environment != "aaaa1111" {
		t.Fatalf("%+v", st)
	}
	if st, body := do("DELETE", ""); st != 200 || strings.Contains(body, `"installed":true`) {
		t.Fatalf("%d %s", st, body)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/local/share/ca-certificates", "wei-egress-aaaa1111.crt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the certificate stays after the removal")
	}
	// Now another environment's CA is accepted.
	if st, _ := put(testCA(t, "bbbb2222")); st != 200 {
		t.Fatalf("%d", st)
	}
	// Removing when there is none is not an error.
	do("DELETE", "")
	if st, _ := do("DELETE", ""); st != 200 {
		t.Fatalf("%d", st)
	}
	if st, _ := do("PUT", `{"environment":"aaaa1111","certificate":"x","admin":true}`); st != 400 {
		t.Fatalf("an unknown field: %d", st)
	}
}

func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

//go:build !windows

package guest

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// newEgressCAManager is the inspection CA's manager alone (the other kind's is not used by the test).
func newEgressCAManager(stateDir string, lg *log.Logger, store caStore) *egressCAManager {
	m, _ := newEgressCAManagers(stateDir, lg, store)
	return m
}

func coverOf(st api.EgressCAStatus, prefix string) *api.EgressCACoverage {
	for i := range st.Coverage {
		if strings.HasPrefix(st.Coverage[i].Target, prefix) {
			return &st.Coverage[i]
		}
	}
	return nil
}

// The report says what the agent did and what it could not, and what it made it takes away with the CA.
func TestTheAgentCoversProgramsWithTheirOwnTrustAndSaysWhatItCouldNot(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"usr/local/share/ca-certificates", "etc/ssl/certs", "etc/profile.d", "usr/lib/jvm/java-17/lib/security", "usr/lib/firefox"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sys := "-----BEGIN CERTIFICATE-----\nSYSTEM-BUNDLE-ENTRY\n-----END CERTIFICATE-----\n"
	_ = os.WriteFile(filepath.Join(root, "etc/ssl/certs/ca-certificates.crt"), []byte(sys), 0o644)
	_ = os.WriteFile(filepath.Join(root, "usr/lib/jvm/java-17/lib/security/cacerts"), []byte("jks"), 0o644)
	// Somebody's own line in /etc/environment and the proxy's lines stay.
	_ = os.WriteFile(filepath.Join(root, "etc/environment"), []byte("LANG=C\nhttp_proxy=http://127.0.0.1:3128 # wei-egress\n"), 0o644)
	st, ran := rootedStore(root, "update-ca-certificates", "keytool")
	m := newEgressCAManager(t.TempDir(), log.New(os.Stderr, "", 0), st)
	cfg := testCA(t, "abcd1234")
	got, err := m.put(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string]string{"Programs that use the system": api.CoverageCovered, "Node.js": api.CoverageCovered, "Python requests": api.CoverageCovered,
		"Java": api.CoverageCovered, "Firefox": api.CoverageNot, "Programs that pin": api.CoverageNot} {
		c := coverOf(got, prefix)
		if c == nil || c.State != want {
			t.Errorf("%s: %+v (all: %+v)", prefix, c, got.Coverage)
		}
	}
	ca, _ := os.ReadFile(filepath.Join(root, "usr/local/share/wei-egress/ca.pem"))
	bundle, _ := os.ReadFile(filepath.Join(root, "usr/local/share/wei-egress/ca-bundle.pem"))
	if !strings.Contains(string(ca), "BEGIN CERTIFICATE") || !strings.Contains(string(bundle), "SYSTEM-BUNDLE-ENTRY") || !strings.Contains(string(bundle), cfg.Certificate) {
		t.Fatalf("%q %q", ca, bundle)
	}
	env, _ := os.ReadFile(filepath.Join(root, "etc/environment"))
	if !strings.Contains(string(env), "NODE_EXTRA_CA_CERTS=/usr/local/share/wei-egress/ca.pem # wei-egress-ca") || !strings.Contains(string(env), "REQUESTS_CA_BUNDLE=/usr/local/share/wei-egress/ca-bundle.pem # wei-egress-ca") ||
		!strings.Contains(string(env), "LANG=C") || !strings.Contains(string(env), "http_proxy=http://127.0.0.1:3128 # wei-egress\n") {
		t.Fatalf("%s", env)
	}
	// The proxy's settings are rewritten and the CA's lines stay (they are another marker's).
	if next := setMarkedLines(string(env), []string{"http_proxy=http://127.0.0.1:3129"}); !strings.Contains(next, "NODE_EXTRA_CA_CERTS") || strings.Contains(next, "3128") {
		t.Fatalf("%s", next)
	}
	var keytool int
	for _, c := range ran.got {
		if strings.HasPrefix(c, "keytool -importcert") && strings.Contains(c, "-alias wei-egress-abcd1234") {
			keytool++
		}
	}
	if keytool != 1 {
		t.Fatalf("keytool ran %v", ran.got)
	}
	// The report is kept in the record and survives a restart of the agent.
	if again := newEgressCAManager(m.path[:len(m.path)-len("egress-ca.json")], nil, st).get(); len(again.Coverage) != len(got.Coverage) {
		t.Fatalf("%+v", again)
	}

	// Taken out: everything it made goes, and what was not its own stays.
	if _, err := m.remove(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"usr/local/share/wei-egress/ca.pem", "usr/local/share/wei-egress/ca-bundle.pem", "etc/profile.d/wei-egress-ca.sh"} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			t.Errorf("%s stays", f)
		}
	}
	env, _ = os.ReadFile(filepath.Join(root, "etc/environment"))
	if strings.Contains(string(env), "NODE_EXTRA_CA_CERTS") || !strings.Contains(string(env), "LANG=C") || !strings.Contains(string(env), "wei-egress\n") {
		t.Fatalf("%s", env)
	}
	var deleted bool
	for _, c := range ran.got {
		deleted = deleted || strings.HasPrefix(c, "keytool -delete -alias wei-egress-abcd1234")
	}
	if !deleted {
		t.Fatalf("the Java alias was not taken out: %v", ran.got)
	}
}

func TestAVariableSomethingElseSetsIsLeftAloneAndAFileThatIsNotTheAgentsIsNotOverwritten(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"usr/local/share/ca-certificates", "etc/ssl/certs", "etc/profile.d", "usr/local/share/wei-egress"} {
		_ = os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	_ = os.WriteFile(filepath.Join(root, "etc/ssl/certs/ca-certificates.crt"), []byte("-----BEGIN CERTIFICATE-----\nX\n-----END CERTIFICATE-----\n"), 0o644)
	theirs := filepath.Join(root, "usr/local/share/wei-egress/ca.pem")
	_ = os.WriteFile(theirs, []byte("somebody's file"), 0o644)
	st, _ := rootedStore(root, "update-ca-certificates")
	m := newEgressCAManager(t.TempDir(), nil, st)
	got, err := m.put(testCA(t, "abcd1234"))
	if err != nil {
		t.Fatal(err)
	}
	if c := coverOf(got, "Node.js"); c == nil || c.State != api.CoverageNot {
		t.Fatalf("%+v", got.Coverage)
	}
	if b, _ := os.ReadFile(theirs); string(b) != "somebody's file" {
		t.Fatal("a file that is not the agent's was changed")
	}
	if _, err := m.remove(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(theirs); string(b) != "somebody's file" {
		t.Fatal("a file that is not the agent's was removed")
	}
}

func TestCoverageIsBoundedAndCleanedWhateverAStoreSays(t *testing.T) {
	var in []api.EgressCACoverage
	for i := 0; i < 40; i++ {
		in = append(in, api.EgressCACoverage{Target: "t\n" + strings.Repeat("x", 500), State: "weird", Detail: "d\x00" + strings.Repeat("y", 900)})
	}
	out := cleanCoverage(in)
	if len(out) != api.MaxEgressCoverage {
		t.Fatalf("%d", len(out))
	}
	for _, c := range out {
		if c.State != api.CoverageUnknown || len(c.Target) > 80 || len(c.Detail) > 240 || strings.ContainsAny(c.Target+c.Detail, "\n\x00") {
			t.Fatalf("%+v", c)
		}
	}
}

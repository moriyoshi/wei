//go:build !windows

package guest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
)

const trustKey = "http.https://gossip.e.wei.internal:8418/.sslCAInfo"

// A rig whose plugin's root can be changed (a rotation of the environment CA).
func rotatingRig(t *testing.T) (*gossipRig, func(string)) {
	t.Helper()
	needGit(t)
	var mu sync.Mutex
	root := testRootPEM(t)
	r := newGossipRig(t, func() (int, any) {
		mu.Lock()
		defer mu.Unlock()
		return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Machine: "web", Root: root}
	})
	return r, func(pem string) { mu.Lock(); root = pem; mu.Unlock() }
}

func (r *gossipRig) pluginRoot(t *testing.T) string {
	t.Helper()
	s, err := gossipGetSetup(r.o)
	if err != nil {
		t.Fatal(err)
	}
	return s.Root
}

// trustCA puts the root where the agent puts the environment CA (the trust files of the first distribution family).
func (r *gossipRig) trustCA(t *testing.T, name, pem string) {
	t.Helper()
	d := filepath.Join(r.o.TrustRoot, "usr/local/share/ca-certificates")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, name+".crt"), []byte(pem), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r *gossipRig) git(t *testing.T, args ...string) (string, error) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Env = r.o.Env
	b, err := c.Output()
	return strings.TrimSpace(string(b)), err
}

func (r *gossipRig) setup(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := GossipMain(append([]string{"setup"}, args...), &out, &errb, r.o); code != 0 {
		t.Fatalf("setup: %d: %s", code, errb.String())
	}
	return out.String()
}

func TestGossipSetupSetsNoTrustWhenTheSystemStoreHasTheEnvironmentCA(t *testing.T) {
	r, _ := rotatingRig(t)
	r.trustCA(t, "wei-env-e", r.pluginRoot(t))
	out := r.setup(t)
	if v, err := r.git(t, "config", "--global", "--get", trustKey); err == nil {
		t.Fatalf("a per-URL trust was set: %q", v)
	}
	if !strings.Contains(out, "Git needs no setting for https://gossip.e.wei.internal:8418/: this machine's system trust store has the environment CA") {
		t.Fatalf("the output does not say what was done:\n%s", out)
	}
	for _, p := range []string{filepath.Join(r.home, ".config", "wei", "gossip", "root.pem"), r.o.ManagedRoot} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("a root file was written: %s", p)
		}
	}
}

// Another CA in the store, or a file of ours that holds another certificate, is not the CA Gossip chains to.
func TestGossipSetupFallsBackWhenTheStoreHasAnotherRoot(t *testing.T) {
	r, _ := rotatingRig(t)
	r.trustCA(t, "wei-env-e", testRootPEM(t))
	r.trustCA(t, "wei-egress-e", r.pluginRoot(t)) // the inspection CA's file is not the environment CA
	out := r.setup(t)
	if !strings.Contains(out, "system trust store does not have the environment CA") {
		t.Fatalf("%s", out)
	}
	if v, err := r.git(t, "config", "--global", "--get", trustKey); err != nil || v == "" {
		t.Fatalf("no trust set: %v", err)
	}
}

// The setting that an earlier setup made goes when the store has the CA; one a person made stays, in both cases.
func TestGossipSetupTakesAwayItsOwnEarlierTrustAndNeverAPersons(t *testing.T) {
	r, _ := rotatingRig(t)
	own := filepath.Join(r.home, ".config", "wei", "gossip", "root.pem")
	out := r.setup(t) // the store has no CA: the setting is set, to a copy
	if v, _ := r.git(t, "config", "--global", "--get", trustKey); v != own {
		t.Fatalf("the earlier setup's trust is %q: %s", v, out)
	}
	if !strings.Contains(out, "is not kept up to date") || !strings.Contains(out, "run this setup again") {
		t.Fatalf("a copy that is not kept must say so:\n%s", out)
	}
	r.trustCA(t, "wei-env-e", r.pluginRoot(t)) // the daemon delivers the CA
	out = r.setup(t)
	if v, err := r.git(t, "config", "--global", "--get", trustKey); err == nil {
		t.Fatalf("the earlier setting is still there: %q", v)
	}
	if !strings.Contains(out, "took away the earlier setting") || !strings.Contains(out, own) {
		t.Fatalf("the output does not say it:\n%s", out)
	}
	// Again: nothing to take away, nothing said of it.
	if out = r.setup(t); strings.Contains(out, "took away") {
		t.Fatalf("%s", out)
	}

	// A person's own setting for the URL, which names another file, is never touched, whether the store has the CA or not.
	mine := filepath.Join(r.home, "my-ca.pem")
	if _, err := r.git(t, "config", "--global", trustKey, mine); err != nil {
		t.Fatal(err)
	}
	out = r.setup(t) // the store has it
	if v, _ := r.git(t, "config", "--global", "--get", trustKey); v != mine || !strings.Contains(out, "left http.") || !strings.Contains(out, mine) {
		t.Fatalf("a person's setting: %q\n%s", v, out)
	}
	_ = os.RemoveAll(filepath.Join(r.o.TrustRoot, "usr"))
	_ = os.Remove(own) // the copy of the first setup
	out = r.setup(t)   // the store has not
	if v, _ := r.git(t, "config", "--global", "--get", trustKey); v != mine || !strings.Contains(out, "left http.") {
		t.Fatalf("a person's setting was overwritten: %q\n%s", v, out)
	}
	if _, err := os.Stat(own); err == nil {
		t.Fatal("a copy was written for a setting that was not going to be made")
	}
	// A person's setting in the same file that is not wei's even when it looks alike (a root.pem of another folder).
	other := filepath.Join(r.home, "elsewhere", "root.pem")
	if _, err := r.git(t, "config", "--global", trustKey, other); err != nil {
		t.Fatal(err)
	}
	r.trustCA(t, "wei-env-e", r.pluginRoot(t))
	r.setup(t)
	if v, _ := r.git(t, "config", "--global", "--get", trustKey); v != other {
		t.Fatalf("a root.pem of another folder was taken away: %q", v)
	}
	// Only -dir names the folder of an earlier custom setup.
	custom := filepath.Join(r.home, "custom")
	if _, err := r.git(t, "config", "--global", trustKey, filepath.Join(custom, "root.pem")); err != nil {
		t.Fatal(err)
	}
	r.setup(t, "-dir", custom)
	if v, err := r.git(t, "config", "--global", "--get", trustKey); err == nil && v == filepath.Join(custom, "root.pem") {
		t.Fatalf("the setting of -dir stayed: %q", v)
	}
}

// As root, the file is the agent's; the agent rewrites it when the plugin's root changes, and Git's setting is the same path before and after.
func TestGossipRootFileIsKeptAcrossARotation(t *testing.T) {
	r, rotate := rotatingRig(t)
	r.o.AsRoot = true
	first := r.pluginRoot(t)
	out := r.setup(t)
	if !strings.Contains(out, "the agent keeps that file equal to the environment's root") {
		t.Fatalf("%s", out)
	}
	if v, _ := r.git(t, "config", "--system", "--get", trustKey); v != r.o.ManagedRoot {
		t.Fatalf("Git trusts %q, not the agent's file", v)
	}
	if b, _ := os.ReadFile(r.o.ManagedRoot); string(b) != first {
		t.Fatal("the agent's file does not hold the root")
	}
	second := testRootPEM(t)
	rotate(second)
	keepGossipRoot(r.o, nil)
	if b, _ := os.ReadFile(r.o.ManagedRoot); string(b) != second {
		t.Fatal("the agent's file was not rewritten after the rotation")
	}
	if v, _ := r.git(t, "config", "--system", "--get", trustKey); v != r.o.ManagedRoot {
		t.Fatalf("the setting moved: %q", v)
	}
	// The CA is delivered later: the file that exists is still kept (a Git setting may name it), and setup takes the setting away.
	rotate(first)
	r.trustCA(t, "wei-env-e", first)
	keepGossipRoot(r.o, nil)
	if b, _ := os.ReadFile(r.o.ManagedRoot); string(b) != first {
		t.Fatal("an existing file of the agent's is not kept")
	}
	if out = r.setup(t); !strings.Contains(out, "took away the earlier setting") {
		t.Fatalf("%s", out)
	}
	if v, err := r.git(t, "config", "--system", "--get", trustKey); err == nil {
		t.Fatalf("still set: %q", v)
	}
}

func TestGossipAgentMakesItsFileOnlyWhereTheStoreLacksTheCA(t *testing.T) {
	r, _ := rotatingRig(t)
	r.trustCA(t, "wei-env-e", r.pluginRoot(t))
	keepGossipRoot(r.o, nil)
	if _, err := os.Stat(r.o.ManagedRoot); err == nil {
		t.Fatal("the agent made a file for a machine that trusts the CA already")
	}
	_ = os.RemoveAll(filepath.Join(r.o.TrustRoot, "usr"))
	keepGossipRoot(r.o, nil)
	if b, _ := os.ReadFile(r.o.ManagedRoot); string(b) != r.pluginRoot(t) {
		t.Fatal("the agent did not make its file")
	}
	// An account that is not root, and the file there: it is the one Git is told about, and it is kept.
	out := r.setup(t)
	if v, _ := r.git(t, "config", "--global", "--get", trustKey); v != r.o.ManagedRoot || !strings.Contains(out, "keeps that file equal") {
		t.Fatalf("%q\n%s", v, out)
	}
}

// What the agent really puts in the store (egress_ca.go) is what this recognises, before and after a rotation of the CA.
func TestEnvironmentCAInSystemTrustFollowsTheAgentsOwnStore(t *testing.T) {
	root := coverRoot(t)
	st, _ := rootedStore(root, "update-ca-certificates", "keytool")
	_, env := newEgressCAManagers(t.TempDir(), nil, st)
	a, b := testCA(t, "abcd1234"), testCA(t, "abcd1234")
	if envCAInSystemTrust(root, a.Certificate) {
		t.Fatal("trusted before it was put")
	}
	if _, err := env.put(a); err != nil {
		t.Fatal(err)
	}
	if !envCAInSystemTrust(root, a.Certificate) || envCAInSystemTrust(root, b.Certificate) {
		t.Fatal("the CA put is the one trusted")
	}
	if _, err := env.put(b); err != nil {
		t.Fatal(err)
	}
	if envCAInSystemTrust(root, a.Certificate) || !envCAInSystemTrust(root, b.Certificate) {
		t.Fatal("after the rotation the new CA is the one trusted")
	}
	if _, err := env.remove(); err != nil {
		t.Fatal(err)
	}
	if envCAInSystemTrust(root, b.Certificate) {
		t.Fatal("still trusted after it was taken out")
	}
}

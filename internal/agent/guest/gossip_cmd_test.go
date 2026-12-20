package guest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

func testRootPEM(t *testing.T) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// gossipRig is a machine as `wei-agent gossip` sees it: an info file, a socket that answers /v1/setup, and a home folder.
type gossipRig struct {
	o    GossipOptions
	home string
	root string
}

func newGossipRig(t *testing.T, setup func() (int, any)) *gossipRig {
	t.Helper()
	dir, err := os.MkdirTemp("", "gossip")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	info := filepath.Join(dir, "relay.json")
	b, _ := json.Marshal(agentapi.RelayInfo{Host: "gossip.e.wei.internal", Port: 8418})
	if err := os.WriteFile(info, b, 0o644); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "g.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/setup" || r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		code, v := setup()
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	home := filepath.Join(dir, "home")
	_ = os.MkdirAll(home, 0o755)
	env := append(os.Environ(), "HOME="+home, "GIT_CONFIG_SYSTEM="+filepath.Join(dir, "gitconfig-system"), "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "GIT_TERMINAL_PROMPT=0")
	// TrustRoot and ManagedRoot keep the tests off the machine's own trust files and /etc/wei.
	return &gossipRig{o: GossipOptions{InfoFile: info, PluginSocket: sock, Euid: 1000, Home: home, Env: env, TrustRoot: filepath.Join(dir, "trust"), ManagedRoot: filepath.Join(dir, "managed", "root.pem")}, home: home, root: dir}
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func TestGossipSetupTrustsTheRootForTheUrlOnly(t *testing.T) {
	needGit(t)
	root := testRootPEM(t)
	r := newGossipRig(t, func() (int, any) {
		return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Machine: "web", Root: root}
	})
	repo := filepath.Join(r.root, "work")
	cmd := exec.Command("git", "init", "-q", repo)
	cmd.Env = r.o.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var out, errb bytes.Buffer
	if code := GossipMain([]string{"setup", "-repo", repo}, &out, &errb, r.o); code != 0 {
		t.Fatalf("%d: %s", code, errb.String())
	}
	// The message says the URLs a person will see in `git remote -v`, as the machine uses them.
	for _, want := range []string{
		"fetch from https://gossip.e.wei.internal:8418/all.git\n",
		"push to    https://gossip.e.wei.internal:8418/me.git\n",
		"the remote gossip of " + repo + " has them",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the setup message lacks %q:\n%s", want, out.String())
		}
	}
	file := filepath.Join(r.home, ".config", "wei", "gossip", "root.pem")
	if b, err := os.ReadFile(file); err != nil || string(b) != root {
		t.Fatalf("the root file: %v", err)
	}
	get := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Env = r.o.Env
		b, _ := c.Output()
		return strings.TrimSpace(string(b))
	}
	if got := get("config", "--global", "http.https://gossip.e.wei.internal:8418/.sslCAInfo"); got != file {
		t.Fatalf("the trust setting is %q", got)
	}
	// No global trust: http.sslCAInfo is not set, only the URL's.
	if got := get("config", "--global", "http.sslCAInfo"); got != "" {
		t.Fatalf("trust for every site: %q", got)
	}
	if got := get("-C", repo, "config", "remote.gossip.url"); got != "https://gossip.e.wei.internal:8418/all.git" {
		t.Fatalf("url %q", got)
	}
	if got := get("-C", repo, "config", "remote.gossip.pushurl"); got != "https://gossip.e.wei.internal:8418/me.git" {
		t.Fatalf("pushurl %q", got)
	}
	if got := get("-C", repo, "config", "remote.gossip.fetch"); got != "+refs/namespaces/*:refs/gossip/*" {
		t.Fatalf("fetch %q", got)
	}
	// Again: the same.
	if code := GossipMain([]string{"setup", "-repo", repo}, &out, &errb, r.o); code != 0 {
		t.Fatalf("again: %d: %s", code, errb.String())
	}
	if n := strings.Count(get("-C", repo, "config", "--get-all", "remote.gossip.fetch"), "\n"); n != 0 {
		t.Fatalf("the fetch refspec is there %d more times", n)
	}
}

func TestGossipSetupRefusesWhatIsNotRight(t *testing.T) {
	needGit(t)
	for _, c := range []struct {
		name  string
		setup func() (int, any)
		want  string
	}{
		{"the plugin says no", func() (int, any) { return 503, map[string]string{"error": "no certificate yet"} }, "no certificate yet"},
		{"another name", func() (int, any) {
			return 200, api.GossipSetup{Name: "gossip.other.wei.internal", Machine: "web", Root: testRootPEM(t)}
		}, "hosts file"},
		{"a key in the root", func() (int, any) {
			return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Root: "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"}
		}, "only certificates"},
		{"nothing", func() (int, any) { return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Root: "hello"} }, "not one to four"},
	} {
		r := newGossipRig(t, c.setup)
		var out, errb bytes.Buffer
		if code := GossipMain([]string{"setup"}, &out, &errb, r.o); code == 0 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: %d %s", c.name, code, errb.String())
		}
		if _, err := os.Stat(filepath.Join(r.home, ".config", "wei", "gossip", "root.pem")); err == nil {
			t.Errorf("%s: a root was written", c.name)
		}
	}
	// No relay: Gossip is off.
	r := newGossipRig(t, func() (int, any) { return 200, nil })
	_ = os.Remove(r.o.InfoFile)
	var out, errb bytes.Buffer
	if code := GossipMain([]string{"setup"}, &out, &errb, r.o); code == 0 || !strings.Contains(errb.String(), "not on") {
		t.Errorf("no relay: %d %s", code, errb.String())
	}
}

func TestGossipSaysWhenGitIsMissing(t *testing.T) {
	r := newGossipRig(t, func() (int, any) {
		return 200, api.GossipSetup{Name: "gossip.e.wei.internal", Machine: "web", Root: testRootPEM(t)}
	})
	r.o.Git = filepath.Join(r.root, "no-such-git")
	for _, args := range [][]string{{"setup"}, {"push"}, {"fetch"}, {"status"}} {
		var out, errb bytes.Buffer
		code := GossipMain(args, &out, &errb, r.o)
		if args[0] == "status" {
			if code == 0 || !strings.Contains(out.String()+errb.String(), "git is not installed") {
				t.Errorf("%v: %d %s %s", args, code, out.String(), errb.String())
			}
			continue
		}
		if code == 0 || !strings.Contains(errb.String(), "git is not installed") {
			t.Errorf("%v: %d %s", args, code, errb.String())
		}
	}
	if code := GossipMain([]string{"nope"}, &bytes.Buffer{}, &bytes.Buffer{}, r.o); code != 2 {
		t.Errorf("an unknown command: %d", code)
	}
}

package gossip

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed: the tests of the repository run the real one")
	}
}

// testCA is a certificate authority that signs what the Leaf asks for, as the certificate manager does for the name.
type testCA struct {
	key     *ecdsa.PrivateKey
	cert    *x509.Certificate
	rootPEM string
	mu      sync.Mutex
	issued  int
	// life is how long a certificate lasts; back how long before now it begins.
	life, back time.Duration
	// fail makes the next issuances fail with the error.
	fail error
	// names, when set, is what the certificate says instead of the request's names (a wrong name).
	names []string
	// clock, when set, is the time the certificates are made at.
	clock func() time.Time
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &testCA{key: key, cert: c, rootPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), life: 7 * 24 * time.Hour, back: time.Hour}
}

func (ca *testCA) issue(_ context.Context, csrPEM string) (api.CertIssueResult, error) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ca.fail != nil {
		return api.CertIssueResult{}, ca.fail
	}
	b, _ := pem.Decode([]byte(csrPEM))
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return api.CertIssueResult{}, err
	}
	names := csr.DNSNames
	if ca.names != nil {
		names = ca.names
	}
	ca.issued++
	now := time.Now()
	if ca.clock != nil {
		now = ca.clock()
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(int64(100 + ca.issued)), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: now.Add(-ca.back), NotAfter: now.Add(ca.life - ca.back), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, csr.PublicKey, ca.key)
	if err != nil {
		return api.CertIssueResult{}, err
	}
	return api.CertIssueResult{Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), Root: ca.rootPEM, Names: names}, nil
}

// rig is a plugin's front on a loopback port, with a proxy in front of it that writes the daemon's first line for the machine that dials it.
type rig struct {
	t     *testing.T
	repo  *Repo
	leaf  *Leaf
	ca    *testCA
	front *Front
	addr  string // the front's own
	dir   string
	name  string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	needGit(t)
	dir := t.TempDir()
	repo := NewRepo(dir, "")
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	ca := newTestCA(t)
	name := "gossip.e.wei.internal"
	leaf := NewLeaf(dir, name, ca.issue, nil)
	if err := leaf.Ensure(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	f := &Front{Repo: repo, Leaf: leaf, Env: "e"}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go f.Serve(ctx, ln)
	t.Cleanup(cancel)
	return &rig{t: t, repo: repo, leaf: leaf, ca: ca, front: f, addr: ln.Addr().String(), dir: dir, name: name}
}

// via starts the proxy of a machine: what dials it is that machine, as far as the plugin is told. preamble is what it writes first.
func (r *rig) via(machine string) string {
	return r.viaLine(func() string {
		b, _ := json.Marshal(plugin.Preamble{Caller: api.PluginCallerMachine, Environment: "e", Machine: machine, Endpoint: "git"})
		return string(b) + "\n"
	})
}

func (r *rig) viaLine(line func() string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				u, err := net.Dial("tcp", r.addr)
				if err != nil {
					return
				}
				defer u.Close()
				if _, err := io.WriteString(u, line()); err != nil {
					return
				}
				go func() { _, _ = io.Copy(u, c); _ = u.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(c, u)
			}()
		}
	}()
	return ln.Addr().String()
}

// client is a working copy that a machine would have: real git, with the CA trusted for the name and the name mapped to the proxy.
type client struct {
	t    *testing.T
	dir  string
	home string
	env  []string
	url  string
	port string
}

func (r *rig) client(machine string) *client {
	proxy := r.via(machine)
	_, port, _ := net.SplitHostPort(proxy)
	home := r.t.TempDir()
	root := filepath.Join(home, "root.pem")
	if err := os.WriteFile(root, []byte(r.ca.rootPEM), 0o600); err != nil {
		r.t.Fatal(err)
	}
	base := "https://" + r.name + ":" + port + "/"
	c := &client{t: r.t, dir: filepath.Join(home, "work"), home: home, url: base, port: port}
	c.env = append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0="+r.name+":"+port+":127.0.0.1",
		"GIT_CONFIG_KEY_1=http."+base+".sslCAInfo", "GIT_CONFIG_VALUE_1="+root)
	_ = os.MkdirAll(c.dir, 0o755)
	c.git("init", "-q", "-b", "main", ".")
	c.git("remote", "add", "gossip", base+"all.git")
	c.git("config", "remote.gossip.pushurl", base+"me.git")
	c.git("config", "remote.gossip.fetch", "+refs/namespaces/*:refs/gossip/*")
	return c
}

func (c *client) run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c *client) git(args ...string) string {
	c.t.Helper()
	out, err := c.run(args...)
	if err != nil {
		c.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func (c *client) commit(file, content, msg string) string {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, file), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
	c.git("add", file)
	c.git("commit", "-q", "-m", msg)
	return c.git("rev-parse", "HEAD")
}

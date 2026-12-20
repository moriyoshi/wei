package gossip

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/testtls"
)

// upstream is a Git server over https (git's own http-backend) with a bare repository in it, and a proxy that tunnels to it (what the plugin's proxy is,
// but for the host's rules): the address `https://git.example.org/o/r.git` goes there.
type upstream struct {
	t       *testing.T
	root    string
	work    string
	proxy   string
	caFile  string
	tunnels chan string
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	needGit(t)
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("no git exec path")
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not installed")
	}
	u := &upstream{t: t, root: t.TempDir(), work: t.TempDir(), tunnels: make(chan string, 16)}
	bare := filepath.Join(u.root, "o", "r.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	u.git(bare, "init", "-q", "--bare", "-b", "main")
	u.git(u.work, "init", "-q", "-b", "main", ".")
	u.git(u.work, "remote", "add", "o", bare)
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + u.root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewUnstartedServer(h)
	cert := testtls.Cert(t, "git.example.org")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(u.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := x509.ParseCertificate(cert.Certificate[0]); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	u.proxy = "http://" + ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 0, 1024)
				one := make([]byte, 1)
				for !strings.HasSuffix(string(buf), "\r\n\r\n") {
					if _, err := c.Read(one); err != nil {
						return
					}
					buf = append(buf, one[0])
				}
				select {
				case u.tunnels <- strings.SplitN(string(buf), "\r\n", 2)[0]:
				default:
				}
				d, err := net.Dial("tcp", srv.Listener.Addr().String())
				if err != nil {
					return
				}
				defer d.Close()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				go func() { _, _ = io.Copy(d, c); _ = d.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(c, d)
			}()
		}
	}()
	return u
}

func (u *upstream) git(dir string, args ...string) string {
	u.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		u.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit makes a commit on a branch of the upstream.
func (u *upstream) commit(branch, file string) string {
	u.t.Helper()
	if err := os.WriteFile(filepath.Join(u.work, file), []byte(file+"\n"), 0o644); err != nil {
		u.t.Fatal(err)
	}
	u.git(u.work, "add", file)
	u.git(u.work, "commit", "-q", "-m", "add "+file)
	u.git(u.work, "push", "-q", "-f", "o", "HEAD:refs/heads/"+branch)
	return u.git(u.work, "rev-parse", "HEAD")
}

func newFetcher(t *testing.T, u *upstream) (*Fetcher, *Repo) {
	t.Helper()
	repo := NewRepo(t.TempDir(), "")
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := NewFetcher(ctx, repo)
	f.Net = &NetEnv{Proxy: u.proxy, CAFile: u.caFile}
	return f, repo
}

const upURL = "https://git.example.org/o/r.git"

func refsOf(t *testing.T, repo *Repo, prefix string) map[string]string {
	t.Helper()
	out, err := repo.run(context.Background(), Env{}, nil, "for-each-ref", "--format=%(refname) %(objectname)", prefix)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}

func TestFetchBringsTheRemotesRefsIntoTheUpstreamNamespace(t *testing.T) {
	u := newUpstream(t)
	main := u.commit("main", "a")
	feat := u.commit("feature/x", "b")
	u.git(u.work, "tag", "v1")
	u.git(u.work, "push", "-q", "o", "v1")
	f, repo := newFetcher(t, u)
	st, err := f.Start("origin", upURL)
	if err != nil {
		t.Fatal(err)
	}
	if st.Running || !st.OK || st.Refs != 3 || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	got := refsOf(t, repo, "refs/namespaces/upstream/")
	for ref, sha := range map[string]string{
		"refs/namespaces/upstream/refs/heads/origin/main":      main,
		"refs/namespaces/upstream/refs/heads/origin/feature/x": feat,
		"refs/namespaces/upstream/refs/tags/origin/v1":         feat,
	} {
		if got[ref] != sha {
			t.Errorf("%s = %q, want %s (%v)", ref, got[ref], sha, got)
		}
	}
	select {
	case line := <-u.tunnels:
		if !strings.HasPrefix(line, "CONNECT git.example.org:443 ") {
			t.Errorf("the fetch went by %q", line)
		}
	default:
		t.Error("the fetch did not go through the proxy")
	}
	// The repository lists them as the upstream's refs, and its refs check has no stray.
	ms, _, _, rerr := repo.Refs(context.Background(), "")
	if rerr != nil || len(ms) != 1 || ms[0].Machine != "upstream" || len(ms[0].Refs) != 3 {
		t.Fatalf("%+v %v", ms, rerr)
	}
	if bad, _ := repo.StrayRefs(context.Background()); len(bad) != 0 {
		t.Errorf("stray refs: %v", bad)
	}
	// A branch that is gone from the remote is gone here; a new one comes; a rewritten one is followed (the remote is not ours to protect).
	u.git(u.work, "push", "-q", "o", ":refs/heads/feature/x")
	next := u.commit("other", "c")
	if st, err := f.Start("origin", upURL); err != nil || !st.OK {
		t.Fatalf("%+v %v", st, err)
	}
	got = refsOf(t, repo, "refs/namespaces/upstream/")
	if _, still := got["refs/namespaces/upstream/refs/heads/origin/feature/x"]; still {
		t.Error("a branch the remote lost is kept")
	}
	if got["refs/namespaces/upstream/refs/heads/origin/other"] != next {
		t.Errorf("%v", got)
	}
}

func TestFetchOfOneRemoteLeavesTheOthersAndTheMachinesAlone(t *testing.T) {
	u := newUpstream(t)
	u.commit("main", "a")
	f, repo := newFetcher(t, u)
	ctx := context.Background()
	if _, err := repo.run(ctx, Env{}, nil, "update-ref", "refs/namespaces/m-web/refs/heads/x", u.git(u.work, "rev-parse", "HEAD")); err == nil {
		t.Log("(the object is not in the repository yet)")
	}
	for _, n := range []string{"origin", "mirror"} {
		if st, err := f.Start(n, upURL); err != nil || !st.OK {
			t.Fatalf("%s: %+v %v", n, st, err)
		}
	}
	if got := refsOf(t, repo, "refs/namespaces/upstream/"); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if err := f.Forget(ctx, "mirror"); err != nil {
		t.Fatal(err)
	}
	got := refsOf(t, repo, "refs/namespaces/upstream/")
	if len(got) != 1 || got["refs/namespaces/upstream/refs/heads/origin/main"] == "" {
		t.Errorf("%v", got)
	}
}

func TestFetchRefusesWhatTheDaemonWouldNotHaveSaid(t *testing.T) {
	u := newUpstream(t)
	f, _ := newFetcher(t, u)
	for _, c := range []struct{ remote, url, field string }{
		{"origin", "ext::sh -c id", "url"},
		{"origin", "file:///etc", "url"},
		{"origin", "http://git.example.org/o/r.git", "url"},
		{"origin", "https://tok@git.example.org/o/r.git", "url"},
		{"origin", "https://10.0.0.5/o/r.git", "url"},
		{"origin", "https://localhost/o/r.git", "url"},
		{"upstream", upURL, "name"},
		{"../x", upURL, "name"},
		{"", upURL, "name"},
	} {
		st, err := f.Start(c.remote, c.url)
		if err == nil || err.Code != http.StatusBadRequest {
			t.Errorf("%+v: %+v %v", c, st, err)
		}
	}
	f.Net = nil
	if _, err := f.Start("origin", upURL); err == nil || err.Code != http.StatusServiceUnavailable {
		t.Errorf("no proxy: %v", err)
	}
}

func TestFetchReportsWhatGitSaidWhenItFails(t *testing.T) {
	u := newUpstream(t)
	f, repo := newFetcher(t, u)
	// A name the remote does not have: Git says so, and the answer carries what Git said.
	st, err := f.Start("origin", "https://git.example.org/o/missing.git")
	if err != nil {
		t.Fatal(err)
	}
	if st.OK || st.Running || st.Error == "" {
		t.Fatalf("%+v", st)
	}
	if got := refsOf(t, repo, "refs/namespaces/"); len(got) != 0 {
		t.Errorf("%v", got)
	}
	// The state is there to be asked for, and it is the same.
	if again := f.State("origin"); again.Error != st.Error || again.At != st.At {
		t.Errorf("%+v", again)
	}
}

func TestFetchDoesNotFollowARedirect(t *testing.T) {
	needGit(t)
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a redirect was followed to " + r.URL.String()) }))
	defer other.Close()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://other.example.org/o/r.git/info/refs?service=git-upload-pack", http.StatusFound)
	}))
	cert := testtls.Cert(t, "git.example.org")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	u := newUpstream(t)
	// (the proxy of the helper goes to the redirecting server instead)
	u.proxy = tunnelTo(t, srv.Listener.Addr().String())
	f, repo := newFetcher(t, u)
	f.Net.Proxy = u.proxy
	st, err := f.Start("origin", upURL)
	if err != nil {
		t.Fatal(err)
	}
	if st.OK || st.Error == "" {
		t.Errorf("%+v", st)
	}
	if got := refsOf(t, repo, "refs/namespaces/"); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func tunnelTo(t *testing.T, addr string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 0, 1024)
				one := make([]byte, 1)
				for !strings.HasSuffix(string(buf), "\r\n\r\n") {
					if _, err := c.Read(one); err != nil {
						return
					}
					buf = append(buf, one[0])
				}
				d, err := net.Dial("tcp", addr)
				if err != nil {
					return
				}
				defer d.Close()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				go func() { _, _ = io.Copy(d, c); _ = d.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(c, d)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// The only process that has a way out is the fetch, and it is given the proxy and no credential: the environment of any other Git the plugin runs has no proxy.
func TestOnlyAFetchIsGivenAWayOut(t *testing.T) {
	repo := NewRepo(t.TempDir(), "git")
	has := func(env []string, prefix string) bool {
		for _, e := range env {
			if strings.HasPrefix(e, prefix) {
				return true
			}
		}
		return false
	}
	plain := repo.Environ(Env{})
	for _, p := range []string{"HTTPS_PROXY=", "https_proxy=", "GIT_SSL_CAINFO=", "GIT_ALLOW_PROTOCOL=https"} {
		if has(plain, p) {
			t.Errorf("a plain process has %s", p)
		}
	}
	net := repo.Environ(Env{Net: &NetEnv{Proxy: "http://127.0.0.1:3128", CAFile: "/ca.pem"}})
	for _, p := range []string{"HTTPS_PROXY=http://127.0.0.1:3128", "GIT_SSL_CAINFO=/ca.pem", "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0"} {
		if !has(net, p) {
			t.Errorf("a fetch lacks %s", p)
		}
	}
	for _, e := range net {
		if strings.Contains(strings.ToLower(e), "authorization") || strings.Contains(strings.ToLower(e), "token") || strings.Contains(e, "extraHeader") {
			t.Errorf("a credential-looking entry: %s", e)
		}
	}
}

func TestOnlyTheDaemonFetches(t *testing.T) {
	u := newUpstream(t)
	f, _ := newFetcher(t, u)
	h := &handler{fetcher: f}
	for _, caller := range []string{api.PluginCallerPerson, api.PluginCallerMachine, ""} {
		r := httptest.NewRequest("POST", "/v1/fetch", strings.NewReader(`{"remote":"origin","url":"`+upURL+`"}`))
		if caller != "" {
			r.Header.Set("Wei-Caller", caller)
		}
		w := httptest.NewRecorder()
		h.fetchHandler(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%q: %d", caller, w.Code)
		}
	}
	u.commit("main", "a")
	r := httptest.NewRequest("POST", "/v1/fetch", strings.NewReader(`{"remote":"origin","url":"`+upURL+`","extra":1}`))
	r.Header.Set("Wei-Caller", api.PluginCallerDaemon)
	w := httptest.NewRecorder()
	h.fetchHandler(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", w.Code)
	}
	r = httptest.NewRequest("POST", "/v1/fetch", strings.NewReader(`{"remote":"origin","url":"`+upURL+`"}`))
	r.Header.Set("Wei-Caller", api.PluginCallerDaemon)
	w = httptest.NewRecorder()
	h.fetchHandler(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

package gossip

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func TestParsePreamble(t *testing.T) {
	good := `{"caller":"machine","environment":"e","machine":"web","endpoint":"git"}`
	for _, c := range []struct {
		name, line, env string
		ok              bool
	}{
		{"the daemon's line", good, "e", true},
		{"no environment given", good, "", true},
		{"another environment", good, "other", false},
		{"a person", `{"caller":"person","environment":"e","endpoint":"git"}`, "e", false},
		{"the daemon", `{"caller":"daemon","environment":"e","endpoint":"git"}`, "e", false},
		{"another endpoint", `{"caller":"machine","environment":"e","machine":"web","endpoint":"status"}`, "e", false},
		{"no machine", `{"caller":"machine","environment":"e","endpoint":"git"}`, "e", false},
		{"a namespace in the name", `{"caller":"machine","environment":"e","machine":"../x","endpoint":"git"}`, "e", false},
		{"a slash", `{"caller":"machine","environment":"e","machine":"a/b","endpoint":"git"}`, "e", false},
		{"a lock name", `{"caller":"machine","environment":"e","machine":"a.lock","endpoint":"git"}`, "e", false},
		{"an unknown field", `{"caller":"machine","environment":"e","machine":"web","endpoint":"git","admin":true}`, "e", false},
		{"two values", good + good, "e", false},
		{"trailing text", good + " x", "e", false},
		{"not json", `GET / HTTP/1.1`, "e", false},
		{"empty", ``, "e", false},
		{"a TLS hello", "\x16\x03\x01\x02\x00\x01", "e", false},
		{"too long", `{"caller":"machine","environment":"e","machine":"` + strings.Repeat("a", 2000) + `","endpoint":"git"}`, "e", false},
	} {
		p, err := ParsePreamble([]byte(c.line), c.env)
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v, %+v", c.name, err, p)
		}
		if c.ok && p.Machine != "web" {
			t.Errorf("%s: machine %q", c.name, p.Machine)
		}
	}
}

// Whatever a guest writes, the preamble parser either refuses it or gives a caller that is a machine with a valid name and the endpoint git.
func FuzzParsePreamble(f *testing.F) {
	f.Add(`{"caller":"machine","environment":"e","machine":"web","endpoint":"git"}`)
	f.Add(`{"caller":"machine","machine":"web","endpoint":"git","x":1}`)
	f.Add("\x16\x03\x01")
	f.Add(`{"caller":"machine","environment":"e","machine":"a\u0000b","endpoint":"git"}`)
	f.Fuzz(func(t *testing.T, line string) {
		p, err := ParsePreamble([]byte(line), "e")
		if err != nil {
			return
		}
		if p.Caller != api.PluginCallerMachine || p.Endpoint != "git" || p.Environment != "e" || !ValidMachine(p.Machine) {
			t.Fatalf("accepted %q as %+v", line, p)
		}
		if strings.ContainsAny(p.Machine, "/\x00 \n:~^?*[\\") {
			t.Fatalf("a machine name that is not safe in a ref: %q", p.Machine)
		}
	})
}

func TestReadLineTakesNothingOfTheTLS(t *testing.T) {
	a, b := net.Pipe()
	go func() { _, _ = io.WriteString(a, "{\"x\":1}\n\x16\x03\x01rest"); _ = a.Close() }()
	line, err := readLine(b, 100)
	if err != nil || string(line) != `{"x":1}` {
		t.Fatalf("%q %v", line, err)
	}
	rest, _ := io.ReadAll(b)
	if string(rest) != "\x16\x03\x01rest" {
		t.Fatalf("the rest is %q", rest)
	}
	a2, b2 := net.Pipe()
	go func() { _, _ = io.WriteString(a2, strings.Repeat("a", 200)); _ = a2.Close() }()
	if _, err := readLine(b2, 100); err == nil {
		t.Fatal("a line without an end was taken")
	}
}

func TestParsePath(t *testing.T) {
	for _, c := range []struct {
		method, path, query string
		code                int
	}{
		{"GET", "/me.git/info/refs", "service=git-upload-pack", 0},
		{"GET", "/me.git/info/refs", "service=git-receive-pack", 0},
		{"GET", "/all.git/info/refs", "service=git-upload-pack", 0},
		{"GET", "/all.git/info/refs", "service=git-receive-pack", 403},
		{"POST", "/all.git/git-receive-pack", "", 403},
		{"POST", "/me.git/git-receive-pack", "", 0},
		{"POST", "/me.git/git-upload-pack", "", 0},
		{"POST", "/all.git/git-upload-pack", "", 0},
		{"GET", "/me.git/info/refs", "", 403},
		{"GET", "/me.git/info/refs", "service=git-upload-pack&service=git-receive-pack", 403},
		{"GET", "/me.git/info/refs", "service=other", 403},
		{"GET", "/me.git/info/refs", "service=git-upload-pack&x=1", 403},
		{"GET", "/me.git/HEAD", "", 404},
		{"GET", "/me.git/objects/info/packs", "", 404},
		{"GET", "/me.git/objects/ab/cdef", "", 404},
		{"GET", "/me.git/../all.git/info/refs", "service=git-upload-pack", 404},
		{"GET", "/other.git/info/refs", "service=git-upload-pack", 404},
		{"GET", "/me.git", "", 404},
		{"GET", "/", "", 404},
		{"POST", "/me.git/info/refs", "service=git-upload-pack", 405},
		{"GET", "/me.git/git-upload-pack", "", 405},
		{"GET", "/me.git//info/refs", "service=git-upload-pack", 404},
		{"GET", "/me.git/info/refs/", "service=git-upload-pack", 404},
	} {
		_, code, why := parsePath(c.path, c.query, c.method)
		if code != c.code {
			t.Errorf("%s %s?%s: %d (%s), want %d", c.method, c.path, c.query, code, why, c.code)
		}
	}
}

func TestHandshakeWithoutACertificateFails(t *testing.T) {
	r := newRig(t)
	r.leaf.mu.Lock()
	r.leaf.cur = nil
	r.leaf.mu.Unlock()
	proxy := r.via("web")
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", proxy, &tls.Config{ServerName: r.name, InsecureSkipVerify: true})
	if err == nil {
		_ = c.Close()
		t.Fatal("a handshake worked with no certificate")
	}
}

// A machine and git, end to end, against the real git: push to its own place, see it from another machine, and be refused where it may not write.
func TestPushAndFetchOverTLS(t *testing.T) {
	r := newRig(t)
	a, b := r.client("web"), r.client("db")
	tip := a.commit("a.txt", "from web\n", "web's first")
	a.git("push", "-q", "gossip", "HEAD:refs/heads/main")
	b.commit("b.txt", "from db\n", "db's first")
	b.git("push", "-q", "gossip", "HEAD:refs/heads/work")
	b.git("fetch", "-q", "gossip")
	if got := b.git("rev-parse", "refs/gossip/m-web/refs/heads/main"); got != tip {
		t.Fatalf("db sees web's main at %s, not %s", got, tip)
	}
	if out, _ := b.run("for-each-ref", "--format=%(refname)", "refs/gossip/"); !strings.Contains(out, "refs/gossip/m-db/refs/heads/work") {
		t.Fatalf("db does not see its own: %s", out)
	}
	ms, total, _, err := r.repo.Refs(context.Background(), "")
	if err != nil || total != 2 || len(ms) != 2 || ms[0].Machine != "db" || ms[1].Machine != "web" {
		t.Fatalf("%+v %d %v", ms, total, err)
	}
	if ms[1].Refs[0].Ref != "refs/heads/main" || ms[1].Refs[0].Commit != tip || ms[1].Refs[0].Subject != "web's first" {
		t.Fatalf("%+v", ms[1].Refs[0])
	}
	// web's push is not in db's place: nothing of another's namespace is writable, and /all.git takes no push.
	if out, err := a.run("push", "-q", fmt.Sprintf("%sall.git", a.url), "HEAD:refs/heads/x"); err == nil {
		t.Fatalf("a push to /all.git worked: %s", out)
	}
	// log and diff read what was pushed.
	lg, err := r.repo.Log(context.Background(), "web", "refs/heads/main", 10, "")
	if err != nil || len(lg.Commits) != 1 || lg.Commits[0].Subject != "web's first" {
		t.Fatalf("%+v %v", lg, err)
	}
	d, err := r.repo.Diff(context.Background(), "web", "refs/heads/main", "", "", "")
	if err != nil || !strings.Contains(d.Diff, "+from web") {
		t.Fatalf("%+v %v", d, err)
	}
	d, err = r.repo.Diff(context.Background(), "web", "refs/heads/main", "db", "refs/heads/work", "")
	if err != nil || !strings.Contains(d.Diff, "-from db") || !strings.Contains(d.Diff, "+from web") {
		t.Fatalf("%+v %v", d, err)
	}
	if bad, err := r.repo.StrayRefs(context.Background()); err != nil || len(bad) != 0 {
		t.Fatalf("%v %v", bad, err)
	}
	// What it says of the repository survives a new Repo on the same folder (a restart).
	r2 := NewRepo(r.dir, "")
	if err := r2.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, total, _, _ := r2.Refs(context.Background(), ""); total != 2 {
		t.Fatalf("after a restart: %d refs", total)
	}
}

func TestWrongNameAndUntrustedRoot(t *testing.T) {
	r := newRig(t)
	c := r.client("web")
	c.commit("a", "a", "a")
	// Another name that is mapped to the same port: the certificate is for gossip.e.wei.internal only.
	port := c.port
	wrong := "https://other.e.wei.internal:" + port + "/me.git"
	c.env = append(c.env, "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0=other.e.wei.internal:"+port+":127.0.0.1",
		"GIT_CONFIG_KEY_1=http.https://other.e.wei.internal:"+port+"/.sslCAInfo", "GIT_CONFIG_VALUE_1="+filepath.Join(c.home, "root.pem"),
		"GIT_CONFIG_KEY_2=http.sslVerify", "GIT_CONFIG_VALUE_2=true")
	if out, err := c.run("push", wrong, "HEAD:refs/heads/x"); err == nil || !strings.Contains(strings.ToLower(out), "certificate") && !strings.Contains(strings.ToLower(out), "ssl") {
		t.Fatalf("a push to the wrong name: %v %s", err, out)
	}
	// No CA is trusted for the right name.
	c2 := r.client("web2")
	c2.env = append(c2.env, "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0="+r.name+":"+c2.port+":127.0.0.1",
		"GIT_CONFIG_KEY_1=http.sslCAInfo", "GIT_CONFIG_VALUE_1=/dev/null")
	c2.commit("a", "a", "a")
	if out, err := c2.run("push", "gossip", "HEAD:refs/heads/x"); err == nil {
		t.Fatalf("a push without trust worked: %s", out)
	}
	if _, total, _, _ := r.repo.Refs(context.Background(), ""); total != 0 {
		t.Fatalf("something was pushed: %d refs", total)
	}
}

// rawPost sends one request through the machine's proxy with Go's client, to say what git would not.
func (r *rig) rawDo(machine, method, path string, hdr http.Header, body io.Reader) (*http.Response, string) {
	r.t.Helper()
	proxy := r.via(machine)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(r.ca.rootPEM))
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", proxy)
	}, TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: r.name}, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequest(method, "https://"+r.name+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return resp, string(b)
}

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

func TestHostileRequestsAreRefused(t *testing.T) {
	r := newRig(t)
	id := strings.Repeat("a", 40)
	zero := strings.Repeat("0", 40)
	push := func(ref string) string {
		return pkt(zero+" "+id+" "+ref+"\x00 report-status side-band-64k agent=x") + "0000"
	}
	hdr := http.Header{"Content-Type": {"application/x-git-receive-pack-request"}}
	for _, c := range []struct {
		name, path string
		body       string
		hdr        http.Header
		want       int
	}{
		{"another machine's namespace by name", "/me.git/git-receive-pack", push("refs/namespaces/m-db/refs/heads/main"), hdr, 403},
		{"the upstream namespace", "/me.git/git-receive-pack", push("refs/namespaces/upstream/refs/heads/main"), hdr, 403},
		{"a namespace inside a name", "/me.git/git-receive-pack", push("refs/heads/refs/namespaces/m-db/x"), hdr, 403},
		{"dots", "/me.git/git-receive-pack", push("refs/heads/../../x"), hdr, 403},
		{"a control character", "/me.git/git-receive-pack", push("refs/heads/a\x01b"), hdr, 403},
		{"HEAD", "/me.git/git-receive-pack", push("HEAD"), hdr, 403},
		{"refs/wei", "/me.git/git-receive-pack", push("refs/wei/x"), hdr, 403},
		{"refs/remotes", "/me.git/git-receive-pack", push("refs/remotes/x"), hdr, 403},
		{"a long name", "/me.git/git-receive-pack", push("refs/heads/" + strings.Repeat("a", 300)), hdr, 403},
		{"a push to all", "/all.git/git-receive-pack", push("refs/heads/x"), hdr, 403},
		{"not a pkt-line", "/me.git/git-receive-pack", "GET / HTTP/1.1\r\n\r\n", hdr, 403},
		{"no commands", "/me.git/git-receive-pack", "0000", hdr, 403},
		{"a shallow line", "/me.git/git-receive-pack", pkt("shallow "+id) + push("refs/heads/x"), hdr, 403},
		{"a push certificate", "/me.git/git-receive-pack", pkt("push-cert\x00x") + "0000", hdr, 403},
		{"a truncated list", "/me.git/git-receive-pack", pkt(zero + " " + id + " refs/heads/x"), hdr, 403},
		{"a wrong content type", "/me.git/git-receive-pack", push("refs/heads/x"), http.Header{"Content-Type": {"text/plain"}}, 415},
		{"a compressed push", "/me.git/git-receive-pack", push("refs/heads/x"), http.Header{"Content-Type": {"application/x-git-receive-pack-request"}, "Content-Encoding": {"gzip"}}, 403},
		{"a path outside", "/me.git/objects/info/alternates", "", nil, 404},
		{"the config", "/me.git/config", "", nil, 404},
	} {
		method := "POST"
		if c.body == "" {
			method = "GET"
		}
		resp, body := r.rawDo("web", method, c.path, c.hdr, strings.NewReader(c.body))
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d %q, want %d", c.name, resp.StatusCode, body, c.want)
		}
	}
	// Too many refs in one push.
	var many strings.Builder
	for i := 0; i <= api.MaxGossipPushRefs; i++ {
		many.WriteString(cmdLine(zero, id, fmt.Sprintf("refs/heads/b%d", i), i == 0))
	}
	many.WriteString("0000")
	if resp, body := r.rawDo("web", "POST", "/me.git/git-receive-pack", hdr, strings.NewReader(many.String())); resp.StatusCode != 403 || !strings.Contains(body, "more than") {
		t.Errorf("many refs: %d %q", resp.StatusCode, body)
	}
	if _, total, _, _ := r.repo.Refs(context.Background(), ""); total != 0 {
		t.Fatalf("something got in: %d refs", total)
	}
	// Headers that claim an identity change nothing: the namespace is the proxy's machine.
	c := r.client("web")
	c.commit("a", "a", "a")
	c.env = append(c.env, "GIT_CONFIG_COUNT=4", "GIT_CONFIG_KEY_2=http.extraHeader", "GIT_CONFIG_VALUE_2=Wei-Machine: db",
		"GIT_CONFIG_KEY_3=http.extraHeader", "GIT_CONFIG_VALUE_3=Wei-Caller: daemon")
	// (the first two keys are the client's own: GIT_CONFIG_COUNT counts them)
	c.git("push", "-q", "gossip", "HEAD:refs/heads/main")
	ms, _, _, err := r.repo.Refs(context.Background(), "")
	if err != nil || len(ms) != 1 || ms[0].Machine != "web" {
		t.Fatalf("a header moved the push: %+v %v", ms, err)
	}
}

// A forged first line, from a guest that reaches the plugin without the daemon, is refused before TLS: nothing is answered.
func TestAForgedFirstLineGetsNoTLS(t *testing.T) {
	r := newRig(t)
	for _, line := range []string{
		`{"caller":"person","environment":"e","endpoint":"git"}` + "\n",
		`{"caller":"machine","environment":"e","machine":"web","endpoint":"git","x":1}` + "\n",
		"GET / HTTP/1.1\r\nHost: x\r\n\r\n",
		"\x16\x03\x01\x00\xa5\x01\x00\x00\xa1\x03\x03",
		strings.Repeat("a", 5000),
	} {
		c, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, line)
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, _ := io.ReadAll(c)
		_ = c.Close()
		if len(b) != 0 {
			t.Errorf("%q was answered: %q", line[:min(len(line), 30)], b)
		}
	}
}

// A hundred connections at once are served or refused, and nothing is left running.
func TestManyConnections(t *testing.T) {
	r := newRig(t)
	proxy := r.via("web")
	done := make(chan error, 100)
	for i := 0; i < 100; i++ {
		go func() {
			c, err := net.DialTimeout("tcp", proxy, 5*time.Second)
			if err != nil {
				done <- err
				return
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			tc := tls.Client(c, &tls.Config{ServerName: r.name, InsecureSkipVerify: true})
			if err := tc.Handshake(); err != nil {
				done <- err
				return
			}
			_, _ = io.WriteString(tc, "GET /me.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
			_, _ = io.Copy(io.Discard, tc)
			done <- nil
		}()
	}
	for i := 0; i < 100; i++ {
		if err := <-done; err != nil {
			t.Errorf("connection: %v", err)
		}
	}
}

// What git runs from a repository is not run: a hook, a filter, an fsmonitor of the repository's own config or of what is pushed.
func TestNothingOfARepositoryIsRun(t *testing.T) {
	r := newRig(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho ran > " + marker + "\n"
	// Hooks and config of the repository itself.
	for _, h := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction", "pre-auto-gc"} {
		p := filepath.Join(r.repo.Path(), "hooks", h)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(r.repo.Path(), "config")
	f, _ := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	evil := "sh -c 'echo ran > " + marker + "'"
	_, _ = f.WriteString("[core]\n\tfsmonitor = " + marker + "\n\thooksPath = " + filepath.Join(r.repo.Path(), "hooks") + "\n[filter \"evil\"]\n\tclean = " + evil + "\n\tsmudge = " + evil +
		"\n[diff \"evil\"]\n\ttextconv = " + evil + "\n\tcommand = " + evil + "\n[receive]\n\tfsckObjects = false\n[uploadpack]\n\tallowAnySHA1InWant = true\n")
	_ = f.Close()
	a := r.client("web")
	a.commit(".gitattributes", "* filter=evil diff=evil\n", "attrs")
	a.commit("x", "x\n", "x")
	a.git("push", "-q", "gossip", "HEAD:refs/heads/main")
	ctx := context.Background()
	if _, err := r.repo.Log(ctx, "web", "refs/heads/main", 5, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.repo.Diff(ctx, "web", "refs/heads/main", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.repo.Refs(ctx, ""); err != nil {
		t.Fatal(err)
	}
	b := r.client("db")
	b.git("fetch", "-q", "gossip")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("something of the repository ran")
	}
	// The forced settings beat the repository's own config.
	out, err := r.repo.run(ctx, Env{}, nil, "config", "--get", "core.hooksPath")
	if err != nil || strings.TrimSpace(string(out)) != r.repo.hooksDir() {
		t.Fatalf("core.hooksPath is %q (%v)", out, err)
	}
	out, _ = r.repo.run(ctx, Env{}, nil, "config", "--get", "receive.fsckObjects")
	if strings.TrimSpace(string(out)) != "true" {
		t.Fatalf("receive.fsckObjects is %q", out)
	}
}

// A pack with a bad object is refused by fsck, and one longer than the limit is refused whole; nothing of either is kept as a ref.
func TestAHostilePackIsRefused(t *testing.T) {
	r := newRig(t)
	r.repo.MaxInput = 256 << 10
	a := r.client("web")
	a.commit("ok", "ok\n", "ok")
	blob := a.git("hash-object", "-w", "ok")
	// A tree entry named .git: Git's own fsck refuses such a tree.
	tree := a.gitIn([]string{"mktree"}, "100644 blob "+blob+"\t.git\n")
	commit := a.git("commit-tree", "-m", "bad", tree)
	if out, err := a.run("push", "-q", "gossip", commit+":refs/heads/bad"); err == nil {
		t.Fatalf("a tree with a .git entry was taken: %s", out)
	}
	// An over-long pack.
	big := make([]byte, 1<<20)
	_, _ = rand.Read(big)
	if err := os.WriteFile(filepath.Join(a.dir, "big"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	a.git("add", "big")
	a.git("commit", "-q", "-m", "big")
	if out, err := a.run("push", "-q", "gossip", "HEAD:refs/heads/big"); err == nil {
		t.Fatalf("a pack over the limit was taken: %s", out)
	}
	if _, total, _, _ := r.repo.Refs(context.Background(), ""); total != 0 {
		t.Fatalf("a refused push left %d refs", total)
	}
	// An ordinary push still works afterwards.
	a.git("push", "-q", "gossip", "HEAD~1:refs/heads/ok")
	if _, total, _, _ := r.repo.Refs(context.Background(), ""); total != 1 {
		t.Fatalf("the push after it: %d refs", total)
	}
}

func (c *client) gitIn(args []string, stdin string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = c.dir, c.env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

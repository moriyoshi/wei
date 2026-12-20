package vagrantcli

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// A daemon that answers only what a test teaches it, over a Unix socket, and keeps every request it gets (the method, the path and the body). The commands
// of the plugin's egress and of Gossip's remotes are tested against it: it is the API's shape that they speak, not the daemon's behaviour.
type fakeWei struct {
	t      *testing.T
	sock   string
	mu     sync.Mutex
	reqs   []fakeReq
	handle func(w http.ResponseWriter, r *http.Request, body []byte) bool
}

type fakeReq struct{ Method, Path, Body string }

func newFakeWei(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body []byte) bool) *fakeWei {
	t.Helper()
	dir, err := os.MkdirTemp("", "fw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeWei{t: t, sock: filepath.Join(dir, "s"), handle: handle}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/wei/1.0/" && r.Method == http.MethodGet {
			response.Sync(w, api.Server{APIVersion: api.Version, Host: api.ServerHost{IncusReady: true}})
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, fakeReq{r.Method, r.URL.Path, string(body)})
		f.mu.Unlock()
		if f.handle != nil && f.handle(w, r, body) {
			return
		}
		response.NotFound(w, "the fake daemon knows nothing of "+r.Method+" "+r.URL.Path)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

// calls are the requests with this method and a path that ends with suffix.
func (f *fakeWei) calls(method, suffix string) []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeReq
	for _, r := range f.reqs {
		if r.Method == method && strings.HasSuffix(r.Path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

// log is everything the daemon was asked, but for the bodies of the requests that are named by method: the log of a person who looks for a secret.
func (f *fakeWei) log() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, r := range f.reqs {
		b.WriteString(r.Method + " " + r.Path + "\n")
	}
	return b.String()
}

func (f *fakeWei) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

type cliRun struct {
	stdin string
	tty   bool
}

func (f *fakeWei) run(c cliRun, args ...string) result {
	f.t.Helper()
	var out, errOut syncBuffer
	a := New("wei")
	a.Version = "test"
	a.Stdout, a.Stderr = &out, &errOut
	a.Stdin = strings.NewReader(c.stdin)
	env := map[string]string{"WEI_SOCKET": f.sock, "NO_COLOR": "1"}
	a.Getenv = func(k string) string { return env[k] }
	dir := f.t.TempDir()
	a.Getwd = func() (string, error) { return dir, nil }
	a.IsTerminal = func(any) bool { return c.tty }
	a.Signals = make(chan os.Signal, 4)
	a.Geteuid = func() int { return 1000 }
	a.Getegid = func() int { return 1000 }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := a.Run(ctx, args)
	return result{code, out.String(), errOut.String()}
}

func (f *fakeWei) do(args ...string) result { return f.run(cliRun{}, args...) }

func syncJSON(w http.ResponseWriter, v any) { response.Sync(w, v) }

func jsonOf(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("a request body that is not JSON: %v\n%s", err, body)
	}
}

// ---- Gossip's remotes ----

func sampleRemote(name string) api.GossipRemote {
	return api.GossipRemote{
		Name: api.Name(name), URL: "https://github.com/acme/shop.git", Host: "github.com", Port: 443,
		Credential: api.GossipCredential{Kind: api.GossipCredNone},
		Fetch:      api.GossipFetchSettings{Enabled: true, EverySeconds: 3600},
		Rule:       &api.GossipRemoteRule{ID: "r_77", Host: "github.com", Port: 443, FetchOnly: false},
		Source:     "person", CreatedAt: time.Now(), Namespace: "refs/gossip/upstream/refs/heads/" + name + "/",
	}
}

const pushRulesYAML = `
- from: "web/feature/*"
  to: "wei/*"
  action: allow
  sign: resign
  where: { commits: 20, ff: true }
  rate: 5
- action: ask
`

func TestGossipRemoteAddSendsTheSpecAndShowsTheRule(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes" {
			var spec api.GossipRemoteSpec
			jsonOf(t, string(body), &spec)
			rm := sampleRemote(string(spec.Name))
			rm.URL, rm.Push = spec.URL, spec.Push
			syncJSON(w, rm)
			return true
		}
		return false
	})
	file := filepath.Join(t.TempDir(), "push.yaml")
	if err := os.WriteFile(file, []byte(pushRulesYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, flagName := range []string{"--push-rule", "--policy"} { // the second is the same option under another name
		res := f.do("gossip", "remote", "add", "origin", "https://github.com/acme/shop.git", "--fetch-every", "1h", flagName, file, "--env", "shop")
		if res.code != 0 {
			t.Fatalf("%s: exit %d\n%s%s", flagName, res.code, res.out, res.errOut)
		}
		contains(t, "add", res.out, "Added the remote origin", "r_77", "github.com port 443", "made by the daemon", "every 1h",
			"allow when from web/feature/*, to wei/*, at most 20 commits, only a fast-forward", "sign: resign", "5 an hour", "refs/gossip/upstream/refs/heads/origin/")
	}
	posts := f.calls("POST", "/gossip/remotes")
	if len(posts) != 2 {
		t.Fatalf("%d requests", len(posts))
	}
	var spec api.GossipRemoteSpec
	jsonOf(t, posts[0].Body, &spec)
	if spec.Name != "origin" || spec.Fetch == nil || !spec.Fetch.Enabled || spec.Fetch.EverySeconds != 3600 || len(spec.Push) != 2 ||
		spec.Push[0].Where.Commits != 20 || !spec.Push[0].Where.FF || spec.Push[0].Rate != 5 || spec.Push[1].Action != "ask" {
		t.Fatalf("the spec: %+v", spec)
	}
	if strings.Contains(posts[0].Body, "credential") || strings.Contains(posts[0].Body, "secret") {
		t.Errorf("a remote's spec carries no credential: %s", posts[0].Body)
	}
}

// What can be judged without the daemon is refused without a request, naming the field and the option it comes from.
func TestGossipRemoteAddRefusesBadInputNamingTheField(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, nil)
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"plain http", []string{"add", "o", "http://github.com/a/b.git"}, []string{"URL (/url)", "https"}},
		{"a password in the address", []string{"add", "o", "https://u:pw-sentinel@github.com/a/b.git"}, []string{"URL (/url)", "credential"}},
		{"a name of this computer", []string{"add", "o", "https://localhost/a/b.git"}, []string{"URL (/url)"}},
		{"a name Gossip uses", []string{"add", "upstream", "https://github.com/a/b.git"}, []string{"NAME", "upstream"}},
		{"a bad name", []string{"add", "a.b", "https://github.com/a/b.git"}, []string{"NAME (/name)"}},
		{"fetching too often", []string{"add", "o", "https://github.com/a/b.git", "--fetch-every", "1m"}, []string{"--fetch-every", "5m to 7d"}},
		{"not a duration", []string{"add", "o", "https://github.com/a/b.git", "--fetch-every", "soon"}, []string{"--fetch-every", "not a duration"}},
		{"both ways", []string{"add", "o", "https://github.com/a/b.git", "--fetch-every", "1h", "--no-fetch"}, []string{"--fetch-every", "--no-fetch"}},
		{"no such file", []string{"add", "o", "https://github.com/a/b.git", "--push-rule", filepath.Join(dir, "none.yaml")}, []string{"--push-rule", "can't be read"}},
		{"not a list", []string{"add", "o", "https://github.com/a/b.git", "--push-rule", write("map.yaml", "action: allow\n")}, []string{"--push-rule", "must be a list"}},
		{"an unknown field", []string{"add", "o", "https://github.com/a/b.git", "--push-rule", write("unk.yaml", "- action: allow\n  sign: resign\n  frm: web\n")}, []string{"--push-rule", "frm"}},
		{"an allow rule with no way to sign", []string{"add", "o", "https://github.com/a/b.git", "--push-rule", write("nosign.yaml", "- action: allow\n")}, []string{"--push-rule (/push/0/sign)", "resign, squash or none"}},
	}
	for _, c := range cases {
		res := f.do(append([]string{"gossip", "remote"}, append(c.args, "--env", "shop")...)...)
		if res.code == 0 {
			t.Errorf("%s: accepted\n%s", c.name, res.out)
			continue
		}
		contains(t, c.name, res.errOut, c.want...)
		lacks(t, c.name, res.out+res.errOut, "pw-sentinel")
	}
	if n := f.count(); n != 0 {
		t.Errorf("a refused command asked the daemon %d times:\n%s", n, f.log())
	}
}

// A refusal of the daemon names its field, and a name that exists points at set and rm.
func TestGossipRemoteAddShowsTheDaemonsRefusals(t *testing.T) {
	t.Parallel()
	mode := ""
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != http.MethodPost {
			return false
		}
		switch mode {
		case "refused":
			response.Error(w, http.StatusBadRequest, "invalid request", &api.ErrorMetadata{Code: "egress_refused_destination",
				Fields: api.FieldErrors{{Pointer: "/url", Reason: "the daemon never lets anything reach github.com", Code: "egress_refused_destination"}}})
		case "exists":
			response.Error(w, http.StatusConflict, "exists", &api.ErrorMetadata{Code: api.CodeGossipRemoteExists})
		case "off":
			response.Error(w, http.StatusConflict, "Gossip is not turned on in this environment", &api.ErrorMetadata{Code: "plugin_off"})
		}
		return true
	})
	mode = "refused"
	res := f.do("gossip", "remote", "add", "o", "https://github.com/a/b.git", "--env", "shop")
	if res.code == 0 {
		t.Fatal("accepted")
	}
	contains(t, "refused", res.errOut, "URL (/url)", "never lets anything reach")
	mode = "exists"
	res = f.do("gossip", "remote", "add", "o", "https://github.com/a/b.git", "--env", "shop")
	contains(t, "exists", res.errOut, "named o exists already", "gossip remote set o", "gossip remote rm o")
	mode = "off"
	res = f.do("gossip", "remote", "add", "o", "https://github.com/a/b.git", "--env", "shop")
	contains(t, "off", res.errOut, "not turned on", "plugin enable gossip")
}

func TestGossipRemoteListShowSetAndRemove(t *testing.T) {
	t.Parallel()
	cur := sampleRemote("origin")
	cur.Credential = api.GossipCredential{Kind: api.GossipCredBearer, Set: true}
	cur.Rule = &api.GossipRemoteRule{ID: "r_77", Host: "github.com", Port: 443, Inspect: true, FetchOnly: true}
	cur.LastFetch = &api.GossipFetched{At: time.Now(), OK: false, Error: "authentication failed\x1b[31m"}
	cur.Push = []api.GossipPushRule{{Action: "deny", Kind: "snapshot"}}
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		switch {
		case r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes" && r.Method == http.MethodGet:
			syncJSON(w, api.GossipRemotes{Remotes: []api.GossipRemote{cur}, Proposals: []api.GossipRemoteProposal{{Name: "p"}}, Egress: "down"})
		case r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes/origin" && r.Method == http.MethodGet:
			syncJSON(w, cur)
		case r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes/origin" && r.Method == http.MethodPut:
			var up api.GossipRemoteUpdate
			jsonOf(t, string(body), &up)
			cur.URL, cur.Push = up.URL, up.Push
			if up.Fetch != nil {
				cur.Fetch = *up.Fetch
			}
			syncJSON(w, cur)
		case r.URL.Path == "/wei/1.0/environments/shop/gossip/remotes/origin" && r.Method == http.MethodDelete:
			response.Empty(w)
		default:
			return false
		}
		return true
	})
	res := f.do("gossip", "remote", "--env", "shop") // a bare `remote` is `remote ls`
	contains(t, "ls", res.out, "origin", "https://github.com/acme/shop.git", "bearer, set", "every 1h", "failed", "authentication failed", "rule r_77",
		"1 proposal(s) of the Vagrantfile wait for you", "no way out for its remotes now: down")
	lacks(t, "ls", res.out, "\x1b")

	res = f.do("gossip", "remote", "show", "origin", "--env", "shop")
	contains(t, "show", res.out, "inspected", "Git's read paths only", "made by the daemon", "1. deny when kind snapshot")

	// set changes what it is told to and keeps the rest
	res = f.do("gossip", "remote", "set", "origin", "--no-fetch", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	var up api.GossipRemoteUpdate
	jsonOf(t, f.calls("PUT", "/remotes/origin")[0].Body, &up)
	if up.URL != cur.URL || up.Fetch == nil || up.Fetch.Enabled || len(up.Push) != 1 || up.Push[0].Action != "deny" {
		t.Errorf("set kept what it was not told to change? %+v", up)
	}
	contains(t, "set", res.out, "Changed the remote origin", "fetch         off")
	res = f.do("gossip", "remote", "set", "origin", "--clear-push-rule", "--env", "shop")
	up = api.GossipRemoteUpdate{}
	jsonOf(t, f.calls("PUT", "/remotes/origin")[1].Body, &up)
	if len(up.Push) != 0 || up.Fetch == nil || up.Fetch.Enabled {
		t.Errorf("--clear-push-rule: %+v", up)
	}
	before := f.count()
	for _, args := range [][]string{{"set", "origin"}, {"set", "origin", "--push-rule", "x", "--clear-push-rule"}, {"set", "origin", "--url", "http://x.example/a"}} {
		if res := f.do(append([]string{"gossip", "remote"}, append(args, "--env", "shop")...)...); res.code == 0 {
			t.Errorf("%v: accepted", args)
		}
	}
	if f.count() > before+2 { // the last one reads the remote, and no more
		t.Errorf("refused commands changed things:\n%s", f.log())
	}

	res = f.do("gossip", "remote", "rm", "origin", "--env", "shop")
	contains(t, "rm", res.out, "Removed the remote origin", "its egress rule and its credential")
	res = f.do("--machine-readable", "gossip", "remote", "show", "origin", "--env", "shop")
	contains(t, "mr", res.out, "gossip-remote,", "gossip-remote-rule,r_77")
}

// The secret is read from a file or standard input and is in one request body, that of the PUT. No command line holds it, nothing printed has it, and the
// daemon's log of requests names no body with it.
func TestGossipRemoteCredentialNeverShowsTheSecret(t *testing.T) {
	t.Parallel()
	const secret = "ghp_SENTINELsecret0123456789"
	echo := false
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		p := "/wei/1.0/environments/shop/gossip/remotes/origin/credential"
		switch {
		case r.URL.Path == p && r.Method == http.MethodPut:
			if echo { // a daemon that is careless: the CLI still prints nothing of it
				response.Error(w, http.StatusBadRequest, "bad token "+secret, &api.ErrorMetadata{Fields: api.FieldErrors{{Pointer: "/secret", Reason: "the token " + secret + " is refused"}}})
				return true
			}
			var req api.GossipCredentialRequest
			jsonOf(t, string(body), &req)
			rm := sampleRemote("origin")
			rm.Credential = api.GossipCredential{Kind: req.Kind, User: req.User, Set: true}
			rm.Rule = &api.GossipRemoteRule{ID: "r_77", Host: "github.com", Port: 443, Inspect: true, FetchOnly: true}
			syncJSON(w, rm)
		case r.URL.Path == p && r.Method == http.MethodDelete:
			rm := sampleRemote("origin")
			syncJSON(w, rm)
		default:
			return false
		}
		return true
	})
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, c := range []struct {
		run  cliRun
		args []string
	}{
		{cliRun{stdin: secret + "\n"}, []string{"--kind", "bearer"}},
		{cliRun{}, []string{"--kind", "basic", "--user", "octocat", "--secret-file", file}},
		{cliRun{stdin: secret + "\r\n"}, []string{"--kind", "bearer", "--secret-file", "-"}},
	} {
		res := f.run(c.run, append([]string{"gossip", "remote", "credential", "origin", "--env", "shop"}, c.args...)...)
		if res.code != 0 {
			t.Fatalf("%v: %d %s%s", c.args, res.code, res.out, res.errOut)
		}
		seen = append(seen, res.out, res.errOut)
		contains(t, "credential", res.out, "has a ", "credential now", "r_77", "inspected", "Git's read paths only")
	}
	res := f.run(cliRun{}, "--machine-readable", "gossip", "remote", "show", "origin", "--env", "shop")
	seen = append(seen, res.out, res.errOut)
	for _, s := range seen {
		lacks(t, "output", s, secret)
	}
	puts := f.calls("PUT", "/credential")
	if len(puts) != 3 {
		t.Fatalf("%d PUTs", len(puts))
	}
	var req api.GossipCredentialRequest
	for i, p := range puts {
		jsonOf(t, p.Body, &req)
		if req.Secret != secret {
			t.Errorf("PUT %d sent %q (the newline of the file is not the secret's)", i, req.Secret)
		}
	}
	if req.Kind != "bearer" {
		t.Errorf("the kind: %+v", req)
	}
	jsonOf(t, puts[1].Body, &req)
	if req.Kind != "basic" || req.User != "octocat" {
		t.Errorf("a basic credential: %+v", req)
	}
	lacks(t, "the requests the daemon was asked", f.log(), secret)
	for _, r := range f.reqs {
		if !strings.HasSuffix(r.Path, "/credential") && strings.Contains(r.Body, secret) {
			t.Errorf("the secret is in a request to %s", r.Path)
		}
	}

	// A daemon that repeats the secret in its refusal: nothing of it is printed.
	echo = true
	res = f.run(cliRun{stdin: secret}, "gossip", "remote", "credential", "origin", "--kind", "bearer", "--env", "shop")
	if res.code == 0 {
		t.Fatal("accepted")
	}
	lacks(t, "a refusal that echoes", res.out+res.errOut, secret)
	contains(t, "a refusal that echoes", res.errOut, "the secret (/secret)")
}

func TestGossipRemoteCredentialRefusesWhatItCannotTake(t *testing.T) {
	t.Parallel()
	const secret = "ghp_ARGUMENTsentinel99"
	f := newFakeWei(t, nil)
	dir := t.TempDir()
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", api.MaxGossipSecretBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		run  cliRun
		args []string
		want []string
	}{
		{"the secret as a flag", cliRun{}, []string{"--kind", "bearer", "--secret", secret}, []string{"never an argument", "--secret-file"}},
		{"the secret as a flag with =", cliRun{}, []string{"--kind", "bearer", "--secret=" + secret}, []string{"never an argument"}},
		{"the secret as a word", cliRun{}, []string{"--kind", "bearer", secret}, []string{"never an argument"}},
		{"no kind", cliRun{stdin: "x"}, nil, []string{"--kind is required"}},
		{"a user for a bearer", cliRun{stdin: "x"}, []string{"--kind", "bearer", "--user", "u"}, []string{"--user"}},
		{"an empty secret", cliRun{stdin: "\n"}, []string{"--kind", "bearer"}, []string{"secret is empty"}},
		{"a secret that is too long", cliRun{}, []string{"--kind", "bearer", "--secret-file", big}, []string{"longer than"}},
		{"no such file", cliRun{}, []string{"--kind", "bearer", "--secret-file", filepath.Join(dir, "none")}, []string{"--secret-file", "can't be read"}},
		{"clear with a kind", cliRun{}, []string{"--clear", "--kind", "bearer"}, []string{"--clear"}},
		{"another kind", cliRun{stdin: "x"}, []string{"--kind", "digest"}, []string{"digest"}},
	}
	for _, c := range cases {
		res := f.run(c.run, append([]string{"gossip", "remote", "credential", "origin", "--env", "shop"}, c.args...)...)
		if res.code == 0 {
			t.Errorf("%s: accepted", c.name)
		}
		contains(t, c.name, res.errOut, c.want...)
		lacks(t, c.name, res.out+res.errOut, secret)
	}
	if n := f.count(); n != 0 {
		t.Errorf("refused commands asked the daemon %d times:\n%s", n, f.log())
	}
}

func TestGossipRemoteCredentialClear(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/gossip/remotes/origin/credential") {
			syncJSON(w, sampleRemote("origin"))
			return true
		}
		return false
	})
	res := f.do("gossip", "remote", "credential", "origin", "--clear", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "clear", res.out, "credential of the remote origin is removed", "credential    none")
}

func TestGossipRemoteCheckIsADryRun(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/gossip/remotes/origin/policy") {
			syncJSON(w, api.GossipPolicyDecision{Action: "allow", Rule: 1, Sign: "resign", Key: "SHA256:abc", Override: true, Reason: "rule 2 allows fast-forwards of feature branches", Protected: true})
			return true
		}
		return false
	})
	res := f.do("gossip", "remote", "check", "origin", "--machine", "web", "--ref", "feature/x", "--to", "wei/x", "--kind", "commits",
		"--label", "ai", "--label", "ci", "--commits", "3", "--files", "7", "--bytes", "2048", "--ff", "--flagged", "--recent", "2", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "check", res.out, "ALLOW (rule 2)", "rule 2 allows fast-forwards", "protected", "resign with key SHA256:abc", "choose another way to sign", "Nothing was pushed")
	var q api.GossipPolicyQuery
	jsonOf(t, f.calls("POST", "/policy")[0].Body, &q)
	if q.Machine != "web" || q.Ref != "feature/x" || q.To != "wei/x" || q.Kind != "commits" || len(q.Labels) != 2 || q.Commits != 3 || q.Files != 7 ||
		q.Bytes != 2048 || !q.FastForward || !q.Flagged || q.Recent != 2 {
		t.Errorf("the query: %+v", q)
	}
	if res := f.do("gossip", "remote", "check", "origin", "--machine", "web", "--env", "shop"); res.code == 0 || !strings.Contains(res.errOut, "--ref") {
		t.Errorf("a push that says no ref: %d %s", res.code, res.errOut)
	}
	if res := f.do("gossip", "remote", "check", "origin", "--machine", "web", "--ref", "a", "--to", "b", "--commits", "-1", "--env", "shop"); res.code == 0 || !strings.Contains(res.errOut, "--commits") {
		t.Errorf("a negative count: %d %s", res.code, res.errOut)
	}
}

func TestGossipRemoteProposalsConfirmAndDecline(t *testing.T) {
	t.Parallel()
	prop := api.GossipRemoteProposal{Name: "origin", URL: "https://github.com/acme/shop.git", Digest: "sha256:0123456789abcdef", Change: api.GossipChangeLooser,
		Changes: []string{"the address changes from https://github.com/acme/old.git", "a rule lets more go: \x1b]0;title\x07rule 1"},
		Fetch:   api.GossipFetchSettings{Enabled: true, EverySeconds: 7200},
		Push:    []api.GossipPushRule{{Action: "allow", Sign: "resign", To: "wei/*"}},
		State:   api.GossipProposalPending,
	}
	changed := false
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		base := "/wei/1.0/environments/shop/gossip/remotes"
		switch {
		case r.URL.Path == base && r.Method == http.MethodGet:
			syncJSON(w, api.GossipRemotes{Remotes: []api.GossipRemote{}, Proposals: []api.GossipRemoteProposal{prop}})
		case r.URL.Path == base+"/proposals/origin" && r.Method == http.MethodPost:
			var c api.GossipConfirm
			jsonOf(t, string(body), &c)
			if changed || c.Digest != prop.Digest {
				response.Error(w, http.StatusConflict, "the proposal changed", &api.ErrorMetadata{Code: api.CodeGossipProposalChanged})
				return true
			}
			rm := sampleRemote("origin")
			rm.Source = "vagrantfile"
			syncJSON(w, rm)
		case r.URL.Path == base+"/proposals/origin" && r.Method == http.MethodDelete:
			response.Empty(w)
		default:
			return false
		}
		return true
	})
	res := f.do("gossip", "remote", "proposals", "--env", "shop")
	contains(t, "proposals", res.out, "origin", "LOOSER than the remote you accepted", "the address changes from", "every 2h0m0s", "allow when to wei/*",
		"sha256:0123456789abcdef", "Nothing of a proposal is in force")
	lacks(t, "proposals", res.out, "\x1b", "\x07") // the project's text is cleaned like a guest's

	// No terminal and no -y: asked nothing, done nothing.
	before := len(f.calls("POST", "/proposals/origin"))
	res = f.do("gossip", "remote", "confirm", "origin", "--env", "shop")
	if res.code == 0 || !strings.Contains(res.errOut, "needs a confirmation") || len(f.calls("POST", "/proposals/origin")) != before {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	// A terminal and an answer of no.
	res = f.run(cliRun{tty: true, stdin: "n\n"}, "gossip", "remote", "confirm", "origin", "--env", "shop")
	if res.code == 0 || len(f.calls("POST", "/proposals/origin")) != before {
		t.Fatalf("declined at the prompt, but: %d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "the question", res.out, "LOOSER", "[y/N]")
	// A terminal and yes: the digest of what was shown is what is sent.
	res = f.run(cliRun{tty: true, stdin: "y\n"}, "gossip", "remote", "confirm", "origin", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "confirmed", res.out, "Confirmed: origin is a remote", "r_77", "A Vagrantfile carries no credential")
	var c api.GossipConfirm
	jsonOf(t, f.calls("POST", "/proposals/origin")[0].Body, &c)
	if c.Digest != prop.Digest {
		t.Errorf("the digest: %+v", c)
	}
	// -y, and a proposal that changed meanwhile
	changed = true
	res = f.do("gossip", "remote", "confirm", "origin", "-y", "--env", "shop")
	if res.code == 0 {
		t.Fatal("a proposal that changed was confirmed")
	}
	contains(t, "changed", res.errOut, "not the one you were shown", "gossip remote proposals")
	// No such proposal.
	if res := f.do("gossip", "remote", "confirm", "nothere", "-y", "--env", "shop"); res.code == 0 || !strings.Contains(res.errOut, "nothere") {
		t.Errorf("%d %s", res.code, res.errOut)
	}
	res = f.do("gossip", "remote", "decline", "origin", "--env", "shop")
	contains(t, "decline", res.out, "Declined the proposal of origin")
	if len(f.calls("DELETE", "/proposals/origin")) != 1 {
		t.Error("no DELETE")
	}
}

func TestGossipFetch(t *testing.T) {
	t.Parallel()
	f := newFakeWei(t, func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		base := "/wei/1.0/environments/shop/gossip/remotes"
		switch {
		case r.URL.Path == base && r.Method == http.MethodGet:
			syncJSON(w, api.GossipRemotes{Remotes: []api.GossipRemote{sampleRemote("a"), sampleRemote("b")}})
		case r.URL.Path == base+"/a/fetch":
			syncJSON(w, api.GossipFetchResult{Remote: "a", Fetch: api.GossipFetched{At: time.Now(), OK: true, Refs: 2},
				Refs: []api.GossipRef{{Ref: "refs/heads/a/main", Commit: "0123456789abcdef", Subject: "first\x1b[2J"}}})
		case r.URL.Path == base+"/b/fetch":
			syncJSON(w, api.GossipFetchResult{Remote: "b", Fetch: api.GossipFetched{At: time.Now(), OK: false, Error: "no route to host"}})
		default:
			return false
		}
		return true
	})
	res := f.do("gossip", "fetch", "a", "--env", "shop")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "fetch", res.out, "a: fetched; 2 refs", "refs/gossip/upstream/", "refs/heads/a/main", "0123456789", "first")
	lacks(t, "fetch", res.out, "\x1b")
	res = f.do("gossip", "fetch", "--all", "--env", "shop")
	if res.code != 1 {
		t.Fatalf("one of them failed, the exit is 1: %d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "all", res.out, "a: fetched")
	contains(t, "all", res.errOut, "b: the fetch failed: no route to host")
	for _, args := range [][]string{{"gossip", "fetch"}, {"gossip", "fetch", "a", "--all"}} {
		if res := f.do(append(args, "--env", "shop")...); res.code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
}

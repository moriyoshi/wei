package gossip

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// The push to a remote, against the real Git: the plugin's repository has a machine's commits, the test server is the remote (Git's http-backend over TLS,
// reached through a CONNECT proxy as the plugin's proxy is), and the signer is a key of the test's own that stands for the daemon's agent.

var testPerson = &api.GossipIdentity{Name: "The Person", Email: "person@example.org"}

type signerHarness struct {
	t     *testing.T
	key   ssh.Signer
	mu    sync.Mutex
	asked []string // the push ids that asked
	fail  error
	count int
}

func newSignerHarness(t *testing.T) *signerHarness {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_ = pub
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return &signerHarness{t: t, key: s}
}

func (h *signerHarness) sign(_ context.Context, push string, data []byte) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, push)
	h.count++
	if h.fail != nil {
		return nil, h.fail
	}
	return sshsig.Sign(h.key, "git", sshsig.HashSHA512, data)
}

// allowedSigners writes the file `git verify-commit` reads to know whose key signs.
func (h *signerHarness) allowedSigners() string {
	f := filepath.Join(h.t.TempDir(), "allowed")
	line := "person@example.org " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.key.PublicKey()))) + "\n"
	if err := os.WriteFile(f, []byte(line), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return f
}

type pubEnv struct {
	u    *upstream
	repo *Repo
	pub  *Publisher
	sg   *signerHarness
	work string
}

func newPubEnv(t *testing.T) *pubEnv {
	t.Helper()
	u := newUpstream(t)
	u.git(filepath.Join(u.root, "o", "r.git"), "config", "http.receivepack", "true")
	f, repo := newFetcher(t, u)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sg := newSignerHarness(t)
	p := NewPublisher(ctx, repo)
	p.Net = f.Net
	p.Sign = sg.sign
	e := &pubEnv{u: u, repo: repo, pub: p, sg: sg, work: t.TempDir()}
	e.git("init", "-q", "-b", "main", ".")
	return e
}

func (e *pubEnv) git(args ...string) string {
	e.t().Helper()
	return e.u.git(e.work, args...)
}

func (e *pubEnv) t() *testing.T { return e.u.t }

// commitAs makes a commit in the machine's own repository by an author, and returns its id.
func (e *pubEnv) commitAs(author, file, msg string) string {
	e.t().Helper()
	if err := os.WriteFile(filepath.Join(e.work, file), []byte(file+" contents\n"), 0o644); err != nil {
		e.t().Fatal(err)
	}
	e.git("add", file)
	e.git("commit", "-q", "--author="+author+" <"+strings.ToLower(author)+"@guest.invalid>", "-m", msg)
	return e.git("rev-parse", "HEAD")
}

// offer puts the machine's repository's branch where the plugin keeps the machine's: refs/namespaces/m-<machine>/refs/heads/<branch>.
func (e *pubEnv) offer(machine, branch string) {
	e.t().Helper()
	e.git("push", "-q", "-f", e.repo.Path(), "HEAD:refs/namespaces/m-"+machine+"/refs/heads/"+branch)
}

func (e *pubEnv) fetch() {
	e.t().Helper()
	f := NewFetcher(e.pub.ctx, e.repo)
	f.Net = e.pub.Net
	st, ferr := f.Start("origin", upURL)
	if ferr != nil || !st.OK {
		e.t().Fatalf("fetch: %v %+v", ferr, st)
	}
}

func (e *pubEnv) push(req PushRequest) PushState {
	e.t().Helper()
	if req.ID == "" {
		req.ID = "p_test1"
	}
	if req.Remote == "" {
		req.Remote, req.URL = "origin", upURL
	}
	if req.Machine == "" {
		req.Machine = "web"
	}
	if req.Committer == nil && req.Sign != api.GossipSignNone {
		req.Committer = testPerson
	}
	st, ferr := e.pub.Start(req)
	if ferr != nil {
		e.t().Fatalf("%d %s", ferr.Code, ferr.Msg)
	}
	return st
}

func (e *pubEnv) remoteLog(ref string) []string {
	e.t().Helper()
	out := e.u.git(filepath.Join(e.u.root, "o", "r.git"), "log", "--reverse", "--format=%H|%an|%cn|%ce|%s", ref)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func (e *pubEnv) preview(machine, ref, to string) (*Preview, error) {
	return e.pub.Preview(context.Background(), PreviewRequest{Remote: "origin", Machine: machine, Ref: ref, To: to})
}

func TestAPreviewOfANewBranchListsTheCommitsAndSaysItIsAFastForward(t *testing.T) {
	e := newPubEnv(t)
	c1 := e.commitAs("Ada", "a.txt", "add a")
	c2 := e.commitAs("Bob", "b.txt", "add b")
	e.offer("web", "feature")
	pv, err := e.preview("web", "refs/heads/feature", "refs/heads/wei/feature")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Kind != api.GossipKindCommits || pv.Tip != c2 || pv.Base != "" || !pv.FastForward || pv.Commits != 2 || pv.Files != 2 || pv.Bytes == 0 {
		t.Errorf("%+v", pv.GossipPushPreview)
	}
	if len(pv.List) != 2 || pv.List[0].Commit != c1 || pv.List[0].Author != "Ada" || pv.List[0].Subject != "add a" || pv.List[1].Author != "Bob" {
		t.Errorf("the list is oldest first, with the authors: %+v", pv.List)
	}
	if len(pv.Trees) != 2 || len(pv.Flags) != 0 {
		t.Errorf("trees %v, flags %v", pv.Trees, pv.Flags)
	}
}

func TestAPreviewIsAgainstWhatTheRemoteHasAndSaysWhenItIsNotAFastForward(t *testing.T) {
	e := newPubEnv(t)
	main := e.u.commit("main", "base.txt")
	e.fetch()
	e.git("fetch", "-q", e.u.root+"/o/r.git", "main")
	e.git("checkout", "-q", "-b", "work", "FETCH_HEAD")
	e.commitAs("Ada", "a.txt", "add a")
	e.offer("web", "work")
	pv, err := e.preview("web", "refs/heads/work", "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Base != main || !pv.FastForward || pv.Commits != 1 {
		t.Errorf("on top of the remote's tip: %+v", pv.GossipPushPreview)
	}
	// The remote moves on: the branch is not a fast-forward any more.
	e.u.commit("main", "other.txt")
	e.fetch()
	pv, err = e.preview("web", "refs/heads/work", "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if pv.FastForward || pv.Commits != 1 {
		t.Errorf("a remote that has moved on: %+v", pv.GossipPushPreview)
	}
	// A ref that has nothing the remote lacks, a ref that is not there, a private one.
	e.offer("web", "same")
	e.u.git(filepath.Join(e.u.root, "o", "r.git"), "update-ref", "refs/heads/same", "HEAD")
	e.git("push", "-q", "-f", e.repo.Path(), main+":refs/namespaces/m-web/refs/heads/old")
	if _, err := e.preview("web", "refs/heads/old", "refs/heads/main"); !errors.Is(err, ErrNothing) && err == nil {
		t.Errorf("a ref that is behind: %v", err)
	}
	if _, err := e.preview("web", "refs/heads/nope", "refs/heads/main"); !errors.Is(err, ErrNoRef) {
		t.Errorf("a ref that is not there: %v", err)
	}
	e.git("push", "-q", "-f", e.repo.Path(), "HEAD:refs/namespaces/m-web/refs/wip/private-notes/x")
	if _, err := e.preview("web", "refs/wip/private-notes/x", "refs/heads/wei/x"); err == nil {
		t.Error("a private notes source was previewed for a push")
	}
}

func TestAPreviewFlagsWhatLooksLikeASecretAndNeverQuotesIt(t *testing.T) {
	e := newPubEnv(t)
	e.commitAs("Ada", "ok.txt", "fine")
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\nSECRETBODYSECRETBODY\n-----END OPENSSH PRIVATE KEY-----\n"
	for file, content := range map[string]string{"deploy/id_rsa": key, "app/.env": "X=1\n", "notes.md": "token ghp_" + strings.Repeat("a1", 18) + "\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(e.work, file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.work, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		e.git("add", file)
	}
	e.git("commit", "-q", "--author=Ada <a@g.invalid>", "-m", "add things")
	e.offer("web", "feature")
	pv, err := e.preview("web", "refs/heads/feature", "refs/heads/wei/x")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range pv.Flags {
		got[f.Kind+" "+f.File] = true
		if strings.Contains(f.File, "SECRETBODY") || strings.Contains(f.File, "ghp_") {
			t.Errorf("a flag quotes the secret: %+v", f)
		}
	}
	for _, want := range []string{"secret-file deploy/id_rsa", "private-key deploy/id_rsa", "secret-file app/.env", "token notes.md"} {
		if !got[want] {
			t.Errorf("no flag %q in %v", want, pv.Flags)
		}
	}
}

func TestAPushIsResignedWithTheAuthorsAndOrderKeptAndTheSignaturesVerify(t *testing.T) {
	e := newPubEnv(t)
	e.commitAs("Ada", "a.txt", "add a")
	e.commitAs("Bob", "b.txt", "add b")
	tip := e.commitAs("Ada", "c.txt", "add c")
	e.offer("web", "feature")
	st := e.push(PushRequest{Ref: "refs/heads/feature", To: "refs/heads/wei/feature", Tip: tip, Sign: api.GossipSignResign})
	if !st.OK || st.Signed != 3 || st.Error != "" || st.Pushed == "" || st.Pushed == tip {
		t.Fatalf("%+v", st)
	}
	log := e.remoteLog("refs/heads/wei/feature")
	if len(log) != 3 {
		t.Fatalf("the remote has %v", log)
	}
	for i, want := range []string{"Ada|The Person|person@example.org|add a", "Bob|The Person|person@example.org|add b", "Ada|The Person|person@example.org|add c"} {
		if !strings.HasSuffix(log[i], want) {
			t.Errorf("commit %d is %q, want ...%s (the authors and the order are the machine's; the committer is the person)", i, log[i], want)
		}
	}
	// What the remote has is signed by the key, and Git says so.
	bare := filepath.Join(e.u.root, "o", "r.git")
	allowed := e.sg.allowedSigners()
	for _, l := range log {
		e.u.git(bare, "-c", "gpg.ssh.allowedSignersFile="+allowed, "verify-commit", strings.SplitN(l, "|", 2)[0])
	}
	// The plugin's record of the remote's branch is where the push left it, and its own hold is gone.
	if got := refsOf(t, e.repo, "refs/namespaces/upstream/"); got["refs/namespaces/upstream/refs/heads/origin/wei/feature"] != st.Pushed {
		t.Errorf("the tracking ref is %v, want %s", got, st.Pushed)
	}
	if got := refsOf(t, e.repo, "refs/wei/push/"); len(got) != 0 {
		t.Errorf("the push's hold stays: %v", got)
	}
	// The machine's own ref is as it was: nothing rewrote it.
	if got := refsOf(t, e.repo, "refs/namespaces/m-web/"); got["refs/namespaces/m-web/refs/heads/feature"] != tip {
		t.Errorf("the machine's ref moved: %v", got)
	}
	if len(e.sg.asked) != 3 || e.sg.asked[0] != "p_test1" {
		t.Errorf("the signer was asked %v", e.sg.asked)
	}
}

func TestASquashIsOneSignedCommitWhoseMessageListsTheMachinesCommits(t *testing.T) {
	e := newPubEnv(t)
	main := e.u.commit("main", "base.txt")
	e.fetch()
	e.git("fetch", "-q", e.u.root+"/o/r.git", "main")
	e.git("checkout", "-q", "-b", "work", "FETCH_HEAD")
	e.commitAs("Ada", "a.txt", "add a")
	tip := e.commitAs("Bob", "b.txt", "add b")
	e.offer("web", "work")
	st := e.push(PushRequest{Ref: "refs/heads/work", To: "refs/heads/main", Tip: tip, Sign: api.GossipSignSquash})
	if !st.OK || st.Signed != 1 {
		t.Fatalf("%+v", st)
	}
	bare := filepath.Join(e.u.root, "o", "r.git")
	parents := strings.Fields(e.u.git(bare, "rev-list", "--parents", "-n1", "main"))
	if len(parents) != 2 || parents[1] != main {
		t.Errorf("one commit on the remote's tip: %v", parents)
	}
	msg := e.u.git(bare, "log", "-1", "--format=%B", "main")
	for _, want := range []string{"Squash 2 commits from web/work", "- add a (Ada)", "- add b (Bob)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q is not in %q", want, msg)
		}
	}
	if e.u.git(bare, "log", "-1", "--format=%an|%cn", "main") != "The Person|The Person" {
		t.Error("the squash is by the person")
	}
	if tree := e.u.git(bare, "rev-parse", "main^{tree}"); tree != e.git("rev-parse", tip+"^{tree}") {
		t.Error("the squash does not hold the tip's tree")
	}
	e.u.git(bare, "-c", "gpg.ssh.allowedSignersFile="+e.sg.allowedSigners(), "verify-commit", "main")
}

func TestAPushWithNoSigningSendsTheMachinesCommitsAsTheyAre(t *testing.T) {
	e := newPubEnv(t)
	tip := e.commitAs("Ada", "a.txt", "add a")
	e.offer("web", "feature")
	st := e.push(PushRequest{Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignNone})
	if !st.OK || st.Signed != 0 || st.Pushed != tip || len(e.sg.asked) != 0 {
		t.Fatalf("%+v asked %v", st, e.sg.asked)
	}
	if e.u.git(filepath.Join(e.u.root, "o", "r.git"), "rev-parse", "wei/a") != tip {
		t.Error("the remote does not have the commit as it was")
	}
}

func TestAPushIsRefusedWhenTheRefMovedOrTheRemoteMovedOrTheSignerFails(t *testing.T) {
	e := newPubEnv(t)
	tip := e.commitAs("Ada", "a.txt", "add a")
	e.offer("web", "feature")
	bare := filepath.Join(e.u.root, "o", "r.git")

	// the ref moved since it was shown
	st := e.push(PushRequest{ID: "p_moved", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: strings.Repeat("1", 40), Sign: api.GossipSignResign})
	if st.OK || !strings.Contains(st.Error, "moved") {
		t.Errorf("a tip that is not the ref's: %+v", st)
	}
	// the signer fails: nothing is sent, and nothing of the push is left
	e.sg.fail = errors.New("no push is under way")
	st = e.push(PushRequest{ID: "p_nosig", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignResign})
	if st.OK || !strings.Contains(st.Error, "no push is under way") {
		t.Errorf("a refusal to sign: %+v", st)
	}
	e.sg.fail = nil
	if out := e.u.git(bare, "for-each-ref", "refs/heads/wei/"); out != "" {
		t.Errorf("something reached the remote: %s", out)
	}
	if got := refsOf(t, e.repo, "refs/wei/"); len(got) != 0 {
		t.Errorf("a hold stays: %v", got)
	}
	// the remote moved on: a push that is not a fast-forward is refused unless a forced one is asked for
	e.u.commit("wei/a", "theirs.txt")
	e.fetch()
	st = e.push(PushRequest{ID: "p_nonff", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignResign})
	if st.OK || !strings.Contains(st.Error, "not a fast-forward") {
		t.Errorf("a push that rewrites the remote's branch: %+v", st)
	}
	// a squash of a push that rewrites is refused too
	st = e.push(PushRequest{ID: "p_nonffsq", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignSquash, Force: true, Lease: refsOf(t, e.repo, "refs/namespaces/upstream/")["refs/namespaces/upstream/refs/heads/origin/wei/a"]})
	if st.OK || !strings.Contains(st.Error, "squash") {
		t.Errorf("%+v", st)
	}
	// a forced push is on the tip it was shown at: another is refused
	st = e.push(PushRequest{ID: "p_badlease", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignResign, Force: true, Lease: strings.Repeat("2", 40)})
	if st.OK || !strings.Contains(st.Error, "not where") {
		t.Errorf("%+v", st)
	}
	// and with the right one it goes, over what was there
	lease := refsOf(t, e.repo, "refs/namespaces/upstream/")["refs/namespaces/upstream/refs/heads/origin/wei/a"]
	st = e.push(PushRequest{ID: "p_force", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignResign, Force: true, Lease: lease})
	if !st.OK {
		t.Fatalf("a forced push with the lease: %+v", st)
	}
	if got := e.remoteLog("refs/heads/wei/a"); len(got) != 1 || !strings.HasSuffix(got[0], "|add a") {
		t.Errorf("the remote's branch was rewritten to the person's commit: %v", got)
	}
}

func TestAPushOfAHostileCommitIsStillTheMachinesDataAndNothingElse(t *testing.T) {
	e := newPubEnv(t)
	// a commit whose message and author say things that would be dangerous as arguments or as lines
	if err := os.WriteFile(filepath.Join(e.work, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.git("add", "x")
	e.git("commit", "-q", "--author=--upload-pack=touch /tmp/pwned <a@g.invalid>", "-m", "--force\n\nSigned-off-by: someone <x@y>\ngpgsig fake")
	tip := e.git("rev-parse", "HEAD")
	e.offer("web", "feature")
	st := e.push(PushRequest{Ref: "refs/heads/feature", To: "refs/heads/wei/h", Tip: tip, Sign: api.GossipSignSquash})
	if !st.OK {
		t.Fatalf("%+v", st)
	}
	bare := filepath.Join(e.u.root, "o", "r.git")
	msg := e.u.git(bare, "log", "-1", "--format=%B", "wei/h")
	if !strings.HasPrefix(msg, "Squash 1 commit from web/feature") || !strings.Contains(msg, "- --force (--upload-pack=touch /tmp/pwned)") {
		t.Errorf("%q", msg)
	}
	if _, err := os.Stat("/tmp/pwned"); err == nil {
		t.Error("a guest's text ran")
	}
}

func TestOnlyTheDaemonPreviewsAndPushes(t *testing.T) {
	e := newPubEnv(t)
	h := &handler{publisher: e.pub, repo: e.repo}
	for _, c := range []struct{ method, path, caller string }{
		{"POST", "/v1/preview", ""}, {"POST", "/v1/preview", "machine"}, {"POST", "/v1/preview", "person"},
		{"POST", "/v1/push", "machine"}, {"GET", "/v1/push?id=p_1", "machine"}, {"POST", "/v1/push", "person"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		if c.caller != "" {
			req.Header.Set("Wei-Caller", c.caller)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s as %q: %d", c.method, c.path, c.caller, w.Code)
		}
	}
}

func TestAPushNamesAreJudgedAgainBeforeGitSeesThem(t *testing.T) {
	e := newPubEnv(t)
	tip := e.commitAs("Ada", "a.txt", "add a")
	e.offer("web", "feature")
	good := PushRequest{ID: "p_x", Remote: "origin", URL: upURL, Machine: "web", Ref: "refs/heads/feature", To: "refs/heads/wei/a", Tip: tip, Sign: api.GossipSignResign, Committer: testPerson}
	for name, mod := range map[string]func(r *PushRequest){
		"an id with a slash":       func(r *PushRequest) { r.ID = "../x" },
		"a remote that is a path":  func(r *PushRequest) { r.Remote = "../o" },
		"the upstream as machine":  func(r *PushRequest) { r.Machine = "upstream" },
		"a machine with a dot dot": func(r *PushRequest) { r.Machine = "a..b" },
		"a ref of namespaces":      func(r *PushRequest) { r.Ref = "refs/namespaces/m-db/refs/heads/x" },
		"a short ref":              func(r *PushRequest) { r.Ref = "feature" },
		"a private ref":            func(r *PushRequest) { r.Ref = "refs/wip/private-notes/x" },
		"an option as the branch":  func(r *PushRequest) { r.To = "--force" },
		"a branch that is short":   func(r *PushRequest) { r.To = "wei/a" },
		"a ref outside heads":      func(r *PushRequest) { r.To = "refs/notes/x" },
		"a file url":               func(r *PushRequest) { r.URL = "file:///etc" },
		"an ext url":               func(r *PushRequest) { r.URL = "ext::sh -c id" },
		"a url with a token":       func(r *PushRequest) { r.URL = "https://u:tok@git.example.org/o/r.git" },
		"a tip that is no id":      func(r *PushRequest) { r.Tip = "HEAD" },
		"another way to sign":      func(r *PushRequest) { r.Sign = "forge" },
		"no committer":             func(r *PushRequest) { r.Committer = nil },
		"a committer with a <":     func(r *PushRequest) { r.Committer = &api.GossipIdentity{Name: "a<b", Email: "a@b"} },
		"force with no lease":      func(r *PushRequest) { r.Force = true },
	} {
		r := good
		mod(&r)
		if _, ferr := e.pub.Start(r); ferr == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	e.pub.Net = nil
	if _, ferr := e.pub.Start(good); ferr == nil || ferr.Code != http.StatusServiceUnavailable {
		t.Errorf("with no way out: %v", ferr)
	}
}

func TestASecondPushOfABranchGoesOnFromWhatTheFirstLeftAndIsNotAForcedOne(t *testing.T) {
	e := newPubEnv(t)
	bare := filepath.Join(e.u.root, "o", "r.git")
	e.commitAs("Ada", "a.txt", "add a")
	t2 := e.commitAs("Bob", "b.txt", "add b")
	e.offer("web", "feature")
	st := e.push(PushRequest{ID: "p_one", Ref: "refs/heads/feature", To: "refs/heads/wei/x", Tip: t2, Sign: api.GossipSignResign})
	if !st.OK {
		t.Fatalf("%+v", st)
	}
	first := st.Pushed
	// the machine goes on: the push brings only the new commit, on top of what the remote has
	t3 := e.commitAs("Cy", "c.txt", "add c")
	e.offer("web", "feature")
	pv, err := e.preview("web", "refs/heads/feature", "refs/heads/wei/x")
	if err != nil {
		t.Fatal(err)
	}
	if !pv.FastForward || pv.Commits != 1 || pv.Base != first || pv.Files != 1 || len(pv.List) != 1 || pv.List[0].Subject != "add c" {
		t.Fatalf("what the second push brings: %+v", pv.GossipPushPreview)
	}
	st = e.push(PushRequest{ID: "p_two", Ref: "refs/heads/feature", To: "refs/heads/wei/x", Tip: t3, Sign: api.GossipSignResign})
	if !st.OK || st.Signed != 1 {
		t.Fatalf("%+v", st)
	}
	log := e.remoteLog("refs/heads/wei/x")
	if len(log) != 3 || !strings.HasSuffix(log[2], "|Cy|The Person|person@example.org|add c") {
		t.Fatalf("%v", log)
	}
	if parents := strings.Fields(e.u.git(bare, "rev-list", "--parents", "-n1", "wei/x")); len(parents) != 2 || parents[1] != first {
		t.Errorf("the new commit is on what the first push left: %v (first %s)", parents, first)
	}
	e.u.git(bare, "-c", "gpg.ssh.allowedSignersFile="+e.sg.allowedSigners(), "verify-commit", "wei/x")
	if _, err := e.preview("web", "refs/heads/feature", "refs/heads/wei/x"); !errors.Is(err, ErrNothing) {
		t.Errorf("the same again: %v", err)
	}
	// somebody else moves the remote's branch: it is no longer where a push left it, and the machine's ref no longer goes on from it
	e.u.commit("wei/x", "theirs.txt")
	e.fetch()
	e.commitAs("Cy", "d.txt", "add d")
	e.offer("web", "feature")
	if pv, err = e.preview("web", "refs/heads/feature", "refs/heads/wei/x"); err != nil || pv.FastForward {
		t.Errorf("a branch that moved on: %+v %v", pv, err)
	}
}

func TestASquashGoesOnFromTheLastSquash(t *testing.T) {
	e := newPubEnv(t)
	bare := filepath.Join(e.u.root, "o", "r.git")
	e.commitAs("Ada", "a.txt", "add a")
	t1 := e.commitAs("Bob", "b.txt", "add b")
	e.offer("web", "feature")
	st := e.push(PushRequest{ID: "p_s1", Ref: "refs/heads/feature", To: "refs/heads/wei/s", Tip: t1, Sign: api.GossipSignSquash})
	if !st.OK {
		t.Fatalf("%+v", st)
	}
	t2 := e.commitAs("Cy", "c.txt", "add c")
	e.offer("web", "feature")
	st = e.push(PushRequest{ID: "p_s2", Ref: "refs/heads/feature", To: "refs/heads/wei/s", Tip: t2, Sign: api.GossipSignSquash})
	if !st.OK {
		t.Fatalf("%+v", st)
	}
	if got := strings.Fields(e.u.git(bare, "rev-list", "--parents", "-n1", "wei/s")); len(got) != 2 || got[1] != st0(e, bare, "wei/s~1") {
		t.Errorf("%v", got)
	}
	if msg := e.u.git(bare, "log", "-1", "--format=%B", "wei/s"); !strings.Contains(msg, "Squash 1 commit from web/feature") || !strings.Contains(msg, "- add c (Cy)") || strings.Contains(msg, "add a") {
		t.Errorf("the second squash lists what it adds: %q", msg)
	}
	if e.u.git(bare, "rev-parse", "wei/s^{tree}") != e.git("rev-parse", t2+"^{tree}") {
		t.Error("the squash does not hold the tip's tree")
	}
	if n := len(e.remoteLog("refs/heads/wei/s")); n != 2 {
		t.Errorf("%d commits on the remote", n)
	}
}

func st0(e *pubEnv, bare, rev string) string { return e.u.git(bare, "rev-parse", rev) }

func TestForgettingARemoteForgetsWhatAPushLeftOfItself(t *testing.T) {
	e := newPubEnv(t)
	tip := e.commitAs("Ada", "a.txt", "add a")
	e.offer("web", "feature")
	if st := e.push(PushRequest{ID: "p_f1", Ref: "refs/heads/feature", To: "refs/heads/wei/x", Tip: tip, Sign: api.GossipSignResign}); !st.OK {
		t.Fatalf("%+v", st)
	}
	if got := refsOf(t, e.repo, "refs/wei/"); len(got) != 2 {
		t.Fatalf("a push leaves a record of what it sent: %v", got)
	}
	f := NewFetcher(context.Background(), e.repo)
	if err := f.Forget(context.Background(), "origin"); err != nil {
		t.Fatal(err)
	}
	if got := refsOf(t, e.repo, "refs/wei/"); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

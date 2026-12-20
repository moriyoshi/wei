package gossip

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// mountRig is the plugin's side of the shared mount: a repository, an export folder and an inbox for each machine, all folders of the test (a container
// has mounts there), and a working copy that makes the bundles a machine would.
type mountRig struct {
	t      *testing.T
	repo   *Repo
	export *Export
	intake *Intake
	root   string // the inboxes
	work   string // a machine's working copy
	env    []string
}

func newMountRig(t *testing.T, machines ...string) *mountRig {
	t.Helper()
	needGit(t)
	dir := t.TempDir()
	repo := NewRepo(filepath.Join(dir, "data"), "")
	if err := os.MkdirAll(repo.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	ex := NewExport(repo, filepath.Join(dir, "export"))
	ex.NoMountCheck = true
	if err := os.MkdirAll(ex.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "inbox")
	for _, m := range machines {
		if err := os.MkdirAll(filepath.Join(root, m), 0o777); err != nil {
			t.Fatal(err)
		}
	}
	in := NewIntake(repo, ex, root, repo.dir)
	in.NoMountCheck = true
	r := &mountRig{t: t, repo: repo, export: ex, intake: in, root: root, work: filepath.Join(dir, "work")}
	r.env = append(os.Environ(), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid")
	if err := os.MkdirAll(r.work, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git("init", "-q", "-b", "main", ".")
	return r
}

func (r *mountRig) gitIn(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *mountRig) git(args ...string) string { return r.gitIn(r.work, args...) }

func (r *mountRig) commit(file, content, msg string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.work, file), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", file)
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// bundle makes a bundle of the refs the way the agent does (the commit under refs/wei-push/<ref>), with the exclusions, and puts it in the machine's inbox.
func (r *mountRig) bundle(machine, name, ref, commit string, not ...string) string {
	r.t.Helper()
	r.git("update-ref", api.GossipPushRefPrefix+ref, commit)
	args := []string{"bundle", "create", "-q", filepath.Join(r.root, machine, name), api.GossipPushRefPrefix + ref}
	for _, n := range not {
		args = append(args, "^"+n)
	}
	r.git(args...)
	return filepath.Join(r.root, machine, name)
}

func (r *mountRig) run(machine string) api.GossipIntake {
	r.t.Helper()
	res, err := r.intake.Run(context.Background(), machine)
	if err != nil {
		r.t.Fatalf("intake of %s: %v", machine, err)
	}
	return res
}

func (r *mountRig) refs(dir string) string {
	r.t.Helper()
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname) %(objectname)")
	cmd.Env = append(r.env, "GIT_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("for-each-ref in %s: %v\n%s", dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func state(res api.GossipIntake, name string) api.GossipBundleResult {
	for _, b := range res.Bundles {
		if b.Name == name {
			return b
		}
	}
	return api.GossipBundleResult{Name: name, State: "(not in the answer)"}
}

// A bundle in a machine's inbox becomes refs in that machine's namespace, and the export has them (as refs/gossip/..., the names the HTTPS repository's
// /all.git gives) at once; the same file again is "seen"; a thin bundle that builds on what the plugin has is taken.
func TestTheIntakeTakesABundleIntoTheMachinesNamespaceAndTheExport(t *testing.T) {
	r := newMountRig(t, "web", "db")
	c1 := r.commit("a", "1", "one")
	r.bundle("web", "one.bundle", "refs/heads/main", c1)
	res := r.run("web")
	if b := state(res, "one.bundle"); b.State != api.GossipBundleAccepted || len(b.Refs) != 1 || b.Refs[0] != "refs/heads/main" {
		t.Fatalf("one.bundle: %+v", b)
	}
	if !res.UpdatedExport {
		t.Error("the export was not updated")
	}
	if got := r.refs(r.repo.Path()); got != "refs/namespaces/m-web/refs/heads/main "+c1 {
		t.Errorf("the repository's refs: %q", got)
	}
	if got := r.refs(r.export.Path()); got != "refs/gossip/m-web/refs/heads/main "+c1 {
		t.Errorf("the export's refs: %q", got)
	}
	if st := r.export.Status(); st.State != api.GossipExportOK || st.Refs != 1 {
		t.Errorf("the export's status: %+v", st)
	}
	if st := r.run("web"); state(st, "one.bundle").State != api.GossipBundleSeen {
		t.Errorf("the same file again: %+v", st)
	}
	c2 := r.commit("a", "2", "two")
	r.bundle("web", "two.bundle", "refs/heads/main", c2, c1)
	if b := state(r.run("web"), "two.bundle"); b.State != api.GossipBundleAccepted {
		t.Fatalf("a thin bundle on what the plugin has: %+v", b)
	}
	if got := r.refs(r.export.Path()); got != "refs/gossip/m-web/refs/heads/main "+c2 {
		t.Errorf("the export's refs after the second: %q", got)
	}
	// db's inbox is empty: its intake does not see web's file, and web's refs are not in db's namespace.
	if res := r.run("db"); len(res.Bundles) != 0 {
		t.Errorf("db's intake looked at %+v: another machine's inbox", res.Bundles)
	}
	if inboxes := r.intake.Status(); len(inboxes) != 2 || inboxes[1].Machine != "web" || inboxes[1].Bundles != 2 {
		t.Errorf("the inboxes: %+v", inboxes)
	}
}

// A thin bundle whose prerequisite the plugin does not have is refused with a sentence that says what to send, and the repository does not change.
func TestABundleThatNeedsWhatTheRepositoryLacksIsRefused(t *testing.T) {
	r := newMountRig(t, "web")
	c1 := r.commit("a", "1", "one")
	c2 := r.commit("a", "2", "two")
	r.bundle("web", "thin.bundle", "refs/heads/main", c2, c1)
	b := state(r.run("web"), "thin.bundle")
	if b.State != api.GossipBundleRejected || !strings.Contains(b.Reason, "full bundle") {
		t.Fatalf("thin.bundle: %+v", b)
	}
	if got := r.refs(r.repo.Path()); got != "" {
		t.Errorf("a refused bundle left refs: %q", got)
	}
}

// What a hostile guest can put in its inbox: each is refused with a reason, none changes the repository, and a good bundle next to them is taken.
func TestHostileInboxFilesAreRefusedAndTheRepositoryIsIntact(t *testing.T) {
	r := newMountRig(t, "web")
	inbox := filepath.Join(r.root, "web")
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(inbox, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c1 := r.commit("a", "1", "one")

	write("garbage.bundle", []byte(strings.Repeat("this is not a bundle\n", 10)))
	// A header that is right with a pack that is not: git has to be the one to say so.
	var bad bytes.Buffer
	fmt.Fprintf(&bad, "# v2 git bundle\n%s refs/heads/main\n\nPACK", c1)
	_ = binary.Write(&bad, binary.BigEndian, uint32(2))
	_ = binary.Write(&bad, binary.BigEndian, uint32(3))
	bad.WriteString(strings.Repeat("\xff", 200))
	write("badpack.bundle", bad.Bytes())
	// A pack that claims more objects than the limit.
	var many bytes.Buffer
	fmt.Fprintf(&many, "# v2 git bundle\n%s refs/heads/main\n\nPACK", c1)
	_ = binary.Write(&many, binary.BigEndian, uint32(2))
	_ = binary.Write(&many, binary.BigEndian, uint32(api.MaxGossipBundleObjects+1))
	write("manyobjects.bundle", many.Bytes())
	// A larger file than any bundle may be (a sparse file: no disk is taken).
	f, err := os.Create(filepath.Join(inbox, "huge.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(api.MaxGossipBundleBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// Refs that are not the machine's to write: another machine's namespace, a ref of the repository's own kind, HEAD.
	for i, ref := range []string{"refs/namespaces/m-db/refs/heads/main", "refs/gossip/m-db/refs/heads/main", "refs/wei/x", "HEAD", "refs/heads/../../x"} {
		name := fmt.Sprintf("outside%d.bundle", i)
		var b bytes.Buffer
		fmt.Fprintf(&b, "# v2 git bundle\n%s %s\n\nPACK", c1, ref)
		_ = binary.Write(&b, binary.BigEndian, uint32(2))
		_ = binary.Write(&b, binary.BigEndian, uint32(0))
		write(name, b.Bytes())
	}
	// A bundle git made of a ref in another namespace's name.
	r.git("update-ref", "refs/namespaces/m-db/refs/heads/main", c1)
	r.git("bundle", "create", "-q", filepath.Join(inbox, "othermachine.bundle"), "refs/namespaces/m-db/refs/heads/main")
	// A repository dropped in place of a bundle, a link to a file of the plugin's, a pipe.
	if out, err := exec.Command("git", "init", "-q", "--bare", filepath.Join(inbox, "repo.bundle")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.Symlink(filepath.Join(r.repo.Path(), "config"), filepath.Join(inbox, "link.bundle")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(inbox, "pipe.bundle"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Names that are not looked at at all.
	write("notes.txt", []byte("x"))
	write("..bundle.tmp", []byte("x"))
	// And a good one.
	r.bundle("web", "good.bundle", "refs/heads/main", c1)

	done := make(chan api.GossipIntake, 1)
	go func() { done <- r.run("web") }() // fifteen files: one call takes them all (sixteen at most)
	var all api.GossipIntake
	select {
	case all = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the intake hangs (a pipe?)")
	}
	want := map[string]string{"garbage.bundle": "not a git bundle", "badpack.bundle": "git did not take it", "manyobjects.bundle": "objects", "huge.bundle": "larger",
		"outside0.bundle": "namespace", "outside1.bundle": "not a place", "outside2.bundle": "not a place", "outside3.bundle": "not a place", "outside4.bundle": "..",
		"othermachine.bundle": "namespace", "repo.bundle": "not a regular file", "link.bundle": "link", "pipe.bundle": "not a regular file"}
	got := map[string]api.GossipBundleResult{}
	for _, b := range all.Bundles {
		got[b.Name] = b
	}
	for name, frag := range want {
		b, ok := got[name]
		if !ok {
			t.Errorf("%s was not looked at: %v", name, got)
			continue
		}
		if b.State != api.GossipBundleRejected || !strings.Contains(b.Reason, frag) {
			t.Errorf("%s: %+v, want a refusal that says %q", name, b, frag)
		}
	}
	if g := got["good.bundle"]; g.State != api.GossipBundleAccepted {
		t.Errorf("good.bundle: %+v", g)
	}
	for _, n := range []string{"notes.txt", "..bundle.tmp"} {
		if _, ok := got[n]; ok {
			t.Errorf("%s was looked at", n)
		}
	}
	// Only the good one's ref is there, in web's namespace; nothing is outside, and git finds the repository sound.
	if refs := r.refs(r.repo.Path()); refs != "refs/namespaces/m-web/refs/heads/main "+c1 {
		t.Errorf("the repository's refs after the hostile files: %q", refs)
	}
	if stray, err := r.repo.StrayRefs(context.Background()); err != nil || len(stray) != 0 {
		t.Errorf("stray refs: %v %v", stray, err)
	}
	r.gitIn(r.repo.Path(), "fsck", "--strict", "--no-dangling")
	// The inbox's files are not changed by the plugin (it can't: the volume is read-only for it; here nothing wrote either).
	if _, err := os.Stat(filepath.Join(inbox, "garbage.bundle")); err != nil {
		t.Errorf("the plugin removed a file from the inbox: %v", err)
	}
	// Its temporary copies are gone.
	if ents, _ := os.ReadDir(r.intake.tmpDir()); len(ents) != 0 {
		t.Errorf("copies were left: %v", ents)
	}
}

// A machine whose inbox is not attached has no intake, and a name that is not a machine's has none either.
func TestNoInboxNoIntake(t *testing.T) {
	r := newMountRig(t, "web")
	for _, m := range []string{"db", "../web", "", "web/../web"} {
		if _, err := r.intake.Run(context.Background(), m); err != ErrNoInbox {
			t.Errorf("the intake of %q: %v", m, err)
		}
	}
}

// What a machine reads from the export while the plugin updates it is always whole: every fetch succeeds and has every object of every ref it gets.
func TestTheExportIsReadableWhileItIsUpdated(t *testing.T) {
	r := newMountRig(t, "web")
	c := r.commit("a", "0", "zero")
	r.bundle("web", "b0.bundle", "refs/heads/main", c)
	r.run("web")
	reader := t.TempDir()
	r.gitIn(reader, "init", "-q", "-b", "main", ".")
	fetch := func() error {
		cmd := exec.Command("git", "fetch", "-q", r.export.Path(), "+refs/gossip/*:refs/gossip/*")
		cmd.Dir, cmd.Env = reader, r.env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		cmd = exec.Command("git", "fsck", "--connectivity-only", "--no-dangling")
		cmd.Dir, cmd.Env = reader, r.env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("fsck: %v: %s", err, out)
		}
		return nil
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var errs []error
	var mu sync.Mutex
	reads := 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			err := fetch()
			mu.Lock()
			reads++
			if err != nil {
				errs = append(errs, err)
			}
			mu.Unlock()
		}
	}()
	prev := c
	for i := 1; i <= 12; i++ {
		cur := r.commit("a", fmt.Sprint(i), fmt.Sprint("n", i))
		r.bundle("web", fmt.Sprintf("b%d.bundle", i), "refs/heads/main", cur, prev)
		r.bundle("web", fmt.Sprintf("t%d.bundle", i), fmt.Sprintf("refs/tags/t%d", i), cur, prev)
		res := r.run("web")
		if state(res, fmt.Sprintf("b%d.bundle", i)).State != api.GossipBundleAccepted {
			t.Fatalf("round %d: %+v", i, res)
		}
		prev = cur
	}
	close(stop)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if reads < 3 {
		t.Errorf("the reader read %d times: the test did not overlap the updates", reads)
	}
	for _, e := range errs {
		t.Errorf("a read during the updates failed: %v", e)
	}
	if err := fetch(); err != nil {
		t.Fatal(err)
	}
	if got := r.gitIn(reader, "rev-parse", "refs/gossip/m-web/refs/heads/main"); got != prev {
		t.Errorf("the reader has %s, want %s", got, prev)
	}
}

// What the machines push over HTTPS is in the export too, with the same names (HTTPS and mount machines see the same refs); a ref that is deleted from
// the repository is gone from the export.
func TestAPushOverHTTPSReachesTheExport(t *testing.T) {
	r := newRig(t)
	ex := NewExport(r.repo, filepath.Join(t.TempDir(), "export"))
	ex.NoMountCheck, ex.Debounce, ex.Poll = true, 20*time.Millisecond, 50*time.Millisecond
	if err := os.MkdirAll(ex.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.front.OnPush = ex.Kick
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ex.Run(ctx)
	c := r.client("web")
	id := c.commit("a", "x", "one")
	c.git("push", "-q", "gossip", "HEAD:refs/heads/main")
	c.git("push", "-q", "gossip", "HEAD:refs/heads/gone")
	deadline := time.Now().Add(20 * time.Second)
	want := "refs/gossip/m-web/refs/heads/gone " + id + "\nrefs/gossip/m-web/refs/heads/main " + id
	mr := &mountRig{t: t, env: c.env}
	for {
		if got := mr.refs(ex.Path()); got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the export has %q, want %q", mr.refs(ex.Path()), want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The same refs by the other road: a fetch of /all.git has the same names and commits.
	c.git("fetch", "-q", "gossip")
	if a, b := c.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/gossip/"), mr.refs(ex.Path()); a != b {
		t.Errorf("https sees\n%s\nmount sees\n%s", a, b)
	}
	c.git("push", "-q", "gossip", ":refs/heads/gone")
	for {
		if got := mr.refs(ex.Path()); !strings.Contains(got, "heads/gone") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the deleted ref is still in the export")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The exporter makes the repository the plugin's way: no hook, no sample, a config of its own; and a repository that someone else left there is replaced.
func TestTheExportRepositoryHasNoHooksAndNoTemplate(t *testing.T) {
	r := newMountRig(t)
	if err := os.MkdirAll(r.export.Path(), 0o755); err != nil {
		t.Fatal(err)
	}
	// Not a repository at all: something is in its place.
	if err := os.WriteFile(filepath.Join(r.export.Path(), "evil"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.export.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.export.Path(), "evil")); err == nil {
		t.Error("what was in the place of the repository is still there")
	}
	if ents, _ := os.ReadDir(filepath.Join(r.export.Path(), "hooks")); len(ents) != 0 {
		t.Errorf("the export has hooks: %v", ents)
	}
	if st := r.export.Status(); st.State != api.GossipExportOK {
		t.Errorf("status: %+v", st)
	}
}

// A mount that is not there is no export: off, with no error to alarm anyone.
func TestAnExportWithNoMountIsOff(t *testing.T) {
	needGit(t)
	repo := NewRepo(t.TempDir(), "")
	ex := NewExport(repo, filepath.Join(t.TempDir(), "export"))
	if st := ex.Status(); st.State != api.GossipExportOff {
		t.Errorf("status: %+v", st)
	}
	if err := ex.Update(context.Background()); err == nil {
		t.Error("an update with no mount worked")
	}
	if NewExport(repo, "").Ready() {
		t.Error("an export with no folder is ready")
	}
}

func TestUnescapeMount(t *testing.T) {
	for in, want := range map[string]string{`/mnt/a\040b`: "/mnt/a b", `/mnt/x`: "/mnt/x", `/a\134b`: `/a\b`, `/a\9zz`: `/a\9zz`} {
		if got := unescapeMount(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if !IsMount("/proc") && !IsMount("/") {
		t.Skip("no /proc/self/mountinfo here")
	}
}

// The limits of `sync`, by a clock the test sets: a machine once in ten minutes, and no machine within a minute of any run; a person or the daemon is
// held to ten seconds only. Without the limit a guest could run `git gc` in a loop.
func TestSyncIsLimitedAndSaysWhenToComeBack(t *testing.T) {
	needGit(t)
	repo := NewRepo(t.TempDir(), "")
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h := &handler{repo: repo, now: func() time.Time { return now }, export: NewExport(repo, ""), intake: NewIntake(repo, nil, "", "")}
	call := func(caller, machine string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/sync", nil)
		req.Header.Set("Wei-Caller", caller)
		if machine != "" {
			req.Header.Set("Wei-Machine", machine)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := call("machine", "web"); w.Code != 200 {
		t.Fatalf("the first sync: %d %s", w.Code, w.Body)
	}
	// The same machine at once: refused, with the seconds and a sentence.
	w := call("machine", "web")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "once in 10 minutes") {
		t.Fatalf("a second sync of the same machine: %d %v %s", w.Code, w.Header(), w.Body)
	}
	now = now.Add(30 * time.Second)
	// Another machine within the minute: refused for the rest of the minute.
	if w := call("machine", "db"); w.Code != 429 || w.Header().Get("Retry-After") != "30" {
		t.Fatalf("another machine within a minute: %d %v %s", w.Code, w.Header(), w.Body)
	}
	// A person is not held to the machine's ten minutes: after ten seconds it runs.
	if w := call("person", ""); w.Code != 200 {
		t.Fatalf("a person's sync: %d %s", w.Code, w.Body)
	}
	if w := call("daemon", ""); w.Code != 429 || w.Header().Get("Retry-After") != "10" {
		t.Fatalf("the daemon's sync a moment after a person's: %d %v %s", w.Code, w.Header(), w.Body)
	}
	now = now.Add(11 * time.Second)
	if w := call("daemon", ""); w.Code != 200 {
		t.Fatalf("the daemon's sync after ten seconds: %d %s", w.Code, w.Body)
	}
	// The machine that waited ten minutes may; one that never did is not held by the others' ten minutes.
	now = now.Add(10 * time.Minute)
	if w := call("machine", "web"); w.Code != 200 {
		t.Fatalf("web after ten minutes: %d %s", w.Code, w.Body)
	}
	if w := call("machine", "db"); w.Code != 429 {
		t.Fatalf("db the same minute as web: %d", w.Code)
	}
	now = now.Add(2 * time.Minute)
	if w := call("machine", "db"); w.Code != 200 {
		t.Fatalf("db two minutes after: %d %s", w.Code, w.Body)
	}
}

// The intake over the handler: only a machine, and only for itself.
func TestTheIntakeEndpointIsTheCallingMachinesAlone(t *testing.T) {
	r := newMountRig(t, "web")
	h := &handler{repo: r.repo, now: time.Now, export: r.export, intake: r.intake}
	post := func(caller, machine string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/intake", nil)
		req.Header.Set("Wei-Caller", caller)
		if machine != "" {
			req.Header.Set("Wei-Machine", machine)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := post("person", ""); w.Code != 400 {
		t.Errorf("a person's intake: %d", w.Code)
	}
	if w := post("machine", "db"); w.Code != 409 {
		t.Errorf("a machine without an inbox: %d %s", w.Code, w.Body)
	}
	c := r.commit("a", "1", "one")
	r.bundle("web", "x.bundle", "refs/heads/main", c)
	w := post("machine", "web")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"accepted"`) {
		t.Errorf("web's intake: %d %s", w.Code, w.Body)
	}
}

// junk that sorts first used to be read again at each call and, past sixteen files, held back the machine's later bundles. A refused file is remembered
// now: the next call skips it (no read, no place in the answer), so the good bundle behind it is taken; the memory is kept over a restart; a file whose
// content changes is read again; a file that is removed is forgotten; and the status says what is skipped and why.
func TestRefusedFilesAreRememberedAndDoNotHoldBackLaterBundles(t *testing.T) {
	r := newMountRig(t, "web")
	inbox := filepath.Join(r.root, "web")
	for i := 0; i < 20; i++ { // more than one call reads
		if err := os.WriteFile(filepath.Join(inbox, fmt.Sprintf("a-junk%02d.bundle", i)), []byte(strings.Repeat("junk\n", 20)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c1 := r.commit("a", "1", "one")
	r.bundle("web", "z-good.bundle", "refs/heads/main", c1)

	first := r.run("web")
	if len(first.Bundles) != api.MaxGossipBundleFiles || state(first, "z-good.bundle").State != "(not in the answer)" {
		t.Fatalf("the first call looked at %d files: %+v", len(first.Bundles), first.Bundles)
	}
	second := r.run("web")
	if g := state(second, "z-good.bundle"); g.State != api.GossipBundleAccepted {
		t.Fatalf("the good bundle behind the junk is not taken at the next call: %+v", second.Bundles)
	}
	for _, b := range second.Bundles {
		if strings.HasPrefix(b.Name, "a-junk") && b.Name > "a-junk15.bundle" {
			continue // the four that the first call did not reach
		}
		if strings.HasPrefix(b.Name, "a-junk") {
			t.Errorf("%s was read again at the second call", b.Name)
		}
	}
	// The status lists the 20 files with the reason.
	sts := r.intake.Status()
	if len(sts) != 1 || len(sts[0].Refused) != 20 || sts[0].Refused[0].Name != "a-junk00.bundle" || !strings.Contains(sts[0].Refused[0].Reason, "not a git bundle") || sts[0].Refused[0].At.IsZero() {
		t.Fatalf("status: %+v", sts)
	}
	if sts[0].Bundles != 1 {
		t.Errorf("bundles taken: %d", sts[0].Bundles)
	}

	// A restart keeps what was refused: no junk is read.
	in2 := NewIntake(r.repo, r.export, r.root, r.repo.dir)
	in2.NoMountCheck = true
	again, err := in2.Run(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range again.Bundles {
		if strings.HasPrefix(b.Name, "a-junk") {
			t.Errorf("after a restart %s was read again", b.Name)
		}
	}

	// A file whose content changes is read again: junk07 becomes a good bundle (a new commit).
	c2 := r.commit("a", "2", "two")
	r.git("update-ref", api.GossipPushRefPrefix+"refs/heads/dev", c2)
	tmp := filepath.Join(r.work, "swap.bundle")
	r.git("bundle", "create", "-q", tmp, api.GossipPushRefPrefix+"refs/heads/dev")
	b, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "a-junk07.bundle"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	third, err := in2.Run(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if s := state(third, "a-junk07.bundle"); s.State != api.GossipBundleAccepted {
		t.Errorf("a changed file is not read again: %+v", third.Bundles)
	}
	// A removed file is forgotten.
	if err := os.Remove(filepath.Join(inbox, "a-junk00.bundle")); err != nil {
		t.Fatal(err)
	}
	if _, err := in2.Run(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	if rf := in2.Status()[0].Refused; len(rf) != 18 { // 20, less the one removed and the one that changed
		t.Errorf("refused after the changes: %d: %+v", len(rf), rf)
	}
}

// The memory of refusals is bounded for each machine: past it a file is refused as before (read at each call) but the memory is not pushed out by
// newer junk, so a good bundle is still taken in the end, and the state file stays small.
func TestTheMemoryOfRefusedFilesIsBounded(t *testing.T) {
	r := newMountRig(t, "web")
	inbox := filepath.Join(r.root, "web")
	n := api.MaxGossipRefused + 10 // fewer than the sixteen that a call reads
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(inbox, fmt.Sprintf("a-junk%03d.bundle", i)), []byte(fmt.Sprintf("junk %d\n", i)+strings.Repeat("x", 40)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c1 := r.commit("a", "1", "one")
	r.bundle("web", "z-good.bundle", "refs/heads/main", c1)
	taken := false
	for call := 0; call < 40 && !taken; call++ {
		taken = state(r.run("web"), "z-good.bundle").State == api.GossipBundleAccepted
	}
	if !taken {
		t.Fatal("the good bundle was never taken")
	}
	if rf := r.intake.Status()[0].Refused; len(rf) != api.MaxGossipRefused {
		t.Errorf("remembered %d refusals, want the bound %d", len(rf), api.MaxGossipRefused)
	}
	if b, err := os.ReadFile(r.intake.statePath()); err != nil || len(b) > 256<<10 {
		t.Errorf("the state file is %d bytes (%v)", len(b), err)
	}
}

// Files that are refused without being read (a folder, a link, a pipe, too large) are skipped at later calls too and do not use the sixteen.
func TestFilesRefusedWithoutReadingDoNotUseTheBudget(t *testing.T) {
	r := newMountRig(t, "web")
	inbox := filepath.Join(r.root, "web")
	for i := 0; i < 20; i++ {
		if err := os.Mkdir(filepath.Join(inbox, fmt.Sprintf("a-dir%02d.bundle", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c1 := r.commit("a", "1", "one")
	r.bundle("web", "z-good.bundle", "refs/heads/main", c1)
	first := r.run("web")
	if g := state(first, "z-good.bundle"); g.State != api.GossipBundleAccepted {
		t.Fatalf("folders held the good bundle back: %+v", first.Bundles)
	}
	second := r.run("web")
	for _, b := range second.Bundles {
		if strings.HasPrefix(b.Name, "a-dir") {
			t.Errorf("%s was looked at again", b.Name)
		}
	}
}

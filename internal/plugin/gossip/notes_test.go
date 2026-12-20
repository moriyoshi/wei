package gossip

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func nr(machine, source, commit string, private bool) NoteRef {
	return NoteRef{Machine: machine, Source: source, Commit: commit, Private: private}
}

const (
	c1 = "1111111111111111111111111111111111111111"
	c2 = "2222222222222222222222222222222222222222"
	c3 = "3333333333333333333333333333333333333333"
)

func entryNames(p Plan) []string {
	var out []string
	for _, e := range p.Entries {
		out = append(out, e.Machine+"/"+e.Source)
	}
	return out
}

func TestPlanNotes(t *testing.T) {
	for _, c := range []struct {
		name    string
		refs    []NoteRef
		entries []string
		stale   int
		skipped int
	}{
		{"none", nil, nil, 0, 0},
		{"sorted by machine then source", []NoteRef{nr("web", "app/memory", c1, false), nr("db", "app/CLAUDE.md", c2, false), nr("db", "app/AGENTS.md", c3, false)},
			[]string{"db/app/AGENTS.md", "db/app/CLAUDE.md", "web/app/memory"}, 0, 0},
		{"a private source is not composed", []NoteRef{nr("web", "app/memory", c1, true), nr("web", "app/CLAUDE.md", c2, false)}, []string{"web/app/CLAUDE.md"}, 0, 0},
		{"a source both private and public: the private one wins and the public ref is stale", []NoteRef{nr("web", "app/memory", c1, true), nr("web", "app/memory", c2, false)}, nil, 1, 0},
		{"the same source on two machines is two folders", []NoteRef{nr("web", "memory", c1, false), nr("db", "memory", c2, false)}, []string{"db/memory", "web/memory"}, 0, 0},
		{"a folder inside another's is refused", []NoteRef{nr("web", "app", c1, false), nr("web", "app/memory", c2, false)}, []string{"web/app"}, 0, 1},
		{"a name that is not one", []NoteRef{nr("web", "a b", c1, false), nr("web", "../x", c1, false), nr("web", ".git/x", c1, false), nr("web", "a/b/c", c1, false), nr("web", "x.lock", c1, false), nr("web", "a//b", c1, false)}, nil, 0, 6},
		{"a machine that is not one", []NoteRef{nr("we/b", "memory", c1, false), nr("..", "memory", c1, false)}, nil, 0, 2},
		{"not a commit id", []NoteRef{nr("web", "memory", "xyz", false)}, nil, 0, 1},
	} {
		p := PlanNotes(c.refs)
		got := entryNames(p)
		if strings.Join(got, ",") != strings.Join(c.entries, ",") || len(p.Stale) != c.stale || len(p.Skipped) != c.skipped {
			t.Errorf("%s: entries %v (want %v), stale %d (want %d), skipped %v (want %d)", c.name, got, c.entries, len(p.Stale), c.stale, p.Skipped, c.skipped)
		}
	}
	// The bound.
	var many []NoteRef
	for i := 0; i < MaxNoteSources+5; i++ {
		many = append(many, nr("web", "s"+strings.Repeat("a", i%20)+string(rune('a'+i%26))+"x"+itoa(i), c1, false))
	}
	if p := PlanNotes(many); len(p.Entries) != MaxNoteSources || len(p.Skipped) != 5 {
		t.Errorf("the bound: %d taken, %d skipped", len(p.Entries), len(p.Skipped))
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

// Whatever refs a guest makes, the plan never has an entry whose folder is not a plain two-part path of plain names, or one inside another.
func FuzzPlanNotes(f *testing.F) {
	f.Add("web", "app/memory", false)
	f.Add("web", "app/CLAUDE.md", true)
	f.Add("web", "a/../b", false)
	f.Add("w..eb", ".", false)
	f.Fuzz(func(t *testing.T, machine, source string, private bool) {
		p := PlanNotes([]NoteRef{nr(machine, source, c1, private), nr(machine, "app", c2, false), nr("db", source, c3, false)})
		for _, e := range p.Entries {
			if !ValidMachine(e.Machine) || SourceOK(e.Source) != nil || !hexRe.MatchString(e.Commit) {
				t.Fatalf("an entry that is not safe: %+v", e)
			}
			for _, part := range append(strings.Split(e.Source, "/"), e.Machine) {
				if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\x00\n\\:") || strings.HasPrefix(part, ".") {
					t.Fatalf("a part that is not safe in a tree: %+v", e)
				}
			}
		}
		names := entryNames(p)
		for i, a := range names {
			for j, b := range names {
				if i != j && strings.HasPrefix(b, a+"/") {
					t.Fatalf("%s is inside %s", b, a)
				}
			}
		}
	})
}

// pushNote makes a commit of the files in the machine's working copy (no parent: a snapshot of a folder) and pushes it to the ref of the machine's own place.
func pushNote(t *testing.T, c *client, ref string, files map[string]string) string {
	t.Helper()
	tmp := t.TempDir()
	for name, content := range files {
		p := filepath.Join(tmp, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx := filepath.Join(tmp+"-index", "index")
	_ = os.MkdirAll(filepath.Dir(idx), 0o755)
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = c.dir
		cmd.Env = append(append([]string{}, c.env...), "GIT_WORK_TREE="+tmp, "GIT_DIR="+filepath.Join(c.dir, ".git"), "GIT_INDEX_FILE="+idx)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("add", "-A", ".")
	tree := run("write-tree")
	commit := run("commit-tree", tree, "-m", "snapshot")
	c.git("push", "-q", "-f", "gossip", commit+":"+ref)
	return commit
}

func lsTree(t *testing.T, r *Repo, rev string) []string {
	t.Helper()
	out, err := r.run(context.Background(), Env{}, nil, "ls-tree", "-r", "--name-only", rev)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			names = append(names, l)
		}
	}
	sort.Strings(names)
	return names
}

func TestComposeTwoMachinesWithoutAConflict(t *testing.T) {
	r := newRig(t)
	web, db := r.client("web"), r.client("db")
	// The same file name in the same source name on two machines: two folders, no conflict.
	cw := pushNote(t, web, "refs/wip/notes/app/memory", map[string]string{"MEMORY.md": "web remembers\n", "notes/a.md": "a\n"})
	cd := pushNote(t, db, "refs/wip/notes/app/memory", map[string]string{"MEMORY.md": "db remembers\n"})
	cc := pushNote(t, db, "refs/wip/notes/app/CLAUDE.md", map[string]string{"CLAUDE.md": "rules\n"})
	cm := NewComposer(r.repo)
	res, err := cm.Compose(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Commit == "" || len(res.Sources) != 3 || len(res.Skipped) != 0 {
		t.Fatalf("%+v", res)
	}
	want := []string{"db/app/CLAUDE.md/CLAUDE.md", "db/app/memory/MEMORY.md", "web/app/memory/MEMORY.md", "web/app/memory/notes/a.md"}
	if got := lsTree(t, r.repo, res.Commit); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the tree is %v, not %v", got, want)
	}
	// The message names the commit of each source.
	msg, _ := r.repo.run(context.Background(), Env{}, nil, "log", "-1", "--format=%B", res.Commit)
	for _, c := range []string{cw, cd, cc} {
		if !strings.Contains(string(msg), c) {
			t.Errorf("the message does not name %s: %s", c, msg)
		}
	}
	// A machine sees it as the namespace wei, and every machine can fetch it.
	db.git("fetch", "-q", "gossip")
	if got := db.git("rev-parse", "refs/gossip/wei/refs/heads/notes"); got != res.Commit {
		t.Fatalf("db sees wei/notes at %s, not %s", got, res.Commit)
	}
	if got := db.git("show", "refs/gossip/wei/refs/heads/notes:web/app/memory/MEMORY.md"); got != "web remembers" {
		t.Fatalf("db reads %q", got)
	}
	// The status lists it as the machine wei; the log and the diff work on it.
	ms, _, _, err := r.repo.Refs(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ms {
		if m.Machine == "wei" && len(m.Refs) == 1 && m.Refs[0].Ref == api.GossipNotesBranch {
			found = true
		}
	}
	if !found {
		t.Fatalf("the status has no wei/notes: %+v", ms)
	}
	if lg, err := r.repo.Log(context.Background(), "wei", api.GossipNotesBranch, 5, ""); err != nil || len(lg.Commits) != 1 {
		t.Fatalf("%+v %v", lg, err)
	}

	// Nothing new: no commit, and the ref stays.
	again, err := cm.Compose(context.Background())
	if err != nil || again.Changed || again.Commit != res.Commit {
		t.Fatalf("a second composition changed things: %+v %v", again, err)
	}
	// A source moves: a new commit on top of the old one, with only that folder changed.
	pushNote(t, web, "refs/wip/notes/app/memory", map[string]string{"MEMORY.md": "web remembers more\n", "notes/a.md": "a\n"})
	next, err := cm.Compose(context.Background())
	if err != nil || !next.Changed || next.Commit == res.Commit {
		t.Fatalf("%+v %v", next, err)
	}
	if p, _ := r.repo.run(context.Background(), Env{}, nil, "rev-parse", next.Commit+"^"); strings.TrimSpace(string(p)) != res.Commit {
		t.Fatalf("the parent is %s", p)
	}
	if n, _ := r.repo.run(context.Background(), Env{}, nil, "rev-list", "--count", next.Commit); strings.TrimSpace(string(n)) != "2" {
		t.Fatalf("the history is %s commits", n)
	}
	// A machine with a source that is gone from the repository: it is left out of the next composition, the others stay (the folder is not kept).
	if _, err := r.repo.run(context.Background(), Env{}, nil, "update-ref", "-d", "refs/namespaces/m-db/refs/wip/notes/app/CLAUDE.md"); err != nil {
		t.Fatal(err)
	}
	last, err := cm.Compose(context.Background())
	if err != nil || !last.Changed || len(last.Sources) != 2 {
		t.Fatalf("%+v %v", last, err)
	}
}

func TestACompositionOfNothingMakesNoBranch(t *testing.T) {
	r := newRig(t)
	res, err := NewComposer(r.repo).Compose(context.Background())
	if err != nil || res.Changed || res.Commit != "" || res.Sources == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := r.repo.run(context.Background(), Env{}, nil, "rev-parse", "--verify", "-q", notesRef); err == nil {
		t.Fatal("a branch was made from nothing")
	}
}

// A machine can't write the composed branch, whatever it pushes.
func TestAMachineCannotWriteTheNotesBranch(t *testing.T) {
	r := newRig(t)
	web := r.client("web")
	web.commit("a.txt", "a\n", "a")
	for _, ref := range []string{"refs/namespaces/wei/refs/heads/notes", "refs/heads/namespaces/wei/refs/heads/notes", "refs/wip/namespaces/wei/x"} {
		if out, err := web.run("push", "-q", "gossip", "HEAD:"+ref); err == nil {
			t.Fatalf("%s was pushed: %s", ref, out)
		}
	}
	if bad, _ := r.repo.StrayRefs(context.Background()); len(bad) != 0 {
		t.Fatalf("stray refs %v", bad)
	}
	if _, _, _, err := r.repo.Refs(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestAPrivateSourceIsKeptAndShownToNoOtherMachine(t *testing.T) {
	r := newRig(t)
	web, db := r.client("web"), r.client("db")
	secret := pushNote(t, web, "refs/wip/private-notes/app/memory", map[string]string{"MEMORY.md": "the password is hunter2\n"})
	pushNote(t, web, "refs/wip/notes/app/CLAUDE.md", map[string]string{"CLAUDE.md": "rules\n"})
	pushNote(t, db, "refs/wip/notes/app/memory", map[string]string{"MEMORY.md": "db\n"})
	res, err := NewComposer(r.repo).Compose(context.Background())
	if err != nil || len(res.Sources) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, f := range lsTree(t, r.repo, res.Commit) {
		if strings.Contains(f, "web/app/memory") {
			t.Fatalf("the private source is in wei/notes: %s", f)
		}
	}
	// The machine that owns it has it, in its own namespace (a fetch of /me.git shows its own, whole).
	if out := web.git("ls-remote", web.url+"me.git"); !strings.Contains(out, secret) {
		t.Fatalf("web does not see its own private source: %s", out)
	}
	// Another machine does not see it in /all.git, whatever it asks for.
	db.git("fetch", "-q", "gossip")
	if out, _ := db.run("for-each-ref", "refs/gossip/"); strings.Contains(out, "private-notes") {
		t.Fatalf("db sees a private ref: %s", out)
	}
	if out := db.git("ls-remote", db.url+"all.git"); strings.Contains(out, "private-notes") || strings.Contains(out, secret) {
		t.Fatalf("/all.git advertises it: %s", out)
	}
	for _, ver := range []string{"0", "1", "2"} {
		out, err := db.run("-c", "protocol.version="+ver, "fetch", "-q", db.url+"all.git", secret)
		if err == nil {
			t.Fatalf("protocol %s: db fetched a commit that only a private ref reaches: %s", ver, out)
		}
	}
	if _, err := db.run("cat-file", "-e", secret); err == nil {
		t.Fatal("db has the private commit")
	}
	// Its status, log and diff say nothing of it to another machine, and everything to a person or to the owner.
	ms, _, _, err := r.repo.Refs(context.Background(), "db")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		for _, ref := range m.Refs {
			if strings.Contains(ref.Ref, "private-notes") {
				t.Fatalf("db's status lists %s of %s", ref.Ref, m.Machine)
			}
		}
	}
	for _, viewer := range []string{"", "web"} {
		ms, _, _, _ := r.repo.Refs(context.Background(), viewer)
		n := 0
		for _, m := range ms {
			for _, ref := range m.Refs {
				if strings.Contains(ref.Ref, "private-notes") {
					n++
				}
			}
		}
		if n != 1 {
			t.Fatalf("viewer %q sees %d private refs", viewer, n)
		}
	}
	if _, err := r.repo.Log(context.Background(), "web", "refs/wip/private-notes/app/memory", 5, "db"); err == nil {
		t.Fatal("db read the log of web's private source")
	}
	if _, err := r.repo.Diff(context.Background(), "db", "refs/wip/notes/app/memory", "web", "refs/wip/private-notes/app/memory", "db"); err == nil {
		t.Fatal("db diffed against web's private source")
	}
	if _, err := r.repo.Log(context.Background(), "web", "refs/wip/private-notes/app/memory", 5, "web"); err != nil {
		t.Fatalf("web can't read its own: %v", err)
	}
	if _, err := r.repo.Log(context.Background(), "web", "refs/wip/private-notes/app/memory", 5, ""); err != nil {
		t.Fatalf("a person can't read it: %v", err)
	}
}

// The person marks a source private after it was gathered: the public ref goes, so nothing keeps showing it.
func TestAFlagSetLateRemovesThePublicCopy(t *testing.T) {
	r := newRig(t)
	web, db := r.client("web"), r.client("db")
	pushNote(t, web, "refs/wip/notes/app/memory", map[string]string{"MEMORY.md": "first\n"})
	cm := NewComposer(r.repo)
	if res, err := cm.Compose(context.Background()); err != nil || len(res.Sources) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	pushNote(t, web, "refs/wip/private-notes/app/memory", map[string]string{"MEMORY.md": "second\n"})
	res, err := cm.Compose(context.Background())
	if err != nil || len(res.Sources) != 0 || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if got := lsTree(t, r.repo, res.Commit); len(got) != 0 {
		t.Fatalf("wei/notes still has %v", got)
	}
	db.git("fetch", "-q", "gossip")
	if out, _ := db.run("for-each-ref", "--format=%(refname)", "refs/gossip/m-web/"); strings.Contains(out, "memory") {
		t.Fatalf("db still sees the source: %s", out)
	}
}

// The export (the mount machines read it whole) carries neither the ref nor the objects of a private source.
func TestTheExportDoesNotCarryPrivateNotes(t *testing.T) {
	needGit(t)
	dir := t.TempDir()
	repo := NewRepo(dir, "")
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Two sources are made by hand in the repository (a scratch repository pushes to it).
	scratch := t.TempDir()
	env := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b")
	g := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = scratch, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	g("init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(scratch, "pub.md"), []byte("public\n"), 0o644)
	g("add", ".")
	g("commit", "-q", "-m", "pub")
	pub := g("rev-parse", "HEAD")
	g("push", "-q", repo.Path(), pub+":refs/namespaces/m-web/refs/wip/notes/app/memory")
	// The secret is its own history (an orphan), so that no public ref reaches it.
	g("checkout", "-q", "--orphan", "o")
	g("rm", "-q", "-rf", ".")
	_ = os.WriteFile(filepath.Join(scratch, "sec.md"), []byte("secret\n"), 0o644)
	g("add", ".")
	g("commit", "-q", "-m", "sec")
	orphan := g("rev-parse", "HEAD")
	g("push", "-q", repo.Path(), orphan+":refs/namespaces/m-web/refs/wip/private-notes/app/memory")

	ex := NewExport(repo, filepath.Join(dir, "export"))
	ex.NoMountCheck = true
	_ = os.MkdirAll(ex.Dir, 0o755)
	if err := ex.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	out, err := repo.run(context.Background(), Env{Dir: ex.Path()}, nil, "for-each-ref", "--format=%(refname)")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "private") || !strings.Contains(string(out), "refs/gossip/m-web/refs/wip/notes/app/memory") {
		t.Fatalf("the export has: %s", out)
	}
	if _, err := repo.run(context.Background(), Env{Dir: ex.Path()}, nil, "cat-file", "-e", orphan); err == nil {
		t.Fatal("the export has the private commit's object")
	}
	// What was exported before the flag was set is removed by the next update.
	if _, err := repo.run(context.Background(), Env{}, nil, "update-ref", "refs/namespaces/m-web/refs/wip/private-notes/app/pub", pub); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.run(context.Background(), Env{Dir: ex.Path()}, nil, "update-ref", "refs/gossip/m-web/refs/wip/private-notes/app/pub", pub); err != nil {
		t.Fatal(err)
	}
	if err := ex.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if out, _ := repo.run(context.Background(), Env{Dir: ex.Path()}, nil, "for-each-ref", "--format=%(refname)"); strings.Contains(string(out), "private") {
		t.Fatalf("the export still has: %s", out)
	}
}

// What the machine's agent asks for is the daemon's word about that machine, and only a machine asks.
func TestTheGatherConfigIsTheDaemonsWordAboutTheCaller(t *testing.T) {
	needGit(t)
	dir := t.TempDir()
	repo := NewRepo(dir, "")
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	var asked []string
	h := &handler{repo: repo, now: time.Now, config: func(_ context.Context, m string) (api.GossipMachineConfig, error) {
		asked = append(asked, m)
		if m == "liar" {
			return api.GossipMachineConfig{Machine: "web"}, nil
		}
		return api.GossipMachineConfig{Machine: m, Gather: api.GossipGatherManual, Paths: []api.GossipPath{{Path: "/srv/app"}}, Notes: []api.GossipNotes{}, Skip: []string{"/vagrant"}}, nil
	}}
	call := func(caller, machine string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/gather-config", nil)
		req.Header.Set("Wei-Caller", caller)
		req.Header.Set("Wei-Machine", machine)
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := call(api.PluginCallerMachine, "web"); code != 200 || !strings.Contains(body, `"/srv/app"`) || !strings.Contains(body, `"/vagrant"`) {
		t.Fatalf("%d %s", code, body)
	}
	for _, c := range [][2]string{{api.PluginCallerPerson, "web"}, {api.PluginCallerMachine, ""}, {api.PluginCallerMachine, "../x"}, {api.PluginCallerMachine, "liar"}} {
		if code, _ := call(c[0], c[1]); code == 200 {
			t.Errorf("%v was answered", c)
		}
	}
	if len(asked) != 2 {
		t.Fatalf("the daemon was asked for %v", asked)
	}
}

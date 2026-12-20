//go:build !windows

package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// A tree and what a snapshot of it does, against the real Git. The snapshot goes to the agent's own repository in a state folder; these tests look at the
// person's tree before and after (every file of it, .git included), and at what the snapshot holds.

type gatherRig struct {
	t     *testing.T
	home  string
	state string
	env   []string
	o     GossipOptions
}

func newGatherRig(t *testing.T) *gatherRig {
	t.Helper()
	needGit(t)
	home := t.TempDir()
	env := append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid")
	r := &gatherRig{t: t, home: home, state: filepath.Join(home, "state"), env: env}
	r.o = GossipOptions{Euid: 1000, Home: home, Env: env, StateDir: r.state}
	return r
}

func (r *gatherRig) git(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tree makes a working tree with a history, a staged file, an unstaged change, an untracked file, an ignored one and a stash.
func (r *gatherRig) tree(name string) string {
	dir := filepath.Join(r.home, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.git(dir, "init", "-q", "-b", "main")
	write(r.t, dir, ".gitignore", "build/\n*.log\n")
	write(r.t, dir, "main.go", "package main\n")
	write(r.t, dir, "keep.txt", "keep\n")
	r.git(dir, "add", ".")
	r.git(dir, "commit", "-q", "-m", "first")
	write(r.t, dir, "stashed.txt", "to be stashed\n")
	r.git(dir, "add", "stashed.txt")
	r.git(dir, "stash", "-q")
	write(r.t, dir, "main.go", "package main\n// edited, not staged\n")
	write(r.t, dir, "staged.txt", "staged new\n")
	r.git(dir, "add", "staged.txt")
	write(r.t, dir, "new.txt", "untracked\n")
	write(r.t, dir, "build/out.bin", "ignored\n")
	write(r.t, dir, "debug.log", "ignored\n")
	return dir
}

// fingerprint is a hash of every file of the folder: the names, the modes, the sizes and the contents (the .git folder too).
func fingerprint(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	var names []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			names = append(names, p)
		}
		return nil
	})
	sort.Strings(names)
	for _, p := range names {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		h.Write([]byte(p + "\x00" + fi.Mode().String() + "\x00"))
		if fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			h.Write(b)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			l, _ := os.Readlink(p)
			h.Write([]byte(l))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *gatherRig) gatherer() *gatherer {
	return &gatherer{o: r.o, state: r.state, maxFile: api.GossipMaxFileBytes, maxTotal: api.GossipMaxSnapshotBytes, maxFiles: api.GossipMaxSnapshotFiles, out: &bytes.Buffer{}}
}

// files lists the files of a snapshot commit (in the snapshot's repository).
func (r *gatherRig) files(res gatherResult) []string {
	r.t.Helper()
	out := r.git(res.repo, "ls-tree", "-r", "--name-only", res.commit)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func (r *gatherRig) show(res gatherResult, path string) string {
	r.t.Helper()
	return r.git(res.repo, "show", res.commit+":"+path)
}

func code(name, path string, exclude ...string) gatherSource {
	return gatherSource{kind: "code", name: name, path: path, tree: name, exclude: exclude}
}

func TestASnapshotOfATreeTouchesNothingOfTheTree(t *testing.T) {
	r := newGatherRig(t)
	dir := r.tree("app")
	before := fingerprint(t, dir)
	statusBefore := r.git(dir, "status", "--porcelain=v2", "--branch", "--show-stash")
	branchesBefore := r.git(dir, "for-each-ref", "--format=%(refname) %(objectname)")
	stashBefore := r.git(dir, "stash", "list")
	indexBefore := r.git(dir, "ls-files", "--stage")
	head := r.git(dir, "rev-parse", "HEAD")
	if before2 := fingerprint(t, dir); before2 != before {
		t.Fatalf("the tree changes by itself (the check is not sound)")
	}

	res := r.gatherer().snapshot(context.Background(), code("app", dir))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if after := fingerprint(t, dir); after != before {
		t.Fatalf("the snapshot changed the tree (or its .git)")
	}
	if got := r.git(dir, "status", "--porcelain=v2", "--branch", "--show-stash"); got != statusBefore {
		t.Errorf("status differs:\n%s\n---\n%s", statusBefore, got)
	}
	if got := r.git(dir, "for-each-ref", "--format=%(refname) %(objectname)"); got != branchesBefore {
		t.Errorf("refs differ:\n%s\n---\n%s", branchesBefore, got)
	}
	if got := r.git(dir, "stash", "list"); got != stashBefore || !strings.Contains(got, "stash@{0}") {
		t.Errorf("stash differs: %q", got)
	}
	if got := r.git(dir, "ls-files", "--stage"); got != indexBefore {
		t.Errorf("the index differs")
	}

	// What the snapshot holds: HEAD's files, the unstaged edit, the staged and the untracked file; not the ignored ones, not the stash.
	want := []string{".gitignore", "keep.txt", "main.go", "new.txt", "staged.txt"}
	if got := r.files(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the snapshot has %v, want %v", got, want)
	}
	if got := r.show(res, "main.go"); !strings.Contains(got, "edited, not staged") {
		t.Errorf("main.go is %q", got)
	}
	if got := r.git(res.repo, "rev-parse", res.commit+"^"); got != head {
		t.Errorf("the snapshot is on top of %s, not HEAD %s", got, head)
	}
	if res.ref != "refs/wip/code/app/main" {
		t.Errorf("the ref is %s", res.ref)
	}
	if !res.changed || res.files != 3 {
		t.Errorf("changed %v, files %d", res.changed, res.files)
	}
	// The change against its parent is exactly the person's uncommitted work.
	if got := r.git(res.repo, "diff", "--name-status", res.commit+"^", res.commit); got != "M\tmain.go\nA\tnew.txt\nA\tstaged.txt" {
		t.Errorf("the change is:\n%s", got)
	}
	// The person's repository has none of the snapshot's objects (they are in the agent's own).
	if out, err := exec.Command("git", "-C", dir, "cat-file", "-e", res.commit).CombinedOutput(); err == nil {
		t.Errorf("the snapshot's commit is in the person's repository: %s", out)
	}
	// Again with nothing new: the same commit, and nothing is made.
	again := r.gatherer().snapshot(context.Background(), code("app", dir))
	if again.err != nil || again.commit != res.commit || again.changed {
		t.Errorf("a second snapshot: %+v", again)
	}
	// A change: a new commit with the same parent.
	write(t, dir, "new.txt", "untracked, changed\n")
	third := r.gatherer().snapshot(context.Background(), code("app", dir))
	if third.err != nil || third.commit == res.commit || !third.changed {
		t.Fatalf("a third snapshot: %+v", third)
	}
	if got := r.git(res.repo, "rev-parse", third.commit+"^"); got != head {
		t.Errorf("the parent is %s", got)
	}
	// A removed file is out of the snapshot; a committed one that is removed too.
	_ = os.Remove(filepath.Join(dir, "new.txt"))
	_ = os.Remove(filepath.Join(dir, "keep.txt"))
	fourth := r.gatherer().snapshot(context.Background(), code("app", dir))
	if got := r.files(fourth); strings.Join(got, ",") != ".gitignore,main.go,staged.txt" {
		t.Errorf("after removals: %v", got)
	}
}

func TestASnapshotOfATreeWithNoCommitAndOfADetachedHead(t *testing.T) {
	r := newGatherRig(t)
	dir := filepath.Join(r.home, "fresh")
	_ = os.MkdirAll(dir, 0o755)
	r.git(dir, "init", "-q", "-b", "trunk")
	write(t, dir, "a.txt", "a\n")
	write(t, dir, ".gitignore", "x\n")
	write(t, dir, "x", "ignored\n")
	res := r.gatherer().snapshot(context.Background(), code("fresh", dir))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if got := r.files(res); strings.Join(got, ",") != ".gitignore,a.txt" {
		t.Errorf("%v", got)
	}
	if res.ref != "refs/wip/code/fresh/trunk" {
		t.Errorf("%s", res.ref)
	}
	if out, err := exec.Command("git", "-C", res.repo, "rev-parse", res.commit+"^").CombinedOutput(); err == nil {
		t.Errorf("a first snapshot has a parent: %s", out)
	}
	r.git(dir, "add", ".")
	r.git(dir, "commit", "-q", "-m", "one")
	r.git(dir, "checkout", "-q", "--detach")
	if got := r.gatherer().snapshot(context.Background(), code("fresh", dir)); got.err != nil || got.ref != "refs/wip/code/fresh/detached" {
		t.Errorf("a detached head: %+v", got)
	}
	r.git(dir, "checkout", "-q", "-b", "feature/my-fix#1+x")
	if got := r.gatherer().snapshot(context.Background(), code("fresh", dir)); got.err != nil || got.ref != "refs/wip/code/fresh/feature/my-fix_1+x" {
		t.Errorf("a branch with odd characters: %+v", got)
	}
}

func TestASnapshotSkipsBigFilesIgnoredFilesAndWhatIsNotAFile(t *testing.T) {
	r := newGatherRig(t)
	dir := r.tree("app")
	write(t, dir, "big.bin", strings.Repeat("x", 3000))
	write(t, dir, "sub/ok.txt", "ok\n")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A nested repository, and a link to a file outside the tree that is stored as a link and never read.
	nested := filepath.Join(dir, "vendor", "lib")
	_ = os.MkdirAll(nested, 0o755)
	r.git(nested, "init", "-q")
	write(t, nested, "x.txt", "nested\n")
	secret := filepath.Join(r.home, "outside-secret")
	write(t, r.home, "outside-secret", "do not read me\n")
	if err := os.Symlink(secret, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	g := r.gatherer()
	g.maxFile = 1024
	res := g.snapshot(context.Background(), code("app", dir))
	if res.err != nil {
		t.Fatal(res.err)
	}
	got := r.files(res)
	want := []string{".gitignore", "keep.txt", "link", "main.go", "new.txt", "staged.txt", "sub/ok.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the snapshot has %v, want %v", got, want)
	}
	if out := r.show(res, "link"); out != secret {
		t.Errorf("the link is stored as %q", out)
	}
	if out, _ := exec.Command("git", "-C", res.repo, "grep", "-l", "do not read me", res.commit).CombinedOutput(); len(out) != 0 {
		t.Errorf("the link's target was read: %s", out)
	}
	joined := strings.Join(res.skipped, "\n")
	for _, w := range []string{"big.bin: 2.9 KiB is more than the 1.0 KiB", "vendor/lib/: a folder"} {
		if !strings.Contains(joined, w) {
			t.Errorf("the skipped list has no %q:\n%s", w, joined)
		}
	}
	// A bound on the whole: a snapshot that is more than it takes is refused, naming the bound; nothing is made.
	g2 := r.gatherer()
	g2.maxTotal = 10
	if res := g2.snapshot(context.Background(), code("app", dir)); res.err == nil || !strings.Contains(res.err.Error(), "changed more than a snapshot takes") {
		t.Errorf("a snapshot over the bound: %+v", res)
	}
	g3 := r.gatherer()
	g3.maxFiles = 2
	if res := g3.snapshot(context.Background(), code("app", dir)); res.err == nil {
		t.Errorf("a snapshot with too many files: %+v", res)
	}
}

func TestAFolderSyncedFromTheHostIsNotGathered(t *testing.T) {
	r := newGatherRig(t)
	synced := filepath.Join(r.home, "vagrant")
	dir := filepath.Join(synced, "app")
	_ = os.MkdirAll(dir, 0o755)
	r.git(dir, "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "a\n")
	// A configured path under a synced folder is refused, naming the folder; nothing is snapshotted.
	cfg := api.GossipMachineConfig{Machine: "web", Paths: []api.GossipPath{{Path: api.GuestPath(dir)}}, Skip: []string{synced}}
	var out, errb bytes.Buffer
	if rc := gatherRun(context.Background(), cfg, cfg.Skip, gatherLimits{}, true, false, &out, &errb, r.o); rc == 0 || !strings.Contains(errb.String(), "under "+synced+", a folder synced from the host") {
		t.Fatalf("%d %s %s", rc, out.String(), errb.String())
	}
	if entries, _ := os.ReadDir(r.state); len(entries) != 0 && func() bool {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "src-") {
				return true
			}
		}
		return false
	}() {
		t.Errorf("a repository was made for a refused source")
	}
	// A notes source under it is refused the same way.
	cfg = api.GossipMachineConfig{Machine: "web", Notes: []api.GossipNotes{{Path: api.GuestPath(dir), Name: "n"}}, Skip: []string{synced}}
	errb.Reset()
	if rc := gatherRun(context.Background(), cfg, cfg.Skip, gatherLimits{}, true, false, &out, &errb, r.o); rc == 0 || !strings.Contains(errb.String(), "synced from the host") {
		t.Fatalf("%d %s", rc, errb.String())
	}
	// A tree that has a synced folder inside leaves it out.
	tree := r.tree("tree")
	inner := filepath.Join(tree, "shared")
	write(t, inner, "from-host.txt", "host's\n")
	g := r.gatherer()
	g.skip = []string{inner}
	res := g.snapshot(context.Background(), code("tree", tree))
	if res.err != nil {
		t.Fatal(res.err)
	}
	for _, f := range r.files(res) {
		if strings.HasPrefix(f, "shared/") {
			t.Errorf("the synced folder is in the snapshot: %s", f)
		}
	}
}

func TestTheNotesFoundByNameAreTheirOwnSourcesAndLeftOutOfTheCode(t *testing.T) {
	r := newGatherRig(t)
	dir := r.tree("app")
	write(t, dir, "memory/MEMORY.md", "the agent remembers\n")
	write(t, dir, "memory/sub/more.md", "more\n")
	write(t, dir, "CLAUDE.md", "rules v1\n")
	r.git(dir, "add", "CLAUDE.md")
	r.git(dir, "commit", "-q", "-m", "claude")
	write(t, dir, "CLAUDE.md", "rules v2, edited\n")
	write(t, dir, "AGENTS.md", "agents\n")
	cfg := api.GossipMachineConfig{Machine: "web", Paths: []api.GossipPath{{Path: api.GuestPath(dir), Name: "app", Private: []string{"AGENTS.md"}}}, Skip: []string{}}
	srcs, problems := sourcesOf(cfg, nil)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	names := map[string]gatherSource{}
	for _, s := range srcs {
		names[s.name] = s
	}
	for _, n := range []string{"app", "app/memory", "app/CLAUDE.md", "app/AGENTS.md"} {
		if _, ok := names[n]; !ok {
			t.Fatalf("no source %s in %v", n, srcs)
		}
	}
	if !names["app/AGENTS.md"].private || names["app/CLAUDE.md"].private || names["app/memory"].private {
		t.Errorf("private: %+v", srcs)
	}
	g := r.gatherer()
	app := g.snapshot(context.Background(), names["app"])
	if app.err != nil {
		t.Fatal(app.err)
	}
	for _, f := range r.files(app) {
		if strings.HasPrefix(f, "memory/") || f == "AGENTS.md" {
			t.Errorf("a note is in the code: %s", f)
		}
	}
	// CLAUDE.md is tracked: the code keeps HEAD's version, and the person's edit is the notes' business.
	if got := r.show(app, "CLAUDE.md"); got != "rules v1" {
		t.Errorf("CLAUDE.md in the code is %q", got)
	}
	mem := g.snapshot(context.Background(), names["app/memory"])
	if mem.err != nil || strings.Join(r.files(mem), ",") != "MEMORY.md,sub/more.md" || mem.ref != "refs/wip/notes/app/memory" {
		t.Errorf("memory: %+v %v", mem, r.files(mem))
	}
	cl := g.snapshot(context.Background(), names["app/CLAUDE.md"])
	if cl.err != nil || strings.Join(r.files(cl), ",") != "CLAUDE.md" || r.show(cl, "CLAUDE.md") != "rules v2, edited" || cl.ref != "refs/wip/notes/app/CLAUDE.md" {
		t.Errorf("CLAUDE.md: %+v", cl)
	}
	ag := g.snapshot(context.Background(), names["app/AGENTS.md"])
	if ag.err != nil || ag.ref != "refs/wip/private-notes/app/AGENTS.md" {
		t.Errorf("AGENTS.md: %+v", ag)
	}
	// A note that is not there is not a source.
	_ = os.RemoveAll(filepath.Join(dir, "memory"))
	srcs, _ = sourcesOf(cfg, nil)
	for _, s := range srcs {
		if s.name == "app/memory" {
			t.Errorf("a memory folder that is gone is a source")
		}
	}
	// A notes snapshot reads nothing of the git repository around it, and its repository is the agent's.
	if !strings.HasPrefix(mem.repo, r.state) {
		t.Errorf("the notes repository is %s", mem.repo)
	}
}

func TestANotesSourceThatIsNotGitKeepsItsOwnHistory(t *testing.T) {
	r := newGatherRig(t)
	notes := filepath.Join(r.home, "notes")
	write(t, notes, "a.md", "one\n")
	write(t, notes, ".gitignore", "*.tmp\n")
	write(t, notes, "scratch.tmp", "ignored\n")
	src := gatherSource{kind: "notes", name: "mynotes", path: notes, tree: "mynotes"}
	before := fingerprint(t, notes)
	g := r.gatherer()
	first := g.snapshot(context.Background(), src)
	if first.err != nil || strings.Join(r.files(first), ",") != ".gitignore,a.md" || first.ref != "refs/wip/notes/mynotes" {
		t.Fatalf("%+v %v", first, r.files(first))
	}
	if fingerprint(t, notes) != before {
		t.Error("the notes folder changed")
	}
	if _, err := os.Stat(filepath.Join(notes, ".git")); err == nil {
		t.Error("a .git was made in the person's folder")
	}
	if again := g.snapshot(context.Background(), src); again.commit != first.commit || again.changed {
		t.Errorf("an unchanged folder made a new snapshot: %+v", again)
	}
	write(t, notes, "a.md", "two\n")
	write(t, notes, "b.md", "new\n")
	second := g.snapshot(context.Background(), src)
	if second.err != nil || second.commit == first.commit {
		t.Fatalf("%+v", second)
	}
	if got := r.git(second.repo, "rev-parse", second.commit+"^"); got != first.commit {
		t.Errorf("the history is not chained: %s", got)
	}
	// A deleted file leaves the tree; the history keeps it.
	_ = os.Remove(filepath.Join(notes, "a.md"))
	third := g.snapshot(context.Background(), src)
	if strings.Join(r.files(third), ",") != ".gitignore,b.md" {
		t.Errorf("%v", r.files(third))
	}
	// A notes source that is one file.
	one := filepath.Join(r.home, "CLAUDE.md")
	write(t, r.home, "CLAUDE.md", "rules\n")
	f := g.snapshot(context.Background(), gatherSource{kind: "notes", name: "rules", path: one, file: "CLAUDE.md", tree: "rules"})
	if f.err != nil || strings.Join(r.files(f), ",") != "CLAUDE.md" {
		t.Errorf("a file source: %+v %v", f, r.files(f))
	}
	// A path that is not a Git tree can't be a code source, and one that is inside a tree can't either: the messages say what to do.
	if res := g.snapshot(context.Background(), code("n", notes)); res.err == nil || !strings.Contains(res.err.Error(), "notes") {
		t.Errorf("a folder that is not a tree as code: %+v", res)
	}
	dir := r.tree("app")
	if res := g.snapshot(context.Background(), code("n", filepath.Join(dir, "sub"))); res.err == nil {
		t.Errorf("a folder inside a tree as code: %+v", res)
	}
}

func TestGatherRefusesWhatItCannotDo(t *testing.T) {
	r := newGatherRig(t)
	var out, errb bytes.Buffer
	// No plugin socket: the command says so.
	if rc := GossipMain([]string{"gather", "-C", r.home}, &out, &errb, r.o); rc == 0 || !strings.Contains(errb.String(), "plugin is not reachable") {
		t.Errorf("%d %s", rc, errb.String())
	}
	for _, args := range [][]string{{"gather", "stray"}, {"gather", "-notes", "no-equals"}, {"gather", "-notes", "/x=bad name"}, {"gather", "-private", "x", "-C", r.home}} {
		out.Reset()
		errb.Reset()
		if rc := GossipMain(args, &out, &errb, r.o); rc != 2 && rc != 1 {
			t.Errorf("%v: %d %s", args, rc, errb.String())
		}
	}
	// Dry run with explicit trees needs no plugin.
	dir := r.tree("app")
	out.Reset()
	errb.Reset()
	if rc := GossipMain([]string{"gather", "-dry-run", "-C", dir, "-skip", filepath.Join(r.home, "vagrant")}, &out, &errb, r.o); rc != 0 || !strings.Contains(out.String(), "refs/wip/code/app/main") {
		t.Errorf("%d %s %s", rc, out.String(), errb.String())
	}
	// Git missing.
	r.o.Git = filepath.Join(r.home, "no-such-git")
	out.Reset()
	errb.Reset()
	if rc := GossipMain([]string{"gather", "-dry-run", "-C", dir}, &out, &errb, r.o); rc == 0 || !strings.Contains(errb.String(), "git is not installed") {
		t.Errorf("%d %s", rc, errb.String())
	}
}

func TestRefBranch(t *testing.T) {
	for in, want := range map[string]string{
		"main": "main", "feature/x": "feature/x", "a b": "a_b", "x..y": "x_y", "a//b": "a/b", "/lead/": "lead", ".hidden": "_hidden",
		"v1.lock": "v1.lock_", "": "detached", "...": "_", "a@{b": "a@_b", "namespaces/x": "_namespaces/x", "é": "_",
	} {
		if got := refBranch(in); got != want {
			t.Errorf("refBranch(%q) = %q, want %q", in, got, want)
		}
	}
}

// Whatever a branch is called, the ref of its snapshot is one that the plugin takes.
func FuzzRefBranch(f *testing.F) {
	for _, s := range []string{"main", "a b", "x..y", "\x00", "a/.b", "refs/../x", strings.Repeat("a/", 100)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b string) {
		got := refBranch(b)
		ref := api.GossipCodeRefDir + "app/" + got
		if !pushDstRe.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") ||
			strings.Contains(ref, "@{") || strings.Contains(ref, "namespaces") && !strings.Contains(ref, "_namespaces") || len(ref) > api.MaxGossipRefName {
			t.Fatalf("%q gives %q", b, ref)
		}
		for _, part := range strings.Split(ref, "/") {
			if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
				t.Fatalf("%q gives %q: part %q", b, ref, part)
			}
		}
	})
}

// The agent run by root over a tree of another user runs Git as that user (so that the tree's own configuration is not run as root).
func TestRootRunsGitAsTheOwnerOfTheTree(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	r := newGatherRig(t)
	dir := r.tree("app")
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			_ = os.Lchown(p, 12345, 12345)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A filter in the tree's own configuration that records who ran it.
	marker := filepath.Join(t.TempDir(), "who")
	_ = os.Chmod(filepath.Dir(marker), 0o777)
	r.git(dir, "config", "core.fsmonitor", "id -u > "+marker)
	r.o.Euid = 0
	res := r.gatherer().snapshot(context.Background(), code("app", dir))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Errorf("the tree's fsmonitor ran: %s", b)
	}
}

// The exit of the phase, in the shape of an AI agent's day: two machines, each with a working tree and a memory folder, one gather each. The code of each is
// on its own refs, the notes of both are in the one wei/notes under their prefixes, and none of them is in a code branch. A private source is on the plugin
// and in no other machine's view.
func TestGatherOfTwoMachinesEndsInOneNotesBranch(t *testing.T) {
	p := newMountPlugin(t)
	web, db := p.machine("web"), p.machine("db")
	web.setup(t)
	db.setup(t)
	web.o.StateDir, db.o.StateDir = filepath.Join(web.o.Home, "state"), filepath.Join(db.o.Home, "state")

	mk := func(m *mountMachine, memory, claude string) string {
		dir := filepath.Join(m.o.Home, "app")
		_ = os.MkdirAll(dir, 0o755)
		for _, args := range [][]string{{"init", "-q", "-b", "main"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir, cmd.Env = dir, m.o.Env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		write(t, dir, "main.go", "package main // "+memory+"\n")
		write(t, dir, "memory/MEMORY.md", memory+"\n")
		write(t, dir, "CLAUDE.md", claude+"\n")
		write(t, dir, "secret.md", "private "+memory+"\n")
		for _, args := range [][]string{{"add", "main.go"}, {"commit", "-q", "-m", "first"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir, cmd.Env = dir, m.o.Env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		write(t, dir, "wip.go", "package wip\n")
		return dir
	}
	wd, dd := mk(web, "web remembers", "web rules"), mk(db, "db remembers", "db rules")
	secret := filepath.Join(web.o.Home, "diary")
	write(t, secret, "d.md", "dear diary\n")
	p.mu.Lock()
	p.config["web"] = api.GossipMachineConfig{Machine: "web", Gather: api.GossipGatherManual, Paths: []api.GossipPath{{Path: api.GuestPath(wd), Name: "app", Notes: []string{"memory", "CLAUDE.md"}}},
		Notes: []api.GossipNotes{{Path: api.GuestPath(secret), Name: "diary", Private: true}}, Skip: []string{}}
	p.config["db"] = api.GossipMachineConfig{Machine: "db", Gather: api.GossipGatherManual, Paths: []api.GossipPath{{Path: api.GuestPath(dd), Name: "app", Notes: []string{"memory", "CLAUDE.md"}}}, Skip: []string{}}
	p.mu.Unlock()

	before := fingerprint(t, wd)
	var out, errb bytes.Buffer
	if rc := GossipMain([]string{"gather"}, &out, &errb, web.o); rc != 0 {
		t.Fatalf("web gather: %d %s %s", rc, out.String(), errb.String())
	}
	if fingerprint(t, wd) != before {
		t.Error("gather changed web's tree")
	}
	out.Reset()
	if rc := GossipMain([]string{"gather"}, &out, &errb, db.o); rc != 0 {
		t.Fatalf("db gather: %d %s %s", rc, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "wei/notes:") {
		t.Errorf("gather says: %s", out.String())
	}

	pg := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_DIR="+p.repo.Path())
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	// The code of each is on its own refs; no code branch has a note.
	for _, m := range []string{"web", "db"} {
		ref := "refs/namespaces/m-" + m + "/refs/wip/code/app/main"
		got := pg("ls-tree", "-r", "--name-only", ref)
		if !strings.Contains(got, "main.go") || !strings.Contains(got, "wip.go") || strings.Contains(got, "memory/") || strings.Contains(got, "CLAUDE.md") {
			t.Errorf("%s's code snapshot: %s", m, got)
		}
	}
	// wei/notes has both memories under their prefixes, and the private one is not in it.
	got := pg("ls-tree", "-r", "--name-only", "refs/namespaces/wei/refs/heads/notes")
	want := "db/app/CLAUDE.md/CLAUDE.md\ndb/app/memory/MEMORY.md\nweb/app/CLAUDE.md/CLAUDE.md\nweb/app/memory/MEMORY.md"
	if got != want {
		t.Errorf("wei/notes holds:\n%s\nwant:\n%s", got, want)
	}
	if got := pg("show", "refs/namespaces/wei/refs/heads/notes:web/app/memory/MEMORY.md"); got != "web remembers" {
		t.Errorf("web's memory is %q", got)
	}
	if refs := pg("for-each-ref", "--format=%(refname)", "refs/namespaces/m-web/refs/wip/private-notes/"); refs != "refs/namespaces/m-web/refs/wip/private-notes/diary" {
		t.Errorf("web's private source: %q", refs)
	}
	// A machine fetching sees the code of the other and wei/notes, and not the private ref.
	if rc, o2, e2 := db.gossip("fetch", "-C", db.work); rc != 0 {
		t.Fatalf("fetch: %d %s %s", rc, o2, e2)
	}
	refs := db.git("for-each-ref", "--format=%(refname)", "refs/gossip/")
	for _, w := range []string{"refs/gossip/m-web/refs/wip/code/app/main", "refs/gossip/wei/refs/heads/notes", "refs/gossip/m-web/refs/wip/notes/app/memory"} {
		if !strings.Contains(refs, w) {
			t.Errorf("db does not have %s:\n%s", w, refs)
		}
	}
	if strings.Contains(refs, "private-notes") {
		t.Errorf("db sees a private ref:\n%s", refs)
	}

	// Gathering again with nothing changed: nothing is pushed, and wei/notes stays.
	notes1 := pg("rev-parse", "refs/namespaces/wei/refs/heads/notes")
	out.Reset()
	if rc := GossipMain([]string{"gather"}, &out, &errb, web.o); rc != 0 {
		t.Fatalf("again: %d %s %s", rc, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "unchanged") || pg("rev-parse", "refs/namespaces/wei/refs/heads/notes") != notes1 {
		t.Errorf("a second gather: %s", out.String())
	}
	// A memory changes: one new commit of wei/notes with web's folder changed alone.
	write(t, wd, "memory/MEMORY.md", "web remembers more\n")
	if rc := GossipMain([]string{"gather"}, &out, &errb, web.o); rc != 0 {
		t.Fatalf("third: %d %s", rc, errb.String())
	}
	notes2 := pg("rev-parse", "refs/namespaces/wei/refs/heads/notes")
	if notes2 == notes1 || pg("diff", "--name-only", notes1, notes2) != "web/app/memory/MEMORY.md" {
		t.Errorf("the change of wei/notes: %s", pg("diff", "--name-only", notes1, notes2))
	}
	// The spec's refusal: a path under a synced folder.
	p.mu.Lock()
	c := p.config["web"]
	c.Skip = []string{wd}
	p.config["web"] = c
	p.mu.Unlock()
	errb.Reset()
	if rc := GossipMain([]string{"gather"}, &out, &errb, web.o); rc == 0 || !strings.Contains(errb.String(), "synced from the host") {
		t.Errorf("a path under a synced folder: %d %s", rc, errb.String())
	}
}

// With `gather: interval` the agent's loop gathers by itself; with `manual` it does nothing, and with no plugin it says nothing.
func TestTheIntervalLoopGathersOnItsOwn(t *testing.T) {
	old := gossipMinEvery
	gossipMinEvery = 0
	t.Cleanup(func() { gossipMinEvery = old })
	p := newMountPlugin(t)
	web := p.machine("web")
	web.setup(t)
	web.o.StateDir = filepath.Join(web.o.Home, "state")
	dir := filepath.Join(web.o.Home, "app")
	_ = os.MkdirAll(dir, 0o755)
	cmd := exec.Command("git", "init", "-q", "-b", "main")
	cmd.Dir, cmd.Env = dir, web.o.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	write(t, dir, "memory/MEMORY.md", "one\n")
	cfg := api.GossipMachineConfig{Machine: "web", Gather: api.GossipGatherManual, Paths: []api.GossipPath{{Path: api.GuestPath(dir), Name: "app"}}, Skip: []string{}}
	p.mu.Lock()
	p.config["web"] = cfg
	p.mu.Unlock()
	var lg bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runGossipLoop(ctx, web.o, 20*time.Millisecond, log.New(&lg, "", 0)); close(done) }()
	defer func() { cancel(); <-done }()
	refs := func() string {
		c := exec.Command("git", "for-each-ref", "--format=%(refname)", "refs/namespaces/m-web/")
		c.Env = append(os.Environ(), "GIT_DIR="+p.repo.Path())
		b, _ := c.Output()
		return string(b)
	}
	time.Sleep(300 * time.Millisecond)
	if refs() != "" {
		t.Fatalf("a manual machine gathered: %s", refs())
	}
	cfg.Gather, cfg.IntervalSeconds = api.GossipGatherInterval, 1
	p.mu.Lock()
	p.config["web"] = cfg
	p.mu.Unlock()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(refs(), "refs/wip/notes/app/memory") || !strings.Contains(refs(), "refs/wip/code/app/main") {
		if time.Now().After(deadline) {
			t.Fatalf("nothing was gathered; the log says %q", lg.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Settings the environment already has by GIT_CONFIG_COUNT (the machine's own: a name resolved for the Gossip URL) are kept when more are added.
func TestWithCfgKeepsWhatTheEnvironmentHad(t *testing.T) {
	env := []string{"A=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0=h:1:127.0.0.1"}
	got := withCfg(env, "core.hooksPath", "/dev/null", "gc.auto", "0")
	want := []string{"A=1", "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0=h:1:127.0.0.1", "GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1=/dev/null",
		"GIT_CONFIG_KEY_2=gc.auto", "GIT_CONFIG_VALUE_2=0"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", got)
	}
	if got := withCfg([]string{"A=1"}, "k", "v"); strings.Join(got, ",") != "A=1,GIT_CONFIG_COUNT=1,GIT_CONFIG_KEY_0=k,GIT_CONFIG_VALUE_0=v" {
		t.Errorf("%q", got)
	}
	// A count that lies (more than there are, or a key with no value) makes no hole.
	if got := withCfg([]string{"GIT_CONFIG_COUNT=5", "GIT_CONFIG_KEY_0=a", "GIT_CONFIG_VALUE_0=b"}, "k", "v"); strings.Join(got, ",") != "GIT_CONFIG_COUNT=2,GIT_CONFIG_KEY_0=a,GIT_CONFIG_VALUE_0=b,GIT_CONFIG_KEY_1=k,GIT_CONFIG_VALUE_1=v" {
		t.Errorf("%q", got)
	}
}

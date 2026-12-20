package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// Gathering (docs/gossip.md, "Gathering and notes"): `wei-agent gossip gather` takes a snapshot of each working tree and each notes source of the machine
// and pushes it to the machine's own place in the environment's repository, then asks the plugin to compose `wei/notes`.
//
// A snapshot touches nothing of the person's: the files are read, and the objects and the commit are written to a repository of the agent's own, in its
// state folder (never in the person's folder), one per source. For a Git working tree that repository borrows the tree's objects (an alternates file),
// so the snapshot is a commit on top of the tree's HEAD with every change of the working tree in it, made with a temporary index: the tree's own index,
// stash, branches, refs, hooks and configuration are not written or run. A notes source that is not a Git repository is the same thing with an empty base
// and no parent but its own earlier snapshot. What the snapshot leaves out: what .gitignore says, files over the size cap (listed), anything that is not
// a regular file or a link, nested repositories, folders synced from the host, and, in a tree's code, the notes found in it by name (they are the
// notes' own source).
//
// The refs, in the machine's namespace: refs/wip/code/<tree>/<branch>, refs/wip/notes/<tree>/<note> or refs/wip/notes/<source>, and the same under
// refs/wip/private-notes/ for a source that is private.

var errGatherBusy = errors.New("another gather is running in this machine")

// multiFlag is a repeatable flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// gatherSource is one thing that is snapshotted.
type gatherSource struct {
	kind    string // "code" or "notes"
	name    string // "app", "app/memory", "claude-memory"
	path    string // the folder, or the file of a notes source
	file    string // for a file source: its name (the work tree is the folder it is in)
	private bool
	// exclude are the names (relative to the tree) that a code snapshot leaves out: the notes found in it.
	exclude []string
	tree    string // the tree's name, for the ref
}

// gatherResult is what one source came to.
type gatherResult struct {
	src     gatherSource
	repo    string // the agent's own repository for it
	commit  string
	ref     string
	changed bool
	files   int
	bytes   int64
	skipped []string
	err     error
}

// refOf is where the snapshot of the source goes.
func (g gatherSource) refOf(branch string) string {
	switch {
	case g.kind == "code":
		return api.GossipCodeRefDir + g.name + "/" + branch
	case g.private:
		return api.GossipPrivateRefDir + g.name
	}
	return api.GossipNotesRefDir + g.name
}

var branchBadRe = regexp.MustCompile(`[^A-Za-z0-9._/@+=,-]`)

// refBranch makes a branch's name one that a ref of the repository may have (letters, digits and ._/@+=,-; no .., //, leading dot, .lock).
func refBranch(b string) string {
	b = branchBadRe.ReplaceAllString(b, "_")
	for strings.Contains(b, "..") || strings.Contains(b, "//") || strings.Contains(b, "@{") {
		b = strings.NewReplacer("..", "_", "//", "/", "@{", "_{").Replace(b)
	}
	parts := strings.Split(b, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ".") {
			p = "_" + p[1:]
		}
		if strings.HasSuffix(p, ".lock") {
			p += "_"
		}
		if p == "namespaces" {
			p = "_namespaces"
		}
		parts[i] = p
	}
	b = strings.Trim(strings.Join(parts, "/"), "/.")
	if len(b) > 100 {
		b = strings.TrimRight(b[:100], "/.")
	}
	if b == "" {
		return "detached"
	}
	return b
}

// ---- state ----

// stateDir is where the agent keeps its snapshots' repositories: /var/lib/wei-agent/gossip as root, else ~/.local/state/wei/gossip.
func (o GossipOptions) stateDir() (string, error) {
	if o.StateDir != "" {
		return o.StateDir, nil
	}
	if o.euid() == 0 {
		return filepath.Join(agentapi.StateDir, "gossip"), nil
	}
	home := o.Home
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return "", errors.New("no home folder to keep the snapshots in")
	}
	if x := os.Getenv("XDG_STATE_HOME"); x != "" && o.Home == "" {
		return filepath.Join(x, "wei", "gossip"), nil
	}
	return filepath.Join(home, ".local", "state", "wei", "gossip"), nil
}

// ---- Git ----

// baseEnv is the environment the commands run in, without the variables that name a repository.
func (o GossipOptions) baseEnv() []string {
	env := o.Env
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+8)
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		switch k {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_COMMON_DIR",
			"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE":
			continue
		}
		out = append(out, e)
	}
	return out
}

// withCfg adds `-c key=value` settings to an environment as Git's GIT_CONFIG_COUNT variables say them (the last word over every file), keeping the settings
// the environment already had by the same variables (the machine's own, such as a name resolved for the Gossip URL).
func withCfg(env []string, kv ...string) []string {
	var keys, vals []string
	byIdx := map[string][2]string{}
	n := 0
	out := make([]string, 0, len(env)+len(kv)*3/2+2)
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		switch {
		case k == "GIT_CONFIG_COUNT":
			n, _ = strconv.Atoi(v)
		case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
			x := byIdx[strings.TrimPrefix(k, "GIT_CONFIG_KEY_")]
			x[0] = v
			byIdx[strings.TrimPrefix(k, "GIT_CONFIG_KEY_")] = x
		case strings.HasPrefix(k, "GIT_CONFIG_VALUE_"):
			x := byIdx[strings.TrimPrefix(k, "GIT_CONFIG_VALUE_")]
			x[1] = v
			byIdx[strings.TrimPrefix(k, "GIT_CONFIG_VALUE_")] = x
		default:
			out = append(out, e)
		}
	}
	for i := 0; i < n && i < 1000; i++ {
		if x, ok := byIdx[strconv.Itoa(i)]; ok && x[0] != "" {
			keys, vals = append(keys, x[0]), append(vals, x[1])
		}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		keys, vals = append(keys, kv[i]), append(vals, kv[i+1])
	}
	out = append(out, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(keys)))
	for i := range keys {
		out = append(out, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, keys[i]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, vals[i]))
	}
	return out
}

// gitRun runs Git; dir is the working folder; asOf, when set, is a folder whose owner runs the command (when this is root).
type gitCmd struct {
	o     GossipOptions
	dir   string
	env   []string
	stdin io.Reader
	asOf  string
}

func (c gitCmd) run(ctx context.Context, args ...string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, c.o.git(), args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	cmd.Stdin = c.stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &limitedBuf{b: &errb, max: 4096}
	if c.asOf != "" {
		asOwner(cmd, c.asOf)
	}
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("git is not installed in this machine: install it with the system's package manager, then run this again")
		}
		msg := firstLineOf(errb.String(), err)
		return out.Bytes(), fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.Bytes(), nil
}

func (o GossipOptions) userEnv() []string {
	// The person's repository is only read, with no lock taken and no program of its configuration that watches the files.
	return withCfg(append(o.baseEnv(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), "core.fsmonitor", "false", "core.untrackedCache", "false")
}

func (o GossipOptions) snapEnv(repo, work, index, state string) []string {
	empty := filepath.Join(state, "empty-home")
	_ = os.MkdirAll(empty, 0o700)
	env := append(o.baseEnv(), "GIT_DIR="+repo, "GIT_WORK_TREE="+work, "GIT_INDEX_FILE="+index, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C", "HOME="+empty, "XDG_CONFIG_HOME="+empty,
		"GIT_AUTHOR_NAME=wei gossip", "GIT_AUTHOR_EMAIL=gossip@wei.invalid", "GIT_COMMITTER_NAME=wei gossip", "GIT_COMMITTER_EMAIL=gossip@wei.invalid")
	return withCfg(env, "core.hooksPath", "/dev/null", "core.fsmonitor", "false", "core.autocrlf", "false", "core.safecrlf", "false",
		"core.attributesFile", "/dev/null", "core.excludesFile", "/dev/null", "core.untrackedCache", "false", "gc.auto", "0")
}

// ---- the snapshot ----

type gatherer struct {
	o        GossipOptions
	state    string
	skip     []string
	maxFile  int64
	maxTotal int64
	maxFiles int
	out      io.Writer
}

func (g *gatherer) repoFor(src gatherSource) (string, error) {
	sum := sha256.Sum256([]byte(src.kind + "\x00" + src.path + "\x00" + src.file))
	dir := filepath.Join(g.state, "src-"+hex.EncodeToString(sum[:6])+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(g.state, 0o700); err != nil {
		return "", err
	}
	c := gitCmd{o: g.o, dir: g.state, env: append(g.o.baseEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")}
	if _, err := c.run(context.Background(), "init", "--bare", "--quiet", "--template=", "--initial-branch=snapshot", dir); err != nil {
		return "", err
	}
	return dir, nil
}

// snapshot makes the snapshot of one source and returns what it came to. It never writes in the source.
func (g *gatherer) snapshot(ctx context.Context, src gatherSource) (res gatherResult) {
	res.src = src
	repo, err := g.repoFor(src)
	if err != nil {
		res.err = err
		return
	}
	res.repo = repo
	work := src.path
	if src.file != "" {
		work = filepath.Dir(src.path)
	}
	index := filepath.Join(repo, fmt.Sprintf("index-%d", os.Getpid()))
	defer os.Remove(index)
	// (run in the work tree: update-index reads its paths relative to the folder it runs in)
	snap := gitCmd{o: g.o, dir: work, env: g.o.snapEnv(repo, work, index, g.state)}

	var head, branch, base string // base: the commit the snapshot is on top of (code: the tree's HEAD)
	var changed []string          // paths that may differ from the base, relative to work
	var removed []string
	if src.kind == "code" {
		user := gitCmd{o: g.o, dir: work, env: g.o.userEnv(), asOf: work}
		top, err := user.run(ctx, "rev-parse", "--show-toplevel")
		if err != nil {
			res.err = fmt.Errorf("%s is not a Git working tree (%v): a folder that is not one goes in `notes`", src.path, strings.TrimPrefix(err.Error(), "git rev-parse: "))
			return
		}
		a, _ := filepath.EvalSymlinks(strings.TrimSpace(string(top)))
		b, _ := filepath.EvalSymlinks(work)
		if a != b {
			res.err = fmt.Errorf("%s is inside the working tree at %s: name the top folder of the tree", src.path, strings.TrimSpace(string(top)))
			return
		}
		if out, err := user.run(ctx, "rev-parse", "--is-bare-repository"); err == nil && strings.TrimSpace(string(out)) == "true" {
			res.err = fmt.Errorf("%s is a bare repository: there is no working tree to snapshot", src.path)
			return
		}
		if out, err := user.run(ctx, "rev-parse", "-q", "--verify", "HEAD^{commit}"); err == nil {
			head = strings.TrimSpace(string(out))
		}
		if out, err := user.run(ctx, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
			branch = refBranch(strings.TrimSpace(string(out)))
		} else {
			branch = "detached"
		}
		// The objects of the tree are read where they are: the snapshot's repository borrows them.
		objs, err := user.run(ctx, "rev-parse", "--git-path", "objects")
		if err != nil {
			res.err = err
			return
		}
		od := strings.TrimSpace(string(objs))
		if !filepath.IsAbs(od) {
			od = filepath.Join(work, od)
		}
		if err := os.MkdirAll(filepath.Join(repo, "objects", "info"), 0o700); err != nil {
			res.err = err
			return
		}
		if err := writeFileAtomic(filepath.Join(repo, "objects", "info", "alternates"), []byte(od+"\n"), 0o600); err != nil {
			res.err = err
			return
		}
		base = head
		// What differs from HEAD: the files of the tree's own index that changed (the tree's stat cache says which, with nothing written), and the files that
		// are not in the index and not ignored. With no commit yet: every file there is.
		if head != "" {
			out, err := user.run(ctx, "diff-index", "-z", "--no-renames", "--name-status", "HEAD", "--")
			if err != nil {
				res.err = err
				return
			}
			toks := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			for i := 0; i+1 < len(toks); i += 2 {
				if strings.HasPrefix(toks[i], "D") {
					removed = append(removed, toks[i+1])
				} else {
					changed = append(changed, toks[i+1])
				}
			}
			out, err = user.run(ctx, "ls-files", "-z", "-o", "--exclude-standard")
			if err != nil {
				res.err = err
				return
			}
			changed = append(changed, splitZ(out)...)
		} else {
			out, err := user.run(ctx, "ls-files", "-z", "-c", "-o", "--exclude-standard")
			if err != nil {
				res.err = err
				return
			}
			changed = splitZ(out)
		}
	} else {
		// Notes: the whole of the source, from nothing. A file is the one name; a folder lists what its .gitignore files leave.
		if src.file != "" {
			changed = []string{src.file}
		} else {
			if _, err := snap.run(ctx, "read-tree", "--empty"); err != nil {
				res.err = err
				return
			}
			out, err := snap.run(ctx, "ls-files", "-z", "-o", "--exclude-standard")
			if err != nil {
				res.err = err
				return
			}
			changed = splitZ(out)
		}
	}

	// Choose what goes in.
	var take []string
	var total int64
	sort.Strings(changed)
	seen := map[string]bool{}
	for _, rel := range changed {
		if seen[rel] || rel == "" {
			continue
		}
		seen[rel] = true
		if bad := badRel(rel); bad != "" {
			res.skipped = append(res.skipped, clipName(rel)+": "+bad)
			continue
		}
		if excluded(rel, src.exclude) {
			continue
		}
		abs := filepath.Join(work, filepath.FromSlash(rel))
		if _, under := api.UnderGuestPath(abs, g.skip); under {
			continue
		}
		fi, err := os.Lstat(abs)
		switch {
		case err != nil:
			removed = append(removed, rel)
			continue
		case strings.HasSuffix(rel, "/") || fi.IsDir():
			res.skipped = append(res.skipped, clipName(rel)+": a folder (a nested repository or a submodule is not part of a snapshot)")
			continue
		case fi.Mode()&os.ModeSymlink != 0:
		case !fi.Mode().IsRegular():
			res.skipped = append(res.skipped, clipName(rel)+": not a regular file ("+fi.Mode().Type().String()+")")
			continue
		case fi.Size() > g.maxFile:
			res.skipped = append(res.skipped, fmt.Sprintf("%s: %s is more than the %s a snapshot takes of one file", clipName(rel), humanSize(fi.Size()), humanSize(g.maxFile)))
			continue
		}
		total += fi.Size()
		if total > g.maxTotal || len(take) >= g.maxFiles {
			res.err = fmt.Errorf("%s changed more than a snapshot takes (%s in %d files): commit or move what is not needed, or raise -max-bytes", src.path, humanSize(g.maxTotal), g.maxFiles)
			return
		}
		take = append(take, rel)
	}
	for _, rel := range removed {
		if !excluded(rel, src.exclude) && badRel(rel) == "" {
			take = append(take, rel) // update-index --remove takes it out when the file is gone
		}
	}
	res.files, res.bytes = len(take), total

	// Apply them to a temporary index that starts as the base.
	if src.kind == "code" {
		if head != "" {
			if _, err := snap.run(ctx, "read-tree", head); err != nil {
				res.err = err
				return
			}
		} else if _, err := snap.run(ctx, "read-tree", "--empty"); err != nil {
			res.err = err
			return
		}
	}
	if len(take) > 0 {
		in := strings.Join(take, "\x00") + "\x00"
		c := snap
		c.stdin = strings.NewReader(in)
		if _, err := c.run(ctx, "update-index", "-z", "--add", "--remove", "--stdin"); err != nil {
			res.err = err
			return
		}
	}
	tout, err := snap.run(ctx, "write-tree")
	if err != nil {
		res.err = err
		return
	}
	tree := strings.TrimSpace(string(tout))

	// The same tree on the same base as the last snapshot is that snapshot: nothing new is made, so nothing new is pushed.
	parent := base
	var prev string
	if out, err := snap.run(ctx, "rev-parse", "-q", "--verify", "refs/snapshot^{commit}"); err == nil {
		prev = strings.TrimSpace(string(out))
	}
	if src.kind == "notes" {
		parent = prev
	}
	if prev != "" {
		if info, err := snap.run(ctx, "cat-file", "commit", prev); err == nil {
			pt, pp := commitTreeParent(string(info))
			// (a notes snapshot is the same when its tree is: its parent is the one before; a code snapshot's is HEAD, which must be the same too)
			if pt == tree && (src.kind == "notes" || pp == parent) {
				res.commit = prev
				res.ref = src.refOf(branch)
				return
			}
		}
	}
	msg := fmt.Sprintf("Snapshot of %s", src.name)
	if src.kind == "code" {
		msg = fmt.Sprintf("Snapshot of %s: %s at %s", src.name, branch, shortOID(base))
		if base == "" {
			msg = fmt.Sprintf("Snapshot of %s: %s, no commit yet", src.name, branch)
		}
	}
	msg += fmt.Sprintf("\n\nWei-Source: %s\nWei-Kind: %s\nWei-Files: %d\n", src.name, src.kind, len(take))
	args := []string{"commit-tree", tree, "-m", msg}
	if parent != "" {
		args = []string{"commit-tree", tree, "-p", parent, "-m", msg}
	}
	cout, err := snap.run(ctx, args...)
	if err != nil {
		res.err = err
		return
	}
	res.commit = strings.TrimSpace(string(cout))
	res.changed = true
	if _, err := snap.run(ctx, "update-ref", "refs/snapshot", res.commit); err != nil {
		res.err = err
		return
	}
	res.ref = src.refOf(branch)
	return
}

func commitTreeParent(c string) (tree, parent string) {
	for _, l := range strings.Split(c, "\n") {
		if l == "" {
			break
		}
		switch {
		case strings.HasPrefix(l, "tree "):
			tree = strings.TrimPrefix(l, "tree ")
		case strings.HasPrefix(l, "parent ") && parent == "":
			parent = strings.TrimPrefix(l, "parent ")
		}
	}
	return
}

func splitZ(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}

// badRel says why a path a tool listed can't go in: Git lists paths relative to the tree, so one that climbs out or is absolute is not what Git says.
func badRel(rel string) string {
	switch {
	case strings.HasPrefix(rel, "/") || rel == ".." || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../"):
		return "not a path inside the tree"
	case strings.Contains(rel, "\n"):
		return "a name with a new line in it"
	}
	for _, p := range strings.Split(strings.TrimSuffix(rel, "/"), "/") {
		if p == ".git" {
			return "a .git entry is not taken"
		}
	}
	return ""
}

func excluded(rel string, ex []string) bool {
	for _, e := range ex {
		if rel == e || strings.HasPrefix(rel, e+"/") {
			return true
		}
	}
	return false
}

func clipName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// ---- the sources ----

// sourcesOf turns the machine's configuration into what is snapshotted, and the problems with it (a path that is not there, one under a synced folder).
func sourcesOf(cfg api.GossipMachineConfig, skip []string) (srcs []gatherSource, problems []string) {
	check := func(label, p string) bool {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			problems = append(problems, fmt.Sprintf("%s: %q is not an absolute, clean path", label, clipName(p)))
			return false
		}
		if f, under := api.UnderGuestPath(p, skip); under {
			problems = append(problems, fmt.Sprintf("%s: %s is under %s, a folder synced from the host: it is the host's own files and Gossip skips it", label, p, f))
			return false
		}
		return true
	}
	used := map[string]bool{}
	for _, p := range cfg.Paths {
		name := p.TreeName()
		if !check(name, string(p.Path)) {
			continue
		}
		if used[name] {
			problems = append(problems, name+": the name is used twice")
			continue
		}
		used[name] = true
		tree := gatherSource{kind: "code", name: name, path: string(p.Path), tree: name}
		for _, n := range p.NotesOf() {
			tree.exclude = append(tree.exclude, n)
			np := filepath.Join(string(p.Path), n)
			s := gatherSource{kind: "notes", name: name + "/" + n, path: np, private: p.IsPrivate(n), tree: name}
			if n == api.GossipNoteMemory {
				fi, err := os.Stat(np)
				if err != nil || !fi.IsDir() {
					continue
				}
				if r, err := filepath.EvalSymlinks(np); err == nil {
					s.path = r
				}
				if _, under := api.UnderGuestPath(s.path, skip); under {
					problems = append(problems, fmt.Sprintf("%s: %s is under a folder synced from the host", s.name, s.path))
					continue
				}
			} else {
				fi, err := os.Lstat(np)
				if err != nil || fi.IsDir() {
					continue
				}
				s.file = n
			}
			srcs = append(srcs, s)
		}
		srcs = append(srcs, tree)
	}
	for _, n := range cfg.Notes {
		if !check(n.Name, string(n.Path)) {
			continue
		}
		if used[n.Name] {
			problems = append(problems, n.Name+": the name is used twice")
			continue
		}
		used[n.Name] = true
		fi, err := os.Stat(string(n.Path))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %s is not there", n.Name, n.Path))
			continue
		}
		s := gatherSource{kind: "notes", name: n.Name, path: string(n.Path), private: n.Private, tree: n.Name}
		if r, err := filepath.EvalSymlinks(s.path); err == nil {
			s.path = r
		}
		if !fi.IsDir() {
			s.file = filepath.Base(s.path)
		}
		srcs = append(srcs, s)
	}
	return srcs, problems
}

// ---- the command ----

const gossipGatherUsage = "usage: wei-agent gossip gather [-C DIR]... [-notes PATH=NAME]... [-private NAME]... [-skip PATH]... [-max-file-bytes N] [-max-bytes N] [-dry-run] [-v]"

// gossipGather is `wei-agent gossip gather`.
func gossipGather(args []string, stdout, stderr io.Writer, o GossipOptions) int {
	if runtime.GOOS == "windows" {
		fmt.Fprintln(stderr, "wei-agent gossip: gather is not available on a Windows machine yet: Gossip has no Windows guests until its Windows phase")
		return 1
	}
	fs := flag.NewFlagSet("gossip gather", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var trees, notes, private, skip multiFlag
	fs.Var(&trees, "C", "a working `DIR` to snapshot as code (and to look for the notes by name in); repeatable. With -C or -notes the machine's spec is not used for what to gather")
	fs.Var(&notes, "notes", "a notes source `PATH=NAME`: a folder or a file, kept under the name; repeatable")
	fs.Var(&private, "private", "the `NAME` of a notes source (or TREE/NOTE) that is private: kept in Gossip, shown to no other machine; repeatable")
	fs.Var(&skip, "skip", "a `PATH` that is synced from the host and is never gathered (the machine's spec says which; for tests); repeatable")
	maxFile := fs.Int64("max-file-bytes", api.GossipMaxFileBytes, "the biggest file a snapshot takes")
	maxTotal := fs.Int64("max-bytes", api.GossipMaxSnapshotBytes, "the most a snapshot reads of the files that changed")
	dry := fs.Bool("dry-run", false, "make the snapshots and say what they are, push nothing")
	verbose := fs.Bool("v", false, "also say the notes that are not there")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, gossipGatherUsage)
		return 2
	}
	var cfg api.GossipMachineConfig
	explicit := len(trees)+len(notes) > 0
	if _, b, err := gossipCall(o, "GET", "/v1/gather-config"); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			fmt.Fprintf(stderr, "wei-agent gossip: the plugin's answer can't be read: %v\n", err)
			return 1
		}
	} else if !*dry || !explicit {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	if explicit {
		cfg.Paths, cfg.Notes = nil, nil
		for _, t := range trees {
			p, err := filepath.Abs(t)
			if err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: -C %s: %v\n", t, err)
				return 2
			}
			cfg.Paths = append(cfg.Paths, api.GossipPath{Path: api.GuestPath(p)})
		}
		for _, n := range notes {
			p, name, ok := strings.Cut(n, "=")
			if !ok || !api.ValidGossipSource(name) {
				fmt.Fprintf(stderr, "wei-agent gossip: -notes %q: say PATH=NAME, a name of letters, digits, _ and - (40 at most)\n", n)
				return 2
			}
			p, err := filepath.Abs(p)
			if err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: -notes %s: %v\n", n, err)
				return 2
			}
			cfg.Notes = append(cfg.Notes, api.GossipNotes{Path: api.GuestPath(p), Name: name})
		}
	}
	for _, pv := range private {
		hit := false
		for i := range cfg.Notes {
			if cfg.Notes[i].Name == pv {
				cfg.Notes[i].Private, hit = true, true
			}
		}
		for i := range cfg.Paths {
			if tree, note, ok := strings.Cut(pv, "/"); ok && cfg.Paths[i].TreeName() == tree && slicesContains(cfg.Paths[i].NotesOf(), note) {
				cfg.Paths[i].Private, hit = append(cfg.Paths[i].Private, note), true
			}
		}
		if !hit {
			fmt.Fprintf(stderr, "wei-agent gossip: -private %s: there is no such notes source (NAME of -notes, or TREE/NOTE)\n", pv)
			return 2
		}
	}
	if len(cfg.Paths)+len(cfg.Notes) == 0 {
		fmt.Fprintln(stderr, "wei-agent gossip: nothing to gather: the machine's spec names no tree or notes source (`gossip.paths`, `gossip.notes`), and none was given with -C or -notes")
		return 1
	}
	skips := append([]string{}, cfg.Skip...)
	for _, sk := range skip {
		p, err := filepath.Abs(sk)
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent gossip: -skip %s: %v\n", sk, err)
			return 2
		}
		skips = append(skips, p)
	}
	return gatherRun(context.Background(), cfg, skips, gatherLimits{file: *maxFile, total: *maxTotal}, *dry, *verbose, stdout, stderr, o)
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

type gatherLimits struct{ file, total int64 }

// gatherRun gathers what the configuration says and returns the exit code: 0 all went, 1 some source did not (the others are done and pushed).
func gatherRun(ctx context.Context, cfg api.GossipMachineConfig, skips []string, lim gatherLimits, dry, verbose bool, stdout, stderr io.Writer, o GossipOptions) int {
	state, err := o.stateDir()
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	unlock, err := gatherLock(state)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	defer unlock()
	g := &gatherer{o: o, state: state, skip: skips, maxFile: lim.file, maxTotal: lim.total, maxFiles: api.GossipMaxSnapshotFiles, out: stdout}
	if g.maxFile <= 0 {
		g.maxFile = api.GossipMaxFileBytes
	}
	if g.maxTotal <= 0 {
		g.maxTotal = api.GossipMaxSnapshotBytes
	}
	srcs, problems := sourcesOf(cfg, skips)
	code := 0
	for _, p := range problems {
		fmt.Fprintf(stderr, "refused: %s\n", p)
		code = 1
	}
	byRepo := map[string][]string{}
	var order []string
	for _, src := range srcs {
		res := g.snapshot(ctx, src)
		if res.err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", src.name, res.err)
			code = 1
			continue
		}
		state := "unchanged"
		if res.changed {
			state = fmt.Sprintf("%d files, %s", res.files, humanSize(res.bytes))
		}
		kind := src.kind
		if src.private {
			kind = "private notes"
		}
		fmt.Fprintf(stdout, "%s: %s snapshot %s at %s (%s)\n", src.name, kind, res.ref, shortOID(res.commit), state)
		for i, s := range res.skipped {
			if i == 20 {
				fmt.Fprintf(stdout, "  ... and %d more skipped\n", len(res.skipped)-i)
				break
			}
			fmt.Fprintf(stdout, "  skipped %s\n", s)
		}
		if _, ok := byRepo[res.repo]; !ok {
			order = append(order, res.repo)
		}
		byRepo[res.repo] = append(byRepo[res.repo], "+"+res.commit+":"+res.ref)
	}
	if dry {
		return code
	}
	// (one ask of the plugin for the setup serves every source: the plugin's relay admits a few opens a second)
	var setup api.GossipSetup
	if len(order) > 0 {
		var err error
		if setup, err = gossipGetSetup(o); err != nil {
			fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
			return 1
		}
	}
	for _, repo := range order {
		if err := gossipPushSnapshots(ctx, o, setup, repo, byRepo[repo], stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "wei-agent gossip: pushing %s: %v\n", filepath.Base(repo), err)
			code = 1
		}
	}
	// Ask the plugin to compose wei/notes from what is there now: the result says which commit it is at.
	if _, b, err := gossipCall(o, "POST", "/v1/notes"); err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: wei/notes was not composed: %v\n", err)
		code = 1
	} else {
		var nr api.GossipNotesResult
		if json.Unmarshal(b, &nr) == nil && nr.Commit != "" {
			fmt.Fprintf(stdout, "wei/notes: %s from %d sources\n", shortOID(nr.Commit), len(nr.Sources))
		}
	}
	_ = verbose
	return code
}

// gossipPushSnapshots sends the snapshots' commits to the machine's own place: refspecs are `+<commit>:<ref>`.
func gossipPushSnapshots(ctx context.Context, o GossipOptions, setup api.GossipSetup, repo string, specs []string, stdout, stderr io.Writer) error {
	env := append(o.baseEnv(), "GIT_TERMINAL_PROMPT=0", "GIT_DIR="+repo)
	env = withCfg(env, "core.hooksPath", "/dev/null", "gc.auto", "0")
	if setup.Transport == api.GossipMount {
		// What the machine has fetched of the plugin's export is what the bundle need not carry.
		exp := exportRepoOf(o)
		fe := withCfg(append([]string{}, env...), "core.hooksPath", "/dev/null", "safe.directory", exp)
		c := gitCmd{o: o, dir: repo, env: fe}
		_, _ = c.run(ctx, "fetch", "--quiet", "--no-tags", exp, api.GossipExportRefspec)
		pushSpecs := make([]string, len(specs))
		for i, s := range specs {
			pushSpecs[i] = strings.TrimPrefix(s, "+")
		}
		var errb bytes.Buffer
		if code := gossipPushBundle(ctx, repo, pushSpecs, io.Discard, &errb, o); code != 0 {
			return errors.New(strings.TrimSpace(strings.TrimPrefix(errb.String(), "wei-agent gossip: ")))
		}
		return nil
	}
	ri, err := gossipInfo(o)
	if err != nil {
		return err
	}
	url := gossipURL(ri).base() + strings.TrimPrefix(api.GossipMeRepo, "/")
	c := gitCmd{o: o, dir: repo, env: env}
	args := append([]string{"push", "--quiet", url}, specs...)
	// The wait of the daemon's rate limit is the transport's; a push is a few short requests.
	_, err = c.run(ctx, args...)
	return err
}

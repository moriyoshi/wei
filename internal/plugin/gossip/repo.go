package gossip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/api"
)

// The repository is one bare Git repository on the plugin's own volume (`<data>/repo.git`). It is never mounted in a machine, and the plugin never
// checks a tree out of it: what a guest pushed is objects and refs, parsed by Git's own transport and read by `log`, `diff` and `for-each-ref`
// (which print text; nothing is run from a pushed tree: no hook, no filter, no textconv, no submodule).
//
// Every Git process the plugin starts has its configuration from its environment (GIT_CONFIG_COUNT and its KEY and VALUE), which beats the repository's
// own `config` and every file; the repository's config is the plugin's, and `core.hooksPath` is an empty folder besides.

// Repo is the plugin's repository and the way to run Git on it.
type Repo struct {
	dir  string // the data folder
	git  string // the program
	slot chan struct{}
	now  func() time.Time
	// MaxInput is receive.maxInputSize (a push's pack at most this long); zero is api.MaxGossipPushBytes. Tests make it small.
	MaxInput int64
}

// NewRepo makes the value; Init makes the folders and the repository.
func NewRepo(dir, git string) *Repo {
	if git == "" {
		git = "git"
	}
	return &Repo{dir: dir, git: git, slot: make(chan struct{}, maxGit), now: time.Now}
}

// maxGit is how many Git processes the plugin runs at once (a push or a fetch is one; the rest wait, and give up after the request's time).
const maxGit = 8

// Path is the repository's folder.
func (r *Repo) Path() string { return filepath.Join(r.dir, "repo.git") }

func (r *Repo) hooksDir() string { return filepath.Join(r.dir, "no-hooks") }
func (r *Repo) homeDir() string  { return filepath.Join(r.dir, "home") }

// Init makes the repository if there is none. It is safe to call it again.
func (r *Repo) Init(ctx context.Context) error {
	// The folder that core.hooksPath points at is empty and can't be written (by this program either, once made): no hook of any name is there to run.
	for d, mode := range map[string]os.FileMode{r.hooksDir(): 0o500, r.homeDir(): 0o700} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(r.Path(), "HEAD")); err == nil {
		return nil
	}
	// A template of nothing: no sample hooks, no `info/exclude` of ours. The repository is a bare one of SHA-1 objects, with `main` the name of the first branch.
	out, err := r.run(ctx, Env{}, nil, "init", "--bare", "--quiet", "--template=", "--initial-branch=main", "--object-format=sha1", r.Path())
	if err != nil {
		return fmt.Errorf("git init: %w: %s", err, firstLine(out))
	}
	return nil
}

// Env is what differs between the Git processes: the namespace they work in, whether pushes are taken, and a limit.
type Env struct {
	// Namespace is a machine's Git namespace name ("m-web"), or "" for the whole repository.
	Namespace string
	// Receive says that this process may take a push (http.receivepack).
	Receive bool
	// CGI says that the process is `git http-backend`.
	CGI bool
	// Dir, when set, is another repository the process works in (the export's); the plugin's own is the default.
	Dir string
	// Local lets the process read a local path as a remote: a bundle that the plugin copied for itself, or its own repository (the export's update). It is
	// never set for a path that a guest wrote.
	Local bool
	// Timeout is how long the process may run (30 seconds when zero).
	Timeout time.Duration
	// Index, when set, is the index file the process works in (GIT_INDEX_FILE): the composition of the notes builds a tree in one, never in a work tree.
	Index string
	// Work is a folder named as the work tree (GIT_WORK_TREE) for the commands that want one named and never touch it.
	Work string
	// Extra is more environment of the process (the identity and dates of a commit).
	Extra []string
	// Hide are ref prefixes the process does not advertise or serve (uploadpack.hideRefs, besides the plugin's own).
	Hide []string
	// Net, when set, lets this one process speak https to a remote through the plugin's proxy (the daemon's egress rule decides where, and adds a credential).
	Net *NetEnv
}

// NetEnv is what a Git process that reaches a remote is given: the proxy of the plugin's container (the only way out it has) and the file that has the roots the
// host's inspection signs with (the container's system store has it already; a fake engine's has not). No other process of the plugin has either, and the
// process is given no credential: the daemon adds it on the way out.
type NetEnv struct {
	Proxy  string
	CAFile string
}

// Environ is the environment of a Git process: nothing of the plugin's own, a configuration that the repository can't change, and the namespace.
func (r *Repo) Environ(e Env) []string {
	cfg := [][2]string{
		{"core.hooksPath", r.hooksDir()},
		{"core.fsmonitor", "false"},
		{"core.attributesFile", "/dev/null"},
		{"core.excludesFile", "/dev/null"},
		{"receive.fsckObjects", "true"},
		{"transfer.fsckObjects", "true"},
		{"receive.maxInputSize", strconv.FormatInt(r.maxInput(), 10)},
		{"receive.denyDeletes", "false"},
		{"receive.denyNonFastForwards", "false"},
		{"receive.advertisePushOptions", "false"},
		{"uploadpack.allowAnySHA1InWant", "false"},
		{"uploadpack.allowFilter", "false"},
		{"uploadpack.hideRefs", "refs/wei/"},
		{"http.uploadpack", "true"},
		{"http.receivepack", strconv.FormatBool(e.Receive)},
		{"protocol.allow", "never"},
		{"safe.directory", r.Path()},
	}
	if e.Dir != "" {
		cfg = append(cfg, [2]string{"safe.directory", e.Dir})
	}
	for _, h := range e.Hide {
		cfg = append(cfg, [2]string{"uploadpack.hideRefs", h})
	}
	if e.Local {
		// A path as a remote, for a bundle's file or the plugin's own repository, and for them alone: the protocol is named for the process, never for the
		// repository's config (which can't change it either: the environment's configuration is the last word).
		cfg = append(cfg, [2]string{"protocol.file.allow", "always"})
	}
	allow := ""
	if e.Local {
		allow = "file"
	}
	if e.Net != nil {
		// https alone, to an address the daemon named; no redirect (a redirect to another host is a destination of its own, which the rules did not see), no
		// helper that asks for or stores a credential, no prompt.
		cfg = append(cfg, [2]string{"protocol.https.allow", "always"}, [2]string{"http.followRedirects", "false"}, [2]string{"http.sslVerify", "true"},
			[2]string{"credential.helper", ""}, [2]string{"core.askPass", ""}, [2]string{"http.lowSpeedLimit", "1000"}, [2]string{"http.lowSpeedTime", "120"})
		allow = "https"
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + r.homeDir(),
		"XDG_CONFIG_HOME=" + filepath.Join(r.homeDir(), "xdg"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ALLOW_PROTOCOL=" + allow,
		"LC_ALL=C",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(cfg)),
	}
	for i, kv := range cfg {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}
	if n := e.Net; n != nil {
		env = append(env, "HTTPS_PROXY="+n.Proxy, "https_proxy="+n.Proxy, "NO_PROXY=", "no_proxy=", "GIT_HTTP_USER_AGENT=git/wei-gossip")
		if n.CAFile != "" {
			env = append(env, "GIT_SSL_CAINFO="+n.CAFile)
		}
	}
	if e.CGI {
		env = append(env, "GIT_PROJECT_ROOT="+r.dir, "GIT_HTTP_EXPORT_ALL=1")
	} else if e.Dir != "" {
		env = append(env, "GIT_DIR="+e.Dir)
	} else {
		env = append(env, "GIT_DIR="+r.Path())
	}
	if e.Namespace != "" {
		env = append(env, "GIT_NAMESPACE="+e.Namespace)
	}
	if e.Index != "" {
		env = append(env, "GIT_INDEX_FILE="+e.Index)
	}
	if e.Work != "" {
		env = append(env, "GIT_WORK_TREE="+e.Work)
	}
	return append(env, e.Extra...)
}

func (r *Repo) maxInput() int64 {
	if r.MaxInput > 0 {
		return r.MaxInput
	}
	return api.MaxGossipPushBytes
}

// acquire takes one of the places for a Git process (or gives up with the context).
func (r *Repo) acquire(ctx context.Context) (func(), error) {
	select {
	case r.slot <- struct{}{}:
		return func() { <-r.slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// run runs Git with args, with stdout kept (at most 4 MiB). Its error carries the exit status; the output is returned either way.
func (r *Repo) run(ctx context.Context, e Env, stdin io.Reader, args ...string) ([]byte, error) {
	out, _, err := r.runLimited(ctx, e, stdin, 4<<20, args...)
	return out, err
}

// runLimited is run with the output cut at max bytes (the process is ended then); cut says that it was.
func (r *Repo) runLimited(ctx context.Context, e Env, stdin io.Reader, max int, args ...string) (out []byte, cut bool, err error) {
	release, err := r.acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release()
	limit := e.Timeout
	if limit == 0 {
		limit = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.git, args...)
	cmd.Env = r.Environ(e)
	cmd.Dir = r.dir
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &limitWriter{w: &stderr, n: 4096}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	buf, rerr := io.ReadAll(io.LimitReader(pipe, int64(max)+1))
	if len(buf) > max {
		buf, cut = buf[:max], true
		cancel()
	}
	_, _ = io.Copy(io.Discard, pipe)
	werr := cmd.Wait()
	if cut {
		return buf, true, nil
	}
	if rerr != nil {
		return buf, false, rerr
	}
	if werr != nil {
		return buf, false, fmt.Errorf("%w: %s", werr, firstLine(stderr.Bytes()))
	}
	return buf, false, nil
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return CleanText(s, 200)
}

// Version is what `git --version` says ("2.47.3"), for the health check.
func (r *Repo) Version(ctx context.Context) (string, error) {
	out, err := r.run(ctx, Env{}, nil, "--version")
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "git version "), nil
}

// CleanText makes guest text safe to show: one line, no control, format or private-use character (the direction marks are format characters), at most max runes.
func CleanText(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	rs := make([]rune, 0, min(len(s), max+1))
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = len(rs) > 0
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), r == 0xFFFE || r == 0xFFFF:
			continue
		}
		if space {
			rs = append(rs, ' ')
			space = false
		}
		rs = append(rs, r)
		if len(rs) > max+1 {
			break
		}
	}
	if len(rs) > max {
		return strings.TrimRight(string(rs[:max]), " ") + "..."
	}
	return string(rs)
}

// cleanBlock is CleanText for several lines (a diff): newlines and tabs stay, the rest of the controls and the format characters go.
func cleanBlock(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return -1
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), r == 0xFFFE || r == 0xFFFF:
			return -1
		}
		return r
	}, s)
}

// ---- what is in it ----

var nsRefRe = regexp.MustCompile(`^refs/namespaces/(m-[A-Za-z0-9][A-Za-z0-9_.-]{0,62}|upstream|wei)/(refs/(?:heads|tags|wip)/.+)$`)

// privateRef says whether a ref of a machine's namespace (as the machine names it) is of a private notes source.
func privateRef(ref string) bool { return strings.HasPrefix(ref, api.GossipPrivateRefDir) }

// NamespaceOf is the Git namespace of a machine.
func NamespaceOf(machine string) string { return api.GossipNamespacePrefix + machine }

// ValidMachine says whether a name is one a namespace can be made of (a machine's name: the daemon's word, and checked again here).
func ValidMachine(n string) bool {
	if !api.ValidName(n) || len(n) > 63 || strings.Contains(n, "..") || strings.HasSuffix(n, ".") || strings.HasSuffix(n, ".lock") {
		return false
	}
	return !strings.HasPrefix(n, ".") && !strings.HasPrefix(n, "-")
}

// Refs lists the refs of every namespace (at most api.MaxGossipRefs), by machine, and says whether the list was cut and how many refs there are of
// all kinds. A ref that is not a place a machine writes is not listed (the `refs` health check says it exists).
//
// viewer is the machine that asks ("" for a person or the daemon, who see everything): a private notes source of another machine is not listed to it.
func (r *Repo) Refs(ctx context.Context, viewer string) (machines []api.GossipMachine, total int, cut bool, err error) {
	out, err := r.run(ctx, Env{}, nil, "for-each-ref", "--sort=refname", "--format=%(refname)%00%(objectname)%00%(authorname)%00%(committerdate:unix)%00%(subject)", "refs/namespaces/")
	if err != nil {
		return nil, 0, false, err
	}
	by := map[string]*api.GossipMachine{}
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\x00", 5)
		if len(f) != 5 {
			continue
		}
		total++
		m := nsRefRe.FindStringSubmatch(f[0])
		if m == nil {
			continue
		}
		name := strings.TrimPrefix(m[1], api.GossipNamespacePrefix) // (the upstream's and the notes branch's namespaces have no prefix)
		if viewer != "" && name != viewer && privateRef(m[2]) {
			total--
			continue
		}
		if total > api.MaxGossipRefs {
			cut = true
			continue
		}
		g := by[name]
		if g == nil {
			g = &api.GossipMachine{Machine: name, Refs: []api.GossipRef{}}
			by[name] = g
		}
		ts, _ := strconv.ParseInt(f[3], 10, 64)
		g.Refs = append(g.Refs, api.GossipRef{Ref: m[2], Commit: f[1], Author: CleanText(f[2], 100), Time: time.Unix(ts, 0).UTC(), Subject: CleanText(f[4], 200)})
	}
	for _, g := range by {
		machines = append(machines, *g)
	}
	sort.Slice(machines, func(i, j int) bool { return machines[i].Machine < machines[j].Machine })
	if machines == nil {
		machines = []api.GossipMachine{}
	}
	return machines, total, cut, nil
}

// StrayRefs lists refs that are not in a namespace of a machine or of the upstream (or under refs/wei/): there should be none, and the `refs` check fails with one.
func (r *Repo) StrayRefs(ctx context.Context) ([]string, error) {
	out, err := r.run(ctx, Env{}, nil, "for-each-ref", "--format=%(refname)")
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, l := range strings.Split(string(out), "\n") {
		if l == "" || strings.HasPrefix(l, "refs/wei/") || nsRefRe.MatchString(l) {
			continue
		}
		bad = append(bad, CleanText(l, 120))
	}
	return bad, nil
}

// Size is the bytes the repository takes on disk.
func (r *Repo) Size() int64 {
	var n int64
	_ = filepath.WalkDir(r.Path(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// ErrNoRef is the answer for a ref the namespace does not have.
var ErrNoRef = errors.New("no such ref")

// resolve returns the commit a machine's ref is at.
func (r *Repo) resolve(ctx context.Context, machine, ref, viewer string) (string, error) {
	pseudo := api.IsGossipPseudoMachine(machine)
	if machine == "" || !pseudo && !ValidMachine(machine) {
		return "", &ErrPush{Why: "machine: is not the name of a machine"}
	}
	if err := CheckRefName(ref); err != nil {
		return "", &ErrPush{Why: "ref: " + err.Error()}
	}
	if viewer != "" && viewer != machine && privateRef(ref) {
		return "", ErrNoRef // a private source is shown to no other machine
	}
	ns := NamespaceOf(machine)
	if pseudo {
		ns = machine
	}
	full := "refs/namespaces/" + ns + "/" + ref
	out, err := r.run(ctx, Env{}, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", full+"^{commit}")
	if err != nil {
		return "", ErrNoRef
	}
	id := strings.TrimSpace(string(out))
	if !hexRe.MatchString(id) {
		return "", ErrNoRef
	}
	return id, nil
}

// Log returns the commits of a machine's ref, newest first.
func (r *Repo) Log(ctx context.Context, machine, ref string, limit int, viewer string) (api.GossipLog, error) {
	if limit < 1 || limit > api.MaxGossipLog {
		limit = 50
	}
	tip, err := r.resolve(ctx, machine, ref, viewer)
	if err != nil {
		return api.GossipLog{}, err
	}
	out, err := r.run(ctx, Env{}, nil, "log", "--no-show-signature", "--no-color", "--max-count="+strconv.Itoa(limit+1), "--format=%H%x00%an%x00%at%x00%s", "--end-of-options", tip, "--")
	if err != nil {
		return api.GossipLog{}, err
	}
	res := api.GossipLog{Machine: machine, Ref: ref, Commits: []api.GossipCommit{}}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.SplitN(line, "\x00", 4)
		if len(f) != 4 || !hexRe.MatchString(f[0]) {
			continue
		}
		if len(res.Commits) >= limit {
			res.Truncated = true
			break
		}
		ts, _ := strconv.ParseInt(f[2], 10, 64)
		res.Commits = append(res.Commits, api.GossipCommit{Commit: f[0], Author: CleanText(f[1], 100), Time: time.Unix(ts, 0).UTC(), Subject: CleanText(f[3], 200)})
	}
	return res, nil
}

// Diff returns the change a machine's ref brings: the tip against its first parent, or against another machine's ref.
func (r *Repo) Diff(ctx context.Context, machine, ref, baseMachine, baseRef, viewer string) (api.GossipDiff, error) {
	tip, err := r.resolve(ctx, machine, ref, viewer)
	if err != nil {
		return api.GossipDiff{}, err
	}
	res := api.GossipDiff{Machine: machine, Ref: ref, Commit: tip}
	common := []string{"--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--stat", "--patch", "--binary=false"}
	common = common[:len(common)-1] // (no --binary: a binary change is "Binary files differ")
	var args []string
	if baseMachine != "" || baseRef != "" {
		base, err := r.resolve(ctx, baseMachine, baseRef, viewer)
		if err != nil {
			if errors.Is(err, ErrNoRef) {
				return api.GossipDiff{}, fmt.Errorf("base: %w", err)
			}
			return api.GossipDiff{}, err
		}
		res.BaseMachine, res.BaseRef = baseMachine, baseRef
		args = append([]string{"diff"}, common...)
		args = append(args, "--end-of-options", base, tip, "--")
	} else {
		args = append([]string{"show", "--first-parent", "--format="}, common...)
		args = append(args, "--end-of-options", tip, "--")
	}
	out, cut, err := r.runLimited(ctx, Env{}, nil, api.MaxGossipDiffBytes, args...)
	if err != nil {
		return api.GossipDiff{}, err
	}
	res.Diff, res.Truncated = cleanBlock(string(out)), cut
	return res, nil
}

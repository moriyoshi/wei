//go:build !windows

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/gossip"
)

// mountMachine is a machine in mount mode as `wei-agent gossip` sees it: its folders, the plugin's own repository and intake behind a socket (the real
// code of the plugin, so what the agent writes is what the plugin reads), and Git.
type mountMachine struct {
	o    GossipOptions
	work string
}

// mountPlugin is the plugin: a repository, an export, an inbox for each machine, and a socket that answers like the plugin does.
type mountPlugin struct {
	t      *testing.T
	dir    string
	repo   *gossip.Repo
	export *gossip.Export
	intake *gossip.Intake
	busy   atomic.Int32 // intake answers 429 this many times first
	// composer composes wei/notes; config is what the daemon says each machine gathers (the tests set it).
	composer *gossip.Composer
	mu       sync.Mutex
	config   map[string]api.GossipMachineConfig
}

func newMountPlugin(t *testing.T) *mountPlugin {
	t.Helper()
	needGit(t)
	dir, err := os.MkdirTemp("", "gmount")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	data := filepath.Join(dir, "data")
	repo := gossip.NewRepo(data, "")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	ex := gossip.NewExport(repo, filepath.Join(dir, "export"))
	ex.NoMountCheck = true
	if err := os.MkdirAll(ex.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	in := gossip.NewIntake(repo, ex, filepath.Join(dir, "inbox"), data)
	in.NoMountCheck = true
	cm := gossip.NewComposer(repo)
	in.Composer = cm
	return &mountPlugin{t: t, dir: dir, repo: repo, export: ex, intake: in, composer: cm, config: map[string]api.GossipMachineConfig{}}
}

// machine makes a machine's folders and the socket of the plugin for it: the plugin answers /v1/setup and /v1/intake as the machine that the socket is of.
func (p *mountPlugin) machine(name string) *mountMachine {
	t := p.t
	inbox := filepath.Join(p.dir, "inbox", name)
	if err := os.MkdirAll(inbox, 0o777); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(p.dir, name+".sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/setup" && r.Method == "GET":
			_ = p.export.Update(r.Context())
			_ = json.NewEncoder(w).Encode(api.GossipSetup{Name: "gossip.e.wei.internal", Machine: name, Transport: api.GossipMount, Export: api.GossipExportPath, Inbox: api.GossipInboxPath})
		case r.URL.Path == "/v1/intake" && r.Method == "POST":
			if p.busy.Add(-1) >= 0 {
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "too many calls in a short time"})
				return
			}
			p.busy.Store(0)
			res, err := p.intake.Run(r.Context(), name)
			if err != nil {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			_ = json.NewEncoder(w).Encode(res)
		case r.URL.Path == "/v1/gather-config" && r.Method == "GET":
			p.mu.Lock()
			cfg, ok := p.config[name]
			p.mu.Unlock()
			if !ok {
				cfg = api.GossipMachineConfig{Machine: name, Gather: api.GossipGatherManual, Paths: []api.GossipPath{}, Notes: []api.GossipNotes{}, Skip: []string{}}
			}
			cfg.Machine = name
			_ = json.NewEncoder(w).Encode(cfg)
		case r.URL.Path == "/v1/notes" && r.Method == "POST":
			res, err := p.composer.Compose(r.Context())
			if err != nil {
				w.WriteHeader(500)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			if res.Changed {
				_ = p.export.Update(r.Context())
			}
			_ = json.NewEncoder(w).Encode(res)
		default:
			http.NotFound(w, r)
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	home := filepath.Join(p.dir, "home-"+name)
	work := filepath.Join(p.dir, "work-"+name)
	for _, d := range []string{home, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid")
	m := &mountMachine{o: GossipOptions{PluginSocket: sock, Euid: 1000, Home: home, Env: env, ExportDir: p.export.Dir, InboxDir: inbox}, work: work}
	m.git("init", "-q", "-b", "main", ".")
	return m
}

func (m *mountMachine) git(args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = m.work, m.o.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		panic("git " + strings.Join(args, " ") + ": " + err.Error() + "\n" + string(out))
	}
	return strings.TrimSpace(string(out))
}

func (m *mountMachine) commit(file, content string) string {
	if err := os.WriteFile(filepath.Join(m.work, file), []byte(content), 0o644); err != nil {
		panic(err)
	}
	m.git("add", file)
	m.git("commit", "-q", "-m", content)
	return m.git("rev-parse", "HEAD")
}

func (m *mountMachine) gossip(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := GossipMain(args, &out, &errb, m.o)
	return code, out.String(), errb.String()
}

func (m *mountMachine) setup(t *testing.T) {
	t.Helper()
	if code, out, errb := m.gossip("setup", "-repo", m.work); code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, errb)
	}
}

// `setup` of a machine in mount mode: no certificate and no URL to trust, the export is the remote's URL, there is no push URL, and the path is trusted
// for Git's ownership check (its owner is the plugin's account) for that path alone.
func TestGossipSetupInMountMode(t *testing.T) {
	p := newMountPlugin(t)
	m := p.machine("web")
	// An earlier https setup left a push URL: the mount's setup removes it.
	m.git("config", "remote.gossip.pushurl", "https://gossip.e.wei.internal:8418/me.git")
	code, out, errb := m.gossip("setup", "-repo", m.work)
	if code != 0 {
		t.Fatalf("setup: %d %s", code, errb)
	}
	repo := filepath.Join(p.export.Dir, "repo.git")
	if got := m.git("config", "remote.gossip.url"); got != repo {
		t.Errorf("the remote's url: %q, want %q", got, repo)
	}
	if got := m.git("config", "--get-all", "remote.gossip.fetch"); got != api.GossipExportRefspec {
		t.Errorf("the fetch refspec: %q", got)
	}
	cmd := exec.Command("git", "-C", m.work, "config", "remote.gossip.pushurl")
	cmd.Env = m.o.Env
	if b, err := cmd.Output(); err == nil && len(b) > 0 {
		t.Errorf("the push url is still there: %s", b)
	}
	if got := m.git("config", "--global", "safe.directory"); got != repo {
		t.Errorf("safe.directory: %q", got)
	}
	if _, err := os.Stat(filepath.Join(m.o.Home, ".config", "wei", "gossip", "root.pem")); err == nil {
		t.Error("a root certificate was written for a transport that has no TLS")
	}
	if !strings.Contains(out, "read-only") {
		t.Errorf("setup says: %s", out)
	}
	// Twice: one line.
	if code, _, errb := m.gossip("setup", "-repo", m.work); code != 0 {
		t.Fatalf("setup again: %d %s", code, errb)
	}
	if n := len(strings.Split(m.git("config", "--global", "--get-all", "safe.directory"), "\n")); n != 1 {
		t.Errorf("safe.directory is there %d times", n)
	}
}

// A push by bundle reaches the plugin's repository, the export has it, and another machine's `fetch` has it: that is the whole road.
func TestGossipPushByBundleAndFetchFromTheMount(t *testing.T) {
	p := newMountPlugin(t)
	web, db := p.machine("web"), p.machine("db")
	web.setup(t)
	db.setup(t)
	c1 := web.commit("a", "one")
	code, out, errb := web.gossip("push", "-C", web.work, "HEAD:refs/heads/main")
	if code != 0 || !strings.Contains(out, "pushed HEAD -> refs/heads/main") {
		t.Fatalf("push: %d %s %s", code, out, errb)
	}
	// The inbox has nothing left of it, and no temporary ref is left in the machine's repository.
	if ents, _ := os.ReadDir(web.o.InboxDir); len(ents) != 0 {
		t.Errorf("the inbox has %v", ents)
	}
	if got := web.git("for-each-ref", "refs/wei-push/"); got != "" {
		t.Errorf("temporary refs are left: %s", got)
	}
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname) %(objectname)")
	cmd.Env = append(os.Environ(), "GIT_DIR="+p.repo.Path())
	if b, _ := cmd.Output(); strings.TrimSpace(string(b)) != "refs/namespaces/m-web/refs/heads/main "+c1 {
		t.Errorf("the plugin's refs: %s", b)
	}
	if code, out, errb := db.gossip("fetch", "-C", db.work); code != 0 {
		t.Fatalf("fetch: %d %s %s", code, out, errb)
	}
	if got := db.git("rev-parse", "refs/gossip/m-web/refs/heads/main"); got != c1 {
		t.Errorf("db has %s", got)
	}
	// No argument: the current branch goes to the same branch. A second commit goes as a thin bundle on what web has fetched (nothing of its own: web fetches too).
	web.gossip("fetch", "-C", web.work)
	c2 := web.commit("a", "two")
	if code, out, errb := web.gossip("push", "-C", web.work); code != 0 {
		t.Fatalf("push with no argument: %d %s %s", code, out, errb)
	}
	db.gossip("fetch", "-C", db.work)
	if got := db.git("rev-parse", "refs/gossip/m-web/refs/heads/main"); got != c2 {
		t.Errorf("db has %s after the second push, want %s", got, c2)
	}
	// What is there already: the refs alone go (an empty pack), and a tag, which is an object of its own.
	web.git("tag", "-a", "-m", "v1", "v1")
	if code, out, errb := web.gossip("push", "-C", web.work, "v1"); code != 0 {
		t.Fatalf("push of a tag: %d %s %s", code, out, errb)
	}
	if code, out, errb := web.gossip("push", "-C", web.work, "main:refs/heads/copy"); code != 0 {
		t.Fatalf("push of what the plugin has: %d %s %s", code, out, errb)
	}
	db.gossip("fetch", "-C", db.work)
	if got := db.git("rev-parse", "refs/gossip/m-web/refs/heads/copy"); got != c2 {
		t.Errorf("db's copy: %s", got)
	}
	if got := db.git("rev-parse", "refs/gossip/m-web/refs/tags/v1^{commit}"); got != c2 {
		t.Errorf("db's tag: %s", got)
	}
	// db's push is db's alone: web does not see it in its own namespace.
	db.commit("b", "from db")
	if code, out, errb := db.gossip("push", "-C", db.work, "HEAD:refs/wip/x"); code != 0 {
		t.Fatalf("db's push: %d %s %s", code, out, errb)
	}
	web.gossip("fetch", "-C", web.work)
	if web.git("for-each-ref", "refs/gossip/m-db/") == "" || web.git("for-each-ref", "refs/gossip/m-web/refs/wip") != "" {
		t.Errorf("web's view of the namespaces: %s", web.git("for-each-ref", "refs/gossip/"))
	}
}

// A thin bundle that the plugin can't use is refused with the sentence that says what to do, and `-full` is what to do.
func TestGossipPushThinThenFull(t *testing.T) {
	p := newMountPlugin(t)
	web := p.machine("web")
	web.setup(t)
	base := web.commit("a", "base")
	// A ref in refs/gossip that the plugin does not have (a stale one): the thin bundle leaves its commits out.
	web.git("update-ref", "refs/gossip/m-other/refs/heads/x", base)
	web.commit("a", "child")
	code, _, errb := web.gossip("push", "-C", web.work, "HEAD:refs/heads/main")
	if code == 0 || !strings.Contains(errb, "full bundle") {
		t.Fatalf("a thin bundle the plugin can't use: %d %s", code, errb)
	}
	if ents, _ := os.ReadDir(web.o.InboxDir); len(ents) != 0 {
		t.Errorf("the refused bundle was left in the inbox: %v", ents)
	}
	if code, out, errb := web.gossip("push", "-C", web.work, "-full", "HEAD:refs/heads/main"); code != 0 {
		t.Fatalf("a full push: %d %s %s", code, out, errb)
	}
}

// What Git's push has that a bundle can't be is refused by name, and so is a ref that is not a machine's to write.
func TestGossipPushRefusesWhatABundleCant(t *testing.T) {
	p := newMountPlugin(t)
	web := p.machine("web")
	web.setup(t)
	web.commit("a", "one")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--tags"}, "--tags"},
		{[]string{"--delete", "main"}, "--delete"},
		{[]string{":refs/heads/main"}, "deletes a ref"},
		{[]string{"HEAD:refs/namespaces/m-db/refs/heads/x"}, "not a place"},
		{[]string{"HEAD:refs/heads/a..b"}, "not a place"},
		{[]string{"HEAD:refs/other/x"}, "not a place"},
		{[]string{"nosuchref"}, "nosuchref"},
		{[]string{"HEAD:refs/heads/x", "main:refs/heads/x"}, "twice"},
	} {
		code, _, errb := web.gossip(append([]string{"push", "-C", web.work}, c.args...)...)
		if code == 0 || !strings.Contains(errb, c.want) {
			t.Errorf("push %v: %d %s, want a refusal that says %q", c.args, code, errb, c.want)
		}
	}
	if ents, _ := os.ReadDir(web.o.InboxDir); len(ents) != 0 {
		t.Errorf("the inbox has %v", ents)
	}
	if got := web.git("for-each-ref", "refs/wei-push/"); got != "" {
		t.Errorf("temporary refs are left: %s", got)
	}
}

// A machine with no inbox is told, and a plugin that is not there is told.
func TestGossipPushWithNoInbox(t *testing.T) {
	p := newMountPlugin(t)
	web := p.machine("web")
	web.setup(t)
	web.commit("a", "one")
	web.o.InboxDir = filepath.Join(p.dir, "nowhere")
	if code, _, errb := web.gossip("push", "-C", web.work, "HEAD:refs/heads/main"); code == 0 || !strings.Contains(errb, "no inbox") {
		t.Errorf("push with no inbox: %d %s", code, errb)
	}
}

// status says which transport it is and whether the repository answers.
func TestGossipStatusInMountMode(t *testing.T) {
	p := newMountPlugin(t)
	web := p.machine("web")
	web.setup(t)
	web.commit("a", "one")
	if code, _, errb := web.gossip("push", "-C", web.work, "HEAD:refs/heads/main"); code != 0 {
		t.Fatal(errb)
	}
	code, out, errb := web.gossip("status")
	if code != 0 || !strings.Contains(out, "transport: mount") || !strings.Contains(out, "reachable: yes (1 refs)") {
		t.Errorf("status: %d %s %s", code, out, errb)
	}
}

// A push in a loop meets the daemon's rate limit on the plugin's calls: it waits and goes on, it does not fail.
func TestGossipPushWaitsWhenTheDaemonSaysTooManyCalls(t *testing.T) {
	was := intakeRetryWait
	intakeRetryWait = 10 * time.Millisecond
	defer func() { intakeRetryWait = was }()
	p := newMountPlugin(t)
	m := p.machine("web")
	m.setup(t)
	m.commit("a.txt", "one")
	p.busy.Store(3)
	code, out, errb := m.gossip("push", "-C", m.work, "HEAD:refs/heads/main")
	if code != 0 || !strings.Contains(out, "pushed HEAD -> refs/heads/main") {
		t.Fatalf("push: %d %q %q", code, out, errb)
	}
}

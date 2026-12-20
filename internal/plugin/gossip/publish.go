package gossip

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/gossipcommit"
)

// The push to a remote (.agents/docs/design/gossip.md, "G5"). The daemon decides whether a push goes (the remote's policy, a person at a card) and tells this
// plugin which commit of which machine goes to which branch of which address. The plugin makes the commits that are pushed (re-signed or squashed), has each
// signed by the daemon (the callback `sign.sshsig`: it holds no key), and runs `git push` through its proxy, where the host adds the remote's credential (it
// holds no token). It never decides, and never takes a name from a guest: the machine, the ref and the branch are the daemon's words, judged again here.

const (
	pushTimeout = 10 * time.Minute
	// maxBatch bounds what a `cat-file --batch` of commits or blobs may print (a push the plugin reads for its card and its signatures).
	maxBatch = 32 << 20
	// maxScanBlob is the biggest file read for secrets; a bigger one is only counted.
	maxScanBlob = 1 << 20
	// emptyTree is the tree of nothing, which Git knows without having it.
	emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

var pushIDRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,40}$`)

// SignFunc has the daemon sign a commit's text for the push of that id (the callback `sign.sshsig`) and returns the armored signature.
type SignFunc func(ctx context.Context, push string, data []byte) ([]byte, error)

// PreviewRequest is the body of `POST /v1/preview`.
type PreviewRequest struct {
	Remote  string `json:"remote"`
	Machine string `json:"machine"`
	// Ref is the machine's ref whole (`refs/heads/x`); To the remote's ref whole (`refs/heads/wei/x`, `refs/tags/v1`).
	Ref string `json:"ref"`
	To  string `json:"to"`
}

// Preview is the answer: what goes, and the trees of the commits that would be signed (the daemon signs only commits made from those).
type Preview struct {
	api.GossipPushPreview
	// Trees are the trees of the commits a push of this ref has (for a squash, the tip's alone is enough, and is among them).
	Trees []string `json:"trees"`
}

// PushRequest is the body of `POST /v1/push`.
type PushRequest struct {
	// ID is the daemon's name of the push: the plugin passes it back when it asks for a signature.
	ID      string `json:"id"`
	Remote  string `json:"remote"`
	URL     string `json:"url"`
	Machine string `json:"machine"`
	Ref     string `json:"ref"`
	To      string `json:"to"`
	// Tip is the commit the ref was at when the person (or the rule) was shown the push: the push is made from it and from nothing else.
	Tip string `json:"tip"`
	// Sign is resign, squash or none.
	Sign      string              `json:"sign"`
	Committer *api.GossipIdentity `json:"committer,omitempty"`
	// Force pushes with a lease: the remote's branch must still be Lease (the tip the preview saw).
	Force bool   `json:"force,omitempty"`
	Lease string `json:"lease,omitempty"`
}

// PushState is the answer of `/v1/push`: a push that is still going says so, and the daemon asks again with `GET /v1/push?id=`.
type PushState struct {
	ID      string    `json:"id"`
	Running bool      `json:"running"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
	Pushed  string    `json:"pushed,omitempty"`
	Signed  int       `json:"signed"`
	At      time.Time `json:"at"`
}

type pushJob struct {
	req   PushRequest
	state PushState
	done  chan struct{}
}

// Publisher reads what a push would carry and makes the push.
type Publisher struct {
	Repo   *Repo
	Net    *NetEnv
	CAFile func() string
	Sign   SignFunc
	// After is called when a push ended with refs changed (the machines' export).
	After func()
	Now   func() time.Time

	mu   sync.Mutex
	jobs map[string]*pushJob
	ctx  context.Context
}

// NewPublisher makes it; ctx ends the pushes that are running.
func NewPublisher(ctx context.Context, repo *Repo) *Publisher {
	return &Publisher{Repo: repo, Now: time.Now, jobs: map[string]*pushJob{}, ctx: ctx}
}

// trackingRef is where the plugin keeps what a remote has at a ref: the same place a fetch puts it (`refs/namespaces/upstream/refs/heads/<remote>/<branch>`).
func trackingRef(remote, to string) string {
	switch {
	case strings.HasPrefix(to, "refs/heads/"):
		return remoteRefs(remote, "heads") + strings.TrimPrefix(to, "refs/heads/")
	case strings.HasPrefix(to, "refs/tags/"):
		return remoteRefs(remote, "tags") + strings.TrimPrefix(to, "refs/tags/")
	}
	return ""
}

// ErrNothing: the remote has everything the ref has.
var ErrNothing = errors.New("the remote has everything this ref has")

// What a push leaves of itself in the repository (so that the next push of a branch goes on from it): when the commits of a machine's ref were re-made (resigned or
// squashed) and sent to a branch of a remote, `refs/wei/pushed/<remote>/<branch>` is the machine's commit that was sent (its old tip), and
// `refs/wei/pushed-as/<remote>/<branch>` the commit the remote has of it. A later push of the branch, while the remote's branch is still where the push left it,
// sends only what the old tip lacks, on top of what the remote has: a rewrite does not make every push after the first a forced one.
func pushedRefs(remote string) string   { return "refs/wei/pushed/" + remote + "/" }
func pushedAsRefs(remote string) string { return "refs/wei/pushed-as/" + remote + "/" }

func sidecar(prefix, to string) string { return prefix + strings.TrimPrefix(to, "refs/") }

// plan is what a push of one ref to one branch is made of.
type plan struct {
	tip       string
	kind      string
	remoteTip string
	// prevOld is the machine's commit that an earlier push sent as remoteTip ("" when there is none: the remote's branch is not where a push of ours left it).
	prevOld string
	ff      bool
	// commits are the commits that go, oldest first (parents before children).
	commits []string
	// boundary are the commits the remote has that the first commits are on (the remote's tip, or for a new branch the nearest commits of the other branches).
	boundary []string
}

// checkPushNames judges what the daemon named, again (it is the daemon's word, and a plugin that is fed a name it did not check is one bug from a ref it
// should not write).
func checkPushNames(remote, machine, ref, to string) error {
	if !ValidRemote(remote) {
		return refuse("remote: not a remote's name")
	}
	if machine != "wei" && !ValidMachine(machine) || machine == api.GossipUpstreamNamespace {
		return refuse("machine: not a machine whose refs are pushed")
	}
	if n, why := api.NormalGossipPushRef(ref); why != "" || n != ref {
		return refuse("ref: %s", orWhy(why, "a whole ref"))
	}
	if CheckRefName(ref) != nil {
		return refuse("ref: not a ref a machine has")
	}
	if n, why := api.NormalGossipPushTo(to); why != "" || n != to {
		return refuse("to: %s", orWhy(why, "a whole ref"))
	}
	return nil
}

func orWhy(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func kindOf(machine, ref string) string {
	switch {
	case machine == "wei":
		return api.GossipKindNotes
	case strings.HasPrefix(ref, "refs/wip/"):
		return api.GossipKindSnapshot
	}
	return api.GossipKindCommits
}

// pushedFrom is the machine's commit that the remote's branch was made from by an earlier push, when the remote's branch is still at the commit that push made.
func (p *Publisher) pushedFrom(ctx context.Context, remote, to, remoteTip string) string {
	as, err := p.Repo.run(ctx, Env{}, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", sidecar(pushedAsRefs(remote), to)+"^{commit}")
	if err != nil || strings.TrimSpace(string(as)) != remoteTip {
		return ""
	}
	old, err := p.Repo.run(ctx, Env{}, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", sidecar(pushedRefs(remote), to)+"^{commit}")
	if id := strings.TrimSpace(string(old)); err == nil && hexRe.MatchString(id) {
		return id
	}
	return ""
}

func (p *Publisher) plan(ctx context.Context, remote, machine, ref, to string) (*plan, error) {
	if err := checkPushNames(remote, machine, ref, to); err != nil {
		return nil, err
	}
	tip, err := p.Repo.resolve(ctx, machine, ref, "")
	if err != nil {
		return nil, err
	}
	pl := &plan{tip: tip, kind: kindOf(machine, ref)}
	if out, err := p.Repo.run(ctx, Env{}, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", trackingRef(remote, to)+"^{commit}"); err == nil {
		if id := strings.TrimSpace(string(out)); hexRe.MatchString(id) {
			pl.remoteTip = id
		}
	}
	pl.ff = true
	var excl []string
	if pl.remoteTip != "" {
		// what the remote has is what an earlier push of this branch made of the machine's commits, when it is still the remote's tip
		pl.prevOld = p.pushedFrom(ctx, remote, to, pl.remoteTip)
		have := pl.remoteTip
		if pl.prevOld != "" {
			have = pl.prevOld
		}
		excl = []string{have}
		if _, err := p.Repo.run(ctx, Env{}, nil, "merge-base", "--is-ancestor", have, tip); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 1 {
				return nil, err
			}
			pl.ff = false
		}
	} else {
		excl = []string{"--glob=" + remoteRefs(remote, "heads") + "*"}
	}
	args := append([]string{"rev-list", "--topo-order", "--reverse", "--boundary", "--max-count=" + strconv.Itoa(api.MaxGossipPushCommits+1), tip, "--not"}, excl...)
	out, err := p.Repo.run(ctx, Env{}, nil, args...)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case hexRe.MatchString(l):
			pl.commits = append(pl.commits, l)
		case strings.HasPrefix(l, "-") && hexRe.MatchString(l[1:]):
			pl.boundary = append(pl.boundary, l[1:])
		}
	}
	if len(pl.commits) > api.MaxGossipPushCommits {
		return nil, refuse("the push has more than %d commits: push the first of them", api.MaxGossipPushCommits)
	}
	if len(pl.commits) == 0 {
		return nil, ErrNothing
	}
	return pl, nil
}

type batchObj struct {
	id, typ string
	data    []byte
}

// catBatch reads objects with `git cat-file --batch`; one that is missing is reported as an error.
func (p *Publisher) catBatch(ctx context.Context, ids []string, max int) ([]batchObj, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, cut, err := p.Repo.runLimited(ctx, Env{Timeout: 2 * time.Minute}, strings.NewReader(strings.Join(ids, "\n")+"\n"), max, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	if cut {
		return nil, fmt.Errorf("what the push holds is more than %d MiB to read", max>>20)
	}
	var objs []batchObj
	br := bufio.NewReader(bytes.NewReader(out))
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == "missing" {
			return nil, fmt.Errorf("the object %s is not in the repository", short(f[0]))
		}
		if len(f) != 3 {
			return nil, errors.New("git cat-file said something unexpected")
		}
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 0 {
			return nil, errors.New("git cat-file said something unexpected")
		}
		buf := make([]byte, n+1)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, errors.New("git cat-file ended early")
		}
		objs = append(objs, batchObj{id: f[0], typ: f[1], data: buf[:n]})
	}
	return objs, nil
}

func (p *Publisher) readCommits(ctx context.Context, ids []string) ([]InCommit, error) {
	objs, err := p.catBatch(ctx, ids, maxBatch)
	if err != nil {
		return nil, err
	}
	if len(objs) != len(ids) {
		return nil, errors.New("git cat-file did not answer for every commit")
	}
	out := make([]InCommit, len(objs))
	for i, o := range objs {
		if o.typ != "commit" || o.id != ids[i] {
			return nil, fmt.Errorf("%s is not a commit", short(ids[i]))
		}
		c, err := gossipcommit.Parse(o.data)
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", short(ids[i]), err)
		}
		out[i] = InCommit{ID: o.id, C: c}
	}
	return out, nil
}

// subjectOf is the first line of a commit's message, cleaned.
func subjectOf(msg []byte) string {
	s := string(msg)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return CleanText(s, 200)
}

// Preview reads what a push of the ref to the branch would carry: the commits, the size, whether it is a fast-forward, and what looks like a secret.
func (p *Publisher) Preview(ctx context.Context, req PreviewRequest) (*Preview, error) {
	pl, err := p.plan(ctx, req.Remote, req.Machine, req.Ref, req.To)
	if err != nil {
		return nil, err
	}
	commits, err := p.readCommits(ctx, pl.commits)
	if err != nil {
		return nil, err
	}
	pv := &Preview{GossipPushPreview: api.GossipPushPreview{Kind: pl.kind, Tip: pl.tip, Base: pl.remoteTip, FastForward: pl.ff, Commits: len(commits),
		List: []api.GossipPushCommit{}, Flags: []api.GossipPushFlag{}}}
	var flags flagSet
	trees := map[string]bool{}
	for i, c := range commits {
		trees[c.C.Tree()] = true
		if i < api.MaxGossipPushList {
			pv.List = append(pv.List, api.GossipPushCommit{Commit: c.ID, Author: CleanText(gossipcommit.NameOf(c.C.Get("author")), 100), Subject: subjectOf(c.C.Message)})
		} else {
			pv.ListTruncated = true
		}
		for _, k := range ScanContent(c.C.Message) {
			flags.add("(message of "+short(c.ID)+")", k)
		}
	}
	for t := range trees {
		pv.Trees = append(pv.Trees, t)
	}
	sort.Strings(pv.Trees)
	// The change against what the remote has: the files and bytes it brings, and what in them looks like a secret.
	base := emptyTree
	switch {
	case pl.prevOld != "":
		base = pl.prevOld
	case pl.remoteTip != "":
		base = pl.remoteTip
	case len(pl.boundary) > 0:
		base = pl.boundary[0]
	}
	if err := p.scanChange(ctx, base, pl.tip, pv, &flags); err != nil {
		return nil, err
	}
	pv.Flags, pv.FlagsTruncated = append(pv.Flags, flags.flags...), flags.extra
	return pv, nil
}

// scanChange reads the files that differ between base and tip: how many, how many bytes the new ones are, and which look like they hold a secret.
func (p *Publisher) scanChange(ctx context.Context, base, tip string, pv *Preview, flags *flagSet) error {
	out, cut, err := p.Repo.runLimited(ctx, Env{Timeout: 2 * time.Minute}, nil, 16<<20, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--no-commit-id", "--no-ext-diff", "--end-of-options", base, tip)
	if err != nil {
		return err
	}
	if cut {
		return refuse("the push changes more files than can be read (%d at most)", api.MaxGossipPushFiles)
	}
	type file struct{ path, id string }
	var files []file
	parts := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		if len(meta) != 5 {
			continue
		}
		path := parts[i+1]
		pv.Files++
		if pv.Files > api.MaxGossipPushFiles {
			return refuse("the push changes more than %d files: push it in parts", api.MaxGossipPushFiles)
		}
		if meta[4][0] == 'D' || meta[1] == "160000" || meta[1] == "000000" {
			continue // (gone, or a submodule's commit: nothing here to read)
		}
		if SecretFileName(path) {
			flags.add(path, FlagSecretFile)
		}
		files = append(files, file{path, meta[3]})
	}
	if len(files) == 0 {
		return nil
	}
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.id
	}
	// The sizes first (a cheap read), then the contents of what is small, to the budget.
	sizes, _, err := p.Repo.runLimited(ctx, Env{Timeout: 2 * time.Minute}, strings.NewReader(strings.Join(ids, "\n")+"\n"), 8<<20, "cat-file", "--batch-check")
	if err != nil {
		return err
	}
	size := map[string]int64{}
	for _, l := range strings.Split(string(sizes), "\n") {
		f := strings.Fields(l)
		if len(f) == 3 && f[1] == "blob" {
			n, _ := strconv.ParseInt(f[2], 10, 64)
			size[f[0]] = n
		}
	}
	var read []string
	var budget int64
	seen := map[string]bool{}
	for _, f := range files {
		pv.Bytes += size[f.id]
		if seen[f.id] || size[f.id] == 0 || size[f.id] > maxScanBlob || budget+size[f.id] > maxBatch-1<<20 {
			continue
		}
		seen[f.id] = true
		budget += size[f.id]
		read = append(read, f.id)
	}
	objs, err := p.catBatch(ctx, read, maxBatch)
	if err != nil {
		return err
	}
	kinds := map[string][]string{}
	for _, o := range objs {
		kinds[o.id] = ScanContent(o.data)
	}
	for _, f := range files {
		for _, k := range kinds[f.id] {
			flags.add(f.path, k)
		}
	}
	return nil
}

// ---- the push ----

// Start starts the push, or joins the one of that id; it waits for it for a little and returns its state.
func (p *Publisher) Start(req PushRequest) (PushState, *FetchError) {
	if !pushIDRe.MatchString(req.ID) {
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "id: is letters, digits and _ (at most 40)"}
	}
	if err := checkPushNames(req.Remote, req.Machine, req.Ref, req.To); err != nil {
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: err.Error()}
	}
	if _, _, _, why := api.ParseGossipRemoteURL(req.URL); why != "" {
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "url: " + why}
	}
	if !hexRe.MatchString(req.Tip) {
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "tip: is a commit's id"}
	}
	switch req.Sign {
	case api.GossipSignResign, api.GossipSignSquash:
		if req.Committer == nil || gossipcommit.ValidIdentity(gossipcommit.Identity{Name: req.Committer.Name, Email: req.Committer.Email}) != "" {
			return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "committer: the commits go out as somebody"}
		}
		if p.Sign == nil {
			return PushState{}, &FetchError{Code: http.StatusServiceUnavailable, Msg: "the plugin has no way to have a commit signed (its callback socket is not set)"}
		}
	case api.GossipSignNone:
	default:
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "sign: is resign, squash or none"}
	}
	if req.Force && !hexRe.MatchString(req.Lease) {
		return PushState{}, &FetchError{Code: http.StatusBadRequest, Msg: "lease: a forced push is on the tip the remote was seen at"}
	}
	if p.Net == nil || p.Net.Proxy == "" {
		return PushState{}, &FetchError{Code: http.StatusServiceUnavailable, Msg: "the plugin has no way out: its proxy is not set (the egress of the plugin is not attached)"}
	}
	p.mu.Lock()
	for _, j := range p.jobs {
		if j.state.Running && j.req.Remote == req.Remote && j.req.ID != req.ID {
			p.mu.Unlock()
			return PushState{}, &FetchError{Code: http.StatusConflict, Msg: "another push to this remote is still going"}
		}
	}
	j := p.jobs[req.ID]
	if j == nil {
		if len(p.jobs) > 64 {
			for id, o := range p.jobs {
				if !o.state.Running && p.Now().Sub(o.state.At) > fetchKeep {
					delete(p.jobs, id)
				}
			}
		}
		j = &pushJob{req: req, state: PushState{ID: req.ID, Running: true}, done: make(chan struct{})}
		p.jobs[req.ID] = j
		go p.run(j)
	}
	done := j.done
	p.mu.Unlock()
	select {
	case <-done:
	case <-time.After(fetchWait):
	case <-p.ctx.Done():
	}
	return p.State(req.ID), nil
}

// State is the state of a push ("running: false, at: zero" when the plugin knows none of that id).
func (p *Publisher) State(id string) PushState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if j := p.jobs[id]; j != nil {
		return j.state
	}
	return PushState{ID: id}
}

func (p *Publisher) run(j *pushJob) {
	ctx, cancel := context.WithTimeout(p.ctx, pushTimeout)
	defer cancel()
	pushed, signed, err := p.push(ctx, j.req)
	p.mu.Lock()
	j.state.Running, j.state.At, j.state.Signed = false, p.Now().UTC(), signed
	if err != nil {
		j.state.Error = CleanText(err.Error(), 300)
	} else {
		j.state.OK, j.state.Pushed = true, pushed
	}
	close(j.done)
	p.mu.Unlock()
	if err == nil && p.After != nil {
		p.After()
	}
}

// push makes the commits and sends them. It returns the commit the remote's branch is at, and how many commits it had signed.
func (p *Publisher) push(ctx context.Context, req PushRequest) (string, int, error) {
	pl, err := p.plan(ctx, req.Remote, req.Machine, req.Ref, req.To)
	if err != nil {
		return "", 0, err
	}
	if pl.tip != req.Tip {
		return "", 0, errors.New("the ref moved since the push was shown: it is not sent; ask again")
	}
	if !pl.ff && !req.Force {
		return "", 0, errors.New("the remote's branch has commits the ref lacks: it is not a fast-forward, and a forced push was not asked for")
	}
	if req.Force && pl.remoteTip != req.Lease {
		return "", 0, errors.New("the remote's branch is not where the forced push was shown it: it is not sent; ask again")
	}
	send := pl.tip
	signed := 0
	if req.Sign != api.GossipSignNone {
		id := gossipcommit.Identity{Name: req.Committer.Name, Email: req.Committer.Email}
		unix := p.Now().Unix()
		sign := func(unsigned []byte) ([]byte, error) {
			signed++
			return p.Sign(ctx, req.ID, unsigned)
		}
		commits, err := p.readCommits(ctx, pl.commits)
		if err != nil {
			return "", signed, err
		}
		var made []Rewritten
		switch req.Sign {
		case api.GossipSignResign:
			var outside map[string]string
			if pl.prevOld != "" {
				outside = map[string]string{pl.prevOld: pl.remoteTip}
			}
			made, err = Resign(commits, outside, id, unix, sign)
		case api.GossipSignSquash:
			if !pl.ff {
				return "", 0, errors.New("a squash goes on top of what the remote has: this push rewrites it, so it is a resign or none")
			}
			parent := pl.remoteTip
			if parent == "" && len(pl.boundary) > 0 {
				parent = pl.boundary[0]
			}
			sums := make([]SquashSummary, len(commits))
			for i, c := range commits {
				sums[i] = SquashSummary{Subject: subjectOf(c.C.Message), Author: CleanText(gossipcommit.NameOf(c.C.Get("author")), 100)}
			}
			var one Rewritten
			one, err = Squash(commits[len(commits)-1].C.Tree(), parent, id, unix, SquashMessage(req.Machine, req.Ref, sums), sign)
			made = []Rewritten{one}
		}
		if err != nil {
			return "", signed, err
		}
		for _, m := range made {
			if err := p.writeCommit(ctx, m); err != nil {
				return "", signed, err
			}
		}
		send = made[len(made)-1].New
	}
	hold := "refs/wei/push/" + req.ID
	if _, err := p.Repo.run(ctx, Env{}, nil, "update-ref", hold, send); err != nil {
		return "", signed, err
	}
	defer func() { _, _ = p.Repo.run(context.WithoutCancel(ctx), Env{}, nil, "update-ref", "-d", hold) }()
	if err := p.gitPush(ctx, req, send); err != nil {
		return "", signed, err
	}
	// The remote has it: the branch in the upstream's namespace is where the machines see it, and the next push of the branch goes on from here.
	if t := trackingRef(req.Remote, req.To); t != "" {
		if _, err := p.Repo.run(ctx, Env{}, nil, "update-ref", t, send); err != nil {
			return send, signed, fmt.Errorf("the remote has it, and the repository's own record of it was not updated: %w", err)
		}
	}
	old, as := sidecar(pushedRefs(req.Remote), req.To), sidecar(pushedAsRefs(req.Remote), req.To)
	if req.Sign != api.GossipSignNone && send != pl.tip {
		for _, u := range [][]string{{old, pl.tip}, {as, send}} {
			if _, err := p.Repo.run(ctx, Env{}, nil, "update-ref", u[0], u[1]); err != nil {
				return send, signed, fmt.Errorf("the remote has it, and the repository's record of what was sent was not updated: %w", err)
			}
		}
	} else {
		for _, r := range []string{old, as} {
			_, _ = p.Repo.run(ctx, Env{}, nil, "update-ref", "-d", r)
		}
	}
	return send, signed, nil
}

// writeCommit stores a commit that was made, and checks that Git gave it the id that the rewrite computed.
func (p *Publisher) writeCommit(ctx context.Context, m Rewritten) error {
	out, err := p.Repo.run(ctx, Env{}, bytes.NewReader(m.Raw), "hash-object", "-t", "commit", "-w", "--stdin")
	if err != nil {
		return fmt.Errorf("git hash-object: %w", err)
	}
	if got := strings.TrimSpace(string(out)); got != m.New {
		return fmt.Errorf("git made the commit %s, and %s was expected", short(got), short(m.New))
	}
	return nil
}

func (p *Publisher) gitPush(ctx context.Context, req PushRequest, send string) error {
	net := *p.Net
	if p.CAFile != nil && net.CAFile == "" {
		net.CAFile = p.CAFile()
	}
	args := []string{"push", "--quiet", "--no-verify", "--no-recurse-submodules", "--atomic"}
	if req.Force {
		args = append(args, "--force-with-lease="+req.To+":"+req.Lease)
	}
	args = append(args, "--", req.URL, send+":"+req.To)
	if out, err := p.Repo.run(ctx, Env{Net: &net, Timeout: pushTimeout}, nil, args...); err != nil {
		return fmt.Errorf("git push: %w%s", err, tail(out))
	}
	return nil
}

// ---- the endpoints ----

// publishHandler answers /v1/preview (POST) and /v1/push (POST: start or join, GET: the state).
func (h *handler) publishHandler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Wei-Caller") != api.PluginCallerDaemon {
		fail(w, http.StatusForbidden, "only the daemon asks for a push")
		return
	}
	if h.publisher == nil {
		fail(w, http.StatusServiceUnavailable, "this plugin cannot push")
		return
	}
	switch {
	case r.URL.Path == "/v1/preview" && r.Method == http.MethodPost:
		var req PreviewRequest
		if !readJSON(w, r, &req, 4<<10, "the request is {remote, machine, ref, to}") {
			return
		}
		pv, err := h.publisher.Preview(r.Context(), req)
		var pe *ErrPush
		switch {
		case errors.Is(err, ErrNothing):
			fail(w, http.StatusConflict, err.Error())
		case errors.Is(err, ErrNoRef):
			fail(w, http.StatusNotFound, "no such ref in that machine's namespace")
		case errors.As(err, &pe):
			fail(w, http.StatusBadRequest, pe.Why)
		case err != nil:
			fail(w, http.StatusInternalServerError, CleanText(err.Error(), 300))
		default:
			writeJSON(w, http.StatusOK, pv)
		}
	case r.URL.Path == "/v1/push" && r.Method == http.MethodGet:
		id := r.URL.Query().Get("id")
		if !pushIDRe.MatchString(id) {
			fail(w, http.StatusBadRequest, "id: is letters, digits and _")
			return
		}
		writeJSON(w, http.StatusOK, h.publisher.State(id))
	case r.URL.Path == "/v1/push" && r.Method == http.MethodPost:
		var req PushRequest
		if !readJSON(w, r, &req, 8<<10, "the request is {id, remote, url, machine, ref, to, tip, sign, committer, force, lease}") {
			return
		}
		st, ferr := h.publisher.Start(req)
		if ferr != nil {
			fail(w, ferr.Code, ferr.Msg)
			return
		}
		writeJSON(w, http.StatusOK, st)
	default:
		fail(w, http.StatusMethodNotAllowed, "a preview and a push are POSTs, and a push's state a GET")
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any, limit int64, what string) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, what)
		return false
	}
	return true
}

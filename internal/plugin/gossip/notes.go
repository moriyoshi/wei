package gossip

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The notes (docs/gossip.md, "Gathering and notes"). Each machine's agent snapshots its notes sources onto refs of the machine's own namespace:
// `refs/wip/notes/<source>`, where a source is `<tree>/<note>` (a note found by name in a working tree: memory/, CLAUDE.md, AGENTS.md) or the name of a
// source the spec names; and the same under `refs/wip/private-notes/` for a source that is private. The plugin composes ONE orphan-shaped branch from
// them, `wei/notes`, kept in the namespace `wei` at `refs/heads/notes`: a tree with a folder per machine and, in it, one per source,
//
//	<machine>/<source>/<the files of the source's snapshot>
//
// whose parent is the previous `wei/notes` and whose message lists the commit of each source it was made from. Two machines never share a folder, so
// there is no merge and no conflict; each source's own history stays on its own ref. It is built with plumbing (`read-tree --prefix`, `write-tree`,
// `commit-tree`) in a temporary index, never in a checked-out tree, and a composition of what is already composed makes no commit (the tree is the same).
//
// A private source is kept where it is and is shown to no other machine: it is left out of the composition, hidden from `/all.git` and from the export
// by its prefix, and a machine's own `status`, `log` and `diff` are the only ones of a machine that name it. If a source is both (the person marked it
// private after it had been gathered), the private one wins and the public ref is removed, so that a flag set late hides what is there.

// noteRefRe reads a ref of a machine's namespace that is a notes source; the groups are the namespace, the kind and the source.
var noteRefRe = regexp.MustCompile(`^refs/namespaces/(m-[A-Za-z0-9][A-Za-z0-9_.-]{0,62})/refs/wip/(notes|private-notes)/(.+)$`)

// noteComponentRe is a part of a source's name: a letter or digit, then letters, digits and . _ - (so `CLAUDE.md`).
var noteComponentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// MaxNoteSources bounds how many sources a composition takes (the rest are skipped, said in the answer).
const MaxNoteSources = 2048

// NoteRef is a notes ref of a machine as it is in the repository.
type NoteRef struct {
	Machine, Source, Commit string
	Private                 bool
}

// SourceOK says why a source's name can't be a place in `wei/notes`: one or two parts, each a plain name.
func SourceOK(source string) error {
	parts := strings.Split(source, "/")
	if len(parts) > 2 {
		return errors.New("has more than two parts")
	}
	for _, p := range parts {
		switch {
		case !noteComponentRe.MatchString(p):
			return fmt.Errorf("has the part %q, which is not a name (letters, digits, . _ -)", clip(p))
		case strings.Contains(p, ".."), strings.HasSuffix(p, ".lock"), strings.EqualFold(p, ".git"):
			return fmt.Errorf("has the part %q, which Git would not take", clip(p))
		}
	}
	return nil
}

// Plan decides what a composition is made of: the public sources, sorted, each once, with no source inside another's folder. A private source is not in
// it; a source that is both has the private one win (the public ref is in Stale, to be removed). Skipped says what was left out and why.
type Plan struct {
	Entries []NoteRef
	Stale   []NoteRef
	Skipped []string
}

// PlanNotes is the pure part of the composition.
func PlanNotes(refs []NoteRef) Plan {
	var p Plan
	private := map[string]bool{}
	for _, r := range refs {
		if r.Private {
			private[r.Machine+"\x00"+r.Source] = true
		}
	}
	sorted := append([]NoteRef(nil), refs...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Machine != b.Machine {
			return a.Machine < b.Machine
		}
		return a.Source < b.Source
	})
	taken := map[string]bool{} // machine/source folders in use
	for _, r := range sorted {
		if r.Private {
			continue
		}
		label := r.Machine + "/" + r.Source
		if private[r.Machine+"\x00"+r.Source] {
			p.Stale = append(p.Stale, r)
			continue
		}
		if !ValidMachine(r.Machine) {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s: not the name of a machine", clip(label)))
			continue
		}
		if err := SourceOK(r.Source); err != nil {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s: the source's name %v", clip(label), err))
			continue
		}
		if !hexRe.MatchString(r.Commit) {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s: not a commit", clip(label)))
			continue
		}
		if len(p.Entries) >= MaxNoteSources {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s: more than %d sources", clip(label), MaxNoteSources))
			continue
		}
		// `a` and `a/b` can't both be folders of the tree: the first (in order) stays.
		clash := taken[label]
		if i := strings.IndexByte(r.Source, '/'); i >= 0 {
			clash = clash || taken[r.Machine+"/"+r.Source[:i]]
		}
		for k := range taken {
			if strings.HasPrefix(k, label+"/") {
				clash = true
			}
		}
		if clash {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s: its folder is inside (or is) the folder of another source", clip(label)))
			continue
		}
		taken[label] = true
		p.Entries = append(p.Entries, r)
	}
	return p
}

// NotesMessage is the message of a composition: what it was made of.
func NotesMessage(entries []NoteRef) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Compose notes from %d sources\n\n", len(entries))
	for i, e := range entries {
		if i == 200 {
			fmt.Fprintf(&b, "... and %d more\n", len(entries)-i)
			break
		}
		fmt.Fprintf(&b, "%s/%s: %s\n", e.Machine, e.Source, e.Commit)
	}
	return b.String()
}

// MachineOfNamespace is the machine's name of a namespace (`m-web` is `web`).
func MachineOfNamespace(ns string) string { return strings.TrimPrefix(ns, api.GossipNamespacePrefix) }

// NoteRefs lists the notes refs of every machine's namespace. truncated says there were more than the bound (a hostile machine can make refs).
func (r *Repo) NoteRefs(ctx context.Context) (refs []NoteRef, truncated bool, err error) {
	out, cut, err := r.runLimited(ctx, Env{}, nil, 4<<20, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(objecttype)", "refs/namespaces/")
	if err != nil {
		return nil, false, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.SplitN(line, "\x00", 3)
		if len(f) != 3 || f[2] != "commit" {
			continue
		}
		m := noteRefRe.FindStringSubmatch(f[0])
		if m == nil {
			continue
		}
		refs = append(refs, NoteRef{Machine: MachineOfNamespace(m[1]), Source: m[3], Commit: f[1], Private: m[2] == "private-notes"})
		if len(refs) > 4*MaxNoteSources {
			return refs, true, nil
		}
	}
	return refs, cut, nil
}

// Namespaces lists the namespaces that have refs (`m-web`, `upstream`, `wei`), sorted.
func (r *Repo) Namespaces(ctx context.Context) ([]string, error) {
	out, _, err := r.runLimited(ctx, Env{}, nil, 8<<20, "for-each-ref", "--format=%(refname)", "refs/namespaces/")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ns []string
	for _, l := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(l, "refs/namespaces/")
		if !ok {
			continue
		}
		n, _, _ := strings.Cut(rest, "/")
		if n != "" && !seen[n] {
			seen[n] = true
			ns = append(ns, n)
		}
	}
	sort.Strings(ns)
	return ns, nil
}

// PrivateHides are the ref prefixes that `/all.git` hides: the private notes of each machine that has any. (A ref prefix per namespace, since Git's
// hideRefs knows prefixes and not patterns.) An error is the caller's reason to answer 503: it never serves a repository that could not say what to hide.
func (r *Repo) PrivateHides(ctx context.Context) ([]string, error) {
	out, _, err := r.runLimited(ctx, Env{}, nil, 8<<20, "for-each-ref", "--format=%(refname)", "refs/namespaces/*/refs/wip/private-notes/**")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var hides []string
	for _, l := range strings.Split(string(out), "\n") {
		m := noteRefRe.FindStringSubmatch(l)
		if m == nil || m[2] != "private-notes" {
			continue
		}
		p := "refs/namespaces/" + m[1] + "/refs/wip/private-notes/"
		if !seen[p] {
			seen[p] = true
			hides = append(hides, p)
		}
	}
	if len(hides) > 2048 {
		return nil, errors.New("too many namespaces have private notes to hide them one by one")
	}
	sort.Strings(hides)
	return hides, nil
}

// notesRef is where `wei/notes` is kept in the repository.
const notesRef = "refs/namespaces/" + api.GossipNotesNamespace + "/" + api.GossipNotesBranch

// Composer composes `wei/notes`. One composition runs at a time; Kick asks for one soon, and Compose makes one now.
type Composer struct {
	Repo *Repo
	Log  interface{ Printf(string, ...any) }
	// Debounce is how long a kick waits for more of them (300 ms when zero).
	Debounce time.Duration
	// Now is the clock of the commit's dates (time.Now when nil).
	Now func() time.Time

	mu   sync.Mutex
	kick chan struct{}
}

// NewComposer makes the value.
func NewComposer(repo *Repo) *Composer { return &Composer{Repo: repo, kick: make(chan struct{}, 1)} }

// Kick asks for a composition soon (a push or an intake that may have brought notes).
func (c *Composer) Kick() {
	if c == nil {
		return
	}
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// Run is the loop that composes after a kick, until ctx ends.
func (c *Composer) Run(ctx context.Context) {
	if c == nil {
		return
	}
	d := c.Debounce
	if d == 0 {
		d = 300 * time.Millisecond
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.kick:
		}
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return
		}
		if _, err := c.Compose(ctx); err != nil && ctx.Err() == nil && c.Log != nil {
			c.Log.Printf("wei/notes was not composed: %s", CleanText(err.Error(), 300))
		}
	}
}

// Compose makes `wei/notes` from the notes refs there are now: a new commit when the tree differs from the last one's, else nothing is written.
func (c *Composer) Compose(ctx context.Context) (api.GossipNotesResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.Repo
	res := api.GossipNotesResult{Sources: []api.GossipNotesSource{}}
	refs, cut, err := r.NoteRefs(ctx)
	if err != nil {
		return res, err
	}
	plan := PlanNotes(refs)
	res.Skipped = plan.Skipped
	if cut {
		res.Skipped = append(res.Skipped, fmt.Sprintf("more than %d notes refs: the rest are not read", 4*MaxNoteSources))
	}
	// A flag set late: the public ref of a source that is private is removed, so that nothing keeps showing what was hidden.
	for _, s := range plan.Stale {
		ref := "refs/namespaces/" + NamespaceOf(s.Machine) + "/refs/wip/notes/" + s.Source
		if _, err := r.run(ctx, Env{}, nil, "update-ref", "-d", ref, s.Commit); err != nil && c.Log != nil {
			c.Log.Printf("the public copy of a private source was not removed: %s", CleanText(err.Error(), 200))
		}
	}
	for _, e := range plan.Entries {
		res.Sources = append(res.Sources, api.GossipNotesSource{Machine: e.Machine, Source: e.Source, Commit: e.Commit})
	}
	prev := ""
	if out, err := r.run(ctx, Env{}, nil, "rev-parse", "-q", "--verify", notesRef+"^{commit}"); err == nil {
		prev = strings.TrimSpace(string(out))
	}
	if len(plan.Entries) == 0 && prev == "" {
		return res, nil
	}
	index := filepath.Join(r.dir, "notes-index")
	defer os.Remove(index)
	// (`read-tree --prefix` wants a work tree to be named; nothing is ever written to it: no `-u`.)
	work := filepath.Join(r.dir, "notes-work")
	_ = os.MkdirAll(work, 0o700)
	e := Env{Index: index, Work: work, Timeout: 2 * time.Minute}
	entries := plan.Entries
build:
	for {
		_ = os.Remove(index)
		if _, err := r.run(ctx, e, nil, "read-tree", "--empty"); err != nil {
			return res, fmt.Errorf("read-tree: %w", err)
		}
		for _, en := range entries {
			if _, err := r.run(ctx, e, nil, "read-tree", "--prefix="+en.Machine+"/"+en.Source+"/", en.Commit+"^{tree}"); err != nil {
				// A source that Git can't read (its objects are gone, its tree is not one): left out, the others are composed.
				res.Skipped = append(res.Skipped, fmt.Sprintf("%s/%s: %s", clip(en.Machine), clip(en.Source), CleanText(err.Error(), 120)))
				res.Sources = dropSource(res.Sources, en)
				entries = dropEntry(entries, en)
				continue build
			}
		}
		break
	}
	return c.finish(ctx, res, entries, prev, e)
}

func dropSource(s []api.GossipNotesSource, e NoteRef) []api.GossipNotesSource {
	out := s[:0:0]
	for _, x := range s {
		if x.Machine != e.Machine || x.Source != e.Source {
			out = append(out, x)
		}
	}
	return out
}

func dropEntry(s []NoteRef, e NoteRef) []NoteRef {
	out := s[:0:0]
	for _, x := range s {
		if x.Machine != e.Machine || x.Source != e.Source {
			out = append(out, x)
		}
	}
	return out
}

func (c *Composer) finish(ctx context.Context, res api.GossipNotesResult, entries []NoteRef, prev string, e Env) (api.GossipNotesResult, error) {
	r := c.Repo
	out, err := r.run(ctx, e, nil, "write-tree")
	if err != nil {
		return res, fmt.Errorf("write-tree: %w", err)
	}
	tree := strings.TrimSpace(string(out))
	if prev != "" {
		if po, err := r.run(ctx, Env{}, nil, "rev-parse", "--verify", prev+"^{tree}"); err == nil && strings.TrimSpace(string(po)) == tree {
			res.Commit = prev
			return res, nil
		}
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	ce := Env{Timeout: time.Minute, Extra: []string{
		"GIT_AUTHOR_NAME=wei gossip", "GIT_AUTHOR_EMAIL=gossip@wei.invalid", "GIT_COMMITTER_NAME=wei gossip", "GIT_COMMITTER_EMAIL=gossip@wei.invalid",
		"GIT_AUTHOR_DATE=" + fmt.Sprint(now().Unix()) + " +0000", "GIT_COMMITTER_DATE=" + fmt.Sprint(now().Unix()) + " +0000"}}
	args := []string{"commit-tree", tree, "-m", NotesMessage(entries)}
	if prev != "" {
		args = []string{"commit-tree", tree, "-p", prev, "-m", NotesMessage(entries)}
	}
	co, err := r.run(ctx, ce, nil, args...)
	if err != nil {
		return res, fmt.Errorf("commit-tree: %w", err)
	}
	commit := strings.TrimSpace(string(co))
	ua := []string{"update-ref", notesRef, commit}
	if prev != "" {
		ua = append(ua, prev)
	} else {
		ua = append(ua, strings.Repeat("0", 40))
	}
	if _, err := r.run(ctx, Env{}, nil, ua...); err != nil {
		return res, fmt.Errorf("update-ref: %w", err)
	}
	res.Commit, res.Changed = commit, true
	return res, nil
}

// ---- the daemon's word on a machine's gathering ----

// MachineConfigFunc asks the daemon what a machine's spec says of gathering.
type MachineConfigFunc func(ctx context.Context, machine string) (api.GossipMachineConfig, error)

// CallbackMachineConfig asks the daemon, through the callback socket, for a machine's gather settings (the callback gossip.machine-config).
func CallbackMachineConfig(socket string) MachineConfigFunc {
	return func(ctx context.Context, machine string) (api.GossipMachineConfig, error) {
		var res api.GossipMachineConfig
		if socket == "" {
			return res, errors.New("the plugin has no callback socket")
		}
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://daemon/v1/gossip/machine-config?machine="+url.QueryEscape(machine), nil)
		if err != nil {
			return res, err
		}
		c := &http.Client{Transport: tr, Timeout: 20 * time.Second}
		resp, err := c.Do(req)
		if err != nil {
			return res, fmt.Errorf("the daemon did not answer: %w", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		if resp.StatusCode != 200 {
			var e struct{ Error string }
			_ = json.Unmarshal(b, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("the daemon answered %d", resp.StatusCode)
			}
			return res, errors.New(e.Error)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&res); err != nil {
			return res, fmt.Errorf("the daemon's answer can't be read: %w", err)
		}
		return res, nil
	}
}

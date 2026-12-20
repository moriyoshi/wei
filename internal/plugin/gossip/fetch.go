package gossip

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// A remote's fetch (.agents/docs/design/gossip.md, "G4"): the daemon says which remote and which address, and the plugin runs Git through its proxy
// into the `upstream` namespace: the refs of the remote `origin` are `refs/namespaces/upstream/refs/heads/origin/<branch>` (and `.../refs/tags/origin/<tag>`),
// which the machines see as `refs/gossip/upstream/...`. The plugin holds no credential: the daemon's egress rule for the remote's host adds the header on
// the way out, on a connection the host inspects. The daemon alone asks (the manifest's `callers`), and the plugin judges the address again.

const (
	// fetchTimeout is how long a fetch may take (a big repository over a slow link is minutes; a call is not that long, so the daemon asks again for the state).
	fetchTimeout = 10 * time.Minute
	// fetchWait is how long a request waits for a fetch before it says it is still running.
	fetchWait = 20 * time.Second
	// fetchKeep is how long the plugin keeps the outcome of a fetch for the daemon to read.
	fetchKeep = 10 * time.Minute
)

var remoteNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// ValidRemote says whether a name is one a remote's refs can be made of (the daemon's word, judged again here).
func ValidRemote(n string) bool { return remoteNameRe.MatchString(n) && !api.GossipRemoteNameTaken(n) }

// FetchRequest is the body of `POST /v1/fetch`.
type FetchRequest struct {
	Remote string `json:"remote"`
	URL    string `json:"url"`
}

// FetchState is the answer of `/v1/fetch`: a fetch that is still going says so, and the daemon asks again with `GET /v1/fetch?remote=`.
type FetchState struct {
	Remote  string    `json:"remote"`
	Running bool      `json:"running"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
	Refs    int       `json:"refs"`
	At      time.Time `json:"at"`
}

type fetchJob struct {
	url   string
	state FetchState
	done  chan struct{}
}

// Fetcher runs the fetches of one repository: one at a time for a remote.
type Fetcher struct {
	Repo *Repo
	// Net is what the Git process gets for its way out (nil: the plugin has none, and a fetch says so).
	Net *NetEnv
	// CAFile is read for each fetch (the file the fake engine's host signs with is known once the guest is attached).
	CAFile func() string
	// After is called when a fetch ended with refs changed (the machines' export).
	After func()
	// Now is the clock (a test's).
	Now func() time.Time

	mu   sync.Mutex
	jobs map[string]*fetchJob
	ctx  context.Context
}

// NewFetcher makes the fetcher; ctx ends the fetches that are running.
func NewFetcher(ctx context.Context, repo *Repo) *Fetcher {
	return &Fetcher{Repo: repo, Now: time.Now, jobs: map[string]*fetchJob{}, ctx: ctx}
}

// NamespacePrefix is where a remote's refs of one kind are in the repository.
func remoteRefs(remote, kind string) string {
	return "refs/namespaces/" + api.GossipUpstreamNamespace + "/refs/" + kind + "/" + remote + "/"
}

// Start starts a fetch of remote from url, or joins the one that is going; it waits for it for a little and returns its state.
func (f *Fetcher) Start(remote, url string) (FetchState, *FetchError) {
	if !ValidRemote(remote) {
		return FetchState{}, &FetchError{Code: http.StatusBadRequest, Msg: "the name of the remote is letters, digits, - and _ (at most 32), and not one that is a namespace of its own"}
	}
	if _, _, _, why := api.ParseGossipRemoteURL(url); why != "" {
		return FetchState{}, &FetchError{Code: http.StatusBadRequest, Msg: "url: " + why}
	}
	if f.Net == nil || f.Net.Proxy == "" {
		return FetchState{}, &FetchError{Code: http.StatusServiceUnavailable, Msg: "the plugin has no way out: its proxy is not set (the egress of the plugin is not attached)"}
	}
	f.mu.Lock()
	j := f.jobs[remote]
	if j != nil && j.state.Running && j.url != url {
		f.mu.Unlock()
		return FetchState{}, &FetchError{Code: http.StatusConflict, Msg: "a fetch of this remote from another address is still going"}
	}
	if j == nil || !j.state.Running {
		j = &fetchJob{url: url, state: FetchState{Remote: remote, Running: true}, done: make(chan struct{})}
		f.jobs[remote] = j
		go f.run(remote, j)
	}
	done := j.done
	f.mu.Unlock()
	select {
	case <-done:
	case <-time.After(fetchWait):
	case <-f.ctx.Done():
	}
	return f.State(remote), nil
}

// State is the state of the last fetch of a remote ("running: false, at: zero" when there is none).
func (f *Fetcher) State(remote string) FetchState {
	f.mu.Lock()
	defer f.mu.Unlock()
	if j := f.jobs[remote]; j != nil {
		if !j.state.Running && f.Now().Sub(j.state.At) > fetchKeep {
			delete(f.jobs, remote)
		} else {
			return j.state
		}
	}
	return FetchState{Remote: remote}
}

// FetchError is a refusal with the status to answer.
type FetchError struct {
	Code int
	Msg  string
}

func (e *FetchError) Error() string { return e.Msg }

func (f *Fetcher) run(remote string, j *fetchJob) {
	ctx, cancel := context.WithTimeout(f.ctx, fetchTimeout)
	defer cancel()
	n, err := f.fetch(ctx, remote, j.url)
	f.mu.Lock()
	j.state.Running, j.state.At, j.state.Refs = false, f.Now().UTC(), n
	if err != nil {
		j.state.Error = CleanText(err.Error(), 300)
	} else {
		j.state.OK = true
	}
	close(j.done)
	f.mu.Unlock()
	if err == nil && f.After != nil {
		f.After()
	}
}

// fetch runs Git and returns how many refs the remote has in the repository after it.
func (f *Fetcher) fetch(ctx context.Context, remote, url string) (int, error) {
	net := *f.Net
	if f.CAFile != nil && net.CAFile == "" {
		net.CAFile = f.CAFile()
	}
	heads, tags := remoteRefs(remote, "heads"), remoteRefs(remote, "tags")
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--prune", "--", url,
		"+refs/heads/*:" + heads + "*", "+refs/tags/*:" + tags + "*"}
	if out, err := f.Repo.run(ctx, Env{Net: &net, Timeout: fetchTimeout}, nil, args...); err != nil {
		return 0, fmt.Errorf("git fetch: %w%s", err, tail(out))
	}
	n, err := f.count(ctx, remote)
	if err != nil {
		return 0, err
	}
	if n > api.MaxGossipRemoteRefs {
		// More than the repository keeps for one remote: what came is not kept (a remote with a million refs is not a thing a person meant to bring in).
		_ = f.deleteRefs(ctx, remote)
		return 0, fmt.Errorf("the remote has %d refs, and a remote's are kept up to %d: nothing of it was kept", n, api.MaxGossipRemoteRefs)
	}
	return n, nil
}

func tail(out []byte) string {
	if s := firstLine(out); s != "" {
		return ": " + s
	}
	return ""
}

func (f *Fetcher) count(ctx context.Context, remote string) (int, error) {
	out, err := f.Repo.run(ctx, Env{}, nil, "for-each-ref", "--format=%(refname)", remoteRefs(remote, "heads"), remoteRefs(remote, "tags"))
	if err != nil {
		return 0, err
	}
	return len(strings.Fields(string(out))), nil
}

// deleteRefs removes the refs of a remote.
func (f *Fetcher) deleteRefs(ctx context.Context, remote string) error {
	out, err := f.Repo.run(ctx, Env{}, nil, "for-each-ref", "--format=delete %(refname)", remoteRefs(remote, "heads"), remoteRefs(remote, "tags"))
	if err != nil || len(out) == 0 {
		return err
	}
	_, err = f.Repo.run(ctx, Env{}, strings.NewReader(string(out)), "update-ref", "--stdin")
	return err
}

// Forget removes what a remote brought (the remote was removed).
func (f *Fetcher) Forget(ctx context.Context, remote string) error {
	if !ValidRemote(remote) {
		return fmt.Errorf("not a remote's name")
	}
	f.mu.Lock()
	delete(f.jobs, remote)
	f.mu.Unlock()
	// (what a push of this remote's branches left as its record goes too: publish.go)
	out, err := f.Repo.run(ctx, Env{}, nil, "for-each-ref", "--format=delete %(refname)", pushedRefs(remote), pushedAsRefs(remote))
	if err != nil {
		return err
	}
	if len(out) > 0 {
		if _, err := f.Repo.run(ctx, Env{}, strings.NewReader(string(out)), "update-ref", "--stdin"); err != nil {
			return err
		}
	}
	return f.deleteRefs(ctx, remote)
}

// ---- the endpoints ----

// fetchHandler answers /v1/fetch (POST: start or join, GET: the state) and /v1/forget (POST).
func (h *handler) fetchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Wei-Caller") != api.PluginCallerDaemon {
		fail(w, http.StatusForbidden, "only the daemon asks for a fetch")
		return
	}
	if h.fetcher == nil {
		fail(w, http.StatusServiceUnavailable, "this plugin cannot fetch")
		return
	}
	switch {
	case r.URL.Path == "/v1/fetch" && r.Method == http.MethodGet:
		remote := r.URL.Query().Get("remote")
		if !ValidRemote(remote) {
			fail(w, http.StatusBadRequest, "remote: not a remote's name")
			return
		}
		writeJSON(w, http.StatusOK, h.fetcher.State(remote))
	case r.URL.Path == "/v1/fetch" && r.Method == http.MethodPost:
		var req FetchRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			fail(w, http.StatusBadRequest, "the request is {remote, url}")
			return
		}
		st, ferr := h.fetcher.Start(req.Remote, req.URL)
		if ferr != nil {
			fail(w, ferr.Code, ferr.Msg)
			return
		}
		writeJSON(w, http.StatusOK, st)
	case r.URL.Path == "/v1/forget" && r.Method == http.MethodPost:
		var req FetchRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || !ValidRemote(req.Remote) {
			fail(w, http.StatusBadRequest, "the request is {remote}")
			return
		}
		if err := h.fetcher.Forget(r.Context(), req.Remote); err != nil {
			fail(w, http.StatusInternalServerError, CleanText(err.Error(), 300))
			return
		}
		h.composer.Kick()
		h.export.Kick()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		fail(w, http.StatusMethodNotAllowed, "fetch is a POST and its state a GET")
	}
}

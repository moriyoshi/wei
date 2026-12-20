// Package guest is the in-guest half of the wei agent: an HTTP
// server on a root-only Unix socket plus the detached job runner it launches.
package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// ErrAlreadyRunning is returned by Serve when another agent holds the lock.
var ErrAlreadyRunning = errors.New("another agent is already running")

// Options configure a Server. Zero values select production defaults.
type Options struct {
	StateDir   string
	SocketPath string
	// InstallPath is where the host installs the agent (Info reports the hash
	// of the file there); the layout of the system when empty.
	InstallPath string
	// SelfCmd builds a command that re-executes the agent binary with args.
	// The runner and the user-scoped file unpacker are separate processes of
	// the same binary. Tests substitute their own test binary.
	SelfCmd     func(args ...string) *exec.Cmd
	MaxUpload   int64
	Retain      time.Duration // finished jobs older than this are pruned
	MaxFinished int           // and finished jobs beyond this many
	Log         *log.Logger
	// WatchNetwork enables the netlink watcher that keeps addresses applied.
	WatchNetwork bool
	// DesktopRunBase is the parent of the per-user runtime directories.
	DesktopRunBase string
	// DesktopEnv is added to the environment of the desktop process (tests).
	DesktopEnv []string
	// Watchdog configures the guard over the Incus agent (watchdog.go). On
	// Windows it is on by default; elsewhere it is off unless Watchdog.Restarter
	// is set (tests).
	Watchdog WatchdogOptions
}

func (o *Options) defaults() {
	if o.StateDir == "" {
		o.StateDir = defaultStateDir
	}
	if o.SocketPath == "" {
		o.SocketPath = defaultSocketPath
	}
	if o.SelfCmd == nil {
		o.SelfCmd = defaultSelfCmd
	}
	if o.DesktopRunBase == "" {
		o.DesktopRunBase = api.DesktopRunBase
	}
	if o.MaxUpload <= 0 {
		o.MaxUpload = api.DefaultMaxUpload
	}
	if o.Retain == 0 {
		o.Retain = 7 * 24 * time.Hour
	}
	if o.MaxFinished == 0 {
		o.MaxFinished = 500
	}
	if o.Log == nil {
		o.Log = log.New(os.Stderr, "", log.LstdFlags)
	}
}

// Server is the agent's HTTP API.
type Server struct {
	opts    Options
	jobs    *jobManager
	net     *netManager
	link    *linkManager // the machine's link to another network (link.go)
	started time.Time
	userMu  sync.Mutex
	desk    *desktopManager
	shares  *shareManager // nil where Incus's own agent mounts the shares
	mux     *muxState     // the host's sessions (mux.go)
	wd      *watchdog     // nil unless the Incus agent needs watching (watchdog.go)

	exeOnce sync.Once
	exePath string
	exeSum  string
}

// NewServer prepares a server without listening.
func NewServer(opts Options) (*Server, error) {
	opts.defaults()
	if err := os.MkdirAll(opts.StateDir, 0o700); err != nil {
		return nil, err
	}
	s := &Server{opts: opts, started: time.Now().UTC()}
	s.mux = newMuxState(time.Now())
	s.wd = newWatchdog(s.mux, opts)
	jm, err := newJobManager(filepath.Join(opts.StateDir, "jobs"), func(dir string) *exec.Cmd {
		return opts.SelfCmd("run-job", dir)
	}, opts.Log, opts.Retain, opts.MaxFinished)
	if err != nil {
		return nil, err
	}
	s.jobs = jm
	s.net = newNetManager(opts.StateDir, opts.Log)
	s.link = newLinkManager(opts.StateDir, opts.Log)
	if sys := newShareSys(); sys != nil {
		s.shares = newShareManager(sys, opts.StateDir, opts.Log)
	}
	s.desk = newDesktopManager(opts.StateDir, opts.DesktopRunBase, opts.SelfCmd, opts.Log)
	s.desk.extraEnv = opts.DesktopEnv
	return s, nil
}

func (s *Server) fileLimits() FileLimits {
	return FileLimits{MaxBytes: s.opts.MaxUpload, MaxEntries: DefaultFileLimits.MaxEntries}
}

// Handler returns the API handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+api.PathInfo, s.hInfo)
	mux.HandleFunc("GET "+api.PathReady, s.hReady)
	mux.HandleFunc("PUT "+api.PathNetwork, s.hNetwork)
	mux.HandleFunc("PUT "+api.PathLink, s.hLinkPut)
	mux.HandleFunc("GET "+api.PathLink, s.hLinkGet)
	mux.HandleFunc("DELETE "+api.PathLink, s.hLinkDelete)
	mux.HandleFunc("GET "+api.PathLinkStream, s.hLinkStream)
	mux.HandleFunc("POST "+api.PathMuxAttach, s.hMuxAttach)
	mux.HandleFunc("POST "+api.PathMuxBye, s.hMuxBye)
	mux.HandleFunc("PUT "+api.PathSignIn, s.hSignIn)
	mux.HandleFunc("PUT "+api.PathShares, s.hShares)
	mux.HandleFunc("GET "+api.PathShares, s.hSharesGet)
	mux.HandleFunc("PUT "+api.PathUser, s.hUser)
	mux.HandleFunc("POST "+api.PathFiles, s.hFiles)
	mux.HandleFunc("POST "+api.PathJobs, s.hJobStart)
	mux.HandleFunc("GET "+api.PathJobs, s.hJobList)
	mux.HandleFunc("GET "+api.PathJobs+"/{id}", s.hJobGet)
	mux.HandleFunc("GET "+api.PathJobs+"/{id}/events", s.hJobEvents)
	mux.HandleFunc("DELETE "+api.PathJobs+"/{id}", s.hJobDelete)
	s.desktopRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, api.CodeNotFound, "no such endpoint")
	})
	return mux
}

// ---- serving ----

// serveOn runs the API on ln, with the background watchers, until ctx ends.
// Running jobs are separate processes and are unaffected by it returning.
func (s *Server) serveOn(ctx context.Context, ln net.Listener) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	s.link.restore()
	defer s.link.close()
	if s.opts.WatchNetwork {
		wg.Add(1)
		go func() { defer wg.Done(); s.net.run(ctx) }()
	}
	if s.shares != nil {
		s.shares.start(ctx)
	}
	wg.Add(1)
	go func() { defer wg.Done(); s.desk.watch(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); s.desk.keepFresh(ctx) }() // desktop_refresh.go: a desktop of the previous program, at a quiet moment
	s.startSpiceAgent(ctx, &wg)
	if s.wd != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.wd.run(ctx) }()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.jobs.prune()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.jobs.prune()
			}
		}
	}()

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		// No write timeout: event streams are long-lived.
		ErrorLog: s.opts.Log,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	sctx, c := context.WithTimeout(context.Background(), 3*time.Second)
	defer c()
	if e := srv.Shutdown(sctx); e != nil {
		srv.Close()
	}
	cancel()
	wg.Wait()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeErr(w, 500, api.CodeInternal, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.Error{Message: msg, Code: code})
}

func fail(w http.ResponseWriter, err error) {
	var bad errBadArchive
	var st errState
	var mbe *http.MaxBytesError
	var coded errCoded
	switch {
	case errors.As(err, &coded):
		writeErr(w, coded.status, coded.code, coded.msg)
	case errors.Is(err, errNotFound):
		writeErr(w, 404, api.CodeNotFound, err.Error())
	case errors.Is(err, errConflict), errors.Is(err, errRunning), errors.As(err, &st):
		writeErr(w, 409, api.CodeConflict, err.Error())
	case errors.As(err, &mbe):
		writeErr(w, 413, api.CodeTooLarge, "request body too large")
	case errors.As(err, &bad):
		writeErr(w, 400, api.CodeBadRequest, err.Error())
	case errors.As(err, new(badInput)):
		writeErr(w, 400, api.CodeBadRequest, err.Error())
	default:
		writeErr(w, 500, api.CodeInternal, err.Error())
	}
}

// errConflict marks requests the guest's current state contradicts.
type errState struct{ msg string }

func (e errState) Error() string { return e.msg }

// errCoded is an error with a code of its own (see api.Code*).
type errCoded struct {
	status int
	code   string
	msg    string
}

func (e errCoded) Error() string { return e.msg }

type badInput struct{ msg string }

func (e badInput) Error() string { return e.msg }

func badf(format string, a ...any) error { return badInput{fmt.Sprintf(format, a...)} }

func readBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxJSONBody)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return badf("invalid JSON: %v", err)
	}
	return nil
}

// ---- handlers ----

func (s *Server) hInfo(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.info()) }

func (s *Server) hReady(w http.ResponseWriter, r *http.Request) {
	q := api.ReadyQuery{Mounts: r.URL.Query()["mount"]}
	if v := r.URL.Query().Get("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			fail(w, badf("invalid timeout"))
			return
		}
		q.Timeout = min(d, api.MaxReadyWait)
	}
	q.DefaultRoute = r.URL.Query().Get("default_route") == "1" || r.URL.Query().Get("default_route") == "true"
	if len(q.Mounts) > 64 {
		fail(w, badf("too many mounts"))
		return
	}
	for _, m := range q.Mounts {
		if !mountPathOK(m) || strings.ContainsRune(m, 0) {
			fail(w, badf("mount %q must be an absolute path", m))
			return
		}
	}
	deadline := time.Now().Add(q.Timeout)
	for {
		res := s.readyOnce(r.Context(), q)
		if res.Ready || !time.Now().Before(deadline) {
			writeJSON(w, 200, res)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Server) hNetwork(w http.ResponseWriter, r *http.Request) {
	var cfg api.NetworkConfig
	if err := readBody(w, r, &cfg); err != nil {
		fail(w, err)
		return
	}
	st, err := s.net.set(cfg)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) hShares(w http.ResponseWriter, r *http.Request) {
	var cfg api.ShareConfig
	if err := readBody(w, r, &cfg); err != nil {
		fail(w, err)
		return
	}
	if s.shares == nil {
		fail(w, badf("shares: the agent of this machine doesn't mount folders (Incus's agent does)"))
		return
	}
	st, err := s.shares.set(cfg)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) hSharesGet(w http.ResponseWriter, r *http.Request) {
	if s.shares == nil {
		writeJSON(w, 200, &api.ShareStatus{Shares: []api.ShareState{}})
		return
	}
	writeJSON(w, 200, s.shares.status())
}

func (s *Server) hUser(w http.ResponseWriter, r *http.Request) {
	var req api.UserRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	st, err := s.putUser(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	if req.SSH {
		s.desk.rememberUser(req.Name) // the desktop runs as the machine's SSH user
	}
	writeJSON(w, 200, st)
}

func (s *Server) hFiles(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := api.FilesQuery{Dest: v.Get("dest"), User: v.Get("user"), Kind: v.Get("kind"), Contents: v.Get("contents") == "1" || v.Get("contents") == "true"}
	if q.User != "" && !api.ValidUserName(q.User) {
		fail(w, badf("invalid user"))
		return
	}
	body := http.MaxBytesReader(w, r.Body, s.opts.MaxUpload+(s.opts.MaxUpload/8)+(8<<20))
	var res *api.FilesResult
	var err error
	if q.User == "" || q.User == "root" {
		res, err = Unpack(body, q, s.fileLimits())
	} else {
		res, err = s.unpackAs(q.User, body, q)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) hJobStart(w http.ResponseWriter, r *http.Request) {
	var req api.JobRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	job, created, err := s.jobs.start(req.ID, &req.Spec)
	if err != nil {
		fail(w, err)
		return
	}
	code := 200
	if created {
		code = 201
	}
	writeJSON(w, code, job)
}

func (s *Server) hJobList(w http.ResponseWriter, r *http.Request) {
	jobs := s.jobs.list()
	if jobs == nil {
		jobs = []api.Job{}
	}
	writeJSON(w, 200, api.JobList{Jobs: jobs})
}

func (s *Server) hJobGet(w http.ResponseWriter, r *http.Request) {
	j, err := s.jobs.get(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, j)
}

func (s *Server) hJobEvents(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	var from uint64
	if f := v.Get("from"); f != "" {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			fail(w, badf("invalid from"))
			return
		}
		from = n
	}
	follow := v.Get("follow") == "1" || v.Get("follow") == "true"
	if err := s.jobs.events(r.Context(), r.PathValue("id"), from, follow, w); err != nil {
		// Once the stream started the status line is gone; the client sees
		// a stream without an end event and reconnects.
		if w.Header().Get("Content-Type") == "application/x-ndjson" {
			return
		}
		fail(w, err)
	}
}

func (s *Server) hJobDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v := r.URL.Query()
	if v.Get("remove") == "1" || v.Get("remove") == "true" {
		if err := s.jobs.remove(id); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	grace := durParam(v.Get("grace"), api.DefaultCancelGrace, api.MaxCancelGrace)
	wait := durParam(v.Get("wait"), 0, api.MaxCancelGrace+30*time.Second)
	j, err := s.jobs.cancel(r.Context(), id, grace, wait)
	if err != nil {
		fail(w, err)
		return
	}
	code := 200
	if !j.State.Final() {
		code = 202
	}
	writeJSON(w, code, j)
}

func durParam(v string, def, max time.Duration) time.Duration {
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return def
	}
	return min(d, max)
}

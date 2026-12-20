package e2e

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// Config is what a run needs besides the scenarios.
type Config struct {
	Target Target
	// OutDir receives per-scenario logs and the reports.
	OutDir string
	// Timeout bounds one scenario, cleanup excluded.
	Timeout time.Duration
	// CleanupTimeout bounds the cleanup after a scenario (default 5 minutes).
	CleanupTimeout time.Duration
	// Keep leaves a failed scenario's objects in place for inspection.
	Keep bool
	// Out receives progress lines.
	Out io.Writer
	// RunID distinguishes runs on a shared machine; it is part of every name
	// the harness makes.
	RunID string
	// CLI is the wei command line that the cli() builtin runs;
	// empty means the one in the PATH.
	CLI string
	// Browser is the driver of the web browser, when the run has one (see
	// browser.go); BrowserMissing says why not, for the scenarios that are
	// skipped for lack of it.
	Browser        *BrowserEndpoint
	BrowserMissing string
}

// apiClient is a connection to a provisioning API with its recorder.
type apiClient struct {
	name string
	c    *client.Client
	rec  *recorder
	// hc and base serve raw requests (api_request): the same connection
	// and recorder as c, so that raw calls show in failure reports too.
	hc   *http.Client
	base string
}

// Session is the state of one scenario run: what it created, so that exactly
// that can be removed, and the connection to the target.
type Session struct {
	cfg   *Config
	sc    *Scenario
	ctx   context.Context
	start time.Time

	target Target
	caps   Caps
	log    *lockedBuffer

	mu         sync.Mutex
	volumeJobs map[string]*guestVolumeJob
	clients    map[string]*apiClient
	envs       []*trackedEnv
	boxes      map[string]bool // box ids that existed when the scenario began
	cleanups   []cleanup
	tailnet    *tailnetState
	egress     *egressState
	sshAgent   *sshAgentState
	claimed    map[int]bool // port -> was already listening when claimed
	tmp        *sandbox
	seq        int
	didReset   bool
	world      World // taken at the start, and again after env_reset

	followers map[string]*follower
	useClient string // the client= of the builtin being run

	scr      *screenState
	brw      *browserState
	failed   bool // the scenario failed: set when it is cleaned up
	mcp      *mcpState
	cliWatch []map[string]bool // environments known before each background command

	problems []string // trouble found while cleaning up
	opNotes  []string // operations that did not succeed, with the last lines of their output
}

type trackedEnv struct {
	name   string
	client string
}

type cleanup struct {
	early  bool // runs before the environments are removed, not after
	what   string
	script string
	fn     starlark.Callable
	do     func(ctx context.Context) error // Go code, for what a builtin registers
}

// lockedBuffer is a bytes.Buffer safe for concurrent writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newSession(cfg *Config, sc *Scenario) *Session {
	s := &Session{
		cfg: cfg, sc: sc, target: cfg.Target, caps: cfg.Caps(),
		log:     &lockedBuffer{},
		clients: map[string]*apiClient{},
		claimed: map[int]bool{},
		tmp:     &sandbox{},
	}
	return s
}

func (s *Session) logf(format string, a ...any) {
	fmt.Fprintf(s.log, "%s  "+format+"\n", append([]any{time.Since(s.start).Round(time.Millisecond)}, a...)...)
}

// --- Names ------------------------------------------------------------------

var unsafeName = regexp.MustCompile(`[^a-z0-9-]+`)

// uniqueName makes a name that cannot collide with another scenario's or
// another run's, and says whose it is: e2e-<run>-<scenario>-<label>-<n>.
func (s *Session) uniqueName(label string) string {
	s.mu.Lock()
	s.seq++
	n := s.seq
	s.mu.Unlock()
	sc := unsafeName.ReplaceAllString(strings.ToLower(s.sc.Name), "-")
	if len(sc) > 10 {
		// Cut, and keep a few characters of the whole name: two scenarios whose
		// names start alike must not collide (env_snapshot_same_moment and
		// env_snapshot_suspended_machine would).
		sum := sha1.Sum([]byte(s.sc.Name))
		sc = strings.Trim(sc[:10], "-") + "-" + hex.EncodeToString(sum[:])[:4]
	}
	label = unsafeName.ReplaceAllString(strings.ToLower(label), "-")
	if len(label) > 10 {
		label = label[:10]
	}
	name := fmt.Sprintf("e2e-%s-%s", s.cfg.RunID, strings.Trim(sc, "-"))
	if label != "" {
		name += "-" + strings.Trim(label, "-")
	}
	return fmt.Sprintf("%s-%d", name, n)
}

// --- Clients ------------------------------------------------------------------

func (s *Session) newUnixClient(sock string) *apiClient {
	rec := &recorder{base: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		DisableCompression: true,
	}}
	hc := &http.Client{Transport: rec}
	return &apiClient{name: "default", rec: rec, hc: hc, base: "http://wei/wei/1.0", c: client.NewUnix(sock, client.WithHTTPClient(hc))}
}

// api returns a named client; "" is the daemon's Unix socket.
func (s *Session) api(name string) (*apiClient, error) {
	if name == "" {
		name = "default"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.clients[name]; ok {
		return c, nil
	}
	if name != "default" {
		return nil, fmt.Errorf("no API client %q (make one with api_client)", name)
	}
	c := s.newUnixClient(s.target.Socket())
	s.clients[name] = c
	return c, nil
}

func (s *Session) resetRecorders() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.clients {
		c.rec.Reset()
	}
}

// lastExchange returns the exchange that best explains a failure.
func (s *Session) lastExchange() *Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *Exchange
	for _, c := range s.clients {
		if x := c.rec.Last(); x != nil && (best == nil || x.At.After(best.At)) {
			best = x
		}
	}
	return best
}

// --- Tracking -----------------------------------------------------------------

func (s *Session) trackEnv(name, clientName string) {
	s.mu.Lock()
	s.envs = append(s.envs, &trackedEnv{name: name, client: clientName})
	s.mu.Unlock()
}

func (s *Session) addCleanup(c cleanup) {
	s.mu.Lock()
	s.cleanups = append(s.cleanups, c)
	s.mu.Unlock()
}

// claimPort notes a host port the scenario will use, remembering whether
// something already listened on it, so that only a port the scenario left
// listening counts as a leak.
func (s *Session) claimPort(p int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.claimed[p]; !ok {
		s.claimed[p] = portListening(p)
	}
}

// --- Teardown ------------------------------------------------------------------

// finish removes exactly what the scenario created, whatever happened to it,
// and returns what is still there afterwards.
func (s *Session) finish(parent context.Context, failed bool) (leaks []string) {
	timeout := s.cfg.CleanupTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	defer cancel()
	s.ctx = ctx
	s.failed = failed
	s.browserEvidence(ctx)
	if failed && s.cfg.Keep {
		s.logf("cleanup skipped (--keep): the scenario's objects are left for inspection")
		if err := s.ensureDaemon(ctx); err != nil {
			s.logf("and the daemon is not answering: %v", err)
		}
		return nil
	}
	s.logf("cleanup")
	s.stopFollowers()
	problem := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		s.logf("cleanup problem: %s", msg)
		s.problems = append(s.problems, msg)
	}

	// 0. What a scenario broke on purpose, and must mend before the daemon can
	// remove what it made (a mount over a machine's storage, say).
	s.runCleanups(ctx, true, problem)

	// 1. Environments and boxes first: what the daemon made goes before the
	// foreign things a scenario set up beside it.
	// A daemon that died during the scenario must be back to clean up.
	if err := s.ensureDaemon(ctx); err != nil {
		problem("the daemon is not answering, so environments could not be removed: %v", err)
	} else {
		// The snapshot operations' own leftovers go with the machines, so
		// they are looked for first. The daemon may still be putting a
		// machine right (a resync): give it a little time.
		leaks = append(leaks, s.transientCheck(ctx)...)
		s.adoptStrayEnvironments(ctx, failed)
		s.settleOperations(ctx)
		s.removeEnvs(ctx, problem)
		s.removeBoxes(ctx, problem)
	}

	// 2. The scenario's own cleanups, last registered first.
	s.runCleanups(ctx, false, problem)

	// 3. Files.
	if err := s.tmp.removeAll(); err != nil {
		problem("temporary directories: %v", err)
	}

	// 4. What is left.
	leaks = append(leaks, s.leakCheck(ctx)...)
	for p, was := range s.claimed {
		if !was && portListening(p) {
			leaks = append(leaks, fmt.Sprintf("listening port %d", p))
		}
	}
	return leaks
}

// transientCheck reports temporary snapshots and pause marks that outlast
// every operation, after waiting up to 20 s for the daemon to clear them.
func (s *Session) transientCheck(ctx context.Context) []string {
	var last []string
	deadline := time.Now().Add(20 * time.Second)
	for {
		left, err := Transients(ctx, s.target)
		if err != nil {
			s.logf("looking for leftover snapshot marks: %v", err)
			return nil
		}
		if len(left) == 0 {
			return nil
		}
		last = left
		if time.Now().After(deadline) || sleepCtx(ctx, time.Second) != nil {
			break
		}
	}
	return last
}

// runCleanups runs the scenario's on_cleanup entries of one kind, last
// registered first.
func (s *Session) runCleanups(ctx context.Context, early bool, problem func(string, ...any)) {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		c := s.cleanups[i]
		if c.early != early {
			continue
		}
		switch {
		case c.script != "":
			res, err := s.target.RunHost(ctx, c.script)
			if err != nil || res.Code != 0 {
				problem("on_cleanup %q: exit %d: %v %s", c.what, res.Code, err, strings.TrimSpace(res.Output))
			}
		case c.do != nil:
			if err := c.do(ctx); err != nil {
				problem("cleanup of %s: %v", c.what, err)
			}
		case c.fn != nil:
			th := &starlark.Thread{Name: "cleanup", Print: func(_ *starlark.Thread, m string) { s.logf("%s", m) }}
			if _, err := starlark.Call(th, c.fn, nil, nil); err != nil {
				problem("on_cleanup %s: %v", c.what, err)
			}
		}
	}
}

func (s *Session) ensureDaemon(ctx context.Context) error {
	c, err := s.api("")
	if err != nil {
		return err
	}
	ok := func() error {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := c.c.Server(cctx)
		return err
	}
	if ok() == nil {
		return nil
	}
	s.logf("the daemon does not answer; restarting it for the cleanup")
	if err := s.target.DaemonRestart(ctx); err != nil {
		return err
	}
	return ok()
}

// adoptStrayEnvironments takes over the environments that appeared during the
// scenario and that no builtin tracked, when it is certain that they are the
// scenario's: a command that was cut short (the scenario's timeout) made one
// and was not asked afterwards. They are removed with the scenario, so that
// what the cut left running does not spoil the next one. What proves an
// environment ours is the name this run gives (e2e-<run id>-...), or a project
// folder inside a directory this run made (a project of cli() is named after
// its folder). Any other environment may be somebody else's (a person or
// another tool works on the same daemon, with --target host): it is left, and
// the leak check says so. Only for a scenario that failed: one that passed and
// left an environment made behind the harness's back is a leak.
func (s *Session) adoptStrayEnvironments(ctx context.Context, failed bool) {
	if !failed {
		return
	}
	c, err := s.api("")
	if err != nil {
		return
	}
	envs, err := c.c.ListEnvironments(ctx)
	if err != nil {
		return
	}
	known := map[string]bool{}
	for _, n := range s.world.Environments {
		known[n] = true
	}
	s.mu.Lock()
	for _, e := range s.envs {
		known[e.name] = true
	}
	s.mu.Unlock()
	for _, e := range envs {
		if known[string(e.Name)] {
			continue
		}
		if !s.isOurs(e) {
			s.logf("environment %s appeared during the scenario, and nothing shows that it is the scenario's: it is left alone", e.Name)
			continue
		}
		s.logf("environment %s was made during the scenario and was not tracked: it is removed with the scenario", e.Name)
		s.trackEnv(string(e.Name), "default")
	}
}

// isOurs says whether an environment is provably this run's: its name carries
// the run's id, or its project folder is inside a directory the run made.
func (s *Session) isOurs(e api.Environment) bool {
	if strings.HasPrefix(string(e.Name), "e2e-"+s.cfg.RunID+"-") {
		return true
	}
	p := string(e.ProjectPath)
	if p == "" {
		return false
	}
	p = filepath.Clean(p)
	for _, root := range s.tmp.list() {
		if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// settleOperations ends the operations on the scenario's environments that were left running
// (a command cut short by the timeout leaves its operation with the daemon),
// waiting for each to end as cancelled, so that nothing of it is still going on
// when the next scenario starts. The last lines of what the operations that
// did not succeed printed are noted: a mirror that failed shows there, and
// tells it from a fault of ours (opNotes, in the failure report).
func (s *Session) settleOperations(ctx context.Context) {
	c, err := s.api("")
	if err != nil {
		return
	}
	ops, err := c.c.ListOperations(ctx, "", 200)
	if err != nil {
		return
	}
	mine := map[string]bool{} // only operations on the environments that are the scenario's
	s.mu.Lock()
	for _, e := range s.envs {
		mine[e.name] = true
	}
	s.mu.Unlock()
	for i := len(ops) - 1; i >= 0; i-- { // oldest first
		o := ops[i]
		if o.CreatedAt.Before(s.start) || !mine[string(o.Environment)] {
			continue
		}
		wait := ctx
		if o.Status == api.OpRunning {
			s.logf("operation %s (%s %s) was still running: cancelling it", o.ID, o.Action, o.Environment)
			_ = c.c.CancelOperation(ctx, o.ID)
			var stop context.CancelFunc
			wait, stop = context.WithTimeout(ctx, 2*time.Minute)
			defer stop()
		} else if o.Status == api.OpSucceeded {
			continue
		}
		var lines []string
		final, err := c.c.Operation(o).Follow(wait, func(ev api.OperationEvent) error {
			switch ev.Kind {
			case api.EventOutput:
				for _, l := range strings.Split(strings.TrimRight(string(ev.Data), "\r\n"), "\n") {
					lines = append(lines, fmt.Sprintf("%s/%s: %s", ev.Machine, ev.Provisioner, strings.TrimRight(l, "\r")))
				}
			case api.EventStep:
				lines = append(lines, fmt.Sprintf("%s: %s", ev.Machine, ev.Message))
			}
			return nil
		})
		if err != nil {
			s.logf("operation %s could not be followed to its end: %v", o.ID, err)
			continue
		}
		if final.Status == api.OpSucceeded {
			continue
		}
		note := fmt.Sprintf("operation %s %s of %s ended %s", final.ID, final.Action, final.Environment, final.Status)
		if final.Error != "" {
			note += ": " + clipMiddle(final.Error, 400)
		}
		if len(lines) > 0 {
			note += "\n      last output:\n        " + strings.ReplaceAll(tailLines(strings.Join(lines, "\n"), 15), "\n", "\n        ")
		}
		s.mu.Lock()
		s.opNotes = append(s.opNotes, note)
		s.mu.Unlock()
		s.logf("%s", note)
	}
}

func (s *Session) removeEnvs(ctx context.Context, problem func(string, ...any)) {
	for i := len(s.envs) - 1; i >= 0; i-- {
		e := s.envs[i]
		c, err := s.api(e.client)
		if err != nil {
			problem("environment %s: %v", e.name, err)
			continue
		}
		// Wait out an operation still running on it (a cancelled test).
		if ops, err := c.c.ListOperations(ctx, e.name, 50); err == nil {
			for _, o := range ops {
				if o.Status == api.OpRunning {
					_ = c.c.CancelOperation(ctx, o.ID)
					_, _ = c.c.Operation(o).Follow(ctx, nil)
				}
			}
		}
		env, err := c.c.GetEnvironment(ctx, e.name)
		if client.IsNotFound(err) {
			continue
		}
		if err != nil {
			problem("environment %s: %v", e.name, err)
			continue
		}
		if len(env.Machines) > 0 {
			req := api.NewStoppingRequest()
			req.Force = true
			op, err := c.c.Destroy(ctx, e.name, &req)
			if err != nil {
				problem("destroy %s: %v", e.name, err)
				continue
			}
			if _, err := op.Wait(ctx); err != nil {
				problem("destroy %s: %v", e.name, err)
			}
		}
		if err := c.c.RemoveEnvironment(ctx, e.name, "delete"); err != nil && !client.IsNotFound(err) {
			problem("delete environment %s: %v", e.name, err)
		}
	}
}

func (s *Session) removeBoxes(ctx context.Context, problem func(string, ...any)) {
	if s.boxes == nil {
		return
	}
	c, err := s.api("")
	if err != nil {
		return
	}
	boxes, err := c.c.ListBoxes(ctx)
	if err != nil {
		problem("list boxes: %v", err)
		return
	}
	for _, b := range boxes {
		if s.boxes[b.ID] || IsPreparedBox(string(b.Name)) {
			continue
		}
		op, err := c.c.RemoveBox(ctx, b.ID)
		if err == nil {
			_, err = op.Wait(ctx)
		}
		if err != nil && !client.IsNotFound(err) {
			problem("remove box %s (%s): %v", b.Name, b.ID, err)
		}
	}
}

// noteBoxes records the boxes that exist now; later ones are the scenario's.
func (s *Session) noteBoxes(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.boxes != nil {
		return
	}
	s.boxes = map[string]bool{}
	c := s.clients["default"]
	if c == nil {
		return
	}
	if boxes, err := c.c.ListBoxes(ctx); err == nil {
		for _, b := range boxes {
			s.boxes[b.ID] = true
		}
	}
}

// leakCheck compares the world with the one before the scenario. Things that
// vanished are reported too: a scenario must not delete what it did not make.
func (s *Session) leakCheck(ctx context.Context) []string {
	c, err := s.api("")
	if err != nil {
		return []string{err.Error()}
	}
	after, err := gatherWorld(ctx, s.target, c.c)
	if err != nil {
		return []string{"could not list what is left: " + err.Error()}
	}
	added, removed := Leaks(s.world, after)
	var out []string
	for _, a := range added {
		out = append(out, "left behind: "+a)
	}
	for _, r := range removed {
		out = append(out, "removed, although it was not made by the scenario: "+r)
	}
	return out
}

// outputFile returns a path in the scenario's output folder.
func (s *Session) outputFile(name string) string {
	return filepath.Join(s.cfg.OutDir, name)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

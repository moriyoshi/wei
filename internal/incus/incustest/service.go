package incustest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"slices"
	"sync"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
)

// The lifecycle of a fake machine, as the agent runs and watches it (agent/api/lifecycle.go): a first start that runs once (the fake
// checks, as the real agent does, that the credentials are in the machine before it runs: the files of the projected volume, and that
// the request names a script and carries no text), and a watch whose state follows the first start and what a test sets. What arrives is checked as the host's stream checks it
// (host.ValidLifecycleReport), so that a fake that lets through what the real one refuses fails here.

type svcInstance struct {
	booted   bool
	runs     int
	requests []agentapi.LifecycleHook
	failWith string
	// refuse is the reason of a refusal (exit 3: nothing changed) of the next hook, and exit a failing status (not 0 or 3) for it.
	refuse string
	exit   int
	// echo is text the fake's first start "prints", to see what the daemon does with a script that says a secret.
	echo   string
	report *agentapi.LifecycleReport
	// published are the files the first start "made" for the credentials volume, by name; a name that is asked for and not here is made.
	published map[string]string

	// What the fake agent decides about a restart (the real one: guest/lifecycle_pending.go). configured is what the parameter files said when a
	// hook that may put them into the application last ended; launch is what the application that runs was launched with; active says the
	// launcher runs; restarting is true while a restart waits for the application; restarts counts launches.
	configured, launch map[string]string
	active, restarting bool
	restarts           int
	// watchRestart and watchDir are what the open watch asked to be told about (the box's restart parameters, and where their files are).
	watchRestart []string
	watchDir     string
	// restartFail makes the next restart fail with this sentence (the unit is left restarted); restartHold is how long the next restart takes
	// to answer again, so that a test sees the application starting.
	restartFail string
	restartHold time.Duration
	// restartReqs and stateReqs are the restarts and recordings the agent was asked for.
	restartReqs []agentapi.LifecycleRestart
	stateReqs   []agentapi.LifecycleRestart
}

type fakeService struct {
	w    *World
	name string
	ch   chan agentapi.LifecycleEvent
	done chan struct{}
	once sync.Once
}

func (s *fakeService) Next() (agentapi.LifecycleReport, error) {
	select {
	case ev := <-s.ch:
		if ev.Unsupported != "" {
			return agentapi.LifecycleReport{}, fmt.Errorf("%w: %s", host.ErrLifecycleUnsupported, ev.Unsupported)
		}
		if ev.State == nil {
			return agentapi.LifecycleReport{}, fmt.Errorf("the guest sent a line that is not a state")
		}
		return host.ValidLifecycleReport(*ev.State)
	case <-s.done:
		return agentapi.LifecycleReport{}, io.EOF
	}
}

func (s *fakeService) Close() error { s.finish(); return nil }

func (s *fakeService) finish() { s.once.Do(func() { close(s.done) }) }

func (s *fakeService) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

var _ incus.LifecycleAgent = (*agentConn)(nil)

func (w *World) svc(instance string) *svcInstance {
	if w.services == nil {
		w.services = map[string]*svcInstance{}
	}
	s := w.services[instance]
	if s == nil {
		s = &svcInstance{}
		w.services[instance] = s
	}
	return s
}

// reportLocked is what the guest says of its service now: the test's, else starting until the first start is done, then ready.
func (w *World) serviceReportLocked(instance string) agentapi.LifecycleReport {
	s := w.svc(instance)
	pending := w.pendingLocked(instance, s.watchRestart, s.watchDir)
	if s.report != nil {
		r := *s.report
		if r.Pending == nil {
			r.Pending = pending
		}
		return r
	}
	if !s.booted {
		return agentapi.LifecycleReport{State: agentapi.LifecycleStateStarting, Detail: "the first start has not finished"}
	}
	if s.restarting {
		return agentapi.LifecycleReport{State: agentapi.LifecycleStateStarting, Detail: "restarting", Pending: pending}
	}
	return agentapi.LifecycleReport{State: agentapi.LifecycleStateReady, Detail: "answers its health check", Pending: pending}
}

// fileHashesLocked is the SHA-256 of the named parameters' files as the fake guest holds them (the projection at dir).
func (w *World) fileHashesLocked(instance, dir string, names []string) map[string]string {
	out := map[string]string{}
	g := w.guests[instance]
	if g == nil || g.vol == nil || dir == "" {
		return out
	}
	for _, p := range g.vol.proj {
		if path.Clean(p.Path) != path.Clean(dir) {
			continue
		}
		for _, f := range p.Files {
			if slices.Contains(names, f.Name) {
				sum := sha256.Sum256(f.Data)
				out[f.Name] = hex.EncodeToString(sum[:])
			}
		}
	}
	return out
}

// pendingLocked is what the fake agent says is pending: the restart parameters whose files are not what the application was launched with.
func (w *World) pendingLocked(instance string, names []string, dir string) []string {
	s := w.svc(instance)
	if len(names) == 0 || !s.active || s.launch == nil {
		return nil
	}
	cur := w.fileHashesLocked(instance, dir, names)
	var out []string
	for _, n := range names {
		if c, ok := cur[n]; ok && s.launch[n] != c {
			out = append(out, n)
		}
	}
	return out
}

// recordLocked is what the agent does when a hook ends or the host says the files are in place: they are what the next launch reads (and, for
// the first start, what the application runs with now).
func (w *World) recordLocked(instance string, names []string, dir string, launched bool) {
	s := w.svc(instance)
	s.configured = w.fileHashesLocked(instance, dir, names)
	if launched {
		s.launch, s.active = s.configured, true
		s.restarts++
	}
}

// SimulateRestart is "systemctl restart" by somebody else (or a crash and the unit's own restart, or a reboot): the application is launched
// again with what was configured, and a watch says so.
func (w *World) SimulateRestart(instance string) {
	w.mu.Lock()
	s := w.svc(instance)
	if s.active {
		s.launch = s.configured
		s.restarts++
	}
	w.mu.Unlock()
	w.serviceSay(instance)
}

// FailNextRestart makes the next restart of the application fail with this sentence.
func (w *World) FailNextRestart(instance, why string) {
	w.mu.Lock()
	w.svc(instance).restartFail = why
	w.mu.Unlock()
}

// HoldNextRestart makes the next restart take this long to answer again (the application is `starting` meanwhile).
func (w *World) HoldNextRestart(instance string, d time.Duration) {
	w.mu.Lock()
	w.svc(instance).restartHold = d
	w.mu.Unlock()
}

// Restarts is how many times the application was launched (the first start, restarts and SimulateRestart).
func (w *World) Restarts(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.svc(instance).restarts
}

// RestartRequests are the restarts the machine's agent was asked for, and StateRequests the recordings of the parameters.
func (w *World) RestartRequests(instance string) []agentapi.LifecycleRestart {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.LifecycleRestart(nil), w.svc(instance).restartReqs...)
}

func (w *World) StateRequests(instance string) []agentapi.LifecycleRestart {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.LifecycleRestart(nil), w.svc(instance).stateReqs...)
}

// OldLifecycleApply makes the Linux agents ones that have lifecycle/1 and not lifecycle-apply/1.
func (w *World) OldLifecycleApply(v bool) { w.mu.Lock(); w.oldApply = v; w.mu.Unlock() }

// PublishFile sets the text that a machine's fake first start leaves for the credentials volume under a name (default: a line that says the
// fake made it).
func (w *World) PublishFile(instance, name, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.svc(instance)
	if s.published == nil {
		s.published = map[string]string{}
	}
	s.published[name] = text
}

func (s *svcInstance) publishedLocked(names []string) map[string]string {
	if len(names) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, n := range names {
		if v, ok := s.published[n]; ok {
			out[n] = v
		} else {
			out[n] = "# made by the fake first start: " + n + "\n"
		}
	}
	return out
}

// OldLifecycle makes the Linux agents the ones before the lifecycle target: they don't say CapLifecycle (they had service/1).
func (w *World) OldLifecycle(v bool) { w.mu.Lock(); w.oldService = v; w.mu.Unlock() }

func (a *agentConn) serviceCheck() error {
	if _, err := a.guest(); err != nil {
		return err
	}
	if a.isWindows() {
		return fmt.Errorf("%w: a Windows machine has no lifecycle of a box", host.ErrLifecycleUnsupported)
	}
	a.w.mu.Lock()
	old := a.w.oldService
	a.w.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine is older than this", host.ErrLifecycleUnsupported)
	}
	return nil
}

// OpenLifecycleWatch implements incus.LifecycleAgent.
func (a *agentConn) OpenLifecycleWatch(ctx context.Context, ready agentapi.LifecycleReady) (host.LifecycleStream, error) {
	if err := a.serviceCheck(); err != nil {
		return nil, err
	}
	s := &fakeService{w: a.w, name: a.name, ch: make(chan agentapi.LifecycleEvent, 64), done: make(chan struct{})}
	a.w.mu.Lock()
	if len(ready.Restart) > 0 && !a.w.oldApply {
		a.w.svc(a.name).watchRestart, a.w.svc(a.name).watchDir = slices.Clone(ready.Restart), ready.ParametersDir
	}
	st := a.w.serviceReportLocked(a.name)
	a.w.svc(a.name)
	a.w.serviceStreams = append(a.w.serviceStreams, s)
	a.w.mu.Unlock()
	s.ch <- agentapi.LifecycleEvent{State: &st}
	return s, nil
}

// RunHook implements incus.LifecycleAgent. The fake holds the host to what the real stream does: the request names a hook and a script
// (never a path), and it is not run twice for the first start.
func (a *agentConn) RunHook(ctx context.Context, fb agentapi.LifecycleHook, out func(string)) (agentapi.LifecycleDone, error) {
	if err := a.serviceCheck(); err != nil {
		return agentapi.LifecycleDone{}, err
	}
	if !host.ValidHookScriptName(fb.Script) {
		return agentapi.LifecycleDone{}, fmt.Errorf("the hook %q or its script %q is not a name the daemon sends", fb.Name, fb.Script)
	}
	a.w.mu.Lock()
	s := a.w.svc(a.name)
	if (fb.Name == agentapi.HookConfigure || fb.Name == agentapi.HookFirstStart) && (fb.Unit != "" || len(fb.Restart) > 0) && a.w.oldApply {
		a.w.mu.Unlock()
		return agentapi.LifecycleDone{}, host.ErrLifecycleApplyUnsupported
	}
	if s.booted && fb.Name == agentapi.HookFirstStart {
		files := s.publishedLocked(fb.Publish)
		a.w.mu.Unlock()
		return agentapi.LifecycleDone{OK: true, Skipped: true, Files: files}, nil
	}
	s.requests = append(s.requests, fb)
	fail, echo, refuse, exit := s.failWith, s.echo, s.refuse, s.exit
	g := a.w.guests[a.name]
	// The credentials are the files of a projected volume: as the real agent does, wait for them (a moment here) and fail without.
	var missing string
	deadline := time.Now().Add(time.Duration(min(fb.WaitSeconds, 3)) * time.Second)
	a.w.mu.Unlock()
	for {
		a.w.mu.Lock()
		missing = a.w.missingCredentialsLocked(g, fb)
		a.w.mu.Unlock()
		if missing == "" || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return agentapi.LifecycleDone{}, context.Cause(ctx)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if missing != "" {
		return agentapi.LifecycleDone{Error: "the credentials or parameters volume is not in the machine (no file " + missing + " in " + fb.CredentialsDir + " or " + fb.ParametersDir + ")"}, nil
	}
	out("Hook " + fb.Name + " (" + fb.Script + ")")
	if echo != "" {
		out(echo)
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	s.runs++
	switch {
	case refuse != "":
		s.refuse = ""
		three := agentapi.HookRefused
		return agentapi.LifecycleDone{Refused: true, Exit: &three, Error: refuse}, nil
	case exit != 0:
		s.exit = 0
		return agentapi.LifecycleDone{Exit: &exit, Error: fmt.Sprintf("the hook %s failed (exit status %d)", fb.Name, exit)}, nil
	case fail != "":
		s.failWith = ""
		return agentapi.LifecycleDone{Error: fail}, nil
	}
	var pending []string
	if fb.Name == agentapi.HookFirstStart || fb.Name == agentapi.HookConfigure {
		if fb.Unit != "" {
			a.w.recordLocked(a.name, fb.Restart, fb.ParametersDir, fb.Name == agentapi.HookFirstStart)
			pending = a.w.pendingLocked(a.name, fb.Restart, fb.ParametersDir)
		}
	}
	if fb.Name == agentapi.HookFirstStart {
		s.booted = true
		go a.w.serviceSay(a.name)
	} else if len(pending) > 0 || fb.Unit != "" {
		go a.w.serviceSay(a.name)
	}
	zero := 0
	return agentapi.LifecycleDone{OK: true, Exit: &zero, Files: s.publishedLocked(fb.Publish), Pending: pending}, nil
}

// LifecycleApply implements incus.LifecycleAgent.
func (a *agentConn) LifecycleApply(ctx context.Context) (bool, error) {
	if err := a.serviceCheck(); err != nil {
		return false, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	return !a.w.oldApply, nil
}

// RestartApp implements incus.LifecycleAgent: the unit restarts, the application is launched with what was configured, and it answers again after
// the time a test set. The fake holds the request to what the real agent accepts (a unit name, the names of parameters).
func (a *agentConn) RestartApp(ctx context.Context, r agentapi.LifecycleRestart, out func(string)) (agentapi.LifecycleDone, error) {
	if err := a.serviceCheck(); err != nil {
		return agentapi.LifecycleDone{}, err
	}
	a.w.mu.Lock()
	if a.w.oldApply {
		a.w.mu.Unlock()
		return agentapi.LifecycleDone{}, host.ErrLifecycleApplyUnsupported
	}
	s := a.w.svc(a.name)
	s.restartReqs = append(s.restartReqs, r)
	fail, hold := s.restartFail, s.restartHold
	s.restartFail, s.restartHold = "", 0
	s.restarting = true
	s.launch, s.restarts = s.configured, s.restarts+1
	if s.launch == nil {
		s.launch = map[string]string{}
	}
	s.active = true
	a.w.mu.Unlock()
	a.w.serviceSay(a.name)
	out("Restarting " + r.Unit)
	finish := func() {
		a.w.mu.Lock()
		s.restarting = false
		a.w.mu.Unlock()
		a.w.serviceSay(a.name)
	}
	select {
	case <-time.After(hold):
	case <-ctx.Done():
		finish()
		return agentapi.LifecycleDone{}, context.Cause(ctx)
	}
	defer finish()
	if fail != "" {
		return agentapi.LifecycleDone{Error: fail}, nil
	}
	out("The application answers again")
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	return agentapi.LifecycleDone{OK: true, Pending: a.w.pendingLocked(a.name, r.Restart, r.ParametersDir)}, nil
}

// RecordParameters implements incus.LifecycleAgent.
func (a *agentConn) RecordParameters(ctx context.Context, r agentapi.LifecycleRestart) (agentapi.LifecycleDone, error) {
	if err := a.serviceCheck(); err != nil {
		return agentapi.LifecycleDone{}, err
	}
	a.w.mu.Lock()
	if a.w.oldApply {
		a.w.mu.Unlock()
		return agentapi.LifecycleDone{}, host.ErrLifecycleApplyUnsupported
	}
	s := a.w.svc(a.name)
	s.stateReqs = append(s.stateReqs, r)
	a.w.recordLocked(a.name, r.Restart, r.ParametersDir, false)
	pending := a.w.pendingLocked(a.name, r.Restart, r.ParametersDir)
	a.w.mu.Unlock()
	a.w.serviceSay(a.name)
	return agentapi.LifecycleDone{OK: true, Pending: pending}, nil
}

func (w *World) missingCredentialsLocked(g *guest, fb agentapi.LifecycleHook) string {
	if m := w.missingFilesLocked(g, fb.CredentialsDir, fb.Keys); m != "" {
		return m
	}
	if fb.ParametersDir != "" {
		return w.missingFilesLocked(g, fb.ParametersDir, fb.ParameterKeys)
	}
	return ""
}

// missingFilesLocked is the first of the files (keys) that the guest's projected volume at dir lacks, "" when it has them all.
func (w *World) missingFilesLocked(g *guest, dir string, keys []string) string {
	if g == nil || g.vol == nil {
		if len(keys) > 0 {
			return keys[0]
		}
		return ""
	}
	for _, p := range g.vol.proj {
		if path.Clean(p.Path) != path.Clean(dir) {
			continue
		}
		have := map[string]bool{}
		for _, f := range p.Files {
			have[f.Name] = true
		}
		for _, k := range keys {
			if !have[k] {
				return k
			}
		}
		return ""
	}
	if len(keys) > 0 {
		return keys[0]
	}
	return ""
}

// SetServiceReport sets what the guest says of its service, whatever the first start did; a watching stream hears it at once. nil
// goes back to following the first start.
func (w *World) SetServiceReport(instance string, r *agentapi.LifecycleReport) {
	w.mu.Lock()
	w.svc(instance).report = r
	w.mu.Unlock()
	w.serviceSay(instance)
}

// FailFirstStart makes the next hook of a machine fail with this message.
func (w *World) FailFirstStart(instance, msg string) {
	w.mu.Lock()
	w.svc(instance).failWith = msg
	w.mu.Unlock()
}

// FailFirstStartWithExit makes the next hook of a machine fail with this exit status (not 0 or 3).
func (w *World) FailFirstStartWithExit(instance string, status int) {
	w.mu.Lock()
	w.svc(instance).exit = status
	w.mu.Unlock()
}

// RefuseFirstStart makes the next hook of a machine refuse (exit status 3: nothing was changed) with this reason.
func (w *World) RefuseFirstStart(instance, reason string) {
	w.mu.Lock()
	w.svc(instance).refuse = reason
	w.mu.Unlock()
}

// EchoInFirstStart makes the hook of a machine print this text (a script that says a secret).
func (w *World) EchoInFirstStart(instance, text string) {
	w.mu.Lock()
	w.svc(instance).echo = text
	w.mu.Unlock()
}

// FirstStartRuns is how many times the guest ran a machine's hooks (a second request for the first start finds it done).
func (w *World) FirstStartRuns(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.svc(instance).runs
}

// HookRequests are the hooks the machine's agent was asked to run.
func (w *World) HookRequests(instance string) []agentapi.LifecycleHook {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.LifecycleHook(nil), w.svc(instance).requests...)
}

// ServiceWatchOpen is the number of service watch streams open on an instance now.
func (w *World) ServiceWatchOpen(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.serviceStreams {
		if s.name == instance && !s.isDone() {
			n++
		}
	}
	return n
}

// ServiceInject sends a line as the guest could (not what its own checks would make): the host must refuse what is not valid.
func (w *World) ServiceInject(instance string, ev agentapi.LifecycleEvent) {
	for _, s := range w.serviceOpen(instance) {
		select {
		case s.ch <- ev:
		case <-s.done:
		}
	}
}

func (w *World) serviceOpen(instance string) []*fakeService {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*fakeService
	for _, s := range w.serviceStreams {
		if (instance == "" || s.name == instance) && !s.isDone() {
			out = append(out, s)
		}
	}
	return out
}

func (w *World) serviceSay(instance string) {
	for _, s := range w.serviceOpen(instance) {
		w.mu.Lock()
		st := w.serviceReportLocked(s.name)
		w.mu.Unlock()
		select {
		case s.ch <- agentapi.LifecycleEvent{State: &st}:
		case <-s.done:
		}
	}
}

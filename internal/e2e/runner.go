package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.starlark.net/starlark"
)

// Status is how a scenario ended.
type Status string

const (
	Pass Status = "PASS"
	Fail Status = "FAIL"
	Skip Status = "SKIP"
	// NotRun: the scenario is not meant for this target. It is neither a pass
	// nor a skip: it is left out, and listed so that nothing disappears silently.
	NotRun Status = "NOTRUN"
)

// Result is the outcome of one scenario in one iteration.
type Result struct {
	Scenario  string        `json:"scenario"`
	Iteration int           `json:"iteration"`
	Status    Status        `json:"status"`
	Reason    string        `json:"reason,omitempty"`    // why skipped, or the one-line failure
	Detail    string        `json:"detail,omitempty"`    // the full failure report
	SkipCaps  []string      `json:"skip_caps,omitempty"` // capabilities whose absence caused a skip
	Leaks     []string      `json:"leaks,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
	LogFile   string        `json:"log_file,omitempty"`
	Summary   string        `json:"summary,omitempty"`
}

// RunScenario runs one scenario to its end, cleans up after it and checks
// what it left behind.
func RunScenario(ctx context.Context, cfg *Config, sc *Scenario) Result {
	res := Result{Scenario: sc.Name, Summary: sc.Meta.Summary}
	tgt := cfg.Target
	if !matchesTarget(sc, tgt) {
		res.Status = NotRun
		res.Reason = fmt.Sprintf("meant for %s; this is %s", strings.Join(sc.Meta.Targets, ", "), tgt.Name())
		return res
	}
	caps := cfg.Caps()
	var missing, why []string
	for _, c := range sc.Meta.Requires {
		if r := caps.Missing(c); r != "" {
			missing = append(missing, c)
			why = append(why, fmt.Sprintf("%s: %s", c, r))
		}
	}
	if len(missing) > 0 {
		res.Status, res.SkipCaps = Skip, missing
		res.Reason = "needs " + strings.Join(why, "; ")
		return res
	}

	s := newSession(cfg, sc)
	s.start = time.Now()
	res.LogFile = filepath.Join(cfg.OutDir, "logs", sc.Name+".log")
	sctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	s.ctx = sctx
	err := s.execute(sctx)
	timedOut := sctx.Err() != nil && ctx.Err() == nil
	cancel()
	res.Duration = time.Since(s.start)

	var sk *skipSignal
	failed := false
	switch {
	case err != nil && errors.As(err, &sk):
		res.Status, res.Reason = Skip, sk.Reason
	case err != nil:
		failed = true
		res.Status = Fail
		res.Reason, res.Detail = describeFailure(err, timedOut, cfg.Timeout)
	default:
		res.Status = Pass
	}

	// Cleanup runs whatever happened, and judges the scenario once more.
	res.Leaks = s.finish(ctx, failed)
	if len(res.Leaks) > 0 || len(s.problems) > 0 {
		extra := strings.Join(append(append([]string{}, s.problems...), res.Leaks...), "\n    ")
		if res.Status != Fail {
			res.Status, res.Reason = Fail, "left things behind or could not clean up"
		}
		res.Detail += "\n  after the scenario:\n    " + extra
		failed = true
	}
	if s.didReset {
		s.restoreDefaults(ctx)
	}

	logText, _ := tgt.DaemonLog(context.WithoutCancel(ctx), s.start)
	res.Detail = strings.TrimLeft(res.Detail, "\n")
	if failed {
		if len(s.opNotes) > 0 {
			res.Detail += "\n  operations that did not succeed:\n    " + strings.Join(s.opNotes, "\n    ")
		}
		if strings.TrimSpace(logText) != "" {
			res.Detail += "\n  daemon log of this scenario (last 40 lines):\n    " + strings.ReplaceAll(tailLines(strings.TrimSpace(logText), 40), "\n", "\n    ")
		} else {
			res.Detail += "\n  daemon log of this scenario: (nothing)"
		}
	}
	writeScenarioLog(res, s, logText)
	return res
}

func matchesTarget(sc *Scenario, t Target) bool {
	for _, k := range t.Kinds() {
		if contains(sc.Meta.Targets, k) {
			return true
		}
	}
	return false
}

// restoreDefaults puts the target back to its normal setup after a scenario
// that changed the daemon's configuration or wiped Incus, so that the next
// scenario starts from a known state.
func (s *Session) restoreDefaults(ctx context.Context) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	var err error
	switch {
	case s.caps.Missing(CapReset) == "":
		err = s.target.Reset(cctx, DefaultReset)
	case s.caps.Missing(CapDaemonConfig) == "":
		err = s.target.DaemonConfig(cctx, "")
	}
	if err != nil {
		s.logf("restoring the default setup failed: %v", err)
		s.problems = append(s.problems, "restoring the default setup failed: "+err.Error())
	}
}

func describeFailure(err error, timedOut bool, timeout time.Duration) (reason, detail string) {
	var se *StepError
	var f *failure
	switch {
	case timedOut:
		reason = fmt.Sprintf("timed out after %s (--scenario-timeout)", timeout)
	case errors.As(err, &se):
		reason = se.Error()
	default:
		reason = err.Error()
	}
	var b strings.Builder
	var ee *starlark.EvalError
	switch {
	case errors.As(err, &se):
		fmt.Fprintf(&b, "  %s: %s() failed: %v", se.Pos, se.Builtin, se.Err)
		if se.X != nil {
			fmt.Fprintf(&b, "\n  request: %s", se.X)
		}
	case errors.As(err, &ee):
		fmt.Fprintf(&b, "  %s", ee.Backtrace())
	default:
		fmt.Fprintf(&b, "  %v", err)
	}
	if timedOut {
		fmt.Fprintf(&b, "\n  the scenario did not finish within %s", timeout)
	}
	_ = f
	return reason, b.String()
}

func writeScenarioLog(res Result, s *Session, daemonLog string) {
	if res.LogFile == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(res.LogFile), 0o755); err != nil {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "scenario %s on %s: %s (%s)\n%s\n\n", res.Scenario, s.target.Name(), res.Status, res.Duration.Round(time.Millisecond), res.Summary)
	if res.Reason != "" {
		fmt.Fprintf(&b, "reason: %s\n", res.Reason)
	}
	if res.Detail != "" {
		fmt.Fprintf(&b, "%s\n", res.Detail)
	}
	fmt.Fprintf(&b, "\n--- scenario log\n%s", s.log.String())
	if ex := s.allExchanges(); len(ex) > 0 {
		fmt.Fprintf(&b, "\n--- last API requests (oldest first)\n")
		for _, x := range ex {
			fmt.Fprintf(&b, "%s %s\n", x.At.Format("15:04:05.000"), x)
		}
	}
	fmt.Fprintf(&b, "\n--- daemon log since the scenario began\n%s", daemonLog)
	_ = os.WriteFile(res.LogFile, []byte(b.String()), 0o644)
}

func (s *Session) allExchanges() []Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Exchange
	for _, c := range s.clients {
		out = append(out, c.rec.All()...)
	}
	return out
}

// execute loads the world, then runs the scenario's Starlark.
func (s *Session) execute(ctx context.Context) error {
	c, err := s.api("")
	if err != nil {
		return err
	}
	// An earlier scenario may have left the daemon stopped (a failed one under
	// --keep keeps its objects, not a dead daemon).
	if err := s.ensureDaemon(ctx); err != nil {
		return fmt.Errorf("the daemon is not answering and could not be started: %w", err)
	}
	w, err := gatherWorld(ctx, s.target, c.c)
	if err != nil {
		return fmt.Errorf("cannot list what exists before the scenario (is the daemon up?): %w", err)
	}
	s.world = w
	pre, err := s.predeclared()
	if err != nil {
		return err
	}
	loaded := map[string]starlark.StringDict{}
	loading := map[string]bool{}
	thread := &starlark.Thread{
		Name:  s.sc.Name,
		Print: func(_ *starlark.Thread, msg string) { s.logf("%s", msg) },
	}
	thread.Load = func(th *starlark.Thread, module string) (starlark.StringDict, error) {
		p, err := resolveLoad(s.sc.root, s.sc.Path, module)
		if err != nil {
			return nil, err
		}
		if d, ok := loaded[p]; ok {
			return d, nil
		}
		if loading[p] {
			return nil, fmt.Errorf("load cycle through %s", module)
		}
		loading[p] = true
		defer delete(loading, p)
		d, err := starlark.ExecFileOptions(fileOptions, &starlark.Thread{Name: p, Load: th.Load, Print: th.Print}, p, nil, pre)
		if err != nil {
			return nil, err
		}
		loaded[p] = d
		return d, nil
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			thread.Cancel("the scenario was cancelled or timed out")
		case <-done:
		}
	}()
	_, err = starlark.ExecFileOptions(fileOptions, thread, s.sc.Path, nil, pre)
	if err == nil {
		err = s.browserCheck(ctx)
	}
	return err
}

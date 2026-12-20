package vagrantcli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// trigger is a config.trigger block, checked.
type trigger struct {
	raw     vagrantfile.Trigger
	command bool   // type: :command, which wraps the command once, not each machine
	when    string // before or after
	actions []string
	ignore  []string
	name    string
	info    string
	warn    string
	onError string // halt or continue
	only    []onlyOn
	exit    []int
	abort   *int
	run     *hostCmd
	remote  *remoteCmd
}

type onlyOn struct {
	name string
	re   *regexp.Regexp
}

type hostCmd struct {
	inline, path string
	args         []string
	env          map[string]string
}

type remoteCmd struct {
	script     string
	args       []string
	env        map[string]string
	privileged bool
	keepColor  bool
}

// triggerActions are the commands that fire triggers.
var triggerActions = []string{"up", "destroy", "halt", "reload", "provision", "resume", "suspend", "ssh", "ssh_run",
	"snapshot_save", "snapshot_restore", "snapshot_delete", "snapshot_push", "snapshot_pop", "package", "all"}

// parseTrigger checks a trigger. own says that it is written inside a
// machine's config.vm.define block. It reads host files only to see that they
// exist when a path is given.
func (mp *mapper) parseTrigger(t vagrantfile.Trigger, own bool) *trigger {
	tr := &trigger{raw: t, command: t.Type == "command", when: t.When, name: t.Name, info: t.Info, warn: t.Warn, onError: t.OnError, exit: t.ExitCodes, abort: t.Abort}
	setting := "config.trigger." + t.When
	bad := func(format string, a ...any) { mp.problem(t.Line, setting, format, a...) }
	switch t.Type {
	case "hook":
		bad("type: :hook (a hook inside Vagrant's own actions) isn't supported; use the default or type: :command")
	case "command":
		// The documentation: a command trigger isn't tied to a guest, and doesn't
		// work with run_remote or with triggers written inside a guest's block.
		if own {
			bad("type: :command is for the command, not for one machine; write it outside config.vm.define")
		}
		if t.RunRemote != nil {
			bad("type: :command can't use run_remote: it isn't tied to a machine; use run (on the host)")
		}
		if len(t.OnlyOn) > 0 {
			bad("type: :command can't use only_on: it isn't tied to a machine")
		}
	case "action":
		mp.s.ui.WarnOnce("trigger-action", "", "A trigger with type: :action runs before or after the command of the same name here, not inside Vagrant's internal actions.")
	}
	if t.When != "before" && t.When != "after" {
		bad("a trigger runs before or after an action, not %q", t.When)
	}
	allowed := triggerActions
	if tr.command {
		allowed = append(slices.Clone(triggerActions), "status")
	}
	for _, a := range t.Actions {
		a = strings.TrimPrefix(a, ":")
		if !slices.Contains(allowed, a) {
			bad("the action %q isn't one a trigger can wait for (%s)", a, strings.Join(allowed, ", "))
			continue
		}
		tr.actions = append(tr.actions, a)
	}
	if len(tr.actions) == 0 && len(t.Actions) == 0 {
		bad("the trigger names no action")
	}
	for _, a := range t.Ignore {
		tr.ignore = append(tr.ignore, strings.TrimPrefix(a, ":"))
	}
	switch tr.onError = strings.TrimPrefix(tr.onError, ":"); tr.onError {
	case "", "halt":
		tr.onError = "halt"
	case "continue":
	default:
		bad("on_error must be :halt or :continue, not %q", t.OnError)
	}
	if len(tr.exit) == 0 {
		tr.exit = []int{0}
	}
	for _, o := range t.OnlyOn {
		if m := regexArg.FindStringSubmatch(o); m != nil {
			re, err := regexp.Compile(m[1])
			if err != nil {
				bad("only_on %s isn't a valid regular expression: %v", o, err)
				continue
			}
			tr.only = append(tr.only, onlyOn{re: re})
		} else {
			tr.only = append(tr.only, onlyOn{name: o})
		}
	}
	if t.Run != nil {
		o := newOpts(setting+" run", t.Run)
		h := &hostCmd{}
		h.inline, _ = o.str("inline")
		h.path, _ = o.str("path")
		h.args, _ = o.strs("args")
		h.env, _ = o.strMap("env")
		o.ignore("name")
		if (h.inline == "") == (h.path == "") {
			o.errf("give inline or path")
		}
		if h.path != "" {
			if p, err := mp.hostPath(h.path); err != nil {
				o.errf("%v", err)
			} else {
				h.path = p
			}
		}
		o.leftovers()
		for _, e := range o.errs {
			bad("run: %s", e)
		}
		tr.run = h
	}
	if t.RunRemote != nil {
		o := newOpts(setting+" run_remote", t.RunRemote)
		o.ignore("name")
		sh := mp.shell(o, t.Line, setting+" run_remote")
		o.leftovers()
		for _, e := range o.errs {
			bad("run_remote: %s", e)
		}
		tr.remote = &remoteCmd{script: sh.Script, args: sh.Args, env: sh.Env, privileged: sh.Privileged, keepColor: sh.keepColor}
		mp.out.Secrets = append(mp.out.Secrets, sh.secrets...)
	}
	return tr
}

// triggers returns what runs around a machine's part of a command: the outer
// configuration's triggers, then its own. The loader keeps the two lists apart,
// so each trigger is in one of them only. Triggers with type: :command are
// checked here too, and left out: they run once for the command
// (commandTriggers).
func (mp *mapper) triggers(m vagrantfile.Machine) []trigger {
	var out []trigger
	for i, list := range [][]vagrantfile.Trigger{mp.cfg.Triggers, m.Triggers} {
		for _, t := range list {
			if tr := mp.parseTrigger(t, i == 1); !tr.command {
				out = append(out, *tr)
			}
		}
	}
	return out
}

// commandTriggers returns the triggers with type: :command, which are written
// outside any machine's block and run once for the command.
func (mp *mapper) commandTriggers() []trigger {
	var out []trigger
	for _, t := range mp.cfg.Triggers {
		if tr := mp.parseTrigger(t, false); tr.command {
			out = append(out, *tr)
		}
	}
	return out
}

// hostSteps lists the work only the CLI does, for the spec's host_steps.
func (mp *mapper) hostSteps() {
	add := func(machine, desc string) {
		if len(desc) > 1000 {
			desc = desc[:1000]
		}
		mp.out.Spec.HostSteps = append(mp.out.Spec.HostSteps, api.HostStep{Machine: api.Name(machine), Description: desc})
	}
	describe := func(t vagrantfile.Trigger) string {
		var what []string
		if t.Run != nil {
			if p, ok := t.Run["path"].(string); ok && p != "" {
				what = append(what, "runs "+p+" on the host")
			} else {
				what = append(what, "runs a command on the host")
			}
		}
		if t.RunRemote != nil {
			what = append(what, "runs a script in the machine")
		}
		if len(what) == 0 {
			return ""
		}
		acts := strings.Join(t.Actions, ", ")
		return fmt.Sprintf("trigger %s %s: %s", t.When, acts, strings.Join(what, " and "))
	}
	for _, t := range mp.cfg.Triggers {
		if d := describe(t); d != "" {
			add("", d)
		}
	}
	for _, m := range mp.cfg.Machines {
		for _, t := range m.Triggers {
			if d := describe(t); d != "" {
				add(m.Name, d)
			}
		}
		for _, p := range m.Provisioners {
			if p.Type == "ansible" {
				add(m.Name, fmt.Sprintf("provisioner %q runs ansible-playbook on the host", p.Name))
			}
		}
	}
}

// matches says whether the trigger applies to this action on this machine.
func (t *trigger) matches(when, action, machine string) bool {
	if t.when != when {
		return false
	}
	if !(slices.Contains(t.actions, action) || slices.Contains(t.actions, "all") && !slices.Contains(t.ignore, action)) {
		return false
	}
	if len(t.only) == 0 {
		return true
	}
	for _, o := range t.only {
		if o.re != nil && o.re.MatchString(machine) || o.name == machine {
			return true
		}
	}
	return false
}

// triggersFor returns the triggers of a machine from the loaded Vagrantfile,
// or none (with a warning, once) if they can't be read.
func (s *session) triggersFor(proj *project, cfg *vagrantfile.Config, machine string) []trigger {
	if cfg == nil || proj == nil {
		return nil
	}
	for _, m := range cfg.Machines {
		if m.Name != machine {
			continue
		}
		mp := &mapper{s: s, proj: proj, cfg: cfg, dry: true, out: &mapped{KeepColor: map[string]bool{}}, cur: machine, remote: map[string]string{}}
		out := mp.triggers(m)
		if len(mp.probs) > 0 {
			s.ui.WarnOnce("triggers-bad", "", "The triggers of the Vagrantfile have problems, so none runs: "+strings.Join(mp.probs, "; "))
			return nil
		}
		return out
	}
	return nil
}

// commandTriggersFor returns the :command triggers of the loaded Vagrantfile,
// or none (with a warning, once) if they can't be read.
func (s *session) commandTriggersFor(ts *targetSet) []trigger {
	if ts == nil || ts.Cfg == nil || ts.Proj == nil {
		return nil
	}
	mp := &mapper{s: s, proj: ts.Proj, cfg: ts.Cfg, dry: true, out: &mapped{KeepColor: map[string]bool{}}, remote: map[string]string{}}
	out := mp.commandTriggers()
	if len(mp.probs) > 0 {
		s.ui.WarnOnce("triggers-bad", "", "The triggers of the Vagrantfile have problems, so none runs: "+strings.Join(mp.probs, "; "))
		return nil
	}
	return out
}

// fireCommand runs the triggers with type: :command that wait for a command,
// once, whatever number of machines the command names.
func (s *session) fireCommand(ts *targetSet, when, action string) error {
	return s.fire(s.ctx, s.commandTriggersFor(ts), when, action, ts, "")
}

// fire runs the triggers that wait for an action on a machine. A trigger that
// fails stops the command, unless it says on_error :continue. A trigger with
// abort ends the command with that status after it ran.
func (s *session) fire(ctx context.Context, trs []trigger, when, action string, ts *targetSet, machine string) error {
	for i := range trs {
		t := &trs[i]
		if !t.matches(when, action, machine) {
			continue
		}
		label := t.name
		if label == "" {
			label = fmt.Sprintf("%s %s", when, action)
		}
		s.ui.Info(machine, "Running trigger: "+label+"...")
		if t.info != "" {
			s.ui.Info(machine, t.info)
		}
		if t.warn != "" {
			s.ui.Warn(machine, t.warn)
		}
		var err error
		switch {
		case t.run != nil:
			err = s.runHostTrigger(ctx, ts, t, machine)
		case t.remote != nil:
			err = s.runRemoteTrigger(ctx, ts, t, machine)
		}
		if err != nil {
			if t.onError == "continue" {
				s.ui.Warn(machine, fmt.Sprintf("The trigger %q failed (%v); going on because of on_error :continue.", label, err))
			} else if ctx.Err() == nil {
				return failf("The trigger %q failed: %v", label, err)
			} else {
				return ctx.Err()
			}
		}
		if t.abort != nil {
			return &exitError{Code: *t.abort, Msg: fmt.Sprintf("The trigger %q stopped the command (abort).", label)}
		}
	}
	return nil
}

func (s *session) runHostTrigger(ctx context.Context, ts *targetSet, t *trigger, machine string) error {
	h := t.run
	var cmd *exec.Cmd
	if h.inline != "" {
		cmd = s.a.Command(ctx, "/bin/sh", append([]string{"-c", h.inline, "sh"}, h.args...)...)
	} else {
		cmd = s.a.Command(ctx, h.path, h.args...)
	}
	if ts != nil && ts.Proj != nil {
		cmd.Dir = ts.Proj.Dir
	}
	cmd.Env = os.Environ()
	for _, k := range sortedKeys(h.env) {
		cmd.Env = append(cmd.Env, k+"="+h.env[k])
	}
	code, err := s.runLines(cmd, machine, false)
	if err != nil {
		return err
	}
	if !slices.Contains(t.exit, code) {
		return fmt.Errorf("it exited with status %d (allowed: %v)", code, t.exit)
	}
	return nil
}

func (s *session) runRemoteTrigger(ctx context.Context, ts *targetSet, t *trigger, machine string) error {
	if ts == nil {
		return errors.New("no machine to run it in")
	}
	r := t.remote
	code, err := s.execInMachine(ctx, ts, machine, execSpec{script: r.script, args: r.args, env: r.env, privileged: r.privileged, keepColor: r.keepColor, prefix: true})
	if err != nil {
		return err
	}
	if !slices.Contains(t.exit, code) {
		return fmt.Errorf("it exited with status %d (allowed: %v)", code, t.exit)
	}
	return nil
}

// runLines runs a host command and shows its output line by line, prefixed
// with the machine's name. It returns the exit status; err is set only when
// the command couldn't run at all.
func (s *session) runLines(cmd *exec.Cmd, machine string, keepColor bool) (int, error) {
	out := s.lineWriter(machine, false, keepColor)
	errw := s.lineWriter(machine, true, keepColor)
	cmd.Stdout, cmd.Stderr = out, errw
	s.sig.child(1)
	defer s.sig.child(-1)
	err := cmd.Run()
	out.Close()
	errw.Close()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	}
	return 0, err
}

// lineWriter shows what is written to it, a line at a time.
type lineWriter struct {
	s         *session
	machine   string
	stderr    bool
	keepColor bool
	pr        *io.PipeReader
	pw        *io.PipeWriter
	done      chan struct{}
}

func (s *session) lineWriter(machine string, stderr, keepColor bool) *lineWriter {
	pr, pw := io.Pipe()
	w := &lineWriter{s: s, machine: machine, stderr: stderr, keepColor: keepColor, pr: pr, pw: pw, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		br := bufio.NewReaderSize(pr, 64<<10)
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				line = strings.TrimRight(line, "\r\n")
				s.ui.Detail(machine, cleanText(line, keepColor), stderr)
			}
			if err != nil {
				_, _ = io.Copy(io.Discard, pr)
				return
			}
		}
	}()
	return w
}

func (w *lineWriter) Write(p []byte) (int, error) { return w.pw.Write(p) }

// Close ends the writer and waits until everything was shown.
func (w *lineWriter) Close() {
	_ = w.pw.Close()
	<-w.done
}

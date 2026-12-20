package vagrantcli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// timeline records, at the moment a host trigger starts, which trigger it is
// (the text after "echo ") and the state of each machine at that moment. The
// requests that reach the daemon are in it too ("POST up"), in arrival order.
type timeline struct {
	mu     sync.Mutex
	events []string
}

func (tl *timeline) add(e string) {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	tl.events = append(tl.events, e)
}

func (tl *timeline) list() []string {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	return append([]string(nil), tl.events...)
}

// triggerTimeline makes p record its triggers and the daemon's operations.
// Machines are looked at by name.
func triggerTimeline(t *testing.T, r *rig, p *run, machines ...string) *timeline {
	t.Helper()
	tl := &timeline{}
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == "POST" && strings.Contains(req.URL.Path, "/:") {
			body, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(body))
			op := req.URL.Path[strings.LastIndex(req.URL.Path, "/:")+2:]
			tl.add(fmt.Sprintf("request %s %s", op, machinesIn(string(body))))
		}
		return false
	})
	p.env = map[string]string{"WEI_SOCKET": sock}
	p.tweak = func(a *App) {
		orig := a.Command
		a.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "/bin/sh" && len(args) >= 2 && args[0] == "-c" {
				states := make([]string, 0, len(machines))
				rec, ok, _ := readRecord(p.dir)
				for _, m := range machines {
					st := "?"
					if ok {
						if mm, err := r.cl.GetMachine(ctx, rec.Name, m); err == nil {
							st = string(mm.State)
						}
					}
					states = append(states, m+"="+st)
				}
				label, _, _ := strings.Cut(strings.TrimPrefix(args[1], "echo "), ";")
				tl.add("trigger " + label + " [" + strings.Join(states, " ") + "]")
			}
			return orig(ctx, name, args...)
		}
	}
	return tl
}

// machinesIn pulls the machine names out of a request body, as "a,b".
func machinesIn(body string) string {
	i := strings.Index(body, `"machines":[`)
	if i < 0 {
		return "-"
	}
	rest := body[i+len(`"machines":[`):]
	rest = rest[:strings.Index(rest, "]")]
	return strings.ReplaceAll(strings.ReplaceAll(rest, `"`, ""), " ", "")
}

func echo(label string) map[string]any { return hostRun("echo " + label) }

func trig(when, action, label string) vagrantfile.Trigger {
	return vagrantfile.Trigger{When: when, Actions: []string{action}, Name: label, Line: 3, Run: echo(label)}
}

func abProject(a, b []vagrantfile.Trigger, outer ...vagrantfile.Trigger) *vagrantfile.Config {
	ma, mb := machine("a"), machine("b")
	ma.Triggers, mb.Triggers = a, b
	return &vagrantfile.Config{Machines: []vagrantfile.Machine{ma, mb}, Triggers: outer}
}

func wantEvents(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// With --no-parallel the triggers of each machine surround that machine's
// part: the machine is made after its before-trigger and before its
// after-trigger, and the next machine's triggers come after all of that.
func TestTriggersSurroundEachMachinesPartOneAfterAnother(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	outer := trig("before", "up", "outer")
	p := r.project(abProject(
		[]vagrantfile.Trigger{trig("before", "up", "a-before"), trig("after", "up", "a-after")},
		[]vagrantfile.Trigger{trig("before", "up", "b-before"), trig("after", "up", "b-after")}, outer))
	tl := triggerTimeline(t, r, p, "a", "b")
	res := p.must("up", "a", "b", "--no-parallel")
	// the order of the output follows too
	if !(strings.Index(res.out, "a: Running trigger: a-after") < strings.Index(res.out, "b: Running trigger: outer")) {
		t.Errorf("the output of b's triggers is before a's after-trigger:\n%s", res.out)
	}
	wantEvents(t, tl.list(),
		"trigger outer [a=not_created b=not_created]",
		"trigger a-before [a=not_created b=not_created]",
		"request up a",
		"trigger a-after [a=running b=not_created]",
		"trigger outer [a=running b=not_created]",
		"trigger b-before [a=running b=not_created]",
		"request up b",
		"trigger b-after [a=running b=running]")
}

// Without --no-parallel the machines that have triggers go at the same time,
// each in a request of its own with its own triggers around it; the machines
// without any stay together in one request.
func TestTriggersSurroundEachMachinesPartInParallel(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	ma, mb, mc := machine("a"), machine("b"), machine("c")
	mb.Triggers = []vagrantfile.Trigger{trig("before", "up", "b-before"), trig("after", "up", "b-after")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{ma, mb, mc}})
	tl := triggerTimeline(t, r, p, "b")
	p.must("up")
	ev := tl.list()
	pos := func(want string) int {
		for i, e := range ev {
			if e == want {
				return i
			}
		}
		t.Errorf("no %q in %v", want, ev)
		return -1
	}
	if !(pos("trigger b-before [b=not_created]") < pos("request up b") && pos("request up b") < pos("trigger b-after [b=running]")) {
		t.Errorf("b's triggers don't surround b's request: %v", ev)
	}
	pos("request up a,c")
	if len(ev) != 4 {
		t.Errorf("events: %v (one request for b, one for a and c)", ev)
	}
}

// A project with no trigger for the command sends one request for all machines.
func TestNoTriggersKeepOneRequest(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(abProject(nil, []vagrantfile.Trigger{trig("before", "halt", "b-halt")}))
	tl := triggerTimeline(t, r, p, "a", "b")
	p.must("up")
	wantEvents(t, tl.list(), "request up a,b")
	p.must("up", "--no-parallel")
	p.must("suspend", "a")
	wantEvents(t, tl.list()[1:], "request up a,b", "request suspend a")
}

func TestOnlyOnLimitsTheMachinesThatGetTheirOwnRequest(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	outer := trig("after", "up", "outer")
	outer.OnlyOn = []string{"b"}
	p := r.project(abProject(nil, nil, outer))
	tl := triggerTimeline(t, r, p, "a", "b")
	p.must("up", "a", "b", "--no-parallel")
	wantEvents(t, tl.list(),
		"request up a",
		"request up b",
		"trigger outer [a=running b=running]")
}

// The commands that act on machines one request at a time each get their
// triggers around each machine's request.
func TestEveryLifecycleCommandSurroundsEachMachine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	// The machines' parts run side by side, and the timeline looks at a's state at every trigger: b's triggers have names of their own, so that
	// the ones looked at are a's.
	var trsA, trsB []vagrantfile.Trigger
	for _, act := range []string{"reload", "provision", "halt", "suspend", "resume", "destroy"} {
		trsA = append(trsA, trig("before", act, "before-"+act), trig("after", act, "after-"+act))
		trsB = append(trsB, trig("before", act, "b-before-"+act), trig("after", act, "b-after-"+act))
	}
	p := r.project(abProject(trsA, trsB))
	tl := triggerTimeline(t, r, p, "a")
	p.must("up")
	steps := []struct {
		args  []string
		op    string
		after string // the state of a in the after-trigger
	}{
		{[]string{"provision"}, "provision", "running"},
		{[]string{"reload"}, "reload", "running"},
		{[]string{"suspend"}, "suspend", "saved"},
		{[]string{"resume"}, "resume", "running"},
		{[]string{"halt"}, "halt", "poweroff"},
		{[]string{"destroy", "-f"}, "destroy", "not_created"},
	}
	for _, st := range steps {
		before := len(tl.list())
		p.must(st.args...)
		got := tl.list()[before:]
		reqs, aBefore, aAfter := 0, -1, -1
		for i, e := range got {
			switch {
			case strings.HasPrefix(e, "request "+st.op+" "):
				reqs++
			case strings.HasPrefix(e, "trigger before-"+st.op+" "):
				aBefore = i
			case strings.HasPrefix(e, "trigger after-"+st.op+" "):
				aAfter = i
				if !strings.Contains(e, "[a="+st.after+"]") {
					t.Errorf("%s: %s", st.op, e)
				}
			}
		}
		// two machines, both with triggers: two requests, one each; the triggers of a
		// are the 1st and 3rd of the four that run before and after in a's unit
		if reqs != 2 || aBefore < 0 || aAfter < 0 {
			t.Errorf("%s: %d requests, events %v", st.op, reqs, got)
		}
	}
}

// A before-trigger that fails stops the command for that machine; with
// --no-parallel the machines after it are not started.
func TestTriggerFailureOfOneMachineOneAfterAnother(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	bad := trig("before", "up", "a-before")
	bad.Run = hostRun("echo a-before; exit 2")
	p := r.project(abProject([]vagrantfile.Trigger{bad}, []vagrantfile.Trigger{trig("before", "up", "b-before")}))
	tl := triggerTimeline(t, r, p, "a", "b")
	res := p.do("up", "a", "b", "--no-parallel")
	if res.code != 1 {
		t.Errorf("exit %d\n%s", res.code, res.errOut)
	}
	contains(t, "message", res.errOut, `"a-before"`, "status 2")
	wantEvents(t, tl.list(), "trigger a-before [a=not_created b=not_created]")
	wantStates(t, p.must("status").out, "a", "not created", "b", "not created")
}

// In parallel the other machine's part is not stopped by a failing trigger.
func TestTriggerFailureOfOneMachineInParallel(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	bad := trig("before", "up", "a-before")
	bad.Run = hostRun("echo a-before; exit 2")
	p := r.project(abProject([]vagrantfile.Trigger{bad}, []vagrantfile.Trigger{trig("after", "up", "b-after")}))
	tl := triggerTimeline(t, r, p, "a", "b")
	res := p.do("up")
	if res.code != 1 {
		t.Errorf("exit %d\n%s", res.code, res.errOut)
	}
	contains(t, "message", res.errOut, `"a-before"`)
	contains(t, "b's after-trigger ran", strings.Join(tl.list(), "\n"), "trigger b-after [a=not_created b=running]")
	out := p.must("status").out
	wantStates(t, out, "a", "not created", "b", "running")
}

// on_error :continue goes on with the machine and the next ones.
func TestTriggerOnErrorContinueGoesOnWithTheMachines(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	bad := trig("before", "up", "a-before")
	bad.Run, bad.OnError = hostRun("echo a-before; exit 2"), "continue"
	p := r.project(abProject([]vagrantfile.Trigger{bad}, []vagrantfile.Trigger{trig("before", "up", "b-before")}))
	res := p.must("up", "--no-parallel")
	contains(t, "warning", res.out+res.errOut, "on_error :continue")
	out := p.must("status").out
	wantStates(t, out, "a", "running", "b", "running")
}

// abort ends the command with its status, and with --no-parallel the machines
// after the one that aborted are not started.
func TestTriggerAbortOfOneMachineEndsTheCommand(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	stop := trig("after", "up", "a-after")
	stop.Abort = new(int)
	*stop.Abort = 7
	p := r.project(abProject([]vagrantfile.Trigger{stop}, []vagrantfile.Trigger{trig("before", "up", "b-before")}))
	tl := triggerTimeline(t, r, p, "a", "b")
	res := p.do("up", "--no-parallel")
	if res.code != 7 {
		t.Errorf("exit %d, want 7\n%s", res.code, res.errOut)
	}
	wantEvents(t, tl.list(), "request up a", "trigger a-after [a=running b=not_created]")
	wantStates(t, p.must("status").out, "a", "running", "b", "not created")
}

// type: :command triggers run once for the command, whatever the number of
// machines, before everything and after all of the machines' parts.
func TestCommandTriggersRunOnce(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	before, after := trig("before", "up", "cmd-before"), trig("after", "up", "cmd-after")
	before.Type, after.Type = "command", "command"
	p := r.project(abProject(
		[]vagrantfile.Trigger{trig("before", "up", "a-before")}, []vagrantfile.Trigger{trig("after", "up", "b-after")},
		before, after))
	tl := triggerTimeline(t, r, p, "a", "b")
	p.must("up", "--no-parallel")
	ev := tl.list()
	if len(ev) < 2 || ev[0] != "trigger cmd-before [a=? b=?]" || ev[len(ev)-1] != "trigger cmd-after [a=running b=running]" {
		t.Errorf("events: %v", ev)
	}
	n := 0
	for _, e := range ev {
		if strings.HasPrefix(e, "trigger cmd-") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the command triggers ran %d times: %v", n, ev)
	}
	// an action the trigger doesn't wait for doesn't fire it
	tl2 := len(tl.list())
	p.must("halt")
	for _, e := range tl.list()[tl2:] {
		if strings.Contains(e, "cmd-") {
			t.Errorf("a trigger for up ran for halt: %s", e)
		}
	}
}

// The documented example of a command trigger waits for status.
func TestCommandTriggerOnStatus(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	tr := vagrantfile.Trigger{When: "after", Actions: []string{"status"}, Type: "command", Info: "all done", Line: 2}
	p := r.project(abProject(nil, nil, tr))
	res := p.must("status")
	contains(t, "status", res.out, "all done")
	if strings.Index(res.out, "all done") < strings.Index(res.out, "Current machine states") {
		t.Errorf("the after-trigger came before the command's output:\n%s", res.out)
	}
}

func TestCommandTriggersThatCantBeRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  func(cfg *vagrantfile.Config)
		want string
	}{
		{"inside a machine's block", func(cfg *vagrantfile.Config) {
			tr := trig("before", "up", "x")
			tr.Type = "command"
			cfg.Machines[0].Triggers = []vagrantfile.Trigger{tr}
		}, "(machine a): type: :command is for the command, not for one machine"},
		{"run_remote", func(cfg *vagrantfile.Config) {
			cfg.Triggers = []vagrantfile.Trigger{{When: "before", Actions: []string{"up"}, Type: "command", Line: 2, RunRemote: map[string]any{"inline": "true"}}}
		}, "type: :command can't use run_remote"},
		{"only_on", func(cfg *vagrantfile.Config) {
			tr := trig("before", "up", "x")
			tr.Type, tr.OnlyOn = "command", []string{"a"}
			cfg.Triggers = []vagrantfile.Trigger{tr}
		}, "type: :command can't use only_on"},
		{"hook", func(cfg *vagrantfile.Config) {
			tr := trig("before", "up", "x")
			tr.Type = "hook"
			cfg.Triggers = []vagrantfile.Trigger{tr}
		}, "type: :hook"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := startRig(t)
			cfg := abProject(nil, nil)
			c.set(cfg)
			res := r.project(cfg).do("up")
			if res.code == 0 {
				t.Fatalf("it ran:\n%s", res.out)
			}
			contains(t, "message", res.errOut, c.want)
		})
	}
}

// wantStates checks the lines of `status`: pairs of a machine and its state.
func wantStates(t *testing.T, out string, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		found := false
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) > 1 && f[0] == pairs[i] && strings.HasPrefix(strings.Join(f[1:], " "), pairs[i+1]) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s isn't %q in\n%s", pairs[i], pairs[i+1], out)
		}
	}
}

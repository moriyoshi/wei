package mcpserver_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"

	"github.com/moriyoshi/wei/internal/screen/screentest"
)

func consoleRig(t *testing.T) (*rig, string, func(tool string, args map[string]any) (string, bool), *mcp.ClientSession) {
	t.Helper()
	r := newRig(t)
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	cs := r.connect(r.screenToken("*"), "")
	text, isErr := call(t, cs, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	if isErr {
		t.Fatal(text)
	}
	h := field(text, "handle")
	return r, h, func(tool string, args map[string]any) (string, bool) {
		args["handle"] = h
		return call(t, cs, tool, args)
	}, cs
}

func TestAConsoleListsAndStartsApplicationsLikeADesktop(t *testing.T) {
	r, _, do, _ := consoleRig(t)
	text, isErr := do("screen_apps", map[string]any{"query": "browser"})
	if isErr || !strings.Contains(text, `id="org.mozilla.firefox"`) || strings.Contains(text, "running windows") {
		t.Fatalf("%v %s", isErr, text)
	}
	text, isErr = do("screen_app_launch", map[string]any{"app": "foot"})
	if isErr || field(text, "outcome") != "started" || !strings.Contains(text, "screen_screenshot") || !strings.Contains(text, "session of dev") {
		t.Fatalf("%v %s", isErr, text)
	}
	if got := r.eng.Fake.ConsoleLaunches("vms", "vm"); len(got) != 1 || got[0].App != "foot" {
		t.Fatalf("%+v", got)
	}
	// An unknown application is a plain not-found, as on a desktop.
	text, isErr = do("screen_app_launch", map[string]any{"app": "nope"})
	if !isErr || !strings.Contains(text, "no application") {
		t.Fatalf("%v %s", isErr, text)
	}
	// The programs that end are told as such.
	text, isErr = do("screen_app_launch", map[string]any{"command": []string{"false"}})
	if isErr || field(text, "outcome") != "exited" || !strings.Contains(text, "exit status 1") || !strings.Contains(text, "within the first seconds") {
		t.Fatalf("%v %s", isErr, text)
	}
}

func TestAConsoleCantTellWhichApplicationsHaveWindows(t *testing.T) {
	r, _, do, _ := consoleRig(t)
	text, isErr := do("screen_apps", map[string]any{"running": true})
	if !isErr || !strings.Contains(text, "screen_screenshot") || !strings.Contains(text, "can't tell") {
		t.Fatalf("%v %s", isErr, text)
	}
	_ = r
}

func TestAConsoleRefusesInWordsAModelCanActOn(t *testing.T) {
	r, _, do, _ := consoleRig(t)
	for _, tc := range []struct {
		reason string
		want   []string
		apps   bool // the menu can still be listed
	}{
		{screentest.ConsoleNoSession, []string{"Nobody is signed in", "screen_input"}, false},
		{screentest.ConsoleLocked, []string{"locked", "Unlock it", "screen_input"}, true},
		{screentest.ConsoleNoGraphicalSession, []string{"not a graphical one", "screenshot"}, false},
		{screentest.ConsoleOtherUser, []string{"root's", "own user", "`app`"}, false},
	} {
		r.eng.Fake.SetConsoleSeat("vms", "vm", screentest.ConsoleSeat{Refuse: tc.reason})
		text, isErr := do("screen_app_launch", map[string]any{"app": "foot"})
		if !isErr {
			t.Errorf("%s: it started: %s", tc.reason, text)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q is not in: %s", tc.reason, w, text)
			}
		}
		if strings.Contains(text, "engine message") {
			t.Errorf("%s: the refusal is ours and not fenced as the machine's text: %s", tc.reason, text)
		}
		text, isErr = do("screen_apps", map[string]any{})
		if isErr == tc.apps {
			t.Errorf("%s: listing: err=%v %s", tc.reason, isErr, text)
		}
	}
	if got := r.eng.Fake.ConsoleLaunches("vms", "vm"); len(got) != 0 {
		t.Fatalf("something was started: %+v", got)
	}
}

func TestACommandOnAConsoleNeedsTheMachinesOwnUsersSession(t *testing.T) {
	r, _, do, _ := consoleRig(t)
	r.eng.Fake.SetConsoleSeat("vms", "vm", screentest.ConsoleSeat{User: "alice", Own: "dev"})
	text, isErr := do("screen_app_launch", map[string]any{"command": []string{"xterm"}})
	if !isErr || !strings.Contains(text, "own user") {
		t.Fatalf("%v %s", isErr, text)
	}
	// An application of the menu starts for whoever is signed in.
	text, isErr = do("screen_app_launch", map[string]any{"app": "foot"})
	if isErr || !strings.Contains(text, "session of alice") {
		t.Fatalf("%v %s", isErr, text)
	}
	r.eng.Fake.SetConsoleSeat("vms", "vm", screentest.ConsoleSeat{User: "dev", Own: "dev"})
	if text, isErr = do("screen_app_launch", map[string]any{"command": []string{"xterm"}}); isErr || field(text, "outcome") != "started" {
		t.Fatalf("%v %s", isErr, text)
	}
}

func TestACommandOnAConsoleNeedsTheTerminalPermission(t *testing.T) {
	r := newRig(t)
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	cs := r.connect(r.screenOnlyToken("vms"), "")
	text, isErr := call(t, cs, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	if isErr {
		t.Fatal(text)
	}
	h := field(text, "handle")
	text, isErr = call(t, cs, "screen_app_launch", map[string]any{"handle": h, "command": []string{"xterm"}})
	if !isErr || !strings.Contains(text, "terminal") {
		t.Fatalf("%v %s", isErr, text)
	}
	if got := r.eng.Fake.ConsoleLaunches("vms", "vm"); len(got) != 0 {
		t.Fatalf("it started something: %+v", got)
	}
	if text, isErr = call(t, cs, "screen_app_launch", map[string]any{"handle": h, "app": "foot"}); isErr || field(text, "outcome") != "started" {
		t.Fatalf("%v %s", isErr, text)
	}
}

func TestAScriptStartsApplicationsOnAConsole(t *testing.T) {
	needScripts(t)
	_, h, _, cs := consoleRig(t)
	text, isErr, _ := screenScript(t, cs, h, `
apps = screen.apps("browser")
puts "found: #{apps.map { |a| a.id }.inspect} running=#{apps[0].running?}"
o = screen.launch("foot")
puts "outcome: #{o.outcome} started=#{o.started?} running=#{o.running?} user=#{o.user} window=#{o.window.inspect}"
c = screen.launch(command: ["false"])
puts "command: #{c.outcome} exit=#{c.exit_code} #{c.output.strip}"
begin
  screen.apps(running: true)
rescue Screen::Error => e
  puts "running: #{e.message}"
end
`)
	if isErr || field(text, "script") != "finished" {
		t.Fatalf("%v\n%s", isErr, text)
	}
	for _, want := range []string{
		`found: ["org.mozilla.firefox"] running=false`,
		"outcome: started started=true running=true user=dev window=nil",
		"command: exited exit=1 false: it was told to fail",
		"running: this machine's console can't tell which applications have windows",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestAScriptOnAConsoleThatRefusesSaysWhatToDo(t *testing.T) {
	needScripts(t)
	r, h, _, cs := consoleRig(t)
	r.eng.Fake.SetConsoleSeat("vms", "vm", screentest.ConsoleSeat{Refuse: screentest.ConsoleLocked})
	text, _, _ := screenScript(t, cs, h, `screen.launch("foot")`)
	if field(text, "script") != "failed" || !strings.Contains(text, "Unlock it with screen_input") {
		t.Fatalf("%s", text)
	}
	if got := r.eng.Fake.ConsoleLaunches("vms", "vm"); len(got) != 0 {
		t.Fatalf("it started something behind the lock: %+v", got)
	}
}

// The rules of who holds a screen are the same for a launch as for input: the
// handle is the right to use the screen, so starting something needs one that
// was got by the rules (a person who is working on the console is not taken it
// from, however the model asks), and the handle ends when a person or another
// client takes the console.
func TestStartingOnAConsoleFollowsTheRulesOfTakingTheScreen(t *testing.T) {
	r := newRig(t)
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	cs := r.connect(r.screenToken("vms"), "")
	open := func(take bool) (string, bool) {
		a := map[string]any{"environment": "vms", "machine": "vm", "kind": "console"}
		if take {
			a["take_over"] = true
		}
		return call(t, cs, "screen_open", a)
	}
	launches := func() int { return len(r.eng.Fake.ConsoleLaunches("vms", "vm")) }

	// A person is working at the console: no handle, whatever is said. A
	// handle that was never given starts nothing.
	r.people.set(true, true)
	for _, take := range []bool{false, true} {
		if text, isErr := open(take); !isErr || !strings.Contains(strings.ToLower(text), "person") {
			t.Fatalf("take_over=%v: %v %s", take, isErr, text)
		}
	}
	for _, a := range []map[string]any{{"app": "foot"}, {"command": []string{"xterm"}}} {
		a["handle"] = "scr_0000000000000000"
		if text, isErr := call(t, cs, "screen_app_launch", a); !isErr {
			t.Fatalf("a made-up handle started something: %s", text)
		}
	}
	if len(r.people.released) != 0 || launches() != 0 {
		t.Fatalf("the person was taken from, or something started: %v %d", r.people.released, launches())
	}

	// A person who has the console open but stopped working: taking it is
	// asked for by name, then it is allowed and the person is told.
	r.people.set(true, false)
	if text, isErr := open(false); !isErr || !strings.Contains(text, "take_over: true") {
		t.Fatalf("%v %s", isErr, text)
	}
	text, isErr := open(true)
	if isErr || len(r.people.released) != 1 {
		t.Fatalf("%v %s %v", isErr, text, r.people.released)
	}
	h := field(text, "handle")
	if text, isErr = call(t, cs, "screen_app_launch", map[string]any{"handle": h, "app": "foot"}); isErr || field(text, "outcome") != "started" {
		t.Fatalf("%v %s", isErr, text)
	}
	if text, isErr = call(t, cs, "screen_app_launch", map[string]any{"handle": h, "command": []string{"xterm"}}); isErr || field(text, "outcome") != "started" {
		t.Fatalf("%v %s", isErr, text)
	}
	if launches() != 2 {
		t.Fatalf("%d launches", launches())
	}

	// The person comes back and takes the console: the handle ends, and
	// neither an application nor a command starts through it.
	r.scr.Release("vms", "vm", api.ScreenConsole, "a person took over")
	for _, a := range []map[string]any{{"app": "foot"}, {"command": []string{"xterm"}}} {
		a["handle"] = h
		text, isErr := call(t, cs, "screen_app_launch", a)
		if !isErr || !strings.Contains(text, "a person took over") {
			t.Fatalf("%v: %v %s", a, isErr, text)
		}
	}
	if launches() != 2 {
		t.Fatalf("something started through an ended handle: %d", launches())
	}

	// The same when another AI client takes the console over: its handle works, the first one is ended.
	r.people.set(false, false)
	cs2 := r.connect(r.screenToken("vms"), "")
	text, isErr = call(t, cs2, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	if isErr {
		t.Fatal(text)
	}
	h2 := field(text, "handle")
	if text, isErr = call(t, cs, "screen_app_launch", map[string]any{"handle": h2, "app": "foot"}); !isErr {
		t.Fatalf("somebody else's handle started something: %s", text)
	}
	if text, isErr = call(t, cs2, "screen_app_launch", map[string]any{"handle": h2, "app": "foot"}); isErr {
		t.Fatalf("%s", text)
	}
	if launches() != 3 {
		t.Fatalf("%d launches", launches())
	}
}

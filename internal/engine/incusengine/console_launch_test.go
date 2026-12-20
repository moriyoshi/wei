package incusengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

func consoleOpen(r *rig, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	req.Target = agentapi.TargetConsole
	return r.eng.OpenDesktopApp(context.Background(), "shop", "vm", req)
}

func TestAnApplicationStartsOnAVMsConsoleAndACommandIsForTheMachinesOwnUser(t *testing.T) {
	r := vmRig(t)
	inst := r.machine("shop", "vm").Instance
	o, err := consoleOpen(r, agentapi.DesktopOpen{App: "foot", CommandUser: "somebody-the-caller-made-up"})
	if err != nil || o.Outcome != agentapi.OpenStarted || !o.Running || o.User != screentest.DefaultConsoleUser {
		t.Fatalf("%v %+v", err, o)
	}
	got := r.world.ConsoleLaunched(inst)
	if len(got) != 1 || got[0].Target != agentapi.TargetConsole || got[0].CommandUser != "" {
		t.Fatalf("what the agent was asked: %+v", got)
	}
	// A command is for the user the machine was made for, whatever the caller said.
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{User: "vagrant"})
	o, err = consoleOpen(r, agentapi.DesktopOpen{Command: []string{"xterm"}, CommandUser: "root"})
	if err != nil || o.Outcome != agentapi.OpenStarted || o.User != "vagrant" {
		t.Fatalf("%v %+v", err, o)
	}
	if got := r.world.ConsoleLaunched(inst); len(got) != 2 || got[1].CommandUser != "vagrant" {
		t.Fatalf("%+v", got)
	}
	// ... which is not necessarily who is signed in
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{User: "alice"})
	if _, err := consoleOpen(r, agentapi.DesktopOpen{Command: []string{"xterm"}}); !sameRefusal(err, engine.ConsoleOtherUser) {
		t.Fatalf("%v", err)
	}
	if o, err := consoleOpen(r, agentapi.DesktopOpen{App: "foot"}); err != nil || o.User != "alice" {
		t.Fatalf("%v %+v", err, o)
	}
}

func sameRefusal(err error, reason string) bool {
	var ee *engine.Error
	return errors.As(err, &ee) && ee.Message == engine.ConsoleRefused(reason).Message && ee.Code == engine.ConsoleRefused(reason).Code
}

func TestTheRefusalsOfAConsoleAreOurWordsNotTheGuests(t *testing.T) {
	r := vmRig(t)
	inst := r.machine("shop", "vm").Instance
	for _, why := range []string{engine.ConsoleNoSession, engine.ConsoleLocked, engine.ConsoleNoGraphicalSession, engine.ConsoleOtherUser} {
		r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{Refuse: why})
		_, err := consoleOpen(r, agentapi.DesktopOpen{App: "foot"})
		if !sameRefusal(err, why) {
			t.Errorf("%s: %v", why, err)
		}
		if strings.Contains(err.Error(), "nobody is signed in") || strings.Contains(err.Error(), "another user") && why != engine.ConsoleOtherUser {
			t.Errorf("%s: the guest's words: %v", why, err)
		}
	}
	if got := r.world.ConsoleLaunched(inst); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

// An agent from before this answers from its own desktop, which would start
// the program on the wrong screen: it is not asked at all.
func TestAnAgentThatCannotLaunchOnTheConsoleIsNotAsked(t *testing.T) {
	r := vmRig(t)
	r.world.OldConsoleLaunch(true)
	inst := r.machine("shop", "vm").Instance
	_, err := consoleOpen(r, agentapi.DesktopOpen{App: "foot"})
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "too old") {
		t.Fatalf("%v", err)
	}
	if got := r.world.ConsoleLaunched(inst); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	_, err = r.eng.FindDesktopApps(context.Background(), "shop", "vm", agentapi.DesktopAppsQuery{Target: agentapi.TargetConsole})
	if !errors.As(err, &ee) || !strings.Contains(ee.Message, "too old") {
		t.Fatalf("%v", err)
	}
}

func TestTheMenuOfAConsoleHasNoWindowsAndRunningIsRefused(t *testing.T) {
	r := vmRig(t)
	res, err := r.eng.FindDesktopApps(context.Background(), "shop", "vm", agentapi.DesktopAppsQuery{Target: agentapi.TargetConsole, Query: "browser"})
	if err != nil || len(res.Apps) != 1 || res.Apps[0].ID != "org.mozilla.firefox" || res.Apps[0].Running {
		t.Fatalf("%v %+v", err, res)
	}
	_, err = r.eng.FindDesktopApps(context.Background(), "shop", "vm", agentapi.DesktopAppsQuery{Target: agentapi.TargetConsole, Running: true})
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid {
		t.Fatalf("%v", err)
	}
	// the menu is listed behind a lock, and not when nobody is signed in
	inst := r.machine("shop", "vm").Instance
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{Refuse: screentest.ConsoleLocked})
	if _, err := r.eng.FindDesktopApps(context.Background(), "shop", "vm", agentapi.DesktopAppsQuery{Target: agentapi.TargetConsole}); err != nil {
		t.Fatal(err)
	}
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{Refuse: screentest.ConsoleNoSession})
	if _, err := r.eng.FindDesktopApps(context.Background(), "shop", "vm", agentapi.DesktopAppsQuery{Target: agentapi.TargetConsole}); !sameRefusal(err, engine.ConsoleNoSession) {
		t.Fatalf("%v", err)
	}
}

// A Windows guest's console is its desktop: the call goes to the agent as a
// desktop call, with no target, and its session helper does the rest.
func TestAWindowsConsoleGoesTheWayOfTheDesktop(t *testing.T) {
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "win").Instance
	_, err := r.eng.OpenDesktopApp(context.Background(), "shop", "win", agentapi.DesktopOpen{App: "foot", Target: agentapi.TargetConsole})
	// the fake guest has no desktop here: that it says so is the proof that
	// it was asked as a desktop, and not as a Linux console
	var ee *engine.Error
	if !errors.As(err, &ee) || !strings.Contains(ee.Message, "No desktop is running") {
		t.Fatalf("%v", err)
	}
	if got := r.world.ConsoleLaunched(inst); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

// A free command on a Windows console is for the machine's own user: the daemon
// names that user, and the agent that says it checks (CapCommandUser) refuses the
// session of another. An agent that can't check is not asked to start a command at
// all; menu applications don't need the check.
func windowsConsoleRig(t *testing.T) (*rig, string) {
	t.Helper()
	r := newRig(t)
	windowsImage(r)
	r.put("shop", windowsSpec("win"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "win").Instance
	// A Windows machine's desktop is its console, which the daemon does not
	// start (it refuses to open a desktop in a VM): the fake guest has one
	// running, as a Windows guest does from the first sign-in.
	da, ok := r.eng.o.Agents.Client(inst).(incus.DesktopAgent)
	if !ok {
		t.Fatal("the fake agent has no desktop")
	}
	if _, err := da.StartDesktop(context.Background(), agentapi.DesktopRequest{User: "vagrant", Width: 800, Height: 600}); err != nil {
		t.Fatal(err)
	}
	return r, inst
}

func openDesktop2(r *rig, machine string) (engine.Screen, error) {
	return r.eng.OpenScreen(context.Background(), "shop", machine, api.ScreenRequest{Kind: api.ScreenDesktop, Width: 800, Height: 600})
}

func windowsOpen(r *rig, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error) {
	req.Target = agentapi.TargetConsole
	return r.eng.OpenDesktopApp(context.Background(), "shop", "win", req)
}

func TestACommandOnAWindowsConsoleIsForTheMachinesOwnUser(t *testing.T) {
	r, inst := windowsConsoleRig(t)
	o, err := windowsOpen(r, agentapi.DesktopOpen{Command: []string{"zenity"}, CommandUser: "somebody-the-caller-made-up", WaitMS: 100})
	if err != nil || o == nil {
		t.Fatalf("%v %+v", err, o)
	}
	// The agent was asked as a desktop (no target), with the machine's own user named.
	got := r.world.DesktopOpens(inst)
	if len(got) != 1 || got[0].Target != "" || got[0].CommandUser != "vagrant" {
		t.Fatalf("what the agent was asked: %+v", got)
	}
	// Another user is signed in there: the agent refuses and the answer is the console's own.
	r.world.SetConsoleSeat(inst, screentest.ConsoleSeat{User: "alice"})
	if _, err := windowsOpen(r, agentapi.DesktopOpen{Command: []string{"zenity"}}); !sameRefusal(err, engine.ConsoleOtherUser) {
		t.Fatalf("%v", err)
	}
	// A menu application is for whoever is signed in, and carries no user.
	if _, err := windowsOpen(r, agentapi.DesktopOpen{App: "foot", CommandUser: "vagrant", WaitMS: 100}); err != nil {
		t.Fatalf("%v", err)
	}
	got = r.world.DesktopOpens(inst)
	if len(got) != 2 || got[1].App != "foot" || got[1].CommandUser != "" {
		t.Fatalf("%+v", got)
	}
}

func TestACommandOnAWindowsConsoleWithAnOldAgentIsRefusedAndApplicationsAreNot(t *testing.T) {
	r, inst := windowsConsoleRig(t)
	r.world.OldWindowsCommandUser(true)
	_, err := windowsOpen(r, agentapi.DesktopOpen{Command: []string{"zenity"}})
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeScreenUnavailable || !strings.Contains(ee.Message, "too old") {
		t.Fatalf("%v", err)
	}
	if got := r.world.DesktopOpens(inst); len(got) != 0 {
		t.Fatalf("an agent that can't check a command was asked to start one: %+v", got)
	}
	if _, err := windowsOpen(r, agentapi.DesktopOpen{App: "foot", WaitMS: 100}); err != nil {
		t.Fatalf("an application is allowed: %v", err)
	}
	// The same call for a Windows desktop screen (no console) is not the console's.
	_, err = r.eng.OpenDesktopApp(context.Background(), "shop", "win", agentapi.DesktopOpen{Command: []string{"zenity"}, WaitMS: 100})
	if err != nil {
		t.Fatalf("a desktop command: %v", err)
	}
}

// The hint "programs started from a terminal open on the desktop" is for a
// container's desktop. A Windows machine has none to list: its screen is its
// console, and nothing started in its terminal shows up there.
func TestAWindowsMachineListsNoDesktopForTerminalsToDrawOn(t *testing.T) {
	r, _ := windowsConsoleRig(t)
	infos, err := r.eng.ScreenInfos(context.Background(), "shop", "win")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range infos {
		if in.Kind != api.ScreenDesktop {
			continue
		}
		if in.Available || in.Running != nil || in.Enabled != nil {
			t.Fatalf("a Windows machine lists a desktop: %+v", in)
		}
		return
	}
	t.Fatal("no desktop in the list")
}

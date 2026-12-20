package incusengine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/machine"
)

// logBuf is a log sink that tests read while the engine writes.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// lines returns the log lines that contain every word.
func (l *logBuf) lines(words ...string) []string {
	var out []string
outer:
	for _, ln := range strings.Split(l.String(), "\n") {
		for _, w := range words {
			if !strings.Contains(ln, w) {
				continue outer
			}
		}
		out = append(out, ln)
	}
	return out
}

const newAgent = "fakeagenthash-2" // what the updated daemon carries; the machines run "fakeagenthash"

// upgradeRig is a daemon with a running machine "web" in environment "shop",
// whose agent is an older one, and a daemon that came up after that (the state
// after an update of the daemon).
type upgradeRig struct {
	*rig
	log  *logBuf
	inst string
	base int // installs made by up, before the daemon was updated
}

func fastUpgrades(l *logBuf) rigOpt {
	return func(o *Options) {
		o.UpgradeRetry, o.UpgradeHoldoff = 20*time.Millisecond, 400*time.Millisecond
		o.Log = slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
}

// oldBoxRig brings the machine up with the engine that doesn't upgrade (a
// long pause), plants the older agent, and returns before a daemon restart.
func oldBoxRig(t *testing.T) *upgradeRig {
	t.Helper()
	l := &logBuf{}
	r := newRig(t, func(o *Options) { o.UpgradeRetry = time.Hour })
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	u := &upgradeRig{rig: r, log: l, inst: r.machine("shop", "web").Instance}
	u.base = r.world.Installs(u.inst)
	r.world.NewAgentRelease(newAgent)
	return u
}

func (u *upgradeRig) agentCurrent() bool {
	m := u.machine("shop", "web")
	return m.Agent != nil && m.Agent.Current
}

func (u *upgradeRig) waitUpgraded(what string) {
	u.t.Helper()
	until(u.t, what, func() bool { return u.world.AgentHash(u.inst) == newAgent && u.agentCurrent() })
}

func TestARunningMachinesOldAgentIsUpgradedWhenTheDaemonStarts(t *testing.T) {
	u := oldBoxRig(t)
	if u.agentCurrent() {
		t.Fatal("the page says the agent is current while it is not")
	}
	u.restart(fastUpgrades(u.log))
	u.waitUpgraded("the upgrade after the start")
	if n := u.world.Installs(u.inst); n != u.base+1 {
		t.Errorf("the agent was installed %d times", n)
	}
	// One line says what came of it.
	until(t, "the log line", func() bool { return len(u.log.lines("upgraded the guest agent")) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := len(u.log.lines("guest agent")); n != 1 {
		t.Errorf("%d log lines about the agent, want one:\n%s", n, strings.Join(u.log.lines("guest agent"), "\n"))
	}
	// And it stays done: later reads of Incus don't start it again.
	time.Sleep(700 * time.Millisecond)
	if n := u.world.Installs(u.inst); n != u.base+1 {
		t.Errorf("installed again: %d", n)
	}
}

func TestAnUpgradeWaitsForJobsAndGoesOnAfterTheLastOne(t *testing.T) {
	u := oldBoxRig(t)
	a := u.world.Provider().Client(u.inst)
	for _, id := range []string{"j1", "j2"} {
		if _, err := a.StartJob(context.Background(), id, agentapi.JobSpec{Script: "wait " + id}); err != nil {
			t.Fatal(err)
		}
	}
	u.restart(fastUpgrades(u.log))
	until(t, "the log line about waiting", func() bool { return len(u.log.lines("upgrade waits", "jobs run")) == 1 })
	time.Sleep(300 * time.Millisecond)
	if u.world.Installs(u.inst) != u.base || u.agentCurrent() {
		t.Fatal("the agent was replaced while jobs ran")
	}
	u.world.Open("j1")
	time.Sleep(200 * time.Millisecond)
	if u.world.Installs(u.inst) != u.base {
		t.Fatal("the agent was replaced while a job still ran")
	}
	u.world.Open("j2")
	u.waitUpgraded("the upgrade after the last job")
	if n := len(u.log.lines("upgrade waits")); n != 1 {
		t.Errorf("the wait was logged %d times", n)
	}
}

// A caller of Ensure that finds the agent deferred (opening the desktop, the
// message "it is upgraded when the running jobs finish") is what the promise
// is about: no restart of the daemon is involved.
func TestADeferredUpgradeFromEnsureIsTriedAgain(t *testing.T) {
	l := &logBuf{}
	r := newRig(t, fastUpgrades(l))
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	u := &upgradeRig{rig: r, log: l, inst: r.machine("shop", "web").Instance}
	a := r.world.Provider().Client(u.inst)
	if _, err := a.StartJob(context.Background(), "j", agentapi.JobSpec{Script: "wait j"}); err != nil {
		t.Fatal(err)
	}
	r.world.NewAgentRelease(newAgent)
	// What the desktop does.
	_, res, err := r.eng.o.Agents.Ensure(context.Background(), u.inst)
	if err != nil || !res.Deferred {
		t.Fatalf("%+v %v", res, err)
	}
	time.Sleep(200 * time.Millisecond)
	if r.world.AgentHash(u.inst) != "fakeagenthash" {
		t.Fatal("replaced while the job runs")
	}
	r.world.Open("j")
	u.waitUpgraded("the retry after the job")
}

func TestAnUpgradeLeavesTerminalsAndTheDesktopRunning(t *testing.T) {
	l := &logBuf{}
	r := newRig(t, func(o *Options) { o.UpgradeRetry = time.Hour })
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	s, err := r.eng.OpenScreen(context.Background(), "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	inst := r.machine("shop", "web").Instance
	r.world.NewAgentRelease(newAgent)
	// While the agent is the old one, the desktop is as old as the agent.
	if infos, _ := r.eng.ScreenInfos(context.Background(), "shop", "web"); infos[1].Outdated {
		t.Error("the desktop is outdated before anything was upgraded")
	}
	r.restart(fastUpgrades(l))
	until(t, "the upgrade", func() bool { return r.world.AgentHash(inst) == newAgent })
	// The engine looks at the desktop after it put the new agent there; the test must not stop the desktop before that, or the
	// person is rightly told nothing.
	until(t, "the warning about the desktop", func() bool { return len(l.lines("restart it")) == 1 })
	desktop := func() api.ScreenInfo {
		infos, _ := r.eng.ScreenInfos(context.Background(), "shop", "web")
		for _, i := range infos {
			if i.Kind == api.ScreenDesktop {
				return i
			}
		}
		t.Fatal("no desktop in the screens")
		return api.ScreenInfo{}
	}
	if d := desktop(); d.Running == nil || !*d.Running {
		t.Error("the upgrade ended the desktop")
	} else if !d.Outdated {
		t.Error("the desktop runs the program from before the upgrade, and the page isn't told")
	}
	// Stopped and opened again, it runs the new program.
	if err := r.eng.StopDesktop(context.Background(), "shop", "web"); err != nil {
		t.Fatal(err)
	}
	s2, err := r.eng.OpenScreen(context.Background(), "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if d := desktop(); d.Running == nil || !*d.Running || d.Outdated {
		t.Errorf("after a restart of the desktop: %+v", d)
	}
	if len(l.lines("restart it")) != 1 {
		t.Errorf("the person is not told that the desktop keeps the old program:\n%s", l.String())
	}
}

// An agent that became old without the daemon having a say is found by the
// slow check, though the record on the instance says it is current.
func TestAnAgentThatBecameOldByItselfIsFoundByThePeriodicCheck(t *testing.T) {
	l := &logBuf{}
	r := newRig(t, func(o *Options) {
		fastUpgrades(l)(o)
		o.UpgradeCheckEvery = 150 * time.Millisecond
	})
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	time.Sleep(500 * time.Millisecond) // checks of a current agent change nothing
	base := r.world.Installs(inst)
	if base != 1 {
		t.Fatalf("a current agent was installed %d times", base)
	}
	if len(l.lines("older than")) != 0 || len(l.lines("upgraded")) != 0 {
		t.Fatalf("a current agent is not news:\n%s", l.String())
	}
	if err := r.world.RollBackAgent(inst, "fakeagenthash-old"); err != nil {
		t.Fatal(err)
	}
	if !r.machine("shop", "web").Agent.Current {
		t.Fatal("the record is expected to say current")
	}
	until(t, "the agent is the daemon's again", func() bool { return r.world.AgentHash(inst) == "fakeagenthash" })
	until(t, "the line", func() bool { return len(l.lines("upgraded the guest agent")) == 1 })
	time.Sleep(500 * time.Millisecond)
	if n := r.world.Installs(inst); n != base+1 {
		t.Errorf("installed %d times", n)
	}
}

func TestAnOperationHoldingTheMachineDefersTheUpgrade(t *testing.T) {
	l := &logBuf{}
	r := newRig(t, fastUpgrades(l))
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.Provisioners = []api.ProvisionerSpec{shellProv("slow", "wait go")}
	}))
	op, err := r.eng.Up(context.Background(), "shop", upReq())
	if err != nil {
		t.Fatal(err)
	}
	inst := machine.InstanceName("shop", "web")
	until(t, "the job", func() bool { return len(r.world.AllStarts()) > 0 })
	r.world.NewAgentRelease(newAgent)
	r.eng.wantAgentUpgrade(inst)
	until(t, "the log line", func() bool { return len(l.lines("upgrade waits", "holds the machine")) == 1 })
	time.Sleep(150 * time.Millisecond)
	if r.world.AgentHash(inst) != "fakeagenthash" {
		t.Fatal("replaced while the operation holds the machine")
	}
	r.world.Open("go")
	r.waitID(op.ID)
	until(t, "the upgrade after the operation", func() bool { return r.world.AgentHash(inst) == newAgent })
}

func TestAFailingUpgradeIsRetriedWithLimitsAndThenLeftAlone(t *testing.T) {
	u := oldBoxRig(t)
	u.world.FailEnsure(errors.New("exec: the instance is gone"))
	u.restart(fastUpgrades(u.log))
	until(t, "the give-up line", func() bool { return len(u.log.lines("left alone")) == 1 })
	n := u.world.Ensures(u.inst)
	if n > maxUpgradeFailures+3 {
		t.Errorf("%d attempts for a limit of %d", n, maxUpgradeFailures)
	}
	time.Sleep(150 * time.Millisecond)
	if m := u.world.Ensures(u.inst); m != n {
		t.Errorf("went on trying while left alone: %d then %d", n, m)
	}
	// When what was wrong is gone, the pause ends and the next read of Incus
	// brings the agent up to date.
	u.world.FailEnsure(nil)
	u.waitUpgraded("the upgrade after the hold-off")
	if len(u.log.lines("upgraded the guest agent")) != 1 {
		t.Errorf("no line for the result:\n%s", u.log.String())
	}
}

func TestSeveralMachinesAreUpgradedAFewAtATime(t *testing.T) {
	l := &logBuf{}
	r := newRig(t, func(o *Options) { o.UpgradeRetry = time.Hour })
	names := []string{"a", "b", "c", "d", "e"}
	var specs []api.MachineSpec
	for _, n := range names {
		specs = append(specs, machineSpec(n))
	}
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	r.world.NewAgentRelease(newAgent)
	r.restart(fastUpgrades(l))
	until(t, "all upgraded", func() bool {
		for _, n := range names {
			if r.world.AgentHash(machine.InstanceName("shop", n)) != newAgent {
				return false
			}
		}
		return true
	})
	until(t, "five lines\n"+l.String(), func() bool { return len(l.lines("upgraded the guest agent")) == 5 })
}

func TestAWindowsTerminalDefersItsMachinesUpgrade(t *testing.T) {
	r := newRig(t)
	done := r.eng.windowsTerminalOpen("env-m")
	if why := r.eng.upgradeBlocker("env-m", "env", "m", true); !strings.Contains(why, "terminal") {
		t.Errorf("%q", why)
	}
	if why := r.eng.upgradeBlocker("env-m", "env", "m", false); why != "" {
		t.Errorf("a Linux machine is not held up by a terminal: %q", why)
	}
	done()
	if why := r.eng.upgradeBlocker("env-m", "env", "m", true); why != "" {
		t.Errorf("%q", why)
	}
}

// A file replaced under a running agent leaves the running program as it was:
// the next up still puts the daemon's own agent back (the real agent reports
// the hash of the file at its install path, apart from its own program's).
func TestAFileReplacedUnderARunningAgentIsPutBackByTheNextUp(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	base := r.world.Installs(inst)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if n := r.world.Installs(inst); n != base {
		t.Fatalf("a current agent was installed again: %d", n)
	}
	if err := r.world.ReplaceAgentFile(inst, "somethingelse"); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if n := r.world.Installs(inst); n != base+1 {
		t.Fatalf("the replaced file was not put back: %d installs, want %d", n, base+1)
	}
}

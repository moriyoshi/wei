package incusengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
)

func (r *rig) updateState(env, name string) api.AgentUpdate {
	r.t.Helper()
	m := r.machine(env, name)
	if m.Agent == nil || m.Agent.Update == nil {
		r.t.Fatalf("no agent update in %+v", m.Agent)
	}
	return *m.Agent.Update
}

func (u *upgradeRig) untilState(what string, want api.AgentUpdateState) api.AgentUpdate {
	u.t.Helper()
	until(u.t, what, func() bool { return u.updateState("shop", "web").State == want })
	return u.updateState("shop", "web")
}

// The state of an update is part of the machine, and a person sees an old agent as "queued" before the daemon looks at it.
func TestAnOldAgentShowsAsWaitingThenCurrent(t *testing.T) {
	u := oldBoxRig(t)
	if st := u.updateState("shop", "web"); st.State != api.AgentUpdateWaiting || st.Reason != api.AgentReasonQueued {
		t.Fatalf("%+v", st)
	}
	u.restart(fastUpgrades(u.log))
	u.waitUpgraded("the upgrade")
	if st := u.updateState("shop", "web"); st.State != api.AgentUpdateCurrent {
		t.Fatalf("%+v", st)
	}
}

// What waits is told with its reason, and the daemon's polling of it publishes nothing: only a change of the state does.
func TestTheStateOfAWaitingUpdateIsPublishedOnlyWhenItChanges(t *testing.T) {
	u := oldBoxRig(t)
	a := u.world.Provider().Client(u.inst)
	for _, id := range []string{"j1", "j2"} {
		if _, err := a.StartJob(context.Background(), id, agentapi.JobSpec{Script: "wait " + id}); err != nil {
			t.Fatal(err)
		}
	}
	u.restart(fastUpgrades(u.log))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := u.eng.WatchState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	st := u.untilState("waiting for the jobs", api.AgentUpdateWaiting)
	until(t, "the jobs are the reason", func() bool {
		st = u.updateState("shop", "web")
		return st.Reason == api.AgentReasonJobs && st.Jobs == 2
	})
	count := func() (n int) {
		for {
			c, stop := context.WithTimeout(ctx, 150*time.Millisecond)
			ev, err := sub.Next(c)
			stop()
			if err != nil {
				return n
			}
			if ev.Kind == api.StateKindEnvironment {
				n++
			}
		}
	}
	count() // what led up to it
	time.Sleep(600 * time.Millisecond)
	// The task polls every 20 ms to 120 ms and the daemon reads Incus every 300 ms; none of it is news.
	if n := count(); n > 0 {
		t.Errorf("%d events for a state that did not change", n)
	}
	u.world.Open("j1")
	u.world.Open("j2")
	u.waitUpgraded("the upgrade after the jobs")
	if st := u.updateState("shop", "web"); st.State != api.AgentUpdateCurrent {
		t.Fatalf("%+v", st)
	}
}

// Incus's own agent in a Windows VM that does not answer (the known viosock fault) is not "a failure": the state says what is wrong.
func TestAMachineWhoseIncusAgentIsDownIsUnreachableNotFailed(t *testing.T) {
	u := oldBoxRig(t)
	u.world.FailEnsure(fmt.Errorf("check for the agent in %s: %w: exec failed: VM agent isn't currently running (next try in 43s)", u.inst, host.ErrUnreachable))
	u.restart(fastUpgrades(u.log))
	st := u.untilState("unreachable", api.AgentUpdateUnreachable)
	if st.Reason != api.AgentReasonIncusAgent || st.Detail == "" {
		t.Fatalf("%+v", st)
	}
	until(t, "the hold-off", func() bool { return len(u.log.lines("left alone")) == 1 })
	until(t, "the next try is told", func() bool { return u.updateState("shop", "web").NextTryAt != nil })
	if st := u.updateState("shop", "web"); st.State != api.AgentUpdateUnreachable {
		t.Fatalf("%+v", st)
	}
	// Another failure is "failed".
	u.world.FailEnsure(errors.New("exec: the instance is gone"))
	if _, err := u.eng.UpdateAgent(context.Background(), "shop", "web", false); err != nil {
		t.Fatal(err)
	}
	until(t, "failed", func() bool { return u.updateState("shop", "web").State == api.AgentUpdateFailed })
	u.world.FailEnsure(nil)
}

// A new agent that never answers: the guest put the previous one back (host.ErrRolledBack); the machine is held off, not retried in a loop.
func TestARolledBackUpdateIsFailedAndHeldOff(t *testing.T) {
	u := oldBoxRig(t)
	u.world.RollBackNextInstalls(u.inst, 100)
	u.restart(func(o *Options) { fastUpgrades(u.log)(o); o.UpgradeHoldoff = time.Hour })
	u.untilState("failed", api.AgentUpdateFailed)
	until(t, "the hold-off", func() bool { return len(u.log.lines("left alone")) == 1 })
	st := u.updateState("shop", "web")
	if st.Reason != api.AgentReasonRolledBack || st.NextTryAt == nil {
		t.Fatalf("%+v", st)
	}
	if n := u.world.Ensures(u.inst); n > 2 {
		t.Errorf("a rollback was tried %d times: it is not a thing to retry in a loop", n)
	}
	n := u.world.Ensures(u.inst)
	time.Sleep(300 * time.Millisecond)
	if m := u.world.Ensures(u.inst); m != n {
		t.Errorf("tried again while held off: %d then %d", n, m)
	}
	if u.world.AgentHash(u.inst) == newAgent {
		t.Error("the new agent stayed although it did not answer")
	}
	// "Update now" ends the hold-off; the new agent answers this time.
	u.world.RollBackNextInstalls(u.inst, 0)
	if _, err := u.eng.UpdateAgent(context.Background(), "shop", "web", false); err != nil {
		t.Fatal(err)
	}
	u.waitUpgraded("the update asked for")
}

// With automatic updates off nothing replaces an old agent but `up` and "Update now".
func TestWithAutoUpdateOffOnlyUpdateNowReplacesTheAgent(t *testing.T) {
	for _, how := range []string{"daemon", "machine"} {
		t.Run(how, func(t *testing.T) {
			off := false
			l := &logBuf{}
			r := newRig(t, func(o *Options) { o.UpgradeRetry = time.Hour })
			r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
				if how == "machine" {
					m.AgentAutoUpdate = &off
				}
			}))
			r.ok(r.eng.Up(context.Background(), "shop", upReq()))
			u := &upgradeRig{rig: r, log: l, inst: r.machine("shop", "web").Instance}
			u.base = r.world.Installs(u.inst)
			r.world.NewAgentRelease(newAgent)
			r.restart(func(o *Options) {
				fastUpgrades(l)(o)
				if how == "daemon" {
					o.Config.Agent.AutoUpdate = &off
				}
			})
			st := u.untilState("disabled", api.AgentUpdateDisabled)
			if st.NextTryAt != nil {
				t.Errorf("%+v", st)
			}
			time.Sleep(500 * time.Millisecond)
			if r.world.Installs(u.inst) != u.base {
				t.Fatal("the agent was replaced although automatic updates are off")
			}
			if _, err := r.eng.UpdateAgent(context.Background(), "shop", "web", false); err != nil {
				t.Fatal(err)
			}
			u.waitUpgraded("the update asked for")
			if st := u.updateState("shop", "web"); st.State != api.AgentUpdateCurrent {
				t.Fatalf("%+v", st)
			}
		})
	}
}

// A Windows terminal open: "Update now" refuses without force, naming why, and goes on with it.
func TestUpdateNowRefusesWithAWindowsTerminalOpenUnlessForced(t *testing.T) {
	r := newRig(t)
	upWin(r)
	inst := r.machine("shop", "win").Instance
	if err := r.world.RollBackAgent(inst, "oldwindowsagent"); err != nil {
		t.Fatal(err)
	}
	done := r.eng.windowsTerminalOpen(inst)
	_, err := r.eng.UpdateAgent(context.Background(), "shop", "win", false)
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindConflict || ee.Code != api.CodeTerminalOpen {
		t.Fatalf("%v", err)
	}
	if r.world.AgentHash(inst) != "oldwindowsagent" {
		t.Fatal("replaced although it was refused")
	}
	if _, err := r.eng.UpdateAgent(context.Background(), "shop", "win", true); err != nil {
		t.Fatal(err)
	}
	until(t, "the forced update", func() bool { return r.world.AgentHash(inst) == "fakewindowsagenthash" })
	done()
}

// A machine that is not running has no agent to update.
func TestUpdateNowNeedsARunningMachine(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("web"))
	if _, err := r.eng.UpdateAgent(context.Background(), "shop", "web", false); err == nil {
		t.Fatal("a machine that was never made was updated")
	}
	if _, err := r.eng.UpdateAgent(context.Background(), "shop", "nope", false); err == nil {
		t.Fatal("an unknown machine was updated")
	}
}

func TestAFeatureThatNeedsANewerAgentSaysWhyByState(t *testing.T) {
	for _, c := range []struct {
		st   *api.AgentUpdate
		want string
	}{
		{&api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: api.AgentReasonJobs}, "is being updated"},
		{&api.AgentUpdate{State: api.AgentUpdateUpdating}, "is being updated"},
		{&api.AgentUpdate{State: api.AgentUpdateDisabled}, "automatic updates are off"},
		{&api.AgentUpdate{State: api.AgentUpdateFailed, Detail: "boom"}, "boom"},
		{nil, "is being updated"},
	} {
		if got := agentOldMessage("web", "the network link", c.st); !strings.Contains(got, c.want) || !strings.Contains(got, "web") {
			t.Errorf("%+v: %q", c.st, got)
		}
	}
}

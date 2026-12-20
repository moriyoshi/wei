package incusengine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/logtext"
	"github.com/moriyoshi/wei/internal/machine"
)

// A machine's guest agent is replaced by the daemon's own when the two differ.
// The callers of Ensure (up, opening the desktop, ...) do that, but `Ensure`
// leaves the replacing for later when jobs run in the guest (Deferred), and
// nothing came back for it; and a machine that already runs when the daemon is
// updated is never looked at again until someone brings it up. This file is
// what comes back: one task per instance, started when
//
//   - a read of Incus finds a running machine whose recorded agent is not the
//     daemon's (that is also the daemon's start, after an update),
//   - or an Ensure told that it deferred, or found an agent the machine isn't
//     recorded with.
//
// A task waits for what stands in the way, asks Ensure, records the hash of
// the agent that answers (which is what clears "Outdated agent" on the page),
// and says what came of it in one log line. At most agentUpgradeParallel
// instances are worked on at once, a failing instance is retried with growing
// pauses and then left alone for a while, and nothing blocks the engine.
//
// What an upgrade ends (measured in the guest agent's code, see JOURNAL):
// nothing that a person holds. Terminals (web, kept and MCP ones) run through
// Incus exec, job runners and the desktop are detached from the agent's
// service (KillMode=process), and SPICE channels are processes of their own.
// Only what runs inside the agent process ends: its API streams (a windows
// watch, following a job, an upload), which the callers retry. So a running
// terminal or desktop is not a reason to wait. The reasons are:
//
//   - jobs (Ensure says Deferred);
//   - an operation that holds the machine: it is using the agent, and its
//     own steps call Ensure;
//   - a terminal on a Windows machine, where this is not known to hold (the
//     shell is a process of the agent's own file, which the upgrade replaces).
//
// A desktop that runs keeps the program it was started with until it is
// stopped and started (the agent doesn't replace it): the log says so.
const agentUpgradeParallel = 2

// maxUpgradeFailures is how many failed attempts a task makes before it
// leaves the instance alone for Options.UpgradeHoldoff.
const maxUpgradeFailures = 6

type agentUpgrades struct {
	mu      sync.Mutex
	closed  bool
	tasks   map[string]bool      // instance -> a task works on it
	holdoff map[string]time.Time // instance -> not before
	probed  map[string]time.Time // instance -> when a task last asked its agent
	sem     chan struct{}
	wg      sync.WaitGroup
	wake    chan struct{} // closed and replaced when something may have changed
	terms   map[string]int
	ensure  map[string]int       // instance -> Ensure calls under way
	ended   map[string]time.Time // instance -> when the last one ended

	state    map[string]api.AgentUpdate  // instance -> where an update stands (absent: nothing is going on)
	versions map[string]string           // instance -> the version its agent last reported
	licenses map[string]agentapi.License // instance -> the Windows licence its agent last reported
	manual   map[string]bool             // instance -> a person asked ("Update now") for the task that works on it
	force    map[string]bool             // ... and said to go on although a Windows terminal is open
}

func newAgentUpgrades() agentUpgrades {
	return agentUpgrades{tasks: map[string]bool{}, holdoff: map[string]time.Time{}, probed: map[string]time.Time{}, sem: make(chan struct{}, agentUpgradeParallel),
		wake: make(chan struct{}), terms: map[string]int{}, ensure: map[string]int{}, ended: map[string]time.Time{},
		state: map[string]api.AgentUpdate{}, versions: map[string]string{}, licenses: map[string]agentapi.License{}, manual: map[string]bool{}, force: map[string]bool{}}
}

// ensuring marks that an Ensure of the instance's agent is under way: it may
// replace the guest program, which ends the requests that wait on it. The
// returned func ends the mark, and says whether the program was replaced: only
// then are the requests that lost their connection a moment later taken to
// have lost it to the Ensure.
func (u *agentUpgrades) ensuring(inst string) func(replaced bool) {
	u.mu.Lock()
	u.ensure[inst]++
	u.mu.Unlock()
	return func(replaced bool) {
		u.mu.Lock()
		if u.ensure[inst]--; u.ensure[inst] <= 0 {
			delete(u.ensure, inst)
		}
		if replaced {
			u.ended[inst] = time.Now()
		}
		u.mu.Unlock()
	}
}

// upgrading says whether the agent was being ensured now or a moment ago, so
// that what a request that waited on it lost is told as that.
func (u *agentUpgrades) upgrading(inst string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ensure[inst] > 0 || time.Since(u.ended[inst]) < upgradeCutWindow
}

// upgradeCutWindow is how long after an Ensure a request that lost its agent
// connection is taken to have lost it to the Ensure.
const upgradeCutWindow = 5 * time.Second

// poke wakes the tasks that wait: an operation ended, or a terminal closed.
func (u *agentUpgrades) poke() {
	u.mu.Lock()
	close(u.wake)
	u.wake = make(chan struct{})
	u.mu.Unlock()
}

func (u *agentUpgrades) waitChan() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.wake
}

// stop ends the tasks; Close calls it after cancelling the engine's context.
func (u *agentUpgrades) stop() {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.wg.Wait()
}

// windowsTerminalOpen counts a terminal on a Windows machine until the
// returned function is called.
func (e *Engine) windowsTerminalOpen(inst string) func() {
	u := &e.up
	u.mu.Lock()
	u.terms[inst]++
	u.mu.Unlock()
	return func() {
		u.mu.Lock()
		if u.terms[inst]--; u.terms[inst] <= 0 {
			delete(u.terms, inst)
		}
		u.mu.Unlock()
		u.poke()
	}
}

// agentWatch is the provider the engine uses: it tells the engine what every
// Ensure found, so that a deferred upgrade is not forgotten.
type agentWatch struct {
	incus.AgentProvider
	e *Engine
}

func (w agentWatch) Ensure(ctx context.Context, instance string) (incus.Agent, *host.EnsureResult, error) {
	// A first install (nothing recorded yet) replaces no program that a
	// request could be waiting on.
	done := w.e.up.ensuring(instance)
	a, res, err := w.AgentProvider.Ensure(ctx, instance)
	done(res != nil && res.Installed && w.e.recordedAgent(instance) != "")
	if err == nil && res != nil && res.Info != nil {
		w.e.noteAgentInfo(instance, res.Info)
		if !res.Deferred && res.Info.ExeSHA256 != "" {
			if want, werr := w.e.agentWant(instance); werr == nil && res.Info.ExeSHA256 == want {
				w.e.setUpdate(instance, nil) // `up`, or any Ensure, brought it up to date
			}
		}
	}
	if err == nil && res != nil && (res.Deferred || res.Info != nil && res.Info.ExeSHA256 != "" && w.e.recordedAgent(instance) != res.Info.ExeSHA256) {
		w.e.wantAgentUpgrade(instance)
	}
	return a, res, err
}

func (e *Engine) recordedAgent(inst string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i := e.cache[inst]; i != nil {
		return i.Config[machine.KeyAgent]
	}
	return ""
}

// sweepAgents starts a task for each running machine whose agent is not the
// daemon's, and, once in UpgradeCheckEvery for each, one that asks the agent
// what it is: an agent can become old without the daemon having a say (a box
// that holds an older one, a machine restored from a snapshot, a guest that
// went back to its previous program), and the record on the instance then
// still says it is current. It runs after every full read of Incus: the first
// is the daemon's start; later ones find machines that started since.
func (e *Engine) sweepAgents() {
	e.mu.Lock()
	var stale, others []string
	for n, inst := range e.cache {
		if !agentCandidate(inst) {
			continue
		}
		if e.agentStaleLocked(inst) {
			stale = append(stale, n)
		} else if machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows {
			// No periodic question to a Windows machine's agent: each one is a
			// new connection to the guest's Incus agent, which fails on about
			// one in twenty (JOURNAL, Windows). Its record is trusted.
		} else {
			others = append(others, n)
		}
	}
	e.mu.Unlock()
	for _, n := range stale {
		e.wantAgentUpgrade(n)
	}
	now := time.Now()
	for _, n := range others {
		e.up.mu.Lock()
		due := now.Sub(e.up.probed[n]) >= e.o.UpgradeCheckEvery
		e.up.mu.Unlock()
		if due {
			e.wantAgentUpgrade(n)
		}
	}
}

// agentCandidate: a machine that runs, has been set up and isn't being made
// (its operation sets the agent up itself).
func agentCandidate(inst *iapi.InstanceFull) bool {
	return inst.StatusCode == iapi.Running && inst.Config[machine.KeyGuest] != "" && inst.Config[machine.KeyCreating] == ""
}

// agentStaleLocked: a candidate that isn't recorded with the agent this
// daemon carries.
func (e *Engine) agentStaleLocked(inst *iapi.InstanceFull) bool {
	want, err := e.o.Agents.EmbeddedHashFor(agentapi.GuestOSOfConfig(inst.ExpandedConfig))
	return err == nil && inst.Config[machine.KeyAgent] != want
}

// wantAgentUpgrade starts a task for an instance unless one works on it or it
// was given up on lately.
func (e *Engine) wantAgentUpgrade(inst string) {
	if !e.autoUpdateOf(inst) {
		// Only `up` and "Update now" replace this machine's agent; the page says so from the record.
		e.up.mu.Lock()
		busy := e.up.tasks[inst]
		e.up.mu.Unlock()
		if !busy {
			e.setUpdate(inst, nil)
		}
		return
	}
	e.startAgentUpgrade(inst, false, false)
}

// startAgentUpgrade starts the task of an instance unless one works on it (a person's ask is passed on to that one) or it
// was given up on lately (not for a person's ask, which ends the hold-off).
func (e *Engine) startAgentUpgrade(inst string, manual, force bool) {
	u := &e.up
	u.mu.Lock()
	if u.closed || e.ctx.Err() != nil {
		u.mu.Unlock()
		return
	}
	if u.tasks[inst] {
		if manual {
			u.manual[inst] = true
			u.force[inst] = u.force[inst] || force
		}
		u.mu.Unlock()
		if manual {
			u.poke()
		}
		return
	}
	if t, ok := u.holdoff[inst]; ok && time.Now().Before(t) && !manual {
		u.mu.Unlock()
		return
	}
	delete(u.holdoff, inst)
	u.probed[inst] = time.Now()
	u.tasks[inst] = true
	u.manual[inst], u.force[inst] = manual, force
	u.wg.Add(1)
	u.mu.Unlock()
	if e.agentStaleNow(inst) {
		e.setUpdate(inst, &api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: api.AgentReasonQueued})
	}
	go func() {
		defer u.wg.Done()
		e.upgradeAgent(inst)
		u.mu.Lock()
		delete(u.tasks, inst)
		delete(u.manual, inst)
		delete(u.force, inst)
		u.mu.Unlock()
	}()
}

// pause waits d, or until something may have changed; false when the engine
// is closing.
func (e *Engine) pause(d time.Duration) bool {
	wake := e.up.waitChan()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-e.ctx.Done():
		return false
	case <-wake:
	case <-t.C:
	}
	return e.ctx.Err() == nil
}

// upgradeAgent is one task. It ends when the agent is the daemon's (and is
// recorded so), when the machine is gone or stopped, or when it gives up.
func (e *Engine) upgradeAgent(name string) {
	base := e.o.UpgradeRetry
	// The first look comes after a pause: operations that the daemon resumes
	// at its start take their machines first, and a machine that was just
	// brought up has been looked at by its own operation. A person who asked
	// for it ("Update now") does not wait.
	if !e.up.askedByPerson(name) {
		select {
		case <-e.ctx.Done():
			return
		case <-time.After(base):
		}
	}
	var (
		fails    int
		said     string // the reason last logged for waiting
		poll     = base
		attempts int
		// confirmedOld: the agent itself said it isn't the daemon's, whatever
		// the record on the instance says.
		confirmedOld bool
	)
	// holdOff leaves the instance alone for a while, and says so.
	holdOff := func(st api.AgentUpdate) {
		until := time.Now().Add(e.o.UpgradeHoldoff)
		e.up.mu.Lock()
		e.up.holdoff[name] = until
		e.up.mu.Unlock()
		st.NextTryAt = &until
		e.setUpdate(name, &st)
	}
	for {
		e.mu.Lock()
		inst := e.cache[name]
		var cfg map[string]string
		var want string
		var wantErr error
		if inst != nil {
			cfg = inst.Config
			want, wantErr = e.o.Agents.EmbeddedHashFor(agentapi.GuestOSOfConfig(inst.ExpandedConfig))
		}
		running := inst != nil && inst.StatusCode == iapi.Running
		windows := inst != nil && machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows
		e.mu.Unlock()
		if !running || wantErr != nil || cfg[machine.KeyGuest] == "" {
			e.setUpdate(name, nil)
			return // gone, stopped or not set up
		}
		env, mname := cfg[machine.KeyEnv], cfg[machine.KeyMachine]
		log := e.log.With("instance", name, "environment", env, "machine", mname)
		if cfg[machine.KeyAgent] == want && !confirmedOld {
			// Recorded as current: ask the agent, which may have become old
			// since. A machine that doesn't answer isn't this task's to repair
			// (its own operations do); the next check looks again.
			info, err := e.probeAgent(name)
			if err != nil || info.ExeSHA256 == want || info.ExeSHA256 == "" {
				if err != nil && e.ctx.Err() == nil {
					log.Debug("the guest agent was not asked about its version", "error", err)
				}
				e.setUpdate(name, nil)
				return
			}
			confirmedOld = true
			log.Info("the guest agent is older than the daemon's although the machine was recorded with the daemon's", "running", info.ExeSHA256, "want", want)
		}

		if code, why := e.upgradeBlockerCode(name, env, mname, windows); code != "" {
			if why != said {
				said = why
				log.Info("the guest agent is older than the daemon's; its upgrade waits", "because", why)
			}
			e.setUpdate(name, &api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: code, Detail: why})
			if !e.pause(poll) {
				return
			}
			poll = min(poll*2, 6*base)
			continue
		}

		// "Updating" is told unless the last thing told was the wait for jobs: Ensure then defers again and again while they run, and
		// saying "updating" for each look would turn the state over at every poll (a state event each time).
		if cur, ok := e.currentUpdate(name); !ok || cur.Reason != api.AgentReasonJobs {
			e.setUpdate(name, &api.AgentUpdate{State: api.AgentUpdateUpdating})
		}
		res, err := e.ensureForUpgrade(name)
		if e.ctx.Err() != nil {
			return
		}
		attempts++
		switch {
		case err != nil:
			fails++
			st := classifyUpgradeError(err)
			if !incus.IsTransientAgentError(err) || incus.IsUnavailable(err) || fails >= maxUpgradeFailures {
				log.Warn("could not upgrade the guest agent; it is left alone for a while", "error", err, "attempts", attempts, "retry_after", e.o.UpgradeHoldoff.String())
				holdOff(st)
				return
			}
			log.Debug("the guest agent could not be upgraded yet", "error", err, "attempt", attempts)
			// While it is tried again, the page says what is wrong now (a Windows machine whose own agent does not answer stays
			// "unreachable"; anything else is still "updating").
			if st.State == api.AgentUpdateUnreachable {
				e.setUpdate(name, &st)
			}
			if !e.pause(min(base<<fails, 30*base)) {
				return
			}
		case res.Deferred:
			if said != "jobs" {
				said = "jobs"
				log.Info("the guest agent is older than the daemon's; its upgrade waits", "because", "jobs run in the machine", "running_jobs", res.Info.RunningJobs)
			}
			fails = 0
			e.setUpdate(name, &api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: api.AgentReasonJobs, Jobs: res.Info.RunningJobs})
			if !e.pause(poll) {
				return
			}
			poll = min(poll*2, 6*base)
		case res.Info == nil || res.Info.ExeSHA256 != want:
			// The agent that answers isn't the one that was put there (an
			// old process that holds on). Not recorded: the page keeps
			// saying so, which is true.
			got := ""
			if res.Info != nil {
				got = res.Info.ExeSHA256
			}
			fails++
			if fails >= maxUpgradeFailures {
				log.Warn("the guest agent that answers is not the daemon's after the upgrade; it is left alone for a while", "answering", got, "want", want, "attempts", attempts, "retry_after", e.o.UpgradeHoldoff.String())
				holdOff(api.AgentUpdate{State: api.AgentUpdateFailed, Reason: api.AgentReasonError, Detail: "the agent that answers after the update is not the daemon's"})
				return
			}
			if !e.pause(min(base<<fails, 30*base)) {
				return
			}
		default:
			if res.Info != nil {
				e.noteAgentInfo(name, res.Info)
			}
			e.newMC(env, mname, nil, false).recordAgent(e.ctx, want)
			e.setUpdate(name, nil)
			if res.Installed {
				log.Info("upgraded the guest agent", "attempts", attempts)
				if e.desktopStarted(name) {
					log.Warn("the machine's desktop runs the previous guest program until it is stopped and started again: restart it to use what is new")
				}
			} else {
				log.Info("the guest agent is the daemon's; recorded it")
			}
			return
		}
	}
}

// classifyUpgradeError says what an Ensure that failed means for the page.
func classifyUpgradeError(err error) api.AgentUpdate {
	switch {
	case errors.Is(err, host.ErrRolledBack):
		return api.AgentUpdate{State: api.AgentUpdateFailed, Reason: api.AgentReasonRolledBack, Detail: "the new agent did not answer, so the previous one was put back: " + logtext.Visible(err.Error())}
	case errors.Is(err, host.ErrUnreachable):
		if strings.Contains(err.Error(), "isn't currently running") {
			return api.AgentUpdate{State: api.AgentUpdateUnreachable, Reason: api.AgentReasonIncusAgent,
				Detail: "Incus's own agent in the machine is not running, so the daemon cannot reach the machine's guest agent (on Windows, restart the machine or its Incus agent service)"}
		}
		return api.AgentUpdate{State: api.AgentUpdateUnreachable, Reason: api.AgentReasonError, Detail: logtext.Visible(err.Error())}
	}
	return api.AgentUpdate{State: api.AgentUpdateFailed, Reason: api.AgentReasonError, Detail: logtext.Visible(err.Error())}
}

// probeAgent asks a running agent for its info.
func (e *Engine) probeAgent(inst string) (*agentapi.Info, error) {
	select {
	case e.up.sem <- struct{}{}:
	case <-e.ctx.Done():
		return nil, e.ctx.Err()
	}
	defer func() { <-e.up.sem }()
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	info, err := e.o.Agents.Client(inst).Info(ctx)
	if err == nil && info != nil {
		e.noteAgentInfo(inst, info)
	}
	return info, err
}

// ensureForUpgrade is Ensure with a bound, within the number of tasks that
// may run at once.
func (e *Engine) ensureForUpgrade(inst string) (*host.EnsureResult, error) {
	select {
	case e.up.sem <- struct{}{}:
	case <-e.ctx.Done():
		return nil, e.ctx.Err()
	}
	defer func() { <-e.up.sem }()
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Minute)
	defer cancel()
	// The provider itself, not the engine's wrapper: this is the task.
	done := e.up.ensuring(inst)
	_, res, err := e.o.Agents.(agentWatch).AgentProvider.Ensure(ctx, inst)
	done(res != nil && res.Installed && e.recordedAgent(inst) != "")
	if err == nil && res == nil {
		res = &host.EnsureResult{}
	}
	return res, err
}

// upgradeBlocker says why the agent of a machine is not replaced now, or "".
func (e *Engine) upgradeBlocker(inst, env, name string, windows bool) string {
	_, why := e.upgradeBlockerCode(inst, env, name, windows)
	return why
}

// upgradeBlockerCode is upgradeBlocker with the reason as the API names it.
func (e *Engine) upgradeBlockerCode(inst, env, name string, windows bool) (api.AgentUpdateReason, string) {
	if h := e.o.Ops.Holder(env, name); h != "" {
		return api.AgentReasonOperation, "operation " + h + " holds the machine"
	}
	if windows {
		e.up.mu.Lock()
		n := e.up.terms[inst]
		forced := e.up.force[inst]
		e.up.mu.Unlock()
		if n > 0 && !forced {
			return api.AgentReasonWindowsTerminal, "a terminal is open on the machine"
		}
	}
	return "", ""
}

// desktopStarted says whether the machine's desktop runs.
func (e *Engine) desktopStarted(inst string) bool {
	da, ok := e.o.Agents.Client(inst).(incus.DesktopAgent)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(e.ctx, statusTimeout)
	defer cancel()
	st, err := da.Desktop(ctx)
	return err == nil && st != nil && st.Running
}

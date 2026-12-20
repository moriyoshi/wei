package incusengine

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// What the page and the CLI say about the replacing of a machine's guest agent (`agent.update` of a machine) is kept here, in
// memory: a state is a fact about the daemon's work, so it is not written to the instance. Absent means nothing is going on:
// the view then says "current" for an agent that the record says is the daemon's, "disabled" for an old one that no task will
// replace, and "waiting, queued" for an old one that a task is about to look at.

// askedByPerson says whether the task of the instance was started by "Update now".
func (u *agentUpgrades) askedByPerson(inst string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.manual[inst]
}

// currentUpdate is the recorded state of an instance's update, if there is one.
func (e *Engine) currentUpdate(inst string) (api.AgentUpdate, bool) {
	e.up.mu.Lock()
	defer e.up.mu.Unlock()
	st, ok := e.up.state[inst]
	return st, ok
}

// agentWant is the hash of the agent the daemon carries for the instance's system.
func (e *Engine) agentWant(inst string) (string, error) {
	e.mu.Lock()
	i := e.cache[inst]
	e.mu.Unlock()
	if i == nil {
		return "", context.Canceled
	}
	return e.o.Agents.EmbeddedHashFor(agentapi.GuestOSOfConfig(i.ExpandedConfig))
}

// agentStaleNow: the instance's record says another agent than the daemon's.
func (e *Engine) agentStaleNow(inst string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.cache[inst]
	return i != nil && e.agentStaleLocked(i)
}

// autoUpdateOf says whether the daemon replaces the instance's agent by itself: the machine's own setting, else the daemon's.
func (e *Engine) autoUpdateOf(inst string) bool {
	e.mu.Lock()
	i := e.cache[inst]
	e.mu.Unlock()
	if i == nil {
		return e.o.Config.Agent.AutoUpdates()
	}
	spec, ok := e.machineSpecOf(i.Config[machine.KeyEnv], i.Config[machine.KeyMachine])
	return e.autoUpdate(spec, ok)
}

func (e *Engine) autoUpdate(spec api.MachineSpec, ok bool) bool {
	if ok && spec.AgentAutoUpdate != nil {
		return *spec.AgentAutoUpdate
	}
	return e.o.Config.Agent.AutoUpdates()
}

// setUpdate records where the update of an instance stands (nil: nothing is going on) and tells watchers if what a person sees
// changed.
func (e *Engine) setUpdate(inst string, st *api.AgentUpdate) {
	u := &e.up
	u.mu.Lock()
	old, had := u.state[inst]
	same := (st == nil && !had) || (st != nil && had && sameUpdate(old, *st))
	if !same {
		if st == nil {
			delete(u.state, inst)
		} else {
			u.state[inst] = *st
		}
	}
	u.mu.Unlock()
	if !same {
		e.publishInstance(inst)
	}
}

func sameUpdate(a, b api.AgentUpdate) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// noteAgentInfo keeps the version and the Windows licence an agent reported. The licence is read here, where the daemon
// already asks the agent (up, reload, the agent checks), and not by a call of its own.
func (e *Engine) noteAgentInfo(inst string, info *agentapi.Info) {
	if info == nil {
		return
	}
	v := info.AgentVersion
	u := &e.up
	u.mu.Lock()
	changed := v != "" && u.versions[inst] != v
	if v != "" {
		u.versions[inst] = v
	}
	if info.License != nil {
		if old, had := u.licenses[inst]; !had || !sameLicense(old, *info.License) {
			changed = true
		}
		u.licenses[inst] = *info.License
	} else if _, had := u.licenses[inst]; had {
		delete(u.licenses, inst)
		changed = true
	}
	u.mu.Unlock()
	if changed {
		e.publishInstance(inst)
	}
}

func sameLicense(a, b agentapi.License) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// windowsLicenseView is `windows_license` of a machine: what the guest said, with the days left counted now.
func (e *Engine) windowsLicenseView(inst string, now time.Time) *api.WindowsLicense {
	e.up.mu.Lock()
	l, ok := e.up.licenses[inst]
	e.up.mu.Unlock()
	if !ok {
		return nil
	}
	v := &api.WindowsLicense{Edition: l.EditionID, Evaluation: agentapi.IsEvaluationEdition(l.EditionID), Server: agentapi.IsServerEdition(l.EditionID)}
	if v.Evaluation && l.ExpiresAt != nil {
		t := *l.ExpiresAt
		v.ExpiresAt = &t
		days := 0
		if left := t.Sub(now); left > 0 {
			days = int(left / (24 * time.Hour))
		} else {
			v.Expired = true
		}
		v.DaysLeft = &days
	}
	return v
}

// publishInstance tells watchers about the environment of an instance (only if what a person sees of it changed).
func (e *Engine) publishInstance(inst string) {
	e.mu.Lock()
	i := e.cache[inst]
	e.mu.Unlock()
	if i != nil && i.Config[machine.KeyEnv] != "" {
		e.publishEnv(i.Config[machine.KeyEnv])
	}
}

// agentUpdateView is `agent.update` of a machine.
func (e *Engine) agentUpdateView(inst *iapi.InstanceFull, spec *api.MachineSpec) *api.AgentUpdate {
	want, err := e.o.Agents.EmbeddedHashFor(agentapi.GuestOSOfConfig(inst.ExpandedConfig))
	if err != nil {
		return nil
	}
	u := &e.up
	u.mu.Lock()
	st, has := u.state[inst.Name]
	u.mu.Unlock()
	if has {
		return &st
	}
	if inst.Config[machine.KeyAgent] == want {
		return &api.AgentUpdate{State: api.AgentUpdateCurrent}
	}
	auto := e.o.Config.Agent.AutoUpdates()
	if spec != nil && spec.AgentAutoUpdate != nil {
		auto = *spec.AgentAutoUpdate
	}
	if !auto {
		return &api.AgentUpdate{State: api.AgentUpdateDisabled}
	}
	return &api.AgentUpdate{State: api.AgentUpdateWaiting, Reason: api.AgentReasonQueued}
}

// UpdateAgent implements engine.AgentUpdater.
func (e *Engine) UpdateAgent(ctx context.Context, env, name string, force bool) (api.AgentUpdate, error) {
	mv, err := e.machineRef(env, name)
	if err != nil {
		return api.AgentUpdate{}, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil || mv.State != api.StateRunning {
		return api.AgentUpdate{}, engine.Conflict("machine %q is not running", name)
	}
	if machine.TraitsOfConfig(inst.ExpandedConfig).OS == agentapi.OSWindows && !force {
		e.up.mu.Lock()
		n := e.up.terms[inst.Name]
		e.up.mu.Unlock()
		if n > 0 {
			return api.AgentUpdate{}, engine.ConflictCode(api.CodeTerminalOpen, "a terminal is open on machine %q and replacing its guest agent may end it: close the terminal, or ask again with force", name)
		}
	}
	stale := e.agentStaleNow(inst.Name)
	e.startAgentUpgrade(inst.Name, true, force)
	if stale {
		// The task sets the state at once; a moment for it, then the answer is what it says.
		deadline := time.Now().Add(200 * time.Millisecond)
		for time.Now().Before(deadline) {
			e.up.mu.Lock()
			_, has := e.up.state[inst.Name]
			e.up.mu.Unlock()
			if has {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cur := e.instanceFor(env, name)
	if cur == nil {
		return api.AgentUpdate{State: api.AgentUpdateUpdating}, nil
	}
	spec, ok := e.machineSpecOf(env, name)
	var sp *api.MachineSpec
	if ok {
		sp = &spec
	}
	return *e.agentUpdateView(cur, sp), nil
}

// agentOldText is what a feature that needs a newer guest agent says (a 409): the guest agent is being updated, or why it is not.
// It never ends a request that does not need the feature, and a terminal never asks for it.
func (e *Engine) agentOldText(env, name, what string) string {
	inst := e.instanceFor(env, name)
	var st *api.AgentUpdate
	if inst != nil {
		spec, ok := e.machineSpecOf(env, name)
		var sp *api.MachineSpec
		if ok {
			sp = &spec
		}
		st = e.agentUpdateView(inst, sp)
	}
	return agentOldMessage(name, what, st)
}

func agentOldMessage(name, what string, st *api.AgentUpdate) string {
	if st != nil {
		switch st.State {
		case api.AgentUpdateWaiting, api.AgentUpdateUpdating:
			return fmt.Sprintf("the guest agent of machine %q is being updated; %s works when that is done (`agent status` says where it stands)", name, what)
		case api.AgentUpdateDisabled:
			return fmt.Sprintf("the guest agent of machine %q is too old for %s and automatic updates are off for it: `agent update` updates it", name, what)
		case api.AgentUpdateFailed, api.AgentUpdateUnreachable:
			return fmt.Sprintf("the guest agent of machine %q is too old for %s and the update did not work (%s): `agent status` says why, `agent update` tries again", name, what, st.Detail)
		}
	}
	return fmt.Sprintf("the guest agent of machine %q is being updated; %s works when that is done", name, what)
}

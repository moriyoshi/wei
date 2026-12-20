package enginetest

import (
	"context"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

var _ engine.AgentUpdater = (*Fake)(nil)

// SetAgentUpdate makes a machine's guest agent look old, in the given state (nil: current).
func (f *Fake) SetAgentUpdate(env, name string, st *api.AgentUpdate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, fm, err := f.machine(env, name); err == nil {
		fm.update = st
	}
}

// SetTerminalOpen says a terminal is open on the machine (a Windows machine's update then asks for force).
func (f *Fake) SetTerminalOpen(env, name string, open bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, fm, err := f.machine(env, name); err == nil {
		fm.termOpen = open
	}
}

// AgentUpdates is the force of each UpdateAgent that was accepted for the machine.
func (f *Fake) AgentUpdates(env, name string) []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, fm, err := f.machine(env, name); err == nil {
		return append([]bool(nil), fm.updates...)
	}
	return nil
}

// UpdateAgent implements engine.AgentUpdater.
func (f *Fake) UpdateAgent(ctx context.Context, env, name string, force bool) (api.AgentUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, fm, err := f.machine(env, name)
	if err != nil {
		return api.AgentUpdate{}, err
	}
	if fm.state != api.StateRunning {
		return api.AgentUpdate{}, engine.Conflict("machine %q is not running", name)
	}
	if fm.termOpen && !force {
		return api.AgentUpdate{}, engine.ConflictCode(api.CodeTerminalOpen, "a terminal is open on machine %q", name)
	}
	fm.updates = append(fm.updates, force)
	if fm.update == nil {
		return api.AgentUpdate{State: api.AgentUpdateCurrent}, nil
	}
	fm.update = &api.AgentUpdate{State: api.AgentUpdateUpdating}
	return *fm.update, nil
}

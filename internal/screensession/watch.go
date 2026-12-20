package screensession

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// watchRetry is how long Watch waits before following the engine again after
// the stream failed.
const watchRetry = time.Second

// Watch ends the sessions of a machine that stops, is suspended or goes away,
// following the engine's state until ctx ends. A session can't outlive its
// machine: the console of a stopped VM and the desktop of a stopped
// container are gone, and a viewer left open would show a frozen picture.
func (m *Manager) Watch(ctx context.Context, eng engine.Engine) {
	m.mu.Lock()
	m.eng = eng
	m.mu.Unlock()
	for ctx.Err() == nil {
		st, err := eng.WatchState(ctx)
		if err == nil {
			m.follow(ctx, st)
			st.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(watchRetry):
		}
	}
}

func (m *Manager) follow(ctx context.Context, st engine.StateStream) {
	for {
		ev, err := st.Next(ctx)
		if err != nil {
			return
		}
		switch ev.Kind {
		case api.StateKindSnapshot:
			m.reconcile(ev.Environments)
		case api.StateKindEnvironment:
			if ev.Environment != nil {
				m.checkEnvironment(*ev.Environment)
			}
		case api.StateKindEnvironmentRemoved:
			m.CloseMachine(string(ev.Name), "", "the environment was removed")
		}
	}
}

// reconcile is for a snapshot, which says what exists now: a session whose
// machine isn't in it, or isn't running, ends.
func (m *Manager) reconcile(envs []api.Environment) {
	running := map[[2]string]bool{}
	for _, e := range envs {
		for _, mc := range e.Machines {
			running[[2]string{string(e.Name), string(mc.Name)}] = mc.State == api.StateRunning
		}
	}
	for _, s := range m.snapshot() {
		if !running[[2]string{s.env, s.machine}] {
			s.end("the machine stopped")
		}
	}
}

func (m *Manager) checkEnvironment(e api.Environment) {
	have := map[string]bool{}
	for _, mc := range e.Machines {
		have[string(mc.Name)] = true
		if mc.State != api.StateRunning {
			m.CloseMachine(string(e.Name), string(mc.Name), "the machine stopped")
		}
	}
	for _, s := range m.snapshot() {
		if s.env == string(e.Name) && !have[s.machine] {
			s.end("the machine was removed")
		}
	}
}

package enginetest

import (
	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// SetIncusConfig gives the fake the gate that decides which keys of a machine's incus_config it gets (internal/incuscfg), as the real
// engine has one. Without it every key counts.
func (f *Fake) SetIncusConfig(g engine.IncusConfigGate) {
	f.mu.Lock()
	f.incus = g
	f.mu.Unlock()
}

// RefreshEnvironment implements engine.EnvironmentRefresher: the environment's view is built and sent again.
func (f *Fake) RefreshEnvironment(env string) { f.publishEnv(env) }

// gated is the spec a machine is applied from: the keys of its incus_config that the gate lets through, and what was held back. The
// caller holds f.mu or has read f.incus before.
func (f *Fake) gated(env string, spec api.MachineSpec) (api.MachineSpec, *api.MachineIncusConfig) {
	if f.incus == nil || len(spec.IncusConfig) == 0 {
		return spec, nil
	}
	applied, view := engine.Applied(f.incus, env, string(spec.Name), spec.IncusConfig, spec.EffectiveIsolation() != api.IsolationNone)
	if len(applied) == 0 {
		applied = nil
	}
	spec.IncusConfig = applied
	return spec, view
}

package engine

import "github.com/moriyoshi/wei/api"

// IncusConfigVerdict is what the gate says of one machine's incus_config.
type IncusConfigVerdict struct {
	// Applied is the part of the config that the machine's instance gets: the options on the list, those the daemon's configuration adds
	// and those a person allowed.
	Applied map[string]string
	// View is what the machine's view shows: the keys held back (waiting, or declined) and those a person allowed. Nil when there is none.
	View *api.MachineIncusConfig
	// Refused are the keys that are never applied to this machine: the daemon's own, and for an isolated machine those that could undo
	// its isolation. A spec that has one is refused when it is accepted; this is what is left when the rules changed afterwards.
	Refused []api.IncusConfigKV
}

// IncusConfigGate decides which keys of a machine's `incus_config` an engine applies (internal/incuscfg implements it). An engine that
// has none applies every key the spec has, as the validation of the spec let through (the unit tests of the engines do).
type IncusConfigGate interface {
	// IncusConfig judges cfg for the machine. isolated says that the machine is isolated (what its spec says, raised to what the daemon forces).
	IncusConfig(env, machine string, cfg map[string]string, isolated bool) IncusConfigVerdict
}

// Applied is the config an engine applies: what the gate lets through. A nil gate applies all of it.
func Applied(g IncusConfigGate, env, machine string, cfg map[string]string, isolated bool) (map[string]string, *api.MachineIncusConfig) {
	if g == nil || len(cfg) == 0 {
		return cfg, nil
	}
	v := g.IncusConfig(env, machine, cfg, isolated)
	return v.Applied, v.View
}

// EnvironmentRefresher is an engine that can build an environment's view again and send it (the incus_config gate changed what a machine
// gets, and with it whether the machine is out of date).
type EnvironmentRefresher interface {
	RefreshEnvironment(env string)
}

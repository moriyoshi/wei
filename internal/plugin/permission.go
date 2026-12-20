package plugin

import (
	"fmt"
	"slices"
	"strconv"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// ---- what the service enforces ----

// permissionError is a refusal because a permission was not accepted.
type permissionError struct{ id string }

func (e *permissionError) Error() string {
	return fmt.Sprintf("the permission %s was not accepted: turn the plugin on again to read and accept what its manifest requires now", e.id)
}

// grantedLocked says whether the person accepted a permission of the plugin in the environment. s.mu is held.
func (s *Service) grantedLocked(env, plugin, id string) bool {
	rec := s.data.Plugins[env][plugin]
	return rec != nil && slices.Contains(rec.Permissions, id)
}

// Granted says whether the person accepted a permission of the plugin in the environment (a feature of the daemon that makes rules for a plugin checks it).
func (s *Service) Granted(env, plugin, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grantedLocked(env, plugin, id)
}

// granted is grantedLocked for a caller that does not hold the lock.
func (s *Service) granted(r *rt, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grantedLocked(r.env, r.m.Name, id)
}

// relaysOfLocked is RelaysOf for what the person accepted: a relay is made for the endpoints a machine may call, and only for those whose
// serves-machines permission was accepted. s.mu is held.
func (s *Service) relaysOfLocked(r *rt) []Relay {
	var out []Relay
	rec := s.data.Plugins[r.env][r.m.Name]
	for _, rl := range RelaysOf(r.m) {
		keep := rl
		keep.Endpoints = nil
		if rl.PortSetting != "" && rec != nil {
			// A person's setting changes the port the endpoint has in the machines (Set has checked it).
			if n, err := strconv.Atoi(rec.Config[rl.PortSetting]); err == nil && n >= agentapi.MinRelayPort && n <= 65535 {
				keep.Listener.Port = n
			}
		}
		for _, e := range rl.Endpoints {
			if s.grantedLocked(r.env, r.m.Name, permMachines(e.Name)) {
				keep.Endpoints = append(keep.Endpoints, e)
			}
		}
		if len(keep.Endpoints) > 0 {
			out = append(out, keep)
		}
	}
	return out
}

// callbackAllowed says whether the plugin may ask the daemon for the callback: the manifest lists it and the person accepted it.
func (s *Service) callbackAllowed(r *rt, name string) bool {
	return slices.Contains(r.m.Callbacks, name) && s.granted(r, permCallback(name))
}

// missingFeature returns the first feature the manifest says calls the plugin whose permission was not accepted ("" when all were).
func (s *Service) missingFeature(r *rt) string {
	for _, n := range r.m.Needs {
		if !s.granted(r, permFeature(n)) {
			return permFeature(n)
		}
	}
	return ""
}

// machineInScope says whether the person accepted the plugin for the machine. A built-in plugin has no scope (every machine of the environment); a
// third-party one has the scope its record says, and a record with none (it serves no machine) holds none.
func (s *Service) machineInScope(r *rt, machine string) bool {
	if r.p.Package == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machineInScopeLocked(r, machine)
}

func (s *Service) machineInScopeLocked(r *rt, machine string) bool {
	rec := s.data.Plugins[r.env][r.m.Name]
	if r.p.Package == nil {
		// A built-in plugin serves every machine, unless it takes the machines' telemetry and the person narrowed it.
		return rec == nil || rec.Machines == nil || rec.Machines.Has(machine)
	}
	return rec != nil && rec.Machines != nil && rec.Machines.Has(machine)
}

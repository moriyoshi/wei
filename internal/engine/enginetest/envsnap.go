package enginetest

import (
	"context"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
)

// pickExisting returns the machines of env that exist, in spec order, narrowed
// to names. It follows the contract: a named machine that doesn't exist, or
// no machine at all, is a conflict. Caller holds f.mu.
func (f *Fake) pickExisting(env string, names []api.Name) ([]string, error) {
	e, err := f.env(env)
	if err != nil {
		return nil, err
	}
	var all []string
	for _, n := range e.order {
		if e.machines[n].state != api.StateNotCreated {
			all = append(all, n)
		}
	}
	if len(names) == 0 {
		if len(all) == 0 {
			return nil, engine.Conflict("no machine of environment %q exists", env)
		}
		return all, nil
	}
	var out, missing []string
	seen := map[string]bool{}
	for _, n := range names {
		m, ok := e.machines[string(n)]
		switch {
		case !ok || m.state == api.StateNotCreated:
			missing = append(missing, string(n))
		case !seen[string(n)]:
			seen[string(n)] = true
			out = append(out, string(n))
		}
	}
	if len(missing) > 0 {
		return nil, engine.Conflict("machine(s) that don't exist: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

func reservedSnapshot(name string) error {
	if strings.HasPrefix(name, api.SnapshotTempPrefix) {
		return engine.Invalid(nil, "names starting with %s are reserved", api.SnapshotTempPrefix)
	}
	return nil
}

// ListEnvironmentSnapshots implements engine.Engine.
func (f *Fake) ListEnvironmentSnapshots(ctx context.Context, env string) ([]api.EnvironmentSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, err := f.env(env)
	if err != nil {
		return nil, err
	}
	groups := map[string]*api.EnvironmentSnapshot{}
	existing := 0
	for _, n := range e.order {
		m := e.machines[n]
		if m.state == api.StateNotCreated {
			continue
		}
		existing++
		for _, s := range m.snapshots {
			g := groups[string(s.Name)]
			if g == nil {
				g = &api.EnvironmentSnapshot{Name: s.Name}
				groups[string(s.Name)] = g
			}
			g.Machines = append(g.Machines, api.EnvironmentSnapshotMachine{Name: api.Name(n), CreatedAt: s.CreatedAt})
			if s.CreatedAt.After(g.CreatedAt) {
				g.CreatedAt = s.CreatedAt
			}
		}
	}
	out := []api.EnvironmentSnapshot{}
	for _, g := range groups {
		g.Complete = len(g.Machines) == existing
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// SaveEnvironmentSnapshot implements engine.Engine. The snapshots appear all
// at once, at the end.
func (f *Fake) SaveEnvironmentSnapshot(ctx context.Context, env, name string, req api.EnvSnapshotSaveRequest) (api.Operation, error) {
	if err := reservedSnapshot(name); err != nil {
		return api.Operation{}, err
	}
	f.mu.Lock()
	picked, err := f.pickExisting(env, req.Machines)
	if err == nil && !req.Force {
		var has []string
		e, _ := f.env(env)
		for _, n := range picked {
			if hasSnapshot(e.machines[n], name) {
				has = append(has, n)
			}
		}
		if len(has) > 0 {
			err = engine.Conflict("snapshot %q already exists on %s; use force to replace it", name, strings.Join(has, ", "))
		}
	}
	f.mu.Unlock()
	if err != nil {
		return api.Operation{}, err
	}
	return f.mgr.Start(operation.Spec{Action: api.ActionSnapshotSave, Environment: env, Machines: picked, Params: req,
		Run: func(ctx context.Context, op *operation.Op) error {
			if err := f.step(ctx, op, api.ActionSnapshotSave, "", "Saving snapshot "+name); err != nil {
				return err
			}
			at := f.now().UTC()
			f.mu.Lock()
			if e, err := f.env(env); err == nil {
				for _, n := range picked {
					m := e.machines[n]
					var kept []api.Snapshot
					for _, s := range m.snapshots {
						if string(s.Name) != name {
							kept = append(kept, s)
						}
					}
					m.snapshots = append(kept, api.Snapshot{Name: api.Name(name), CreatedAt: at})
				}
			}
			f.mu.Unlock()
			f.publishEnv(env)
			return nil
		}})
}

// RestoreEnvironmentSnapshot implements engine.Engine.
func (f *Fake) RestoreEnvironmentSnapshot(ctx context.Context, env, name string, req api.EnvSnapshotRestoreRequest) (api.Operation, error) {
	if err := reservedSnapshot(name); err != nil {
		return api.Operation{}, err
	}
	f.mu.Lock()
	picked, err := f.pickExisting(env, req.Machines)
	if err == nil {
		var lack []string
		e, _ := f.env(env)
		for _, n := range picked {
			if !hasSnapshot(e.machines[n], name) {
				lack = append(lack, n)
			}
		}
		if len(lack) > 0 {
			err = engine.Conflict("no snapshot named %q on %s; nothing was changed", name, strings.Join(lack, ", "))
		}
	}
	f.mu.Unlock()
	if err != nil {
		return api.Operation{}, err
	}
	return f.mgr.Start(operation.Spec{Action: api.ActionSnapshotRestore, Environment: env, Machines: picked, Params: req,
		Run: func(ctx context.Context, op *operation.Op) error {
			if err := f.step(ctx, op, api.ActionSnapshotRestore, "", "Restoring snapshot "+name); err != nil {
				return err
			}
			for _, n := range picked {
				f.setMachine(env, n, func(e *fakeEnv, m *fakeMachine) {
					m.state = api.StatePoweroff
					if req.Start {
						m.state = api.StateRunning
						if len(m.addresses) == 0 {
							m.addresses = []string{"10.77.0.50"}
						}
					}
				})
			}
			return nil
		}})
}

// DeleteEnvironmentSnapshot implements engine.Engine.
func (f *Fake) DeleteEnvironmentSnapshot(ctx context.Context, env, name string) (api.Operation, error) {
	if err := reservedSnapshot(name); err != nil {
		return api.Operation{}, err
	}
	f.mu.Lock()
	e, err := f.env(env)
	var holders []string
	if err == nil {
		for _, n := range e.order {
			if m := e.machines[n]; m.state != api.StateNotCreated && hasSnapshot(m, name) {
				holders = append(holders, n)
			}
		}
		if len(holders) == 0 {
			err = engine.NotFound("no snapshot named %q in environment %q", name, env)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return api.Operation{}, err
	}
	return f.mgr.Start(operation.Spec{Action: api.ActionSnapshotDelete, Environment: env, Machines: holders,
		Run: func(ctx context.Context, op *operation.Op) error {
			if err := f.step(ctx, op, api.ActionSnapshotDelete, "", "Deleting snapshot "+name); err != nil {
				return err
			}
			for _, n := range holders {
				f.setMachine(env, n, func(e *fakeEnv, m *fakeMachine) {
					var kept []api.Snapshot
					for _, s := range m.snapshots {
						if string(s.Name) != name {
							kept = append(kept, s)
						}
					}
					m.snapshots = kept
				})
			}
			return nil
		}})
}

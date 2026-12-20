package incusengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// DeleteEnvironmentSnapshot implements engine.Engine.
func (e *Engine) DeleteEnvironmentSnapshot(ctx context.Context, env, snap string) (api.Operation, error) {
	if err := checkSnapshotName(snap); err != nil {
		return api.Operation{}, err
	}
	if _, err := e.storedSpec(env); err != nil {
		return api.Operation{}, err
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	v, _ := e.envView(env)
	var holders []string
	for _, m := range v.Machines {
		if m.State == api.StateNotCreated {
			continue
		}
		have, _, err := e.snapshotTimes(ctx, m.Instance)
		if err != nil {
			return api.Operation{}, err
		}
		if _, ok := have[snap]; ok {
			holders = append(holders, string(m.Name))
		}
	}
	if len(holders) == 0 {
		return api.Operation{}, engine.NotFound("no snapshot named %q in environment %q", snap, env)
	}
	return e.o.Ops.Start(operation.Spec{Action: api.ActionSnapshotDelete, Environment: env, Machines: holders,
		Params: envSnapParams{Snapshot: snap},
		Run: func(ctx context.Context, op *operation.Op) error {
			mcs := e.mcsFor(env, holders, op, false)
			op.Step("", "Deleting snapshot "+snap)
			if bad := failures(mcs, each(mcs, func(m *mc) error {
				err := m.incus().DeleteSnapshot(ctx, m.inst, snap)
				if err == nil {
					m.step("Snapshot deleted")
				}
				if incus.IsNotFound(err) {
					return nil
				}
				return wrap(err)
			})); len(bad) > 0 {
				return fmt.Errorf("the snapshot is deleted only on some machines (repeat the request to finish): %s", strings.Join(bad, "; "))
			}
			return nil
		}})
}

// RestoreEnvironmentSnapshot implements engine.Engine.
func (e *Engine) RestoreEnvironmentSnapshot(ctx context.Context, env, snap string, req api.EnvSnapshotRestoreRequest) (api.Operation, error) {
	if err := checkSnapshotName(snap); err != nil {
		return api.Operation{}, err
	}
	picked, _, err := e.existingMachines(env, req.Machines)
	if err != nil {
		return api.Operation{}, err
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if lacking, err := e.lacking(ctx, picked, snap); err != nil {
		return api.Operation{}, err
	} else if len(lacking) > 0 {
		return api.Operation{}, engine.Conflict("no snapshot named %q on %s; nothing was changed. Name the machines that have it to restore only those",
			snap, strings.Join(lacking, ", "))
	}
	p := envSnapParams{Snapshot: snap, Start: req.Start, Provision: req.Provision}
	names := machineNames(picked)
	return e.o.Ops.Start(operation.Spec{Action: api.ActionSnapshotRestore, Environment: env, Machines: names, Params: p,
		Run: func(ctx context.Context, op *operation.Op) error { return e.restoreEnv(ctx, op, env, names, p) }})
}

// lacking names the machines that don't have the snapshot.
func (e *Engine) lacking(ctx context.Context, picked []api.Machine, snap string) ([]string, error) {
	var out []string
	for _, m := range picked {
		have, _, err := e.snapshotTimes(ctx, m.Instance)
		if err != nil {
			return nil, err
		}
		if _, ok := have[snap]; !ok {
			out = append(out, string(m.Name))
		}
	}
	return out, nil
}

// restoreEnv stops every machine, restores them all, and only then starts any.
// A restore can't be undone, so when one fails nothing is started and the error
// says which machines were restored; repeating the request finishes the job.
func (e *Engine) restoreEnv(ctx context.Context, op *operation.Op, env string, names []string, p envSnapParams) error {
	mcs := e.mcsFor(env, names, op, false)

	for _, m := range mcs {
		inst, _, err := m.settled(ctx)
		if err != nil || inst == nil {
			return fmt.Errorf("nothing was changed: %s: %v", m.name, errors.Join(errors.New("the machine is not there"), err))
		}
	}
	if lack, err := e.lackingMCs(ctx, mcs, p.Snapshot); err != nil {
		return err
	} else if len(lack) > 0 {
		return fmt.Errorf("nothing was changed: no snapshot named %s on %s", p.Snapshot, strings.Join(lack, ", "))
	}

	op.Step("", "Stopping the machines")
	if bad := failures(mcs, each(mcs, func(m *mc) error { return m.halt(ctx, false) })); len(bad) > 0 {
		return fmt.Errorf("nothing was restored: couldn't stop the machines: %s", strings.Join(bad, "; "))
	}

	op.Step("", "Restoring snapshot "+p.Snapshot)
	errs := each(mcs, func(m *mc) error {
		if err := m.incus().RestoreSnapshot(ctx, m.inst, p.Snapshot, false); err != nil {
			return wrap(err)
		}
		m.step("Snapshot restored")
		m.afterRestore()
		return nil
	})
	if bad := failures(mcs, errs); len(bad) > 0 {
		var done []string
		for i, err := range errs {
			if err == nil {
				done = append(done, mcs[i].name)
			}
		}
		restored := "none"
		if len(done) > 0 {
			restored = strings.Join(done, ", ")
		}
		return fmt.Errorf("restored: %s. Failed: %s. No machine was started. Repeat the request to finish the job", restored, strings.Join(bad, "; "))
	}

	if !p.Start {
		return nil
	}
	// Everything is restored and must not be restored again: from here a
	// restart only starts the machines.
	op.Commit()
	return startRestored(ctx, mcs, p.Provision)
}

func (e *Engine) lackingMCs(ctx context.Context, mcs []*mc, snap string) ([]string, error) {
	var out []string
	for _, m := range mcs {
		have, _, err := e.snapshotTimes(ctx, m.inst)
		if err != nil {
			return nil, err
		}
		if _, ok := have[snap]; !ok {
			out = append(out, m.name)
		}
	}
	return out, nil
}

// startRestored brings the restored machines up, all at once.
func startRestored(ctx context.Context, mcs []*mc, mode api.ProvisionMode) error {
	if mode == "" {
		mode = api.ProvisionAuto
	}
	bad := failures(mcs, each(mcs, func(m *mc) error { return m.up(ctx, api.ActionSnapshotRestore, mode, nil) }))
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if len(bad) > 0 {
		return fmt.Errorf("the snapshot was restored, but not every machine came up: %s", strings.Join(bad, "; "))
	}
	return nil
}

// afterRestore removes from a restored instance what its snapshot brought back
// from the time it was taken and is no longer true: a saved memory state that
// isn't there, and the marks of operations that were running then. It is
// quick and not left half done, so it ignores the operation being stopped.
func (m *mc) afterRestore() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := m.setKeys(ctx, map[string]string{machine.KeySuspend: "", machine.KeyCreating: "", machine.KeyPaused: ""}); err != nil {
		m.e.log.Warn("couldn't clean a restored instance's keys", "instance", m.inst, "error", err)
	}
	m.e.refresh(ctx, m.inst)
}

// resumeEnvRestore is what the next start does with an environment restore the
// daemon's stop interrupted.
func (e *Engine) resumeEnvRestore(env string, names []string, p envSnapParams, finish bool) operation.Func {
	return func(ctx context.Context, op *operation.Op) error {
		if !finish {
			return errors.New("the daemon stopped before the restore had finished. Some machines may have been restored and none was started; repeat the request to finish the job")
		}
		return startRestored(ctx, e.mcsFor(env, names, op, true), p.Provision)
	}
}

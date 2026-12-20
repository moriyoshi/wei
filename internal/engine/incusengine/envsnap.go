package incusengine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// Environment snapshots are nothing but snapshots of one name on several
// machines; Incus holds them and nothing else is stored. What an operation
// needs to be resumed is in its parameters and in two instance keys.

// envSnapParams is what the three environment snapshot operations store. The
// machines they cover are the operation's own.
type envSnapParams struct {
	Snapshot  string            `json:"snapshot"`
	Force     bool              `json:"force,omitempty"`
	Pause     bool              `json:"pause,omitempty"`
	Start     bool              `json:"start"`
	Provision api.ProvisionMode `json:"provision,omitempty"`
}

// tempSnapshot is the name a snapshot has until all of an operation's snapshots
// exist: derived from the operation, so a restarted daemon can find what a
// dead one left, and never a name a user can give.
func tempSnapshot(opID string) string {
	id := strings.ReplaceAll(opID, "-", "")
	return api.SnapshotTempPrefix + id[:min(12, len(id))]
}

func isTempSnapshot(name string) bool { return strings.HasPrefix(name, api.SnapshotTempPrefix) }

func checkSnapshotName(name string) error {
	if isTempSnapshot(name) {
		return engine.Invalid(api.FieldErrors{{Pointer: "/snapshot", Reason: "names starting with " + api.SnapshotTempPrefix + " are reserved"}},
			"names starting with %s are reserved", api.SnapshotTempPrefix)
	}
	return nil
}

// each runs fn for every machine at once and returns what each returned.
func each(mcs []*mc, fn func(*mc) error) []error {
	errs := make([]error, len(mcs))
	var wg sync.WaitGroup
	for i, m := range mcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("internal error: %v", r)
				}
			}()
			errs[i] = fn(m)
		}()
	}
	wg.Wait()
	return errs
}

// failures names the machines whose call failed.
func failures(mcs []*mc, errs []error) []string {
	var out []string
	for i, err := range errs {
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", mcs[i].name, err))
		}
	}
	return out
}

func (e *Engine) mcsFor(env string, names []string, op *operation.Op, resumed bool) []*mc {
	out := make([]*mc, len(names))
	for i, n := range names {
		out[i] = e.newMC(env, n, op, resumed)
	}
	return out
}

// existingMachines picks the machines of an environment that exist, in the
// order of its view. With names, each must exist (409 otherwise, as the
// contract says); without, it is every one that does, and the others are
// returned as skipped.
func (e *Engine) existingMachines(env string, names []api.Name) (picked []api.Machine, skipped []string, err error) {
	if _, err := e.storedSpec(env); err != nil {
		return nil, nil, err
	}
	v, _ := e.envView(env)
	byName := map[string]api.Machine{}
	for _, m := range v.Machines {
		if m.State == api.StateNotCreated {
			skipped = append(skipped, string(m.Name))
			continue
		}
		byName[string(m.Name)] = m
		picked = append(picked, m)
	}
	if len(names) == 0 {
		if len(picked) == 0 {
			return nil, nil, engine.Conflict("no machine of environment %q exists", env)
		}
		return picked, skipped, nil
	}
	var missing []string
	var out []api.Machine
	seen := map[string]bool{}
	for _, n := range names {
		m, ok := byName[string(n)]
		switch {
		case !ok:
			missing = append(missing, string(n))
		case !seen[string(n)]:
			seen[string(n)] = true
			out = append(out, m)
		}
	}
	if len(missing) > 0 {
		return nil, nil, engine.Conflict("machine(s) that don't exist: %s", strings.Join(missing, ", "))
	}
	return out, nil, nil
}

func machineNames(ms []api.Machine) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = string(m.Name)
	}
	return out
}

// snapshotTimes lists an instance's snapshots by short name, without the
// temporary ones, which are reported by the second result.
func (e *Engine) snapshotTimes(ctx context.Context, instance string) (map[string]time.Time, map[string]bool, error) {
	snaps, err := e.o.Incus.ListSnapshots(ctx, instance)
	if err != nil {
		return nil, nil, wrap(err)
	}
	have, temp := map[string]time.Time{}, map[string]bool{}
	for _, s := range snaps {
		n := shortSnapshot(s.Name, instance)
		if isTempSnapshot(n) {
			temp[n] = true
			continue
		}
		have[n] = s.CreatedAt
	}
	return have, temp, nil
}

// ListEnvironmentSnapshots implements engine.Engine.
func (e *Engine) ListEnvironmentSnapshots(ctx context.Context, env string) ([]api.EnvironmentSnapshot, error) {
	if _, err := e.storedSpec(env); err != nil {
		return nil, err
	}
	v, _ := e.envView(env)
	var existing []api.Machine
	for _, m := range v.Machines {
		if m.State != api.StateNotCreated {
			existing = append(existing, m)
		}
	}
	out := []api.EnvironmentSnapshot{}
	if len(existing) == 0 {
		return out, nil
	}
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	groups := map[string]*api.EnvironmentSnapshot{}
	for _, m := range existing {
		have, _, err := e.snapshotTimes(ctx, m.Instance)
		if err != nil {
			if incus.IsNotFound(err) {
				continue // destroyed since the view was read
			}
			return nil, err
		}
		for n, at := range have {
			g := groups[n]
			if g == nil {
				g = &api.EnvironmentSnapshot{Name: api.Name(n)}
				groups[n] = g
			}
			g.Machines = append(g.Machines, api.EnvironmentSnapshotMachine{Name: m.Name, CreatedAt: at})
			if at.After(g.CreatedAt) {
				g.CreatedAt = at
			}
		}
	}
	for _, g := range groups {
		g.Complete = len(g.Machines) == len(existing)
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

// SaveEnvironmentSnapshot implements engine.Engine.
func (e *Engine) SaveEnvironmentSnapshot(ctx context.Context, env, snap string, req api.EnvSnapshotSaveRequest) (api.Operation, error) {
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
	if !req.Force {
		if err := e.refuseExisting(ctx, picked, snap); err != nil {
			return api.Operation{}, err
		}
	}
	p := envSnapParams{Snapshot: snap, Force: req.Force, Pause: req.Pause}
	names := machineNames(picked)
	return e.o.Ops.Start(operation.Spec{Action: api.ActionSnapshotSave, Environment: env, Machines: names, Params: p,
		Run: func(ctx context.Context, op *operation.Op) error {
			if len(req.Machines) == 0 {
				if _, skipped, err := e.existingMachines(env, nil); err == nil && len(skipped) > 0 {
					op.Step("", "Leaving out machines that don't exist: "+strings.Join(skipped, ", "))
				}
			}
			return e.saveEnv(ctx, op, env, names, p)
		}})
}

// refuseExisting is the 409 for machines that already have the snapshot.
func (e *Engine) refuseExisting(ctx context.Context, picked []api.Machine, snap string) error {
	var has []string
	for _, m := range picked {
		have, _, err := e.snapshotTimes(ctx, m.Instance)
		if err != nil {
			return err
		}
		if _, ok := have[snap]; ok {
			has = append(has, string(m.Name))
		}
	}
	if len(has) > 0 {
		return engine.Conflict("snapshot %q already exists on %s; use force to replace it", snap, strings.Join(has, ", "))
	}
	return nil
}

// saveEnv makes the snapshots. Nothing is changed before everything has been
// checked. The machines are frozen together (if asked and running), a snapshot
// is made of each under a temporary name, and the machines are thawed. Only
// when every machine has one are the old snapshots replaced, which is the
// point from which a restart finishes the job instead of undoing it.
func (e *Engine) saveEnv(ctx context.Context, op *operation.Op, env string, names []string, p envSnapParams) (err error) {
	mcs := e.mcsFor(env, names, op, false)
	tmp := tempSnapshot(op.ID())

	var running []*mc
	var problems []string
	for _, m := range mcs {
		inst, _, err := m.settled(ctx)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: %v", m.name, err))
			continue
		case inst == nil:
			problems = append(problems, fmt.Sprintf("%s: the machine does not exist", m.name))
			continue
		}
		have, _, err := e.snapshotTimes(ctx, m.inst)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", m.name, err))
			continue
		}
		if _, ok := have[p.Snapshot]; ok && !p.Force {
			problems = append(problems, fmt.Sprintf("%s: already has a snapshot named %s", m.name, p.Snapshot))
		}
		if inst.StatusCode == iapi.Running {
			running = append(running, m)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("nothing was changed: %s", strings.Join(problems, "; "))
	}
	if !p.Pause {
		running = nil
	}

	// Whatever happens from here, the machines this operation froze are thawed
	// and its temporary snapshots removed, unless the new ones are already
	// being put in place.
	var paused, made []*mc
	committed := false
	defer func() {
		if committed {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if left := e.undoSave(cctx, op.ID(), paused, made, tmp); left != "" && err != nil {
			err = fmt.Errorf("%w; %s", err, left)
		}
	}()

	if len(running) > 0 {
		op.Step("", fmt.Sprintf("Pausing %d running machine(s) while the snapshots are made", len(running)))
		// Written before the freeze: a daemon that dies in between knows
		// from the instance which machines are to be thawed.
		paused = running
		if bad := failures(running, each(running, func(m *mc) error {
			return m.setKeys(ctx, map[string]string{machine.KeyPaused: op.ID()})
		})); len(bad) > 0 {
			return fmt.Errorf("nothing was changed: couldn't mark the machines to pause: %s", strings.Join(bad, "; "))
		}
		if bad := failures(running, each(running, func(m *mc) error {
			return m.state(ctx, iapi.InstanceStatePut{Action: "freeze"})
		})); len(bad) > 0 {
			return fmt.Errorf("nothing was saved: couldn't pause the machines: %s", strings.Join(bad, "; "))
		}
	}

	op.Step("", "Saving snapshot "+p.Snapshot)
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	made = mcs
	if bad := failures(mcs, each(mcs, func(m *mc) error {
		err := m.incus().CreateSnapshot(ctx, m.inst, iapi.InstanceSnapshotsPost{Name: tmp})
		if err == nil {
			m.step("Snapshot made")
		}
		return wrap(err)
	})); len(bad) > 0 {
		return fmt.Errorf("the snapshot was not saved: %s", strings.Join(bad, "; "))
	}

	// Detached from ctx: thawing is not something to leave half done.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	if len(paused) > 0 {
		if err := e.unpause(cctx, op.ID(), paused); err != nil {
			return fmt.Errorf("the snapshot was not saved: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx) // cancelled in time: the old snapshots stay
	}

	op.Commit()
	committed = true
	op.Step("", "Putting the new snapshots in place")
	if bad := failures(mcs, each(mcs, func(m *mc) error { return m.replaceSnapshot(cctx, p.Snapshot, tmp, p.Force) })); len(bad) > 0 {
		return fmt.Errorf("the snapshots were made but couldn't all be put in place (the new ones may be under the name %s): %s", tmp, strings.Join(bad, "; "))
	}
	return nil
}

// undoSave thaws what the operation froze and removes what it made. It returns
// "" when that is all done, and otherwise what is not, in words that can end an
// error message: nothing claims more than has happened. The reconciliation
// finishes the rest.
func (e *Engine) undoSave(ctx context.Context, opID string, paused, made []*mc, tmp string) string {
	var left []string
	if err := e.unpause(ctx, opID, paused); err != nil {
		e.log.Warn("couldn't thaw machines after a failed snapshot", "error", err)
		left = append(left, "some machines couldn't be thawed yet ("+err.Error()+") and will be thawed shortly")
	}
	errs := each(made, func(m *mc) error { return m.dropTemp(ctx, tmp) })
	var stuck []string
	for i, err := range errs {
		if err != nil {
			e.log.Warn("couldn't remove a temporary snapshot", "instance", made[i].inst, "snapshot", tmp, "error", err)
			stuck = append(stuck, made[i].name)
		}
	}
	if len(stuck) > 0 {
		left = append(left, "the partial copy on "+strings.Join(stuck, ", ")+" couldn't be removed yet (Incus was still busy with it) and will be removed shortly; it is never put in place")
	}
	if len(left) == 0 {
		return ""
	}
	for _, m := range made {
		e.refresh(ctx, m.inst) // so the reconciliation sees what is left
	}
	e.startReconcile()
	return strings.Join(left, "; ")
}

// dropTemp deletes the operation's temporary snapshot, trying again for a
// while (Options.UndoWait) while Incus refuses, as it does while the copy is
// still being made. What is left then is removed by the reconciliation.
func (m *mc) dropTemp(ctx context.Context, tmp string) error {
	wait, poll := m.e.o.UndoWait, m.e.o.UndoPoll
	deadline := time.Now().Add(wait)
	for {
		err := m.incus().DeleteSnapshot(ctx, m.inst, tmp)
		if err == nil || incus.IsNotFound(err) {
			return nil
		}
		if time.Now().Add(poll).After(deadline) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(poll):
		}
	}
}

// unpause thaws the machines the operation froze and clears its mark on them.
// A machine is touched only if it carries this operation's mark: one that
// someone else froze, or that was suspended, never is.
func (e *Engine) unpause(ctx context.Context, opID string, ms []*mc) error {
	bad := failures(ms, each(ms, func(m *mc) error {
		inst, _, err := m.settled(ctx)
		if err != nil || inst == nil || inst.Config[machine.KeyPaused] != opID {
			return err
		}
		if inst.StatusCode == iapi.Frozen {
			if err := m.state(ctx, iapi.InstanceStatePut{Action: "unfreeze"}); err != nil {
				return fmt.Errorf("thaw: %w", err)
			}
		}
		return m.setKeys(ctx, map[string]string{machine.KeyPaused: ""})
	}))
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

// replaceSnapshot gives the temporary snapshot its real name, first removing
// the one that had it. It can be repeated: a machine that no longer has the
// temporary snapshot is done.
func (m *mc) replaceSnapshot(ctx context.Context, name, tmp string, force bool) error {
	snaps, err := m.incus().ListSnapshots(ctx, m.inst)
	if err != nil {
		return wrap(err)
	}
	var hasTmp, hasName bool
	var tmpAt, nameAt time.Time
	for _, s := range snaps {
		switch shortSnapshot(s.Name, m.inst) {
		case tmp:
			hasTmp, tmpAt = true, s.CreatedAt
		case name:
			hasName, nameAt = true, s.CreatedAt
		}
	}
	if !hasTmp {
		return nil
	}
	if hasName && nameAt.After(tmpAt) {
		// Someone made a newer one meanwhile; the temporary one is the old.
		m.e.log.Warn("dropping an environment snapshot: a newer one has the name", "instance", m.inst, "snapshot", name)
		if err := m.incus().DeleteSnapshot(ctx, m.inst, tmp); err != nil && !incus.IsNotFound(err) {
			return wrap(err)
		}
		return nil
	}
	if hasName {
		if !force {
			return fmt.Errorf("a snapshot named %s appeared meanwhile", name)
		}
		if err := m.incus().DeleteSnapshot(ctx, m.inst, name); err != nil && !incus.IsNotFound(err) {
			return wrap(err)
		}
	}
	return wrap(m.incus().RenameSnapshot(ctx, m.inst, tmp, name))
}

// resumeSave continues a save the daemon's stop cut short. Before the new
// snapshots were being put in place it undoes what was done (nothing was
// replaced, so nothing is lost); after, it finishes.
func (e *Engine) resumeSave(env string, names []string, p envSnapParams, finish bool) operation.Func {
	return func(ctx context.Context, op *operation.Op) error {
		mcs := e.mcsFor(env, names, op, true)
		tmp := tempSnapshot(op.ID())
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if finish {
			op.Step("", "Putting the new snapshots in place")
			if bad := failures(mcs, each(mcs, func(m *mc) error { return m.replaceSnapshot(cctx, p.Snapshot, tmp, p.Force) })); len(bad) > 0 {
				return fmt.Errorf("the snapshots couldn't all be put in place: %s", strings.Join(bad, "; "))
			}
			return nil
		}
		op.Step("", "Undoing a snapshot that the daemon stopped making")
		if left := e.undoSave(cctx, op.ID(), mcs, mcs, tmp); left != "" {
			return fmt.Errorf("the daemon stopped while this snapshot was being made, and it was not saved; %s. Run it again once that is done", left)
		}
		return errors.New("the daemon stopped while this snapshot was being made; what had been done was undone and nothing is changed. Run it again")
	}
}

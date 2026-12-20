package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
)

// An environment snapshot freezes machines and makes temporary snapshots, and
// cleans up after itself. When the cleanup itself can't be done (Incus is being
// restarted or upgraded just then) nothing would look at the leftovers again,
// so every full read of Incus looks for them: a machine marked as paused by an
// operation that isn't running, and a temporary snapshot of one that isn't.

// maxReconcileRounds bounds the quick retries of one run: a leftover Incus
// won't let go of is tried again at the next full read anyway.
const maxReconcileRounds = 20

// startReconcile starts a pass unless one is under way, which is then asked to
// look once more when it is done.
func (e *Engine) startReconcile() {
	if !e.reconciling.CompareAndSwap(false, true) {
		e.reconcileAgain.Store(true)
		return
	}
	go func() {
		defer e.reconciling.Store(false)
		for round := 0; e.ctx.Err() == nil && e.requireReady() == nil; round++ {
			e.reconcileAgain.Store(false)
			retry := e.reconcilePass()
			switch {
			case retry && round < maxReconcileRounds:
				e.sleep(e.o.RetryInterval)
			case e.reconcileAgain.Load():
				round = 0
				if retry {
					// Something failed and was asked for again at once: not in
					// a tight loop, whatever asks.
					e.sleep(e.o.RetryInterval)
				}
			default:
				return
			}
		}
	}()
}

// leftovers says whether an instance has what a pass looks for.
func leftovers(inst *iapi.InstanceFull) bool {
	if inst.Config[machine.KeyPaused] != "" {
		return true
	}
	for _, s := range inst.Snapshots {
		if isTempSnapshot(shortSnapshot(s.Name, inst.Name)) {
			return true
		}
	}
	return false
}

// reconcilePass looks at every instance of ours that has a pause mark or
// temporary snapshots. It reports whether something failed that is worth
// another try soon.
func (e *Engine) reconcilePass() (retry bool) {
	if e.adoptLegacyLabels() {
		retry = true
	}
	type cand struct{ env, name, inst string }
	var cands []cand
	e.mu.Lock()
	for _, inst := range e.cache {
		env, name, ok := machine.Identity(inst.Config, inst.Name)
		if !ok {
			continue
		}
		if leftovers(inst) {
			cands = append(cands, cand{env, name, inst.Name})
		}
	}
	e.mu.Unlock()

	for _, c := range cands {
		// The machine's lock: an operation that is just starting or resuming
		// has it, and its own cleanup is what to wait for then.
		release, err := e.o.Ops.Hold(c.env, []string{c.name})
		if err != nil {
			var busy *operation.BusyError
			if !errors.As(err, &busy) {
				return false // shutting down
			}
			// An operation has the machine: its own cleanup may be what
			// started this pass, and it is over in a moment.
			retry = true
			continue
		}
		func() {
			defer release()
			ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
			defer cancel()
			m := &mc{e: e, env: c.env, name: c.name, inst: c.inst}
			if e.reconcileMachine(ctx, m) {
				retry = true
			}
		}()
	}
	return retry
}

// reconcileMachine returns true when a thaw, a mark or a temporary snapshot
// couldn't be dealt with.
func (e *Engine) reconcileMachine(ctx context.Context, m *mc) (retry bool) {
	inst, _, err := m.settled(ctx)
	if err != nil || inst == nil {
		return err != nil
	}
	recs := e.o.Ops.Records(m.env)

	if id := inst.Config[machine.KeyPaused]; id != "" {
		if err := e.releaseMark(ctx, m, inst, id, recs); err != nil {
			e.log.Warn("couldn't thaw a machine an environment snapshot paused; will retry", "instance", m.inst, "operation", id, "error", err)
			retry = true
		}
	}
	for _, s := range inst.Snapshots {
		n := shortSnapshot(s.Name, m.inst)
		if isTempSnapshot(n) && e.settleTemp(ctx, m, inst, n, recs) {
			retry = true
		}
	}
	return retry
}

// releaseMark thaws a machine that carries the mark of an operation that is
// over, and clears the mark. The mark is the only reason to thaw: a machine
// without one is never touched. The mark is also what a snapshot made during
// the pause carries, and can come back by restoring it with Incus directly; the
// operation then succeeded long ago, and the only thing wrong is the mark, so
// that is all that is removed. A machine frozen by someone since stays frozen.
func (e *Engine) releaseMark(ctx context.Context, m *mc, inst *iapi.InstanceFull, id string, recs []operation.Interrupted) error {
	thaw := false
	for _, r := range recs {
		if r.Operation.ID != id {
			continue
		}
		if r.Operation.Status == api.OpRunning {
			return nil // its own cleanup, or its resume, will see to it
		}
		thaw = r.Operation.Status != api.OpSucceeded
	}
	if thaw && inst.StatusCode == iapi.Frozen {
		if err := m.state(ctx, iapi.InstanceStatePut{Action: "unfreeze"}); err != nil {
			return err
		}
		e.log.Warn("thawed a machine that an environment snapshot had paused", "instance", m.inst, "operation", id)
	}
	if err := m.setKeys(ctx, map[string]string{machine.KeyPaused: ""}); err != nil {
		return err
	}
	if !thaw {
		e.log.Info("removed a stale pause mark", "instance", m.inst, "operation", id)
	}
	return nil
}

// settleTemp deals with a temporary snapshot of an operation that is over. One
// whose new snapshots had all been made is put in place, but only if nothing
// has happened to the machine's snapshots since: finishing late would put an
// old copy over a newer one, or bring back one that was deleted or rolled
// back. Anything else is removed. It may appear only after the operation ended,
// when Incus finished a slow copy it was told to stop. It reports whether
// something failed that is worth another try soon (Incus refuses to remove a
// snapshot while it is still being made).
//
// Only the operation says it had reached its commit point (Committed): that it
// could be resumed, or was resumed, proves nothing about the copy.
func (e *Engine) settleTemp(ctx context.Context, m *mc, inst *iapi.InstanceFull, name string, recs []operation.Interrupted) (retry bool) {
	var owner *operation.Interrupted
	for i := range recs {
		if tempSnapshot(recs[i].Operation.ID) == name {
			owner = &recs[i]
		}
	}
	if owner != nil && owner.Operation.Status == api.OpRunning {
		return false
	}
	if owner != nil && owner.Committed {
		var p envSnapParams
		if json.Unmarshal(owner.Params, &p) == nil && p.Snapshot != "" {
			why := e.staleFinish(inst, m, owner, p, name, recs)
			if why == "" {
				if err := m.replaceSnapshot(ctx, p.Snapshot, name, p.Force); err != nil {
					e.log.Warn("couldn't finish putting an environment snapshot in place", "instance", m.inst, "snapshot", p.Snapshot, "error", err)
					return true
				}
				e.log.Warn("finished putting an environment snapshot in place", "instance", m.inst, "snapshot", p.Snapshot)
				return false
			}
			e.log.Warn("dropping an environment snapshot that was never put in place", "instance", m.inst, "snapshot", p.Snapshot, "reason", why)
		}
	}
	if err := m.incus().DeleteSnapshot(ctx, m.inst, name); err != nil && !incus.IsNotFound(err) {
		e.log.Warn("couldn't remove a leftover temporary snapshot", "instance", m.inst, "snapshot", name, "error", err)
		return true
	}
	e.log.Info("removed a leftover temporary snapshot", "instance", m.inst, "snapshot", name)
	return false
}

// staleFinish says why a temporary snapshot must not be put in place any more,
// or returns "" if nothing has happened since it was made.
func (e *Engine) staleFinish(inst *iapi.InstanceFull, m *mc, owner *operation.Interrupted, p envSnapParams, tmp string, recs []operation.Interrupted) string {
	// A later operation on the machine (a save, delete or restore of one
	// machine or of all, a package, a destroy, an up), or any later snapshot
	// operation of the environment, even one that didn't name this machine
	// (a delete only names the machines that had the snapshot), may have
	// changed what the name stands for.
	for _, r := range recs {
		if r.Operation.ID == owner.Operation.ID || !r.Operation.CreatedAt.After(owner.Operation.CreatedAt) {
			continue
		}
		switch r.Operation.Action {
		case api.ActionSnapshotSave, api.ActionSnapshotRestore, api.ActionSnapshotDelete:
			return "a later " + string(r.Operation.Action) + " operation changed snapshots of the environment"
		}
		for _, n := range r.Operation.Machines {
			if string(n) == m.name {
				return "a later " + string(r.Operation.Action) + " operation touched the machine"
			}
		}
	}
	var tmpAt, finalAt time.Time
	hasFinal := false
	for _, s := range inst.Snapshots {
		switch shortSnapshot(s.Name, m.inst) {
		case tmp:
			tmpAt = s.CreatedAt
		case p.Snapshot:
			hasFinal, finalAt = true, s.CreatedAt
		}
	}
	switch {
	case hasFinal && !p.Force:
		return "a snapshot with that name exists and the save didn't ask to replace it"
	case hasFinal && finalAt.After(tmpAt):
		return "the snapshot with that name is newer"
	}
	return ""
}

// adoptLegacyLabels rewrites the labels of the name the product had before
// wei (user.provision.*, user.incus-provision.bootstrap) to the new ones on
// instances and networks that are ours. An object is ours by the same rules as
// any other (machine.Identity, machine.IsOurBridge, the bootstrap bridge), read
// through the adopted view; one that fails them is left exactly as it is, and
// so is one that has no old label. A machine is rewritten only when its lock is
// free: an operation that has it (or is resuming) is looked at again at the
// next pass, which reports a retry. Reads already show the new names, so
// nothing waits for this pass.
func (e *Engine) adoptLegacyLabels() (retry bool) {
	ad, ok := e.o.Incus.(incus.LabelAdopter)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
	defer cancel()
	names, err := ad.LegacyInstances(ctx)
	if err != nil {
		return false // Incus is away; the next full read looks again
	}
	for _, name := range names {
		e.mu.Lock()
		inst := e.cache[name]
		e.mu.Unlock()
		if inst == nil {
			continue
		}
		env, mname, ours := machine.Identity(inst.Config, inst.Name)
		if !ours {
			continue
		}
		release, err := e.o.Ops.Hold(env, []string{mname})
		if err != nil {
			var busy *operation.BusyError
			if errors.As(err, &busy) {
				retry = true
			}
			continue
		}
		done, err := ad.AdoptInstance(ctx, name)
		release()
		switch {
		case err != nil:
			e.log.Warn("couldn't rewrite the labels of a machine to the new name; will retry", "instance", name, "error", err)
			retry = true
		case done:
			e.log.Info("a machine's labels now carry the new name", "instance", name)
		}
	}
	nets, err := ad.LegacyNetworks(ctx)
	if err != nil {
		return retry
	}
	for _, name := range nets {
		n, err := e.o.Incus.GetNetwork(ctx, name) // adopted view
		if err != nil || !(machine.IsOurBridge(n.Config, n.Name) || n.Config["user.wei.bootstrap"] == "true") {
			continue
		}
		if _, err := ad.AdoptNetwork(ctx, name); err != nil {
			e.log.Warn("couldn't rewrite the labels of a network to the new name; will retry", "network", name, "error", err)
			retry = true
		}
	}
	return retry
}

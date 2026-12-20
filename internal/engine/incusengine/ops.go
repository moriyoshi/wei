package incusengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type work func(ctx context.Context, m *mc) error

func (e *Engine) candidates(env string, specOnly bool) ([]engine.Candidate, error) {
	if _, err := e.storedSpec(env); err != nil {
		return nil, err
	}
	v, _ := e.envView(env)
	var out []engine.Candidate
	for _, m := range v.Machines {
		if specOnly && m.Orphaned {
			continue
		}
		out = append(out, engine.Candidate{Name: string(m.Name), Autostart: m.Autostart || m.Orphaned})
	}
	return out, nil
}

// runner runs w for each machine, at once or in turn. A failure in one
// machine never stops the others; the operation then fails naming each machine
// that failed.
func (e *Engine) runner(env string, targets []string, parallel, resumed bool, w work) operation.Func {
	return func(ctx context.Context, op *operation.Op) error {
		if len(targets) == 0 {
			op.Step("", "Nothing to do")
			return nil
		}
		errs := make([]error, len(targets))
		one := func(i int) {
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("%s: internal error: %v", targets[i], r)
					e.log.Error("panic in an operation", "machine", targets[i], "panic", r)
				}
			}()
			errs[i] = w(ctx, e.newMC(env, targets[i], op, resumed))
		}
		if !parallel || len(targets) == 1 {
			for i := range targets {
				if ctx.Err() != nil {
					break
				}
				one(i)
			}
		} else {
			var wg sync.WaitGroup
			for i := range targets {
				wg.Add(1)
				go func() { defer wg.Done(); one(i) }()
			}
			wg.Wait()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.Join(errs...)
	}
}

func (e *Engine) start(env string, action api.OpAction, names []api.Name, forUp, specOnly, parallel bool, params any, w work) (api.Operation, error) {
	cands, err := e.candidates(env, specOnly)
	if err != nil {
		return api.Operation{}, err
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	targets, err := engine.SelectMachines(cands, names, forUp)
	if err != nil {
		return api.Operation{}, err
	}
	run := e.runner(env, targets, parallel, false, w)
	if action == api.ActionDestroy {
		run = e.forgetsWhenDestroyed(env, run)
	}
	return e.o.Ops.Start(operation.Spec{
		Action: action, Environment: env, Machines: targets, Params: params, Resumable: true,
		Run: run,
	})
}

// --- Work for each action -----------------------------------------------------------

func upWork(action api.OpAction, req api.ProvisioningRequest) work {
	return func(ctx context.Context, m *mc) error {
		if action == api.ActionReload {
			skip, err := m.reloadAlreadyRestarted(ctx)
			if err != nil {
				return m.errf(err)
			}
			if !skip {
				if err := m.halt(ctx, false); err != nil {
					return m.errf(err)
				}
			}
		}
		m.restartApp = req.RestartApp
		return m.up(ctx, action, req.Provision, req.Only)
	}
}

// reloadAlreadyRestarted reports whether a resumed reload already stopped and
// started the machine before the daemon went away. Halting it again would
// restart it a second time, and with it everything provisioned since.
func (m *mc) reloadAlreadyRestarted(ctx context.Context) (bool, error) {
	if !m.resumed {
		return false, nil
	}
	inst, _, err := m.settled(ctx)
	if err != nil || inst == nil || inst.StatusCode != iapi.Running {
		return false, err
	}
	if inst.LastUsedAt.After(m.op.CreatedAt()) {
		m.step("The machine was already restarted before the daemon stopped")
		return true, nil
	}
	return false, nil
}

func provisionWork(req api.ProvisionRequest) work {
	return func(ctx context.Context, m *mc) error {
		if err := m.e.requireReady(); err != nil {
			return m.errf(err)
		}
		spec, owner, err := m.spec()
		if err != nil {
			return m.errf(err)
		}
		st, _, err := m.status(ctx)
		if err != nil {
			return m.errf(err)
		}
		if st != iapi.Running {
			return m.errf(errors.New("the machine is not running"))
		}
		a, err := m.settle(ctx, spec, owner)
		if err != nil {
			return m.errf(err)
		}
		// `:provision` runs what is due regardless of earlier success, except
		// `never` provisioners (unless named by `only`).
		return m.errf(m.provisionAll(ctx, a, spec, owner, api.ActionProvision, api.ProvisionAlways, req.Only))
	}
}

func haltWork(req api.StoppingRequest) work {
	return func(ctx context.Context, m *mc) error { return m.errf(m.halt(ctx, req.Force)) }
}

func suspendWork() work {
	return func(ctx context.Context, m *mc) error { return m.errf(m.suspend(ctx)) }
}

func resumeWork() work {
	return func(ctx context.Context, m *mc) error { return m.errf(m.resume(ctx)) }
}

func destroyWork() work {
	return func(ctx context.Context, m *mc) error { return m.errf(m.destroy(ctx)) }
}

// Up implements engine.Engine.
func (e *Engine) Up(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error) {
	if err := e.requiredParameters(env, req.Machines); err != nil {
		return api.Operation{}, err
	}
	return e.start(env, api.ActionUp, req.Machines, true, true, req.Parallel, req, upWork(api.ActionUp, req))
}

// requiredParameters refuses an `up` that would make a machine whose box has a required parameter that nobody answered, before anything is
// made: every missing name is listed, each as a field of the spec.
func (e *Engine) requiredParameters(env string, names []api.Name) error {
	cands, err := e.candidates(env, true)
	if err != nil {
		return nil // `start` says what is wrong
	}
	targets, err := engine.SelectMachines(cands, names, true)
	if err != nil {
		return nil
	}
	stored, err := e.storedSpec(env)
	if err != nil {
		return nil
	}
	v, _ := e.envView(env)
	exists := func(name string) bool {
		for _, m := range v.Machines {
			if string(m.Name) == name {
				return m.State != api.StateNotCreated
			}
		}
		return false
	}
	if errs := e.catalogSet().MissingForUp(stored.Spec, targets, exists); len(errs) > 0 {
		return engine.Invalid(errs, "%d required parameter(s) have no answer: %s", len(errs), errs.Error())
	}
	return nil
}

// Reload implements engine.Engine.
func (e *Engine) Reload(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error) {
	return e.start(env, api.ActionReload, req.Machines, false, true, req.Parallel, req, upWork(api.ActionReload, req))
}

// Provision implements engine.Engine.
func (e *Engine) Provision(ctx context.Context, env string, req api.ProvisionRequest) (api.Operation, error) {
	return e.start(env, api.ActionProvision, req.Machines, false, true, req.Parallel, req, provisionWork(req))
}

// Halt implements engine.Engine.
func (e *Engine) Halt(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error) {
	return e.start(env, api.ActionHalt, req.Machines, false, false, req.Parallel, req, haltWork(req))
}

// Suspend implements engine.Engine.
func (e *Engine) Suspend(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error) {
	return e.start(env, api.ActionSuspend, req.Machines, false, false, true, req, suspendWork())
}

// Resume implements engine.Engine.
func (e *Engine) Resume(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error) {
	return e.start(env, api.ActionResume, req.Machines, false, true, true, req, resumeWork())
}

// Destroy implements engine.Engine.
func (e *Engine) Destroy(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error) {
	return e.start(env, api.ActionDestroy, req.Machines, false, false, req.Parallel, req, destroyWork())
}

// resumeHook rebuilds an operation that was running when the daemon stopped.
// The same operation ID is kept, so the provisioners' job IDs (derived from
// it) lead back to the jobs already running in the guests.
func (e *Engine) resumeHook(in operation.Interrupted) (operation.Func, error) {
	fn, err := e.resumeWork(in)
	if err != nil {
		return nil, err
	}
	// Incus may not be up yet: it starts after us, and during first-start
	// setup that can take minutes. The operation stays running, holding its
	// machine locks, until it is; failing it would lose a provisioner that is
	// still running in a guest.
	return func(ctx context.Context, op *operation.Op) error {
		if err := e.awaitIncus(ctx, op); err != nil {
			return err
		}
		return fn(ctx, op)
	}, nil
}

// awaitIncus blocks until Incus is connected and read, or ctx ends.
func (e *Engine) awaitIncus(ctx context.Context, op *operation.Op) error {
	said := false
	for {
		if e.requireReady() == nil {
			e.mu.Lock()
			ok := e.synced
			e.mu.Unlock()
			if ok {
				return nil
			}
		}
		if !said {
			said = true
			op.Step("", "Waiting for Incus before resuming")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(e.o.PollInterval):
		}
	}
}

func (e *Engine) resumeWork(in operation.Interrupted) (operation.Func, error) {
	op := in.Operation
	env := string(op.Environment)
	targets := make([]string, len(op.Machines))
	for i, n := range op.Machines {
		targets[i] = string(n)
	}
	decode := func(v any) error {
		if len(in.Params) == 0 {
			return nil
		}
		return json.Unmarshal(in.Params, v)
	}
	switch op.Action {
	case api.ActionUp, api.ActionReload:
		req := api.ProvisioningRequest{}
		if err := decode(&req); err != nil {
			return nil, err
		}
		return e.runner(env, targets, req.Parallel, true, upWork(op.Action, req)), nil
	case api.ActionProvision:
		var req api.ProvisionRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		return e.runner(env, targets, req.Parallel, true, provisionWork(req)), nil
	case api.ActionHalt, api.ActionDestroy:
		var req api.StoppingRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		if op.Action == api.ActionHalt {
			return e.runner(env, targets, req.Parallel, true, haltWork(req)), nil
		}
		return e.forgetsWhenDestroyed(env, e.runner(env, targets, req.Parallel, true, destroyWork())), nil
	case api.ActionSuspend:
		return e.runner(env, targets, true, true, suspendWork()), nil
	case api.ActionResume:
		return e.runner(env, targets, true, true, resumeWork()), nil
	case api.ActionSnapshotSave:
		var p envSnapParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		if p.Snapshot != "" { // an environment snapshot
			return e.resumeSave(env, targets, p, in.Committed), nil
		}
	case api.ActionSnapshotRestore:
		var req api.SnapshotRestoreRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		var p envSnapParams
		if err := decode(&p); err != nil {
			return nil, err
		}
		if p.Snapshot != "" { // an environment snapshot
			return e.resumeEnvRestore(env, targets, p, in.Committed && req.Start), nil
		}
		if !in.Committed || !req.Start {
			return nil, errors.New("the daemon stopped before this snapshot restore had finished; check the machine, and restore the snapshot again if it is not as you expect")
		}
		// Incus had finished the restore: what is left is `up`.
		return e.runner(env, targets, false, true, func(ctx context.Context, m *mc) error {
			return m.up(ctx, api.ActionSnapshotRestore, req.Provision, nil)
		}), nil
	}
	if op.Action == api.ActionBoxAdd {
		return nil, errors.New("`box add` was interrupted by the daemon stopping and can't continue; run it again (a URL's credentials and query string are never stored, so a download can't be repeated for you)")
	}
	return nil, fmt.Errorf("%s operations can't be resumed", op.Action)
}

// --- Machine actions ---------------------------------------------------------------

func (m *mc) halt(ctx context.Context, force bool) error {
	if err := m.e.requireReady(); err != nil {
		return err
	}
	inst, _, err := m.settled(ctx)
	if err != nil {
		return err
	}
	switch {
	case inst == nil:
		m.step("Machine is not created")
		if v := m.e.o.Volumes; v != nil {
			v.MachineGone(context.WithoutCancel(ctx), m.env, m.name)
		}
		return nil
	case inst.StatusCode == iapi.Stopped:
		if inst.Config[machine.KeySuspend] == "true" {
			m.step("Discarding the saved state")
			return m.setKeys(ctx, map[string]string{machine.KeySuspend: ""})
		}
		m.step("Machine is already stopped")
		return nil
	}
	if force || inst.StatusCode == iapi.Frozen {
		m.step("Powering off")
	} else {
		m.step("Shutting down")
	}
	return m.stop(ctx, force || inst.StatusCode == iapi.Frozen)
}

func (m *mc) suspend(ctx context.Context) error {
	if err := m.e.requireReady(); err != nil {
		return err
	}
	inst, _, err := m.settled(ctx)
	if err != nil {
		return err
	}
	if m.resumed && inst != nil {
		// The daemon stopped partway through; the work may already be done.
		switch {
		case inst.StatusCode == iapi.Frozen:
			m.step("The machine is already suspended")
			return nil
		case inst.StatusCode == iapi.Stopped && inst.Config[machine.KeySuspend] == "true":
			m.step("The machine is already suspended")
			return nil
		case inst.StatusCode == iapi.Stopped && inst.Stateful:
			// Stopped with its memory saved, but the daemon went away before
			// it wrote down that the machine is suspended.
			m.step("The machine is already suspended")
			return m.setKeys(ctx, map[string]string{machine.KeySuspend: "true"})
		}
	}
	if inst == nil || inst.StatusCode != iapi.Running {
		return errors.New("the machine is not running")
	}
	if inst.Config["migration.stateful"] != "true" {
		if inst.Type == string(iapi.InstanceTypeVM) {
			m.step("Suspending by freezing: a machine with synced folders can't save its memory")
		} else {
			m.step("Suspending")
		}
		return m.state(ctx, iapi.InstanceStatePut{Action: "freeze"})
	}
	m.step("Suspending")
	// A VM's memory is written out by a stateful stop; the flag says the next
	// start restores it.
	secs := max(int(m.e.o.StopTimeout.Seconds()), 1)
	if err := m.state(ctx, iapi.InstanceStatePut{Action: "stop", Stateful: true, Timeout: secs}); err != nil {
		return fmt.Errorf("save the machine's state: %w", err)
	}
	return m.setKeys(ctx, map[string]string{machine.KeySuspend: "true"})
}

func (m *mc) resume(ctx context.Context) error {
	if err := m.e.requireReady(); err != nil {
		return err
	}
	spec, owner, err := m.spec()
	if err != nil {
		return err
	}
	inst, _, err := m.settled(ctx)
	if err != nil {
		return err
	}
	if inst == nil {
		return errors.New("the machine is not suspended")
	}
	switch {
	case m.resumed && inst.StatusCode == iapi.Running:
		// Already woken before the daemon stopped; finish the rest.
		m.step("The machine is already running")
		if inst.Config[machine.KeySuspend] == "true" {
			if err := m.setKeys(ctx, map[string]string{machine.KeySuspend: ""}); err != nil {
				return err
			}
		}
	case inst.StatusCode == iapi.Frozen:
		m.step("Resuming")
		if err := m.state(ctx, iapi.InstanceStatePut{Action: "unfreeze"}); err != nil {
			return err
		}
	case inst.StatusCode == iapi.Stopped && inst.Config[machine.KeySuspend] == "true":
		m.step("Restoring the saved state")
		// No spec changes are applied here: a changed configuration could
		// make the saved state unrestorable. `reload` applies them.
		if err := m.state(ctx, iapi.InstanceStatePut{Action: "start", Stateful: true}); err != nil {
			return fmt.Errorf("restore the saved state: %w", err)
		}
		if err := m.setKeys(ctx, map[string]string{machine.KeySuspend: ""}); err != nil {
			return err
		}
	default:
		return errors.New("the machine is not suspended")
	}
	if _, err := m.waitAgent(ctx, m.bootLimit(spec, nil)); err != nil {
		return err
	}
	fresh, _, err := m.current(ctx)
	if err != nil || fresh == nil {
		return errors.Join(errors.New("the instance disappeared"), err)
	}
	if errs := m.e.reconcileForwards(m.inst, fresh); len(errs) > 0 {
		return fmt.Errorf("the machine is running again but a forwarded port can't be restored: %w", errors.Join(errs...))
	}
	_ = owner
	return nil
}

func (m *mc) destroy(ctx context.Context) error {
	if err := m.e.requireReady(); err != nil {
		return err
	}
	inst, _, err := m.settled(ctx)
	if err != nil {
		return err
	}
	if inst == nil {
		m.e.removeKey(m.inst)
		m.e.forgetLogs(m.env, m.name)
		m.e.machineGone(m.env, m.name)
		m.step("Machine is not created")
		return nil
	}
	m.step("Deleting machine, its snapshots and unused networks")
	if inst.StatusCode != iapi.Stopped {
		if err := m.stop(ctx, true); err != nil && !strings.Contains(err.Error(), "already stopped") {
			return err
		}
	}
	var bridges []string
	machine.Decode(inst.Config, machine.KeyBridges, &bridges)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	err = m.incus().DeleteInstance(ctx, m.inst)
	if err != nil && strings.Contains(err.Error(), "currently running") && ctx.Err() == nil {
		// It read as stopped because it was restarting by itself, and the
		// restart finished while the request waited (it was refused as busy).
		m.step("The machine came back from a restart; powering it off")
		if serr := m.stop(ctx, true); serr != nil && !strings.Contains(serr.Error(), "already stopped") {
			return serr
		}
		err = m.incus().DeleteInstance(ctx, m.inst)
	}
	if err != nil && !isNotFound(err) {
		return wrap(err)
	}
	m.e.usbNoteDestroyed(m.env, m.name, inst)
	m.e.refresh(ctx, m.inst)
	m.e.fwd.Remove(m.inst)
	m.e.o.Agents.Forget(m.inst)
	m.e.removeKey(m.inst)
	m.e.forgetLogs(m.env, m.name)
	m.e.forgetPort(context.WithoutCancel(ctx), m.env, inst)
	m.e.cleanupNetworks(context.WithoutCancel(ctx), bridges)
	if v := m.e.o.Volumes; v != nil {
		v.MachineGone(context.WithoutCancel(ctx), m.env, m.name)
	}
	m.e.machineGone(m.env, m.name)
	return nil
}

// machineGone tells the daemon's services (internal/service) that a machine was destroyed.
func (e *Engine) machineGone(env, name string) {
	if e.o.MachineGone != nil {
		e.o.MachineGone(env, name)
	}
}

func isNotFound(err error) bool { return incus.IsNotFound(err) }

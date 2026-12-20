package incusengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

// LaunchBox implements engine.Engine.
//
// The environment is stored before its `up` starts, and removed again if the
// operation can't start, so the caller sees one step. A daemon that dies
// between the two leaves an environment whose machine isn't created: `up`
// starts it, and deleting the environment removes it.
func (e *Engine) LaunchBox(ctx context.Context, id string, req api.BoxLaunch) (api.Operation, error) {
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	boxes, err := e.boxEntries(ctx)
	if err != nil {
		return api.Operation{}, err
	}
	var b *api.Box
	for i := range boxes { // sorted, so a name on several boxes resolves the same way every time
		if boxes[i].ID == id {
			b = &boxes[i].Box
			break
		}
	}
	if b == nil {
		return api.Operation{}, engine.NotFound("no box with id %q", id)
	}
	env := string(req.Name)
	spec := req.LaunchSpec(*b)
	if b.Type == api.MachineVM && !e.vmCapable() {
		return api.Operation{}, engine.Unsupported("this host can't run virtual machines (no KVM or no QEMU in Incus); the box %q is a virtual machine", b.Name)
	}
	if errs := e.checkSpec(spec); len(errs) > 0 {
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the launch has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	if errs := e.catalogSet().MissingParameterErrors("/machines/0", spec.Machines[0]); len(errs) > 0 {
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the launch has %d required parameter(s) with no answer: %s", len(errs), errs.Error())
	}
	if e.instanceFor(env, env) != nil {
		// A machine of an environment that was forgotten without destroying it.
		return api.Operation{}, engine.Conflict("a machine named %q from an earlier environment still exists in Incus; destroy it first", machine.InstanceName(env, env))
	}
	rec, err := e.o.Store.CreateSpec(env, spec, b.Name, b.ID, time.Now())
	if err != nil {
		if errors.Is(err, state.ErrExists) {
			return api.Operation{}, engine.Conflict("environment %q already exists", env)
		}
		return api.Operation{}, err
	}
	if e.hooks.afterLaunchStored != nil {
		e.hooks.afterLaunchStored(env)
	}
	if hook := engine.LaunchHookOf(ctx); hook != nil {
		if err := hook(ctx, env); err != nil {
			if _, derr := e.o.Store.DeleteLaunchedSpec(rec); derr != nil && !errors.Is(derr, state.ErrNotFound) {
				e.log.Warn("couldn't remove the environment of a refused launch", "environment", env, "error", derr)
			}
			return api.Operation{}, err
		}
	}
	op, err := e.Up(ctx, env, api.NewProvisioningRequest())
	if err != nil {
		// Only the record this launch stored: a PUT that arrived since has
		// made the environment an ordinary one, and its spec is the user's.
		if _, derr := e.o.Store.DeleteLaunchedSpec(rec); derr != nil && !errors.Is(derr, state.ErrNotFound) {
			e.log.Warn("couldn't remove the environment of a refused launch", "environment", env, "error", derr)
		}
		return api.Operation{}, err
	}
	return op, nil
}

// launchedImage is the image a launched machine is created from: the one the
// clicked box had, found by its id among the boxes now. The box's name is not
// resolved again, so a box named after an image server keeps the image that
// was shown (the server's newest would be fetched, and nothing at all offline).
// It returns ok false when the environment was not launched, or was put since.
//
// A box removed in the meantime is an error that names it, rather than
// another image under the same name.
func (e *Engine) launchedImage(ctx context.Context, env string, spec api.MachineSpec) (ref incus.ImageRef, ok bool, err error) {
	stored, serr := e.o.Store.GetSpec(env)
	if serr != nil || stored.LaunchedFrom == "" {
		return incus.ImageRef{}, false, nil
	}
	// The first machine is the launch's; a machine added later (AddMachine) has its own box.
	id := stored.BoxIDFor(string(spec.Name), spec.Box)
	if id == "" {
		return incus.ImageRef{}, false, nil
	}
	boxes, err := e.boxEntries(ctx)
	if err != nil {
		return incus.ImageRef{}, true, err
	}
	for _, b := range boxes {
		if b.ID == id && b.Name == spec.Box && b.Type == spec.Type {
			return incus.ImageRef{Fingerprint: b.Fingerprint, Type: box.ImageType(spec.Type)}, true, nil
		}
	}
	return incus.ImageRef{}, true, fmt.Errorf("the box %q (id %s) that this machine was launched from has been removed; add it again with `box add`, or put the environment with a box that exists", spec.Box, id)
}

// forgetsWhenDestroyed wraps a destroy operation: when it succeeds and the
// environment was launched from a box and has no machine left, the
// environment is forgotten too (unless it has a plugin on or a plugin's data:
// Options.KeepsLaunched). A failed destroy forgets nothing. The
// operation's own log lives apart from the spec and stays readable.
func (e *Engine) forgetsWhenDestroyed(env string, fn operation.Func) operation.Func {
	return func(ctx context.Context, op *operation.Op) error {
		if err := fn(ctx, op); err != nil {
			return err
		}
		e.forgetLaunched(env, op)
		return nil
	}
}

func (e *Engine) forgetLaunched(env string, op *operation.Op) {
	stored, err := e.o.Store.GetSpec(env)
	if err != nil || stored.LaunchedFrom == "" {
		return
	}
	v, ok := e.envView(env)
	if !ok {
		return
	}
	for _, m := range v.Machines {
		if m.State != api.StateNotCreated {
			return
		}
	}
	// A plugin that is on, or the data a plugin keeps, is not for a last destroy to lose or orphan: the environment stays, with no machine
	// created, and removing it (Remove environment, `wei env remove`) stops the plugins and deletes their data.
	if e.o.KeepsLaunched != nil && e.o.KeepsLaunched(env) {
		op.Step("", "Kept the environment "+env+": a plugin of it is on, or has data. Remove the environment to delete them.")
		return
	}
	if e.hooks.beforeForget != nil {
		e.hooks.beforeForget(env)
	}
	// Deleted only if the record is still the launched one that was read:
	// a PUT since then made it an ordinary environment with a spec of the
	// user's, which must stay.
	deleted, err := e.o.Store.DeleteLaunchedSpec(stored)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return // somebody else forgot it
		}
		e.log.Warn("couldn't forget a launched environment", "environment", env, "error", err)
		op.Step("", "The machine is destroyed, but the environment could not be forgotten: "+err.Error())
		return
	}
	if !deleted {
		return
	}
	for _, m := range stored.Spec.Machines {
		e.removeKey(machine.InstanceName(env, string(m.Name)))
	}
	op.Step("", "Forgot the environment "+env)
	e.forgetPublished(env)
	e.bus.Publish(api.StateEvent{Kind: api.StateKindEnvironmentRemoved, Name: api.Name(env)})
}

// AddMachine implements engine.Engine: one more machine in an environment that a launch made, stored in its spec (the record keeps LaunchedFrom)
// and brought up alone, as the operation `up` for that machine. The machine is checked as a launch's is, before anything is stored; it stays in the
// spec when its `up` fails (as a launch's does), so that its log can be read and `:up` repeated, or it destroyed. Nothing of the other machines
// is touched. The hook the context carries (engine.WithAddMachineHook) runs after the machine is stored and before the `up`.
func (e *Engine) AddMachine(ctx context.Context, env string, req api.MachineAdd) (api.Operation, error) {
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	stored, err := e.o.Store.GetSpec(env)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return api.Operation{}, engine.NotFound("no environment %q", env)
		}
		return api.Operation{}, err
	}
	if err := engine.CheckAddable(stored.Name, stored.Spec, stored.LaunchedFrom != "", req); err != nil {
		return api.Operation{}, err
	}
	boxes, err := e.boxEntries(ctx)
	if err != nil {
		return api.Operation{}, err
	}
	var b *api.Box
	for i := range boxes {
		if boxes[i].ID == req.Box {
			b = &boxes[i].Box
			break
		}
	}
	if b == nil {
		return api.Operation{}, engine.NotFound("no box with id %q", req.Box)
	}
	if b.Type == api.MachineVM && !e.vmCapable() {
		return api.Operation{}, engine.Unsupported("this host can't run virtual machines (no KVM or no QEMU in Incus); the box %q is a virtual machine", b.Name)
	}
	m := req.MachineSpec(*b)
	one := api.EnvironmentSpec{Owner: stored.Spec.Owner, Machines: []api.MachineSpec{m}}
	if errs := e.checkSpec(one); len(errs) > 0 {
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the machine has %d problem(s) this daemon can't honour: %s", len(errs), errs.Error())
	}
	if errs := e.catalogSet().MissingParameterErrors("/machines/0", m); len(errs) > 0 {
		for i := range errs {
			errs[i].Pointer = api.LaunchPointer(errs[i].Pointer)
		}
		return api.Operation{}, engine.Invalid(errs, "the machine has %d required parameter(s) with no answer: %s", len(errs), errs.Error())
	}
	if e.instanceFor(env, string(req.Name)) != nil {
		// A machine of an earlier machine of that name that was forgotten without destroying it.
		return api.Operation{}, engine.Conflict("a machine named %q from an earlier environment still exists in Incus; destroy it first", machine.InstanceName(env, string(req.Name)))
	}
	rec, err := e.o.Store.AddLaunchedMachine(env, m, b.ID, time.Now())
	if err != nil {
		return api.Operation{}, addMachineError(env, req, err)
	}
	undo := func() {
		if _, uerr := e.o.Store.RemoveAddedMachine(rec, string(req.Name), time.Now()); uerr != nil && !errors.Is(uerr, state.ErrNotFound) {
			e.log.Warn("couldn't take back the machine of a refused add", "environment", env, "machine", req.Name, "error", uerr)
		}
		e.publishEnv(env)
	}
	if hook := engine.AddMachineHookOf(ctx); hook != nil {
		if err := hook(ctx, env, string(req.Name)); err != nil {
			undo()
			return api.Operation{}, err
		}
	}
	e.publishEnv(env)
	op, err := e.Up(ctx, env, api.ProvisioningRequest{Machines: []api.Name{req.Name}, Provision: api.ProvisionAuto, Parallel: true})
	if err != nil {
		undo()
		return api.Operation{}, err
	}
	return op, nil
}

// addMachineError says which refusal of the store it is, naming the field.
func addMachineError(env string, req api.MachineAdd, err error) error {
	switch {
	case errors.Is(err, state.ErrMachineExists):
		return engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: fmt.Sprintf("the environment %s has a machine of that name", env)}}, "the environment %s has a machine named %s", env, req.Name)
	case errors.Is(err, state.ErrProjectEnvironment):
		return engine.ConflictCode(api.CodeMachinesFromVagrantfile, "the environment %s can't take a machine this way: %s", env, engine.ReasonProject)
	case errors.Is(err, state.ErrNotLaunched):
		return engine.ConflictCode(api.CodeNotLaunched, "the environment %s can't take a machine this way: %s", env, engine.ReasonNotLaunched)
	case errors.Is(err, state.ErrNotFound):
		return engine.NotFound("no environment %q", env)
	}
	return err
}

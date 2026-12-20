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
	if serr != nil || stored.LaunchedFrom == "" || stored.LaunchedBoxID == "" || stored.LaunchedFrom != spec.Box {
		return incus.ImageRef{}, false, nil
	}
	boxes, err := e.boxEntries(ctx)
	if err != nil {
		return incus.ImageRef{}, true, err
	}
	for _, b := range boxes {
		if b.ID == stored.LaunchedBoxID && b.Name == stored.LaunchedFrom && b.Type == spec.Type {
			return incus.ImageRef{Fingerprint: b.Fingerprint, Type: box.ImageType(spec.Type)}, true, nil
		}
	}
	return incus.ImageRef{}, true, fmt.Errorf("the box %q (id %s) that this machine was launched from has been removed; add it again with `box add`, or put the environment with a box that exists", stored.LaunchedFrom, stored.LaunchedBoxID)
}

// forgetsWhenDestroyed wraps a destroy operation: when it succeeds and the
// environment was launched from a box and has no machine left, the
// environment is forgotten too. A failed destroy forgets nothing. The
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

package engine

import (
	"context"
	"fmt"

	"github.com/moriyoshi/wei/api"
)

// The reasons an environment takes no machine through Engine.AddMachine, in words a person reads (the web UI and the CLI show them as they are).
const (
	// ReasonProject: the environment's machines are its Vagrantfile's.
	ReasonProject = "its machines come from its Vagrantfile: add the machine there and run `wei up`"
	// ReasonNotLaunched: the environment has a spec that a client put.
	ReasonNotLaunched = "its machines are the ones in the spec that was put: only an environment made by launching a box takes a machine this way (put its spec with the machine added)"
)

// CheckAddable says why the machine can't be added to the environment now, from what the engine knows of it, the same for every engine: an
// environment with a project (a Vagrantfile) or one that was not made by a launch is a conflict (api.CodeMachinesFromVagrantfile,
// api.CodeNotLaunched) with the reason in words; a name that a machine has is an invalid `/name`. What needs the box or the host is the engine's.
func CheckAddable(env string, spec api.EnvironmentSpec, launched bool, req api.MachineAdd) error {
	switch {
	case spec.ProjectPath != "":
		return ConflictCode(api.CodeMachinesFromVagrantfile, "the environment %s can't take a machine this way: %s", env, ReasonProject)
	case !launched:
		return ConflictCode(api.CodeNotLaunched, "the environment %s can't take a machine this way: %s", env, ReasonNotLaunched)
	}
	for _, m := range spec.Machines {
		if m.Name == req.Name {
			return Invalid(api.FieldErrors{{Pointer: "/name", Reason: fmt.Sprintf("the environment %s has a machine of that name", env)}}, "the environment %s has a machine named %s", env, req.Name)
		}
	}
	return nil
}

// AddMachineHook is called by Engine.AddMachine after the machine is stored in the environment's spec and before its `up` starts, with the
// environment's and the machine's names. The REST layer adds the machine to the lists of the plugins the person chose there, so that the guest
// agent has the plugins' sockets from the first boot. An error takes the machine out of the spec again, no operation starts, and AddMachine
// returns the error.
type AddMachineHook func(ctx context.Context, env, machine string) error

type addMachineHookKey struct{}

// WithAddMachineHook returns a context that AddMachine calls hook for.
func WithAddMachineHook(ctx context.Context, hook AddMachineHook) context.Context {
	return context.WithValue(ctx, addMachineHookKey{}, hook)
}

// AddMachineHookOf is the hook ctx carries, or nil.
func AddMachineHookOf(ctx context.Context) AddMachineHook {
	h, _ := ctx.Value(addMachineHookKey{}).(AddMachineHook)
	return h
}

package provision

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// addMachine is `POST /environments/{env}/:add-machine`: one more machine in an environment that a launch made (.agents/docs/design/add-machine.md).
// The machine is checked as a launch's is; the plugins the person chose to include it in are checked before anything is stored, and widened
// after it is stored and before its `up` (so the guest agent has their sockets from the first boot), and put back if the add then fails.
func (h *Handler) addMachine(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	env := p["env"]
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	req, errs := api.DecodeMachineAdd(data, h.specOptions(env))
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	ctx := r.Context()
	// The environment first: an unknown one is a 404 whatever else is wrong with the request.
	if _, err := h.d.Engine.GetEnvironment(ctx, env); err != nil {
		h.fail(w, r, err)
		return
	}
	// The destinations typed in the form are the person's own rules, as in a launch.
	if req.Egress != nil && len(req.Egress.Allow) > 0 && h.d.Egress != nil {
		if _, ok := h.egressPerson(w, r); !ok {
			return
		}
	}
	var widen []scopeChange
	if len(req.PluginMachines) > 0 {
		s, ok := h.pluginsPerson(w, r)
		if !ok {
			return
		}
		if widen, ok = h.planScopes(w, r, s, env, req); !ok {
			return
		}
		ctx = engine.WithAddMachineHook(ctx, func(ctx context.Context, env, machine string) error {
			return h.applyScopes(ctx, s, env, widen)
		})
	}
	op, err := h.d.Engine.AddMachine(ctx, env, *req)
	if err != nil {
		h.restoreScopes(ctx, env, widen)
		var se *scopeError
		if errors.As(err, &se) {
			h.scopeFail(w, r, se)
			return
		}
		h.fail(w, r, err)
		return
	}
	h.syncAddedMachine(ctx, env, req)
	response.Accepted(w, op)
}

// scopeChange is a plugin whose list of machines the new machine joins: the request that does it, and the list to put back.
type scopeChange struct {
	index int
	name  string
	set   api.PluginSetRequest
	was   api.PluginSetRequest
	done  bool
}

// scopeError is a plugin's refusal of the widening, at the entry of the request it came from.
type scopeError struct {
	index int
	err   error
}

func (e *scopeError) Error() string { return e.err.Error() }
func (e *scopeError) Unwrap() error { return e.err }

// planScopes checks every plugin the person named, and says false (having answered) for the first that can't be widened: it is not on in the
// environment, serves every machine already (or has no list), or has a manifest to review first, since the person's word that was given for it
// is what the widening stands on.
func (h *Handler) planScopes(w http.ResponseWriter, r *http.Request, s Plugins, env string, req *api.MachineAdd) ([]scopeChange, bool) {
	var out []scopeChange
	for i, name := range req.PluginMachines {
		at := fmt.Sprintf("/plugin_machines/%d", i)
		v, err := s.View(r.Context(), env, name)
		switch {
		case errors.Is(err, plugin.ErrUnknown):
			response.InvalidField(w, at, "is not a plugin of this daemon")
			return nil, false
		case err != nil:
			h.pluginFail(w, r, err)
			return nil, false
		case !v.Enabled:
			response.InvalidField(w, at, "is not turned on in this environment")
			return nil, false
		case v.Machines == nil:
			response.InvalidField(w, at, "has no list of machines: it serves every machine of the environment, the new one included")
			return nil, false
		case v.Machines.All:
			response.InvalidField(w, at, "serves every machine of the environment already, the new one included")
			return nil, false
		case v.NeedsReview:
			response.InvalidField(w, at, "has a manifest or image to review first (the Plugins tab): its list of machines is changed on the word the person gave for what it was")
			return nil, false
		}
		pkg := ""
		if v.Source.Kind == api.PluginSourcePackage {
			pkg = v.Source.Digest
		}
		was := api.PluginSetRequest{Enabled: true, Accept: v.AcceptedHash, Package: pkg, Machines: &api.PluginMachines{Names: slices.Clone(v.Machines.Names)}}
		set := was
		set.Machines = &api.PluginMachines{Names: append(slices.Clone(v.Machines.Names), string(req.Name))}
		out = append(out, scopeChange{index: i, name: name, set: set, was: was})
	}
	return out, true
}

// applyScopes widens each list, in order; one that fails puts the ones before it back and says which entry it was.
func (h *Handler) applyScopes(ctx context.Context, s Plugins, env string, list []scopeChange) error {
	for i := range list {
		if _, err := s.Set(ctx, env, list[i].name, list[i].set, h.person()); err != nil {
			h.restoreScopes(ctx, env, list[:i])
			return &scopeError{index: list[i].index, err: err}
		}
		list[i].done = true
	}
	return nil
}

// restoreScopes puts back the lists that applyScopes widened (only those it did), for an add that then failed.
func (h *Handler) restoreScopes(ctx context.Context, env string, list []scopeChange) {
	if h.d.Plugins == nil {
		return
	}
	for _, c := range slices.Backward(list) {
		if !c.done {
			continue
		}
		if _, err := h.d.Plugins.Set(context.WithoutCancel(ctx), env, c.name, c.was, h.person()); err != nil {
			h.log.Warn("couldn't put back the machines of a plugin after a refused add", "environment", env, "plugin", c.name, "error", err)
		}
	}
}

// syncAddedMachine hands what the new machine's spec says to the services that keep a copy of it: the egress feature (the machine's `ask` and rate;
// its typed destinations are the person's rules) and the ssh-agent policy. Both services replace what they hold of the whole environment, so they
// are given every machine of the stored spec (as a launch's one-machine spec was the whole of its environment's), the typed destinations of a
// machine left out as a launch leaves them out.
func (h *Handler) syncAddedMachine(ctx context.Context, env string, req *api.MachineAdd) {
	if req.Egress == nil && !req.ForwardAgent {
		return
	}
	spec, err := h.d.Engine.GetEnvironmentSpec(ctx, env)
	if err != nil {
		h.log.Warn("couldn't read the spec of an environment that got a machine", "environment", env, "error", err)
		return
	}
	if req.Egress != nil {
		whole := spec
		whole.Machines = slices.Clone(spec.Machines)
		for i := range whole.Machines {
			if e := whole.Machines[i].Egress; e != nil {
				c := *e
				c.Allow = nil
				whole.Machines[i].Egress = &c
			}
		}
		h.egressOfAdd(env, req.Name, req.Egress, whole)
	}
	if req.ForwardAgent {
		h.syncSSHAgentSpec(env, spec)
	}
}

// scopeFail answers for the plugin that could not be widened, naming its entry of `plugin_machines` and keeping the plugin service's own status and
// code (a refusal of its policy is a 409 with its code, as the enable call says it).
func (h *Handler) scopeFail(w http.ResponseWriter, r *http.Request, se *scopeError) {
	at := fmt.Sprintf("/plugin_machines/%d", se.index)
	var ref *plugin.Refusal
	var fe *plugin.FieldError
	switch {
	case errors.As(se.err, &fe):
		response.InvalidField(w, at, fe.Reason)
	case errors.As(se.err, &ref):
		response.Error(w, ref.Status, ref.Message, &api.ErrorMetadata{Code: ref.Code, Fields: api.FieldErrors{{Pointer: at, Reason: ref.Message}}})
	default:
		h.fail(w, r, se.err)
	}
}

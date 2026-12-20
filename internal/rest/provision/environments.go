package provision

import (
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

func (h *Handler) getServer(w http.ResponseWriter, r *http.Request, _ params) {
	s, err := h.d.Engine.Server(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, s)
}

func (h *Handler) listEnvironments(w http.ResponseWriter, r *http.Request, _ params) {
	envs, err := h.d.Engine.ListEnvironments(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if envs == nil {
		envs = []api.Environment{}
	}
	response.Sync(w, envs)
}

func (h *Handler) getEnvironment(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	env, err := h.d.Engine.GetEnvironment(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, env)
}

func (h *Handler) putEnvironment(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	opts := api.SpecOptions{ForwardAddress: h.d.ForwardAddress, ReservedPorts: h.d.ReservedPorts}
	if h.d.Store != nil {
		opts.UploadExists = func(id api.UploadID) bool { return h.d.Store.HasUpload(string(id)) }
	}
	spec, errs := api.DecodeEnvironmentSpec(data, opts)
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	env, err := h.d.Engine.PutEnvironment(r.Context(), p["env"], *spec)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, env)
}

func (h *Handler) deleteEnvironment(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	if err := h.d.Engine.DeleteEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) getSpec(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	spec, err := h.d.Engine.GetEnvironmentSpec(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, spec.Redacted())
}

// startOp runs the common shape of the environment-level actions: validate the
// name and body, ask the engine, answer 202.
func startOp[T any](h *Handler, w http.ResponseWriter, r *http.Request, p params, req T, start func(env string, req T) (api.Operation, error)) {
	if !name(w, "env", p["env"]) || !h.body(w, r, &req) {
		return
	}
	op, err := start(p["env"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) up(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.NewProvisioningRequest(), func(env string, req api.ProvisioningRequest) (api.Operation, error) {
		return h.d.Engine.Up(r.Context(), env, req)
	})
}

func (h *Handler) reload(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.NewProvisioningRequest(), func(env string, req api.ProvisioningRequest) (api.Operation, error) {
		return h.d.Engine.Reload(r.Context(), env, req)
	})
}

func (h *Handler) provision(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.NewProvisionRequest(), func(env string, req api.ProvisionRequest) (api.Operation, error) {
		return h.d.Engine.Provision(r.Context(), env, req)
	})
}

func (h *Handler) halt(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.NewStoppingRequest(), func(env string, req api.StoppingRequest) (api.Operation, error) {
		return h.d.Engine.Halt(r.Context(), env, req)
	})
}

func (h *Handler) destroy(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.NewStoppingRequest(), func(env string, req api.StoppingRequest) (api.Operation, error) {
		return h.d.Engine.Destroy(r.Context(), env, req)
	})
}

func (h *Handler) suspend(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.SelectionRequest{}, func(env string, req api.SelectionRequest) (api.Operation, error) {
		return h.d.Engine.Suspend(r.Context(), env, req)
	})
}

func (h *Handler) resume(w http.ResponseWriter, r *http.Request, p params) {
	startOp(h, w, r, p, api.SelectionRequest{}, func(env string, req api.SelectionRequest) (api.Operation, error) {
		return h.d.Engine.Resume(r.Context(), env, req)
	})
}

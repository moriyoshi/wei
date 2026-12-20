package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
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
	opts := h.specOptions(p["env"])
	if h.d.Store != nil {
		opts.UploadExists = func(id api.UploadID) bool { return h.d.Store.HasUpload(string(id)) }
	}
	spec, errs := api.DecodeEnvironmentSpec(data, opts)
	if len(errs) == 0 {
		errs = h.usbSpecErrors(spec)
	}
	if len(errs) == 0 {
		errs = h.volumeSpecErrors(p["env"], spec)
	}
	if len(errs) == 0 {
		errs = h.pluginSpecErrors(spec)
	}
	if len(errs) == 0 {
		errs = h.certSpecErrors(p["env"], spec)
	}
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	env, err := h.d.Engine.PutEnvironment(r.Context(), p["env"], *spec)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.syncEgressSpec(p["env"], *spec)
	h.syncPeerSpec(context.WithoutCancel(r.Context()), p["env"], *spec)
	h.syncVolumesSpec(r.Context(), p["env"], *spec)
	h.d.Services.SyncSpec(context.WithoutCancel(r.Context()), p["env"], spec)
	response.Sync(w, env)
}

func (h *Handler) deleteEnvironment(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	// What becomes of the volumes is asked before anything is removed, and there is no default: data is not removed for want of a word. The
	// question is about the person's volumes: what a plugin keeps in its volume (`source: plugin:<name>`) is deleted with the environment
	// whatever the answer (the owner, 2026-12-27), so it is not asked about, and a request to keep it is refused.
	keep := false
	if h.d.Volumes != nil {
		choice := r.URL.Query().Get("volumes")
		if choice != "" && choice != "keep" && choice != "delete" {
			response.InvalidField(w, "/volumes", "not keep or delete")
			return
		}
		vs, err := h.d.Volumes.List(r.Context(), p["env"])
		var ee *engine.Error
		if err != nil && !(errors.As(err, &ee) && ee.Kind == engine.KindNotFound) {
			h.fail(w, r, err)
			return
		}
		var mine, plugins []string
		for _, v := range vs {
			if p := api.PluginOfSource(v.Source); p != "" {
				plugins = append(plugins, p)
			} else {
				mine = append(mine, string(v.Name))
			}
		}
		switch {
		case len(mine) > 0 && choice == "":
			response.InvalidField(w, "/volumes", fmt.Sprintf("the environment has volumes (%s): say keep or delete, as volumes=keep or volumes=delete%s", strings.Join(mine, ", "), pluginDataNote(plugins)))
			return
		case len(mine) == 0 && choice == "keep" && len(plugins) > 0:
			response.InvalidField(w, "/volumes", "keep: the environment has no volume of a person's to keep"+pluginDataNote(plugins)+"; leave volumes out, or say delete")
			return
		}
		keep = choice == "keep"
	}
	if err := h.d.Engine.DeleteEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	if h.d.Egress != nil {
		h.d.Egress.ForgetEnvironment(p["env"])
	}
	// The plugins' containers go before the volumes are kept or deleted: Incus refuses to remove a volume that a container has. A plugin's
	// data is a volume of the environment that the volumes service deletes either way: the choice above is about the person's volumes.
	if h.d.Plugins != nil {
		h.d.Plugins.RemoveEnvironment(r.Context(), p["env"])
	}
	if h.d.Volumes != nil {
		if keep {
			h.d.Volumes.KeepEnvironment(r.Context(), p["env"])
		} else {
			h.d.Volumes.ForgetEnvironment(r.Context(), p["env"])
		}
	}
	h.d.Services.EnvironmentGone(p["env"])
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
		if req.RestartApp {
			return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/restart_app", Reason: "only `:up` takes restart_app; a reload starts the machine again, and an application that is pending a restart is restarted with it"}},
				"/restart_app: not for :reload")
		}
		return h.d.Engine.Reload(r.Context(), env, req)
	})
}

// restartApp restarts the application that a machine's box launches, as an operation (`:restart-app`). The body is optional.
func (h *Handler) restartApp(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.RestartAppRequest
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if errs := api.DecodeRequest(data, &req); len(errs) > 0 {
			response.Invalid(w, errs)
			return
		}
	}
	op, err := h.d.Engine.RestartApp(r.Context(), p["env"], p["machine"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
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

// pluginDataNote says that the data of plugins is deleted with the environment, naming them (empty when there is none). The catalog's credentials volumes are
// not among them (api.PluginOfSource leaves them out): they are the person's to keep.
func pluginDataNote(plugins []string) string {
	if len(plugins) == 0 {
		return ""
	}
	slices.Sort(plugins)
	return fmt.Sprintf(" (the data of the plugin %s is deleted with the environment: it is not kept)", strings.Join(slices.Compact(plugins), ", "))
}

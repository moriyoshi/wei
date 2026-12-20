package provision

import (
	"context"
	"errors"
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incuscfg"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// IncusConfig is the service that decides which keys of a machine's incus_config are applied (internal/incuscfg implements it).
type IncusConfig interface {
	State(ctx context.Context, env, machine string) (api.IncusConfigState, error)
	Decide(ctx context.Context, env, machine string, d api.IncusConfigDecision, by string) (api.IncusConfigState, error)
	Allowlist() api.IncusConfigAllowlist
}

func (h *Handler) incusConfigFail(w http.ResponseWriter, r *http.Request, err error) {
	var ce *incuscfg.ChangedError
	switch {
	case errors.As(err, &ce):
		response.Error(w, http.StatusConflict, ce.Error(), &api.ErrorMetadata{Code: api.CodeIncusConfigChanged})
	case errors.Is(err, incuscfg.ErrNoMachine):
		response.NotFound(w, "no such machine in the environment's spec")
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) getIncusConfigAllowlist(w http.ResponseWriter, _ *http.Request, _ params) {
	if h.d.IncusConfig == nil {
		response.Sync(w, api.IncusConfigAllowlist{Safe: api.IncusAllowRules(), Extra: []string{}, Held: api.IncusHeldRules(), Never: api.IncusNeverKeys(), IsolatedNever: api.IncusIsolatedNeverKeys()})
		return
	}
	response.Sync(w, h.d.IncusConfig.Allowlist())
}

func (h *Handler) incusConfigFor(w http.ResponseWriter, r *http.Request, p params) (IncusConfig, bool) {
	if !h.names(w, p, "env", "machine") {
		return nil, false
	}
	if h.d.IncusConfig == nil {
		response.Error(w, http.StatusNotImplemented, "this daemon does not keep the allowances of incus_config", nil)
		return nil, false
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return h.d.IncusConfig, true
}

func (h *Handler) getMachineIncusConfig(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.incusConfigFor(w, r, p)
	if !ok {
		return
	}
	st, err := s.State(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.incusConfigFail(w, r, err)
		return
	}
	response.Sync(w, st)
}

// decideMachineIncusConfig is a person's answer: not over plain http from another computer, and never a machine's or a token's.
func (h *Handler) decideMachineIncusConfig(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.incusConfigFor(w, r, p)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "which Incus options a machine gets is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	var req api.IncusConfigDecision
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	st, err := s.Decide(r.Context(), p["env"], p["machine"], req, h.egressBy())
	if err != nil {
		h.incusConfigFail(w, r, err)
		return
	}
	response.Sync(w, st)
}

package provision

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/introspect"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Introspect is the introspection service as the handlers need it (internal/introspect.Service implements it).
type Introspect interface {
	Overview(ctx context.Context) api.IntrospectionOverview
	Machine(ctx context.Context, env, machine string) (api.IntrospectionMachine, error)
	Grant(ctx context.Context, env, machine string, g api.IntrospectionGrant, by string) (api.IntrospectionMachine, error)
	Revoke(ctx context.Context, env, machine, tool string, scope api.IntrospectionScope, by string) (api.IntrospectionMachine, error)
	Decide(ctx context.Context, env, machine, decision, id, by string) (api.IntrospectionMachine, error)
	SetEndpoint(ctx context.Context, env, machine string, on *bool, by string) (api.IntrospectionMachine, error)
	Log(env, machine string, limit int) api.IntrospectionLog
	Subscribe() (<-chan struct{}, func())
	Forget(env, machine string)
}

// introspectPerson is what decides who may have what: only a person, as for what machines may sign.
func (h *Handler) introspectPerson(w http.ResponseWriter, r *http.Request) bool {
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "what machines' AI agents may use is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return false
	}
	return true
}

func (h *Handler) introspectionFor(w http.ResponseWriter, r *http.Request, p params) (Introspect, bool) {
	if !h.names(w, p, "env", "machine") {
		return nil, false
	}
	if h.d.Introspect == nil {
		response.Error(w, http.StatusConflict, introspect.ErrOff.Error(), &api.ErrorMetadata{Code: api.CodeIntrospectionOff})
		return nil, false
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return h.d.Introspect, true
}

// introspectFail maps what the service says to the answer.
func (h *Handler) introspectFail(w http.ResponseWriter, r *http.Request, err error) {
	var fe *introspect.FieldError
	var ce *introspect.CapError
	switch {
	case errors.As(err, &fe):
		fields := api.FieldError{Pointer: fe.Pointer, Reason: fe.Reason}
		if fe.Never {
			fields.Code = api.CodeIntrospectionNever
		}
		response.Invalid(w, api.FieldErrors{fields})
	case errors.As(err, &ce):
		response.Error(w, http.StatusConflict, ce.Error(), &api.ErrorMetadata{Code: api.CodeIntrospectionCap})
	case errors.Is(err, introspect.ErrOff):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeIntrospectionOff})
	case errors.Is(err, introspect.ErrNoMachine), errors.Is(err, introspect.ErrNoProposal):
		response.NotFound(w, err.Error())
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) getIntrospection(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Introspect == nil {
		response.Sync(w, api.IntrospectionOverview{Groups: []api.IntrospectionGroup{}, NeverGrantable: []api.IntrospectionNever{}, Machines: []api.IntrospectionMachineSummary{}})
		return
	}
	response.Sync(w, h.d.Introspect.Overview(r.Context()))
}

func (h *Handler) getMachineIntrospection(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.introspectionFor(w, r, p)
	if !ok {
		return
	}
	v, err := s.Machine(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.introspectFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) putMachineIntrospectionEndpoint(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.introspectionFor(w, r, p)
	if !ok || !h.introspectPerson(w, r) {
		return
	}
	var req api.IntrospectionEndpointRequest
	if !h.body(w, r, &req) {
		return
	}
	v, err := s.SetEndpoint(r.Context(), p["env"], p["machine"], req.Enabled, h.egressBy())
	if err != nil {
		h.introspectFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) grantMachineIntrospection(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.introspectionFor(w, r, p)
	if !ok || !h.introspectPerson(w, r) {
		return
	}
	var req api.IntrospectionGrant
	if !h.body(w, r, &req) {
		return
	}
	v, err := s.Grant(r.Context(), p["env"], p["machine"], req, h.egressBy())
	if err != nil {
		h.introspectFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) revokeMachineIntrospection(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.introspectionFor(w, r, p)
	if !ok || !h.introspectPerson(w, r) {
		return
	}
	tool := r.URL.Query().Get("tool")
	if tool == "" || len(tool) > 64 {
		response.InvalidField(w, "/tool", "a tool or a group name is needed")
		return
	}
	scope := api.IntrospectionScope(r.URL.Query().Get("scope"))
	if scope != "" && !catalog.Scope(scope).Valid() {
		response.InvalidField(w, "/scope", "not one of self, environment, machines")
		return
	}
	v, err := s.Revoke(r.Context(), p["env"], p["machine"], tool, scope, h.egressBy())
	if err != nil {
		h.introspectFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) decideMachineIntrospectionProposals(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.introspectionFor(w, r, p)
	if !ok || !h.introspectPerson(w, r) {
		return
	}
	var req api.IntrospectionProposalDecision
	if !h.body(w, r, &req) {
		return
	}
	if req.Decision != "adopt" && req.Decision != "decline" {
		response.InvalidField(w, "/decision", "not one of adopt, decline")
		return
	}
	v, err := s.Decide(r.Context(), p["env"], p["machine"], req.Decision, req.ID, h.egressBy())
	if err != nil {
		h.introspectFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) getIntrospectionLog(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Introspect == nil {
		response.Sync(w, api.IntrospectionLog{Entries: []api.IntrospectionLogEntry{}})
		return
	}
	q := r.URL.Query()
	env, machine := q.Get("environment"), q.Get("machine")
	if env != "" && !name(w, "environment", env) {
		return
	}
	if machine != "" && env == "" {
		response.InvalidField(w, "/machine", "needs environment")
		return
	}
	if machine != "" && !name(w, "machine", machine) {
		return
	}
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 2000 {
			response.InvalidField(w, "/limit", "not a number between 1 and 2000")
			return
		}
		limit = n
	}
	response.Sync(w, h.d.Introspect.Log(env, machine, limit))
}

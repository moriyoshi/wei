package provision

import (
	"bytes"
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// updateAgent is POST .../:update-agent, "Update now" (api/openapi.yaml). The body is optional.
func (h *Handler) updateAgent(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	u, ok := h.d.Engine.(engine.AgentUpdater)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this server does not update guest agents", nil)
		return
	}
	var req api.UpdateAgentRequest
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
	st, err := u.UpdateAgent(r.Context(), p["env"], p["machine"], req.Force)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.log.Info("guest agent update asked for", "environment", p["env"], "machine", p["machine"], "force", req.Force, "state", string(st.State), "listener", listenerName(h.d.Kind))
	response.Sync(w, st)
}

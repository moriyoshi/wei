package narrow

import (
	"encoding/json"
	"io"
	"net/http"
)

// pendingKeys gives the program the keys that wait for it. They are not removed here: the program says that it kept them
// (keyStored), and only then are they forgotten, so that a program that crashed in between is given them again.
func (h *Handler) pendingKeys(w http.ResponseWriter) {
	kh, ok := h.o.Hooks.(KeyHooks)
	out := []PendingKey{}
	if ok {
		out = append(out, kh.PendingKeys()...)
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, map[string]any{"keys": out})
}

// KeyStoredRequest is the body of PUT /env-keys/{env}/stored.
type KeyStoredRequest struct {
	ID string `json:"id"`
	// Problem is empty when the key was kept, else why not. It is shown to a person, so it is cut and cleaned like the status.
	Problem string `json:"problem,omitempty"`
}

func (h *Handler) keyStored(w http.ResponseWriter, r *http.Request, env string) {
	var req KeyStoredRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil || req.ID == "" {
		refuse(w, http.StatusBadRequest, "body", "the request needs a JSON body with the id of the key")
		return
	}
	if kh, ok := h.o.Hooks.(KeyHooks); ok {
		kh.KeyStored(env, tidy(req.ID), tidy(req.Problem))
	}
	w.WriteHeader(http.StatusNoContent)
}

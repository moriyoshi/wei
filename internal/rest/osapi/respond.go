// The response envelope below follows incus-osd/internal/rest/response in
// lxc/incus-os (Apache-2.0): Incus's api.ResponseRaw, written with HTML
// escaping off. It's trimmed to what this package sends. See NOTICE.

package osapi

import (
	"encoding/json"
	"net/http"

	incusapi "github.com/lxc/incus/v7/shared/api"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if status >= 400 {
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// reply writes a 200 sync response. A nil metadata encodes as {} like upstream's
// EmptySyncResponse, not null, because the Incus client decodes it as a map.
func reply(w http.ResponseWriter, metadata any) {
	if metadata == nil {
		metadata = map[string]any{}
	}
	writeJSON(w, http.StatusOK, incusapi.ResponseRaw{
		Type:       incusapi.SyncResponse,
		Status:     incusapi.Success.String(),
		StatusCode: int(incusapi.Success),
		Metadata:   metadata,
	})
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, incusapi.ResponseRaw{Type: incusapi.ErrorResponse, Code: code, Error: msg})
}

func badRequest(w http.ResponseWriter, msg string) { fail(w, http.StatusBadRequest, msg) }
func notFound(w http.ResponseWriter)               { fail(w, http.StatusNotFound, "not found") }
func notImplemented(w http.ResponseWriter)         { fail(w, http.StatusNotImplemented, "not implemented") }

// internalError reports a failure without leaking more than the message,
// which for these endpoints is what the CLI shows the operator.
func internalError(w http.ResponseWriter, err error) {
	fail(w, http.StatusInternalServerError, err.Error())
}

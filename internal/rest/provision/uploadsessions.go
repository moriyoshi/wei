package provision

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"regexp"
	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/uploadsession"
)

var sessionID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// caller says who is asking, for the bounds and the ownership of upload
// sessions. The daemon has one user, so it is the kind of listener: the
// sessions the web UI made are the web UI's, those of the command line are the
// socket's. (A second web page of the same user shares the first's.)
func (h *Handler) caller() string {
	switch h.d.Kind {
	case Web:
		return "web"
	case Proxy:
		return "proxy"
	}
	return "socket"
}

func (h *Handler) sessions(w http.ResponseWriter) bool {
	if h.d.UploadSessions == nil {
		response.Error(w, http.StatusNotImplemented, "uploads are not available", nil)
		return false
	}
	return true
}

func (h *Handler) sessionParam(w http.ResponseWriter, p params) bool {
	if !h.sessions(w) {
		return false
	}
	if !sessionID.MatchString(p["id"]) {
		response.InvalidField(w, "/id", "not a valid upload session id")
		return false
	}
	return true
}

// uploadFail maps a refusal of the session manager to a response.
func (h *Handler) uploadFail(w http.ResponseWriter, r *http.Request, err error) {
	var ue *uploadsession.Error
	if !errors.As(err, &ue) {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			response.Error(w, http.StatusRequestEntityTooLarge, "a piece has at most 16 MiB", nil)
		case r.Context().Err() != nil:
		default:
			h.log.Error("upload session failed", "error", err)
			response.Internal(w)
		}
		return
	}
	switch ue.Kind {
	case uploadsession.KindNotFound:
		response.NotFound(w, ue.Message)
	case uploadsession.KindInvalid:
		response.Error(w, http.StatusBadRequest, ue.Message, nil)
	case uploadsession.KindTooLarge:
		response.Error(w, http.StatusRequestEntityTooLarge, ue.Message, nil)
	case uploadsession.KindOffset, uploadsession.KindIncomplete:
		got := ue.Received
		code := api.CodeUploadOffset
		if ue.Kind == uploadsession.KindIncomplete {
			code = ""
		}
		response.Error(w, http.StatusConflict, ue.Message, &api.ErrorMetadata{Code: code, Received: &got})
	case uploadsession.KindDiffers:
		response.Error(w, http.StatusConflict, ue.Message, nil)
	case uploadsession.KindLimit:
		response.Error(w, http.StatusTooManyRequests, ue.Message, &api.ErrorMetadata{Code: api.CodeUploadLimit})
	case uploadsession.KindNoSpace:
		response.Error(w, http.StatusInsufficientStorage, ue.Message, &api.ErrorMetadata{Code: api.CodeNoSpace})
	default:
		response.Internal(w)
	}
}

func (h *Handler) createUploadSession(w http.ResponseWriter, r *http.Request, _ params) {
	if !h.sessions(w) {
		return
	}
	var req api.UploadSessionCreate
	if !h.body(w, r, &req) {
		return
	}
	s, err := h.d.UploadSessions.Create(h.caller(), req.Size, req.Name)
	if err != nil {
		h.uploadFail(w, r, err)
		return
	}
	response.Sync(w, s)
}

func (h *Handler) getUploadSession(w http.ResponseWriter, r *http.Request, p params) {
	if !h.sessionParam(w, p) {
		return
	}
	s, err := h.d.UploadSessions.Get(h.caller(), p["id"])
	if err != nil {
		h.uploadFail(w, r, err)
		return
	}
	response.Sync(w, s)
}

func (h *Handler) sendUploadPiece(w http.ResponseWriter, r *http.Request, p params) {
	if !h.sessionParam(w, p) {
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/octet-stream" {
		response.Error(w, http.StatusUnsupportedMediaType, "Content-Type must be application/octet-stream", nil)
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		response.InvalidField(w, "/offset", "the query parameter offset must be a number of bytes, 0 or more")
		return
	}
	body := http.MaxBytesReader(w, r.Body, api.UploadPieceMax+1)
	s, err := h.d.UploadSessions.Piece(h.caller(), p["id"], offset, body)
	if err != nil {
		h.uploadFail(w, r, err)
		return
	}
	response.Sync(w, s)
}

func (h *Handler) deleteUploadSession(w http.ResponseWriter, r *http.Request, p params) {
	if !h.sessionParam(w, p) {
		return
	}
	if err := h.d.UploadSessions.Delete(h.caller(), p["id"]); err != nil {
		h.uploadFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) finishUploadSession(w http.ResponseWriter, r *http.Request, p params) {
	if !h.sessionParam(w, p) {
		return
	}
	res, err := h.d.UploadSessions.Finish(h.caller(), p["id"])
	if err != nil {
		h.uploadFail(w, r, err)
		return
	}
	response.Sync(w, res)
}

// inspect returns what an upload is. It answers the request itself when it
// can't: 404 for an unknown upload, 422 for a file that isn't a usable ISO.
func (h *Handler) inspect(w http.ResponseWriter, r *http.Request, id string, field string) (*api.WindowsISO, bool) {
	if h.d.Store == nil {
		response.Error(w, http.StatusNotImplemented, "uploads are not available", nil)
		return nil, false
	}
	if !api.ValidUploadID(id) || !h.d.Store.HasUpload(id) {
		if field != "" {
			response.InvalidField(w, field, "no such upload; send it with an upload in pieces first")
		} else {
			response.NotFound(w, "no such upload")
		}
		return nil, false
	}
	disc, err := h.d.Inspector.Inspect(r.Context(), id, func() (*os.File, int64, error) { return h.d.Store.OpenUpload(id) })
	var ref *isoinspect.Refused
	switch {
	case err == nil:
		return disc, true
	case errors.As(err, &ref):
		response.Error(w, http.StatusUnprocessableEntity, ref.Message, &api.ErrorMetadata{Code: api.CodeISORefused})
	case r.Context().Err() != nil:
	default:
		h.log.Error("could not inspect an upload", "error", err)
		response.Error(w, http.StatusServiceUnavailable, "the ISO could not be inspected on this server", nil)
	}
	return nil, false
}

func (h *Handler) inspectWindowsUpload(w http.ResponseWriter, r *http.Request, p params) {
	disc, ok := h.inspect(w, r, p["id"], "")
	if !ok {
		return
	}
	response.Sync(w, disc)
}

func (h *Handler) createWindowsBox(w http.ResponseWriter, r *http.Request, _ params) {
	// The body is a Windows box from an upload, or a box of the catalog: the second has a `catalog` key and nothing of the first.
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(data, &probe) == nil {
		if _, isCatalog := probe["catalog"]; isCatalog {
			var req api.CatalogBoxCreate
			if errs := api.DecodeRequest(data, &req); len(errs) > 0 {
				response.Invalid(w, errs)
				return
			}
			op, err := h.d.Engine.CreateCatalogBox(r.Context(), req)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			response.Accepted(w, op)
			return
		}
	}
	var req api.WindowsBoxCreate
	if errs := api.DecodeRequest(data, &req); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	disc, ok := h.inspect(w, r, string(req.Upload), "/upload")
	if !ok {
		return
	}
	op, err := h.d.Engine.CreateWindowsBox(r.Context(), req, *disc)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

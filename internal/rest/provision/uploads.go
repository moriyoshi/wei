package provision

import (
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/state"
)

func (h *Handler) createUpload(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Store == nil {
		response.Error(w, http.StatusNotImplemented, "uploads are not available", nil)
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
		response.Error(w, http.StatusUnsupportedMediaType, "Content-Type must be application/x-tar or application/octet-stream", nil)
		return
	}
	if r.ContentLength > h.d.MaxUploadBytes {
		response.Error(w, http.StatusRequestEntityTooLarge, "upload is too large", nil)
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.d.MaxUploadBytes)
	res, err := h.d.Store.PutUpload(body, h.d.MaxUploadBytes, time.Now())
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.Is(err, state.ErrTooLarge), errors.As(err, &tooBig):
			response.Error(w, http.StatusRequestEntityTooLarge, "upload is too large", nil)
		case r.Context().Err() != nil:
		default:
			h.log.Error("upload failed", "error", err)
			response.Error(w, http.StatusBadRequest, "upload failed", nil)
		}
		return
	}
	if res.Size == 0 {
		response.InvalidField(w, "", "upload is empty")
		return
	}
	response.Sync(w, res)
}

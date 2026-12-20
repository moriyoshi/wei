// Package response writes the Incus response envelope: every provisioning API
// reply is `{"type":"sync", ...}` or `{"type":"error", ...}`, so clients of
// Incus's own API can read ours with the same code. The shapes follow the
// envelope documented by Incus (https://linuxcontainers.org/incus/docs/main/rest-api/);
// no upstream code is copied.
package response

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/moriyoshi/wei/api"
)

// Incus's status_code values: 200 is "Success" and 100 is "Operation created".
const (
	statusSuccess        = "Success"
	statusOperationStart = "Operation created"
	codeOperationStart   = 100
)

func write(w http.ResponseWriter, httpStatus int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpStatus = http.StatusInternalServerError
		body, _ = json.Marshal(api.ErrorEnvelope{Type: "error", Error: "internal error", ErrorCode: httpStatus})
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	// Responses describe live state and may carry secrets.
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(httpStatus)
	_, _ = w.Write(append(body, '\n'))
}

func sync(w http.ResponseWriter, httpStatus int, status string, code int, metadata any) {
	var raw json.RawMessage
	if metadata == nil {
		raw = json.RawMessage("{}")
	} else {
		b, err := json.Marshal(metadata)
		if err != nil {
			Error(w, http.StatusInternalServerError, "internal error", nil)
			return
		}
		raw = b
	}
	write(w, httpStatus, api.SyncEnvelope{Type: "sync", Status: status, StatusCode: code, Metadata: raw})
}

// Sync writes a 200 response carrying metadata. A nil metadata becomes `{}`.
// Pass non-nil slices for lists, so they encode as `[]`.
func Sync(w http.ResponseWriter, metadata any) {
	sync(w, http.StatusOK, statusSuccess, http.StatusOK, metadata)
}

// Empty writes a 200 response with no payload.
func Empty(w http.ResponseWriter) { Sync(w, nil) }

// Created writes a 201 response carrying a new object.
func Created(w http.ResponseWriter, metadata any) {
	sync(w, http.StatusCreated, "Created", http.StatusCreated, metadata)
}

// Accepted writes a 202 response carrying the started operation.
func Accepted(w http.ResponseWriter, op api.Operation) {
	sync(w, http.StatusAccepted, statusOperationStart, codeOperationStart, op)
}

// Secret writes a short-lived secret. Browsers and proxies must not keep it.
func Secret(w http.ResponseWriter, s api.Secret) { Sync(w, s) }

// Error writes an error envelope. meta may be nil.
func Error(w http.ResponseWriter, httpStatus int, message string, meta *api.ErrorMetadata) {
	write(w, httpStatus, api.ErrorEnvelope{Type: "error", Error: message, ErrorCode: httpStatus, Metadata: meta})
}

// Invalid writes a 400 listing the fields at fault.
func Invalid(w http.ResponseWriter, fields api.FieldErrors) {
	msg := "invalid request"
	if len(fields) == 1 {
		msg = "invalid request: " + fields[0].Reason
		if fields[0].Pointer != "" {
			msg = "invalid request: " + fields[0].Pointer + ": " + fields[0].Reason
		}
	} else if len(fields) > 1 {
		msg = "invalid request: " + itoa(len(fields)) + " problems"
	}
	Error(w, http.StatusBadRequest, msg, &api.ErrorMetadata{Fields: fields})
}

// InvalidField is Invalid for a single problem.
func InvalidField(w http.ResponseWriter, pointer, reason string) {
	Invalid(w, api.FieldErrors{{Pointer: pointer, Reason: reason}})
}

// Conflict writes a 409. holder, if not empty, is the operation that holds
// the machine.
func Conflict(w http.ResponseWriter, message, holder string) {
	var meta *api.ErrorMetadata
	if holder != "" {
		meta = &api.ErrorMetadata{Operation: holder}
	}
	Error(w, http.StatusConflict, message, meta)
}

// NotFound writes a 404.
func NotFound(w http.ResponseWriter, message string) { Error(w, http.StatusNotFound, message, nil) }

// Forbidden writes a 403.
func Forbidden(w http.ResponseWriter, message string) { Error(w, http.StatusForbidden, message, nil) }

// Internal writes a 500 without leaking details; log them where they happen.
func Internal(w http.ResponseWriter) {
	Error(w, http.StatusInternalServerError, "internal error", nil)
}

func itoa(n int) string { return strconv.Itoa(n) }

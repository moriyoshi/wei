package provision

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// The OpenTelemetry of machines (step 3 of .agents/docs/design/observability.md): the switch and its status, the traces
// and the metrics. The logs OTLP carries are read with the machine's logs (source "otlp").

func (h *Handler) telemetry(w http.ResponseWriter) (engine.Telemetry, bool) {
	te, ok := h.d.Engine.(engine.Telemetry)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this daemon does not take telemetry", nil)
	}
	return te, ok
}

// getMachineTelemetryStatus answers GET .../machines/{machine}/telemetry/status.
func (h *Handler) getMachineTelemetryStatus(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	out, err := te.MachineTelemetryStatus(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// setMachineTelemetry answers PUT .../machines/{machine}/telemetry/settings.
func (h *Handler) setMachineTelemetry(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	// `enabled` is required, null included: a body without it would otherwise forget a person's choice.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || keys == nil {
		response.Invalid(w, api.FieldErrors{{Pointer: "", Reason: "the body must be a JSON object"}})
		return
	}
	if _, has := keys["enabled"]; !has {
		response.InvalidField(w, "/enabled", "is required (true, false, or null to forget the choice)")
		return
	}
	var s api.TelemetrySettings
	if err := json.Unmarshal(data, &s); err != nil {
		response.InvalidField(w, "/enabled", "must be true, false or null")
		return
	}
	out, err := te.SetMachineTelemetry(r.Context(), p["env"], p["machine"], s)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// setMachineTelemetryEbpf answers PUT .../machines/{machine}/telemetry/ebpf.
func (h *Handler) setMachineTelemetryEbpf(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	// `enabled` is required, null included, as for setMachineTelemetry.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || keys == nil {
		response.Invalid(w, api.FieldErrors{{Pointer: "", Reason: "the body must be a JSON object"}})
		return
	}
	if _, has := keys["enabled"]; !has {
		response.InvalidField(w, "/enabled", "is required (true, false, or null to forget the choice)")
		return
	}
	for k := range keys {
		if k != "enabled" {
			response.InvalidField(w, "/"+k, "is not a field of this request")
			return
		}
	}
	var s api.TelemetrySettings
	if err := json.Unmarshal(data, &s); err != nil {
		response.InvalidField(w, "/enabled", "must be true, false or null")
		return
	}
	out, err := te.SetMachineTelemetryEbpf(r.Context(), p["env"], p["machine"], s)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// searchMachineTraces answers GET .../machines/{machine}/telemetry/traces.
func (h *Handler) searchMachineTraces(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := logstore.TraceQuery{Service: qs.Get("service"), Name: qs.Get("name")}
	if len(q.Service) > api.TelemetryMaxName || len(q.Name) > api.TelemetryMaxName {
		response.InvalidField(w, "/name", "at most 256 bytes")
		return
	}
	var failed bool
	if q.Since, failed = timeParam(w, qs.Get("since"), "/since"); failed {
		return
	}
	if q.Until, failed = timeParam(w, qs.Get("until"), "/until"); failed {
		return
	}
	if s := qs.Get("min_duration_ms"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 || n > 1<<40 {
			response.InvalidField(w, "/min_duration_ms", "must be a whole number of milliseconds")
			return
		}
		q.MinDuration = time.Duration(n) * time.Millisecond
	}
	switch qs.Get("errors") {
	case "", "false":
	case "true":
		q.Errors = true
	default:
		response.InvalidField(w, "/errors", "must be true or false")
		return
	}
	if s := qs.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > api.TelemetryMaxTraceLimit {
			response.InvalidField(w, "/limit", "must be a whole number from 1 to 500")
			return
		}
		q.Limit = n
	}
	out, err := te.SearchTraces(r.Context(), p["env"], p["machine"], q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// getMachineTrace answers GET .../machines/{machine}/telemetry/traces/{trace}.
func (h *Handler) getMachineTrace(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	id := strings.ToLower(p["trace"])
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		response.InvalidField(w, "/trace", "a trace id is 32 hexadecimal digits")
		return
	}
	out, err := te.GetTrace(r.Context(), p["env"], p["machine"], id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// listMachineAppMetrics answers GET .../machines/{machine}/telemetry/metrics.
func (h *Handler) listMachineAppMetrics(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	out, err := te.ListMachineMetrics(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// queryMachineAppMetric answers GET .../machines/{machine}/telemetry/metrics/range.
func (h *Handler) queryMachineAppMetric(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	te, ok := h.telemetry(w)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := logstore.MetricQuery{Name: qs.Get("name")}
	if q.Name == "" || len(q.Name) > api.TelemetryMaxName {
		response.InvalidField(w, "/name", "required, at most 256 bytes")
		return
	}
	var failed bool
	if q.Since, failed = timeParam(w, qs.Get("since"), "/since"); failed {
		return
	}
	if q.Until, failed = timeParam(w, qs.Get("until"), "/until"); failed {
		return
	}
	if s := qs.Get("step_ms"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1000 || n > 86400*1000 {
			response.InvalidField(w, "/step_ms", "must be from 1000 (a second) to 86400000 (a day)")
			return
		}
		q.Step = time.Duration(n) * time.Millisecond
	}
	for _, l := range qs["label"] {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" || len(k) > api.TelemetryMaxAttrKey || len(v) > api.TelemetryMaxAttrValue {
			response.InvalidField(w, "/label", "must be key=value")
			return
		}
		if q.Labels == nil {
			q.Labels = map[string]string{}
		}
		q.Labels[k] = v
	}
	out, err := te.QueryMachineMetric(r.Context(), p["env"], p["machine"], q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

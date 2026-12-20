package provision

import (
	"bytes"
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

// The logs of machines (step 2 of .agents/docs/design/observability.md). A record is sent
// as it is kept, with its control characters in it and counted: whoever shows it
// to a person makes them visible (the CLI and the page do).

func (h *Handler) logs(w http.ResponseWriter) (engine.Logs, bool) {
	le, ok := h.d.Engine.(engine.Logs)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this daemon does not keep logs", nil)
	}
	return le, ok
}

// logFilter reads the parameters the query and the stream share.
func logFilter(w http.ResponseWriter, r *http.Request) (f logstore.Filter, ok bool) {
	q := r.URL.Query()
	f.Text = q.Get("q")
	if len(f.Text) > api.LogMaxQuery {
		response.InvalidField(w, "/q", "at most 256 characters")
		return f, false
	}
	f.Unit = q.Get("unit")
	if len(f.Unit) > api.LogMaxUnit {
		response.InvalidField(w, "/unit", "at most 256 characters")
		return f, false
	}
	if s := q.Get("severity"); s != "" {
		n := api.LogSeverity(s).Rank()
		if n < 0 {
			response.InvalidField(w, "/severity", "must be one of emerg, alert, crit, err, warning, notice, info, debug")
			return f, false
		}
		f.MinSeverity = &n
	}
	f.Boot = q.Get("boot")
	if len(f.Boot) > 128 {
		response.InvalidField(w, "/boot", "not a boot id")
		return f, false
	}
	if t := q.Get("trace"); t != "" {
		if len(t) != 32 || strings.Trim(strings.ToLower(t), "0123456789abcdef") != "" {
			response.InvalidField(w, "/trace", "a trace id is 32 hexadecimal digits")
			return f, false
		}
		f.Trace = strings.ToLower(t)
	}
	switch src := api.LogRecordSource(q.Get("source")); src {
	case "", api.LogFromJournal, api.LogFromOTLP:
		f.Source = src
	default:
		response.InvalidField(w, "/source", "must be journal or otlp")
		return f, false
	}
	return f, true
}

// queryMachineLogs answers GET .../machines/{machine}/logs.
func (h *Handler) queryMachineLogs(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	f, ok := logFilter(w, r)
	if !ok {
		return
	}
	q := logstore.Query{Filter: f, Page: r.URL.Query().Get("page")}
	var failed bool
	if q.Since, failed = timeParam(w, r.URL.Query().Get("since"), "/since"); failed {
		return
	}
	if q.Until, failed = timeParam(w, r.URL.Query().Get("until"), "/until"); failed {
		return
	}
	switch r.URL.Query().Get("order") {
	case "", "desc":
		q.Desc = true
	case "asc":
	default:
		response.InvalidField(w, "/order", "must be desc or asc")
		return
	}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > api.LogMaxPageSize {
			response.InvalidField(w, "/limit", "must be a whole number from 1 to 1000")
			return
		}
		q.Limit = n
	}
	out, err := le.QueryLogs(r.Context(), p["env"], p["machine"], q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// deleteMachineLogs answers DELETE .../machines/{machine}/logs.
func (h *Handler) deleteMachineLogs(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	out, err := le.DeleteMachineLogs(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// getMachineLogStatus answers GET .../machines/{machine}/logs/status.
func (h *Handler) getMachineLogStatus(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	out, err := le.MachineLogStatus(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// getEnvironmentLogStatus answers GET .../environments/{env}/logs/status.
func (h *Handler) getEnvironmentLogStatus(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	var only []string
	if s := r.URL.Query().Get("machines"); s != "" {
		for _, n := range strings.Split(s, ",") {
			n = strings.TrimSpace(n)
			if n == "" {
				response.InvalidField(w, "/machines", "must be names separated by commas")
				return
			}
			only = append(only, n)
		}
	}
	out, err := le.EnvironmentLogStatus(r.Context(), p["env"], only)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// setMachineLogs answers PUT .../machines/{machine}/logs/settings.
func (h *Handler) setMachineLogs(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	// `enabled` is required, null included: a body without it would otherwise
	// forget a person's choice.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil || keys == nil {
		response.Invalid(w, api.FieldErrors{{Pointer: "", Reason: "the body must be a JSON object"}})
		return
	}
	if _, has := keys["enabled"]; !has {
		response.InvalidField(w, "/enabled", "is required (true, false, or null to forget the choice)")
		return
	}
	// null is the one value the generic validation refuses; it means "forget", and
	// the rest of the body is checked as usual without it.
	if string(keys["enabled"]) == "null" {
		delete(keys, "enabled")
		data, _ = json.Marshal(keys)
	}
	var s api.LogSettings
	if errs := api.DecodeRequest(data, &s); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	out, err := le.SetMachineLogs(r.Context(), p["env"], p["machine"], s)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// followMachineLogs answers GET .../machines/{machine}/logs/follow.
func (h *Handler) followMachineLogs(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	le, ok := h.logs(w)
	if !ok {
		return
	}
	f, ok := logFilter(w, r)
	if !ok {
		return
	}
	// A browser that reconnects sends the id of the last record it had.
	f.After = r.URL.Query().Get("after")
	if f.After == "" {
		f.After = r.Header.Get("Last-Event-ID")
	}
	if len(f.After) > 128 {
		response.InvalidField(w, "/after", "not a record id")
		return
	}
	fol, err := le.FollowLogs(r.Context(), p["env"], p["machine"], f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer fol.Close()
	s := startSSE(w)
	if s == nil {
		return
	}
	hb := time.NewTicker(h.d.Heartbeat)
	defer hb.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hb.C:
			if s.comment("keep-alive") != nil {
				return
			}
		case ev, open := <-fol.Events():
			if !open {
				if fol.Lagged() {
					_ = s.eventID("", api.LogEventLagged, []byte(`{}`))
				}
				return
			}
			if !h.sendLogEvent(s, ev) {
				return
			}
		}
	}
}

func (h *Handler) sendLogEvent(s *sse, ev engine.LogEvent) bool {
	var (
		data []byte
		err  error
		id   string
	)
	switch ev.Name {
	case api.LogEventRecord:
		data, err = jsonMarshal(ev.Record)
		id = ev.Record.ID
	case api.LogEventStatus:
		data, err = jsonMarshal(ev.Status)
	default:
		return true
	}
	if err != nil {
		h.log.Error("log event not encoded", "error", err)
		return false
	}
	return s.eventID(id, ev.Name, bytes.TrimSpace(data)) == nil
}

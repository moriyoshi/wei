package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

// handler answers the daemon's calls. The Wei-* headers say who calls: only the daemon can reach this port, and it sets them from the connection the
// call arrived on (a machine can't say it is another, or a person). The plugin takes the machine's name from them and from nowhere else.
type handler struct {
	q  *Queue
	st *stateFile
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, r *Refusal) {
	body := map[string]string{"error": r.Msg}
	if r.Field != "" {
		body["field"] = r.Field
	}
	writeJSON(w, r.Status, body)
}

func failf(w http.ResponseWriter, code int, field, msg string) {
	fail(w, &Refusal{Status: code, Field: field, Msg: msg})
}

// readJSON reads one JSON object of at most 8 KiB; a field it does not know is refused, naming it.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<10+1))
	if err != nil || len(b) > 8<<10 {
		failf(w, http.StatusRequestEntityTooLarge, "", "the request is longer than 8 KiB")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		failf(w, http.StatusBadRequest, "", "the request is not the JSON this endpoint takes: "+err.Error())
		return false
	}
	if dec.More() {
		failf(w, http.StatusBadRequest, "", "the request is more than one JSON value")
		return false
	}
	return true
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller, machine := r.Header.Get("Wei-Caller"), r.Header.Get("Wei-Machine")
	want := func(method string, callers ...string) bool {
		if r.Method != method {
			failf(w, http.StatusMethodNotAllowed, "", "this endpoint takes "+method)
			return false
		}
		for _, c := range callers {
			if caller == c {
				return true
			}
		}
		failf(w, http.StatusForbidden, "", "this endpoint is not for a "+caller)
		return false
	}
	switch r.URL.Path {
	case "/v1/acquire":
		if !want("POST", api.PluginCallerMachine) {
			return
		}
		var req api.JobAcquireRequest
		if !readJSON(w, r, &req) {
			return
		}
		h.answer(w)(h.q.Acquire(machine, api.JobSourceAgent, req))
	case "/v1/heartbeat":
		if !want("POST", api.PluginCallerMachine) {
			return
		}
		var req api.JobIDRequest
		if !readJSON(w, r, &req) {
			return
		}
		t, ref := h.q.Touch(machine, req.ID)
		if ref != nil && t.State == api.JobUnknown {
			// the holder is told in the body what became of the job, as well as by the status
			writeJSON(w, ref.Status, struct {
				api.JobTicket
				Error string `json:"error"`
			}{t, ref.Msg})
			return
		}
		h.answer(w)(t, ref)
	case "/v1/release":
		if !want("POST", api.PluginCallerMachine) {
			return
		}
		var req api.JobIDRequest
		if !readJSON(w, r, &req) {
			return
		}
		h.answer(w)(h.q.Release(machine, req.ID))
	case "/v1/jobs":
		if !want("GET", api.PluginCallerMachine, api.PluginCallerPerson) {
			return
		}
		viewer := ""
		if caller == api.PluginCallerMachine {
			viewer = machine
		}
		writeJSON(w, http.StatusOK, h.q.List(viewer))
	case "/v1/cancel":
		if !want("POST", api.PluginCallerPerson) {
			return
		}
		var req api.JobIDRequest
		if !readJSON(w, r, &req) {
			return
		}
		h.answer(w)(h.q.Cancel(req.ID))
	case "/v1/move":
		if !want("POST", api.PluginCallerPerson) {
			return
		}
		var req api.JobMoveRequest
		if !readJSON(w, r, &req) {
			return
		}
		if ref := h.q.Move(req); ref != nil {
			fail(w, ref)
			return
		}
		writeJSON(w, http.StatusOK, h.q.List(""))
	case "/v1/agent/acquire":
		if !want("POST", api.PluginCallerMCP) {
			return
		}
		var req api.JobAcquireRequest
		if !readJSON(w, r, &req) {
			return
		}
		h.answer(w)(h.q.Acquire(machine, api.JobSourceMCP, req))
	case "/v1/agent/release":
		if !want("POST", api.PluginCallerMCP) {
			return
		}
		var req api.JobIDRequest
		if !readJSON(w, r, &req) {
			return
		}
		h.answer(w)(h.q.Release(machine, req.ID))
	case "/v1/agent/status":
		if !want("GET", api.PluginCallerMCP) {
			return
		}
		if id := r.URL.Query().Get("id"); id != "" {
			// asking about one's own queued job keeps it in the queue
			if t, ref := h.q.Touch(machine, id); ref != nil && t.State != api.JobUnknown {
				fail(w, ref)
				return
			}
			j, ref := h.q.One(machine, id)
			if ref != nil {
				writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": "ended", "note": "the job is not in the queue: it ended, was released, was cancelled or expired"})
				return
			}
			writeJSON(w, http.StatusOK, j)
			return
		}
		writeJSON(w, http.StatusOK, h.q.List(machine))
	case "/v1/health":
		if !want("GET", api.PluginCallerDaemon, api.PluginCallerPerson) {
			return
		}
		writeJSON(w, http.StatusOK, h.report())
	default:
		failf(w, http.StatusNotFound, "", "no such endpoint")
	}
}

// answer writes a result that is a value and a refusal.
func (h *handler) answer(w http.ResponseWriter) func(v any, ref *Refusal) {
	return func(v any, ref *Refusal) {
		if ref != nil {
			fail(w, ref)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// report is the plugin's health: whether its state can be kept, and how full the queue is.
func (h *handler) report() plugin.Report {
	st := h.q.List("")
	rep := plugin.Report{Status: api.PluginHealthOK}
	state := plugin.Check{Name: "state", State: api.PluginHealthOK, Detail: "the queue is kept on the plugin's volume, so that a restart does not hand a held slot out twice"}
	if err := h.st.lastError(); err != nil {
		state.State, state.Detail = api.PluginHealthDegraded, "the queue could not be written: "+err.Error()+" (a restart would forget it)"
	}
	rep.Checks = append(rep.Checks, state)
	queued, running := 0, 0
	for _, j := range st.Jobs {
		if j.State == api.JobRunning {
			running++
		} else {
			queued++
		}
	}
	v := float64(queued)
	rep.Checks = append(rep.Checks, plugin.Check{Name: "queue", State: api.PluginHealthOK, Detail: itoa(running) + " running, " + itoa(queued) + " waiting", Value: &v, Unit: "jobs"})
	return rep
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// stateFile keeps the queue's state across a restart: the whole of it, written whole (a temporary file renamed over the last) after each change that a
// restart must not forget. It is small (at most 512 jobs), and a heartbeat is not a change.
type stateFile struct {
	path string
	log  interface{ Printf(string, ...any) }
	mu   sync.Mutex
	err  error
}

func (s *stateFile) load() (*State, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	if st.Version != 1 {
		return nil, errors.New("it is of a version this plugin does not know")
	}
	return &st, nil
}

func (s *stateFile) save(st State) {
	b, err := json.Marshal(st)
	if err == nil {
		tmp := s.path + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, s.path)
		}
	}
	s.mu.Lock()
	first := err != nil && s.err == nil
	s.err = err
	s.mu.Unlock()
	if first && s.log != nil {
		s.log.Printf("the queue could not be written: %v", err)
	}
}

func (s *stateFile) lastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

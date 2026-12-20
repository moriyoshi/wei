package provision

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// getMachineMetrics answers GET .../machines/{machine}/metrics.
func (h *Handler) getMachineMetrics(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	me, ok := h.d.Engine.(engine.Metrics)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this daemon does not keep metrics", nil)
		return
	}
	q := r.URL.Query()
	var mq engine.MetricsQuery
	var err bool
	if mq.Since, err = timeParam(w, q.Get("since"), "/since"); err {
		return
	}
	if mq.Until, err = timeParam(w, q.Get("until"), "/until"); err {
		return
	}
	if s := q.Get("step"); s != "" {
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 {
			response.InvalidField(w, "/step", "must be a whole number of seconds, 1 or more")
			return
		}
		mq.Step = n
	}
	out, e := me.MachineMetrics(r.Context(), p["env"], p["machine"], mq)
	if e != nil {
		h.fail(w, r, e)
		return
	}
	response.Sync(w, out)
}

// getEnvironmentMetrics answers GET .../environments/{env}/metrics.
func (h *Handler) getEnvironmentMetrics(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	me, ok := h.d.Engine.(engine.Metrics)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this daemon does not keep metrics", nil)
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
	out, err := me.EnvironmentMetrics(r.Context(), p["env"], only)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// getEnvironmentTrend answers GET .../environments/{env}/metrics/trend: processors, memory, disk and network of the machines that run,
// over a window, in one answer (a list shows a small chart of each).
func (h *Handler) getEnvironmentTrend(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	me, ok := h.d.Engine.(engine.Metrics)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this daemon does not keep metrics", nil)
		return
	}
	q := r.URL.Query()
	var mq engine.MetricsQuery
	var bad bool
	if mq.Since, bad = timeParam(w, q.Get("since"), "/since"); bad {
		return
	}
	if mq.Until, bad = timeParam(w, q.Get("until"), "/until"); bad {
		return
	}
	if s := q.Get("step"); s != "" {
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 {
			response.InvalidField(w, "/step", "must be a whole number of seconds, 1 or more")
			return
		}
		mq.Step = n
	}
	env, err := h.d.Engine.GetEnvironment(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := api.MetricsTrend{Machines: []api.MachineTrend{}}
	for _, m := range env.Machines {
		if m.State != api.StateRunning {
			continue
		}
		mm, err := me.MachineMetrics(r.Context(), p["env"], string(m.Name), mq)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		out.Start, out.End, out.StepSeconds, out.Sampling = mm.Start, mm.End, mm.StepSeconds, mm.Sampling
		t := api.MachineTrend{Machine: m.Name, Times: mm.Times, CPU: []api.MetricValue{}, Memory: []api.MetricValue{},
			DiskRead: []api.MetricValue{}, DiskWrite: []api.MetricValue{}, NetworkReceive: []api.MetricValue{}, NetworkTransmit: []api.MetricValue{}}
		for _, s := range mm.Series {
			dir := s.Attributes["direction"]
			switch {
			case s.Name == api.MetricCPUUsage && len(s.Attributes) == 0:
				t.CPU = s.Values
			case s.Name == api.MetricMemoryUsage && len(s.Attributes) == 0:
				t.Memory = s.Values
			case s.Name == api.MetricDiskIO && dir == "read":
				t.DiskRead = s.Values
			case s.Name == api.MetricDiskIO && dir == "write":
				t.DiskWrite = s.Values
			case s.Name == api.MetricNetworkIO && dir == "receive":
				t.NetworkReceive = s.Values
			case s.Name == api.MetricNetworkIO && dir == "transmit":
				t.NetworkTransmit = s.Values
			}
		}
		out.Machines = append(out.Machines, t)
	}
	response.Sync(w, out)
}

// timeParam reads an RFC 3339 time; failed is true when it has answered.
func timeParam(w http.ResponseWriter, s, pointer string) (t time.Time, failed bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		response.InvalidField(w, pointer, "must be a time like 2026-12-17T10:00:00Z")
		return time.Time{}, true
	}
	return t, false
}

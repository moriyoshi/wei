// Package logsrv is the HTTP API of the logs plugin over a store: the sink of OpenTelemetry, the store protocol, forgetting a machine and the health report.
// It is a leaf (the IMBH program, wei-logd, links it and little else); the plugin's manifest and its fake are package logsplugin.
package logsrv

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logintake"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/otlpintake"
)

// The paths and headers of the plugin's API: the same as the manifest's (package logsplugin checks it).
const (
	PathLogs, PathTraces, PathMetrics = "/v1/logs", "/v1/traces", "/v1/metrics"
	PathStore, PathForget, PathHealth = "/v1/store", "/v1/forget", "/v1/health"

	HeaderCaller      = "Wei-Caller"
	HeaderEnvironment = "Wei-Environment"
	HeaderMachine     = "Wei-Machine"
	HeaderLogSource   = "Wei-Log-Source"
)

// Report and Check are the health answer (the plugin's side of the wire, as in the daemon's ParseHealth).
type Report struct {
	Status string  `json:"status"`
	Checks []Check `json:"checks"`
}

// Check is one thing the plugin checks about itself.
type Check struct {
	Name   string     `json:"name"`
	State  string     `json:"state"`
	Detail string     `json:"detail,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Value  *float64   `json:"value,omitempty"`
	Unit   string     `json:"unit,omitempty"`
}

// Worst is the report's overall state.
func (r Report) Worst() string {
	w := r.Status
	for _, c := range r.Checks {
		if api.PluginHealthRank(c.State) > api.PluginHealthRank(w) {
			w = c.State
		}
	}
	if w == "" {
		return api.PluginHealthOK
	}
	return w
}

// Name is the plugin's name; Port is where its HTTP API listens in its container; DataPath is where its volume is.
const (
	Name     = api.LogsPlugin
	Port     = 9006
	DataPath = "/var/lib/wei-plugin/data"
)

// The defaults of the two settings (the daemon's `logs.retention_hours` and `logs.max_mib` were these for the host's store).
const (
	DefaultRetentionHours = 168
	DefaultMaxMiB         = 512
)

// The container's memory, in MiB: what it has unless a person sets the setting memory-mib, and the least that setting takes.
const (
	DefaultMemoryMiB = 256
	MinMemoryMiB     = 128
)

// BufferMiB is how much of a container's memory the store's buffers and caches may use (the program's --memory-mb), from the container's limit in MiB
// (0: no limit is known, so the default container's). A quarter leaves the program far from the limit: at 256 MiB the heaviest run measured (five machines at the
// agent's caps, searches and telemetry reads at once) peaked at 143 MiB that the program could not give back, and a smaller quarter saved little (.agents/docs/design/
// observability-plugins.md, "Resources").
func BufferMiB(limitMiB uint64) uint64 {
	if limitMiB == 0 {
		limitMiB = DefaultMemoryMiB
	}
	return limitMiB / 4
}

// MaxOpenFor is how many machines' databases the program keeps open at once, from its buffers: each open database gets its share of them, and IMBH wants 8 MiB at
// least, so a small budget keeps fewer open (the least recently used is closed to open another; nothing is lost, it costs a seal).
func MaxOpenFor(bufferMiB uint64) int {
	return int(min(max(bufferMiB/8, 4), 16))
}

// MaxBody bounds a delivery's body (the endpoint's max_request).
const MaxBody = 8 << 20

// MaxStoreBody bounds a request or an answer of the store endpoint (remote.MaxFrame).
const MaxStoreBody = 16 << 20

// Options are what the settings come to.
type Options struct {
	Retention time.Duration
	MaxBytes  int64
}

// settingKey is how a setting's name is spelled in the map the program is given: hyphens are underscores (WEI_SETTING_RETENTION_HOURS, lower-cased).
func settingKey(name string) string { return strings.ReplaceAll(name, "-", "_") }

// OptionsOf reads the settings as the plugin's environment gives them (WEI_SETTING_RETENTION_HOURS, with the key in lower case here); a value that is not a
// number in its range is the default (the daemon checked it when it was set).
func OptionsOf(settings map[string]string) Options {
	o := Options{Retention: DefaultRetentionHours * time.Hour, MaxBytes: DefaultMaxMiB << 20}
	if n, err := strconv.Atoi(settings[settingKey(api.LogsSettingRetentionHours)]); err == nil && n >= 1 && n <= 8760 {
		o.Retention = time.Duration(n) * time.Hour
	}
	if n, err := strconv.Atoi(settings[settingKey(api.LogsSettingMaxMiB)]); err == nil && n >= 16 && n <= 1<<20 {
		o.MaxBytes = int64(n) << 20
	}
	return o
}

// MaxMachines bounds the machines whose intake state (the rate and the series seen) the plugin holds; the least recently used one is forgotten when there are
// more, which only gives that machine a fresh budget.
const MaxMachines = 4096

// Handler is the plugin's HTTP API over a store.
type Handler struct {
	// Store keeps the records (and, if it is a logstore.Telemetry, traces and metrics).
	Store logstore.Store
	// Problems says what the store found damaged and set aside (nil: none).
	Problems func() []remote.Problem
	// Log receives what happens (nil: nothing).
	Log *log.Logger
	// Now is the clock (nil: the system's).
	Now func() time.Time

	once   sync.Once
	remote *remote.Server

	mu      sync.Mutex
	intakes map[logstore.Key]*intakeRec

	// Counters for the health: what was refused, and what the store did not take.
	refused, notKept, failed, taken atomic.Int64
}

type intakeRec struct {
	in   *otlpintake.Intake
	used time.Time
}

func (h *Handler) init() {
	h.once.Do(func() {
		if h.Now == nil {
			h.Now = time.Now
		}
		h.remote = &remote.Server{Store: guarded{h.Store}, Problems: h.Problems}
		h.intakes = map[logstore.Key]*intakeRec{}
	})
}

// guarded is the store as the `store` endpoint reaches it: every record that is appended is checked again (logintake.Recheck), and traces and metrics are not
// ingested at all (they come through the sink endpoints, which check them: otlpintake).
type guarded struct{ logstore.Store }

func (g guarded) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	out := make([]api.LogRecord, len(recs))
	copy(out, recs)
	for i := range out {
		logintake.Recheck(&out[i])
	}
	return g.Store.Append(ctx, k, out, cp)
}

func (g guarded) IngestTelemetry(context.Context, logstore.Key, byte, []byte) error {
	return errors.New("traces and metrics are taken at /v1/traces and /v1/metrics, where they are checked")
}

func (g guarded) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	t, ok := g.Store.(logstore.Telemetry)
	if !ok {
		return api.TracePage{}, logstore.ErrNoTelemetry
	}
	return t.SearchTraces(ctx, k, q)
}

func (g guarded) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	t, ok := g.Store.(logstore.Telemetry)
	if !ok {
		return api.Trace{}, logstore.ErrNoTelemetry
	}
	return t.GetTrace(ctx, k, id)
}

func (g guarded) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	t, ok := g.Store.(logstore.Telemetry)
	if !ok {
		return api.AppMetricList{}, logstore.ErrNoTelemetry
	}
	return t.ListMetrics(ctx, k)
}

func (g guarded) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	t, ok := g.Store.(logstore.Telemetry)
	if !ok {
		return api.AppMetricRange{}, logstore.ErrNoTelemetry
	}
	return t.QueryMetric(ctx, k, q)
}

func (g guarded) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	t, ok := g.Store.(logstore.Telemetry)
	if !ok {
		return 0, logstore.ErrNoTelemetry
	}
	return t.TelemetryUsage(ctx, k)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// ServeHTTP answers the daemon's calls. The Wei-* headers say who calls and which machine a delivery is from: only the daemon can reach this port, and it sets
// them from its own connections (a guest's own are stripped before the call is made).
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.init()
	if c := r.Header.Get(HeaderCaller); c != api.PluginCallerDaemon && !(c == api.PluginCallerPerson && r.URL.Path == PathHealth) {
		fail(w, http.StatusForbidden, "only the daemon calls this plugin")
		return
	}
	switch {
	case r.URL.Path == PathLogs && r.Method == http.MethodPost:
		h.ingest(w, r, otlpintake.Logs)
	case r.URL.Path == PathTraces && r.Method == http.MethodPost:
		h.ingest(w, r, otlpintake.Traces)
	case r.URL.Path == PathMetrics && r.Method == http.MethodPost:
		h.ingest(w, r, otlpintake.Metrics)
	case r.URL.Path == PathStore && r.Method == http.MethodPost:
		h.store(w, r)
	case r.URL.Path == PathForget && r.Method == http.MethodPost:
		h.forget(w, r)
	case r.URL.Path == PathHealth && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, h.health(r.Context()))
	default:
		fail(w, http.StatusNotFound, "no such endpoint")
	}
}

func (h *Handler) intakeFor(k logstore.Key) *otlpintake.Intake {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Now()
	if rec := h.intakes[k]; rec != nil {
		rec.used = now
		return rec.in
	}
	if len(h.intakes) >= MaxMachines {
		oldest, first := logstore.Key{}, true
		for key, rec := range h.intakes {
			if first || rec.used.Before(h.intakes[oldest].used) {
				oldest, first = key, false
			}
		}
		delete(h.intakes, oldest)
	}
	rec := &intakeRec{in: otlpintake.New(k.Env, k.Machine, h.Now), used: now}
	h.intakes[k] = rec
	return rec.in
}

// ingest takes one delivery: the body is what an application sent (or several protobuf bodies joined), the identity is in the headers. It is the parser of
// hostile bytes: what does not decode is a 400, which the daemon does not retry.
func (h *Handler) ingest(w http.ResponseWriter, r *http.Request, sig byte) {
	env, machine := r.Header.Get(HeaderEnvironment), r.Header.Get(HeaderMachine)
	if !api.ValidName(env) || !api.ValidName(machine) {
		fail(w, http.StatusBadRequest, "the headers Wei-Environment and Wei-Machine are the names of an environment and a machine")
		return
	}
	switch r.Header.Get(HeaderLogSource) {
	case "otlp":
	case "journal", "console":
		// The journal and the console come as OTLP in a later phase; until then the daemon sends the journal's records through the store endpoint.
		fail(w, http.StatusBadRequest, "this plugin takes the journal's lines as records at /v1/store for now, not as OTLP")
		return
	default:
		fail(w, http.StatusBadRequest, "Wei-Log-Source is otlp, journal or console")
		return
	}
	isJSON := false
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil {
		switch ct {
		case "application/json":
			isJSON = true
		case "application/x-protobuf":
		default:
			fail(w, http.StatusUnsupportedMediaType, "an OTLP body is application/x-protobuf or application/json")
			return
		}
	} else {
		fail(w, http.StatusUnsupportedMediaType, "an OTLP body is application/x-protobuf or application/json")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil || len(body) > MaxBody {
		fail(w, http.StatusRequestEntityTooLarge, "the body is too large")
		return
	}
	k := logstore.Key{Env: env, Machine: machine}
	res, err := h.intakeFor(k).Take(sig, isJSON, body)
	if err != nil {
		h.refused.Add(1)
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	h.taken.Add(1)
	ctx := r.Context()
	switch sig {
	case otlpintake.Logs:
		if len(res.Logs) > 0 {
			_, notKept, err := h.Store.Append(ctx, k, res.Logs, nil)
			if err != nil {
				h.failed.Add(int64(len(res.Logs)))
				w.Header().Set("Retry-After", "5")
				fail(w, http.StatusServiceUnavailable, "the store did not take the records: "+oneLine(err.Error()))
				return
			}
			h.notKept.Add(int64(notKept))
		}
	default:
		if res.Data == nil {
			break
		}
		t, ok := h.Store.(logstore.Telemetry)
		if !ok {
			fail(w, http.StatusNotImplemented, "this store keeps no traces and metrics")
			return
		}
		if err := t.IngestTelemetry(ctx, k, sig, res.Data); err != nil {
			h.failed.Add(int64(res.Items))
			w.Header().Set("Retry-After", "5")
			fail(w, http.StatusServiceUnavailable, "the store did not take the telemetry: "+oneLine(err.Error()))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"items": res.Items})
}

// store answers one request of the store protocol.
func (h *Handler) store(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxStoreBody+1))
	if err != nil || len(body) > MaxStoreBody {
		fail(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	var req remote.Request
	if err := json.Unmarshal(body, &req); err != nil || req.Op == "" {
		fail(w, http.StatusBadRequest, "the body is a request of the store protocol: an operation and its parameters")
		return
	}
	resp := h.remote.Handle(r.Context(), req)
	if req.Op == remote.OpDelete && resp.Err == nil {
		var p struct {
			Key logstore.Key `json:"key"`
		}
		if json.Unmarshal(req.Params, &p) == nil {
			h.dropIntake(p.Key)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) dropIntake(k logstore.Key) {
	h.mu.Lock()
	delete(h.intakes, k)
	h.mu.Unlock()
}

// forget deletes a machine's records and what it holds of its intake. The environment is the plugin's own (the header the daemon sets).
func (h *Handler) forget(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Machine string `json:"machine"`
	}
	env := r.Header.Get(HeaderEnvironment)
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&p); err != nil || !api.ValidName(p.Machine) || !api.ValidName(env) {
		fail(w, http.StatusBadRequest, `the body is {"machine": "name"}`)
		return
	}
	k := logstore.Key{Env: env, Machine: p.Machine}
	d, err := h.Store.DeleteMachine(r.Context(), k)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "could not delete: "+oneLine(err.Error()))
		return
	}
	h.dropIntake(k)
	writeJSON(w, http.StatusOK, d)
}

// health is the plugin's health: whether the store answers, what it found damaged, and what the intake had to refuse.
func (h *Handler) health(ctx context.Context) Report {
	rep := Report{Status: api.PluginHealthOK}
	c := Check{Name: "store", State: api.PluginHealthOK, Detail: "the store answers"}
	if u, err := h.Store.Usage(ctx); err != nil {
		c.State, c.Detail = api.PluginHealthFailing, "the store does not answer: "+oneLine(err.Error())
	} else {
		v := float64(u.Bytes)
		c.Value, c.Unit = &v, "bytes"
	}
	rep.Checks = append(rep.Checks, c)
	if h.Problems != nil {
		if ps := h.Problems(); len(ps) > 0 {
			names := map[string]bool{}
			for _, p := range ps {
				names[p.Machine] = true
			}
			var list []string
			for n := range names {
				list = append(list, n)
			}
			sort.Strings(list)
			rep.Checks = append(rep.Checks, Check{Name: "damaged", State: api.PluginHealthDegraded,
				Detail: "the store found damage and set it aside for: " + oneLine(strings.Join(list, ", "))})
		}
	}
	in := Check{Name: "intake", State: api.PluginHealthOK, Detail: "deliveries taken, refused and not kept are counted since the plugin started"}
	if f := h.failed.Load(); f > 0 {
		in.State, in.Detail = api.PluginHealthDegraded, "the store did not take "+itoa(f)+" items since the plugin started"
	}
	rep.Checks = append(rep.Checks, in)
	rep.Status = rep.Worst()
	return rep
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240]
	}
	return s
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ServeHandler serves the handler on ln until ctx ends.
func ServeHandler(ctx context.Context, ln net.Listener, h *Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		_ = srv.Close()
		return nil
	case err := <-errc:
		return err
	}
}

// Package testsink is the plugin that proves the OpenTelemetry sink contract (.agents/docs/design/observability-plugins.md, "O1 as built"). It is
// a sink for logs, traces and metrics that keeps what the daemon delivers in memory, shows it to a person (`GET /v1/received`) and checks, on every
// delivery, what the contract says of it:
//
//   - the caller is the daemon, and Wei-Environment, Wei-Machine and Wei-Log-Source are there (a delivery without them is a violation, listed);
//   - the header the manifest fixes (X-Sink-Token) is there;
//   - it stamps the identity from those headers on the resource of what it keeps and drops every `wei.*` attribute that the guest wrote, as a real
//     sink must: the answer of `received` shows the attributes as stored, and how many it dropped.
//
// It is the trusted parser of the bytes (the daemon reads none), so it decodes protobuf and OTLP/JSON itself and refuses what does not decode with a
// 400. `PUT /v1/mode` makes it answer the next deliveries with a status of a test's choosing (429 with Retry-After, 503, 400), for the router's retries.
//
// It is compiled into the daemons of the end-to-end tests only (build tag egress_test, internal/plugin/builtin); a daemon that is shipped has
// `certs` and nothing else, and scripts/check-release.sh looks for this one in it.
package testsink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// Name is the plugin's name; Port is where its HTTP API listens in its container.
const (
	Name = "testsink"
	Port = 9011
)

// FixedHeader and FixedValue are the header the manifest asks the daemon to add to every delivery.
const (
	FixedHeader = "X-Sink-Token"
	FixedValue  = "test-token"
)

// MaxKept bounds the deliveries it remembers.
const MaxKept = 500

// Manifest is the plugin's manifest.
func Manifest() plugin.Manifest {
	daemon := []string{api.PluginCallerDaemon}
	sink := func(name, path string) plugin.Endpoint {
		return plugin.Endpoint{Name: name, Kind: api.PluginEndpointHTTP, Callers: daemon, Methods: []string{"POST"}, Path: path,
			Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxRequest: 8 << 20, MaxResponse: 4096, Rate: 60000, Concurrent: 8}
	}
	return plugin.Manifest{
		Name:        Name,
		Title:       "OTLP sink (tests only)",
		Description: "Takes the OpenTelemetry that the daemon delivers, keeps it in memory and checks the sink contract on every delivery. Only the daemons of the end-to-end tests have it.",
		Command:     []string{"/usr/lib/wei-plugin/testsink"},
		Port:        Port,
		Volumes:     []plugin.Volume{},
		Endpoints: []plugin.Endpoint{
			sink("ingest-logs", plugin.SinkPathLogs),
			sink("ingest-traces", "/v1/traces"),
			sink("ingest-metrics", "/v1/metrics"),
			{Name: "received", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson}, Methods: []string{"GET", "DELETE"}, Path: "/v1/received",
				Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxResponse: 2 << 20},
			{Name: "mode", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson}, Methods: []string{"PUT"}, Path: "/v1/mode",
				Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxRequest: 4096},
			{Name: "health", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerDaemon, api.PluginCallerPerson}, Methods: []string{"GET"}, Path: "/v1/health",
				Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxResponse: api.MaxHealthBodyBytes},
		},
		OTLPSink:    &plugin.OTLPSink{Logs: "ingest-logs", Traces: "ingest-traces", Metrics: "ingest-metrics", Headers: map[string]string{FixedHeader: FixedValue}},
		MemoryMiB:   64,
		CPUs:        1,
		Health:      "health",
		Permissions: []string{"otlp-sink:logs+traces+metrics"},
	}
}

// Plugin returns the plugin as the daemon registers it.
func Plugin(image func() ([]byte, string, error)) *plugin.Plugin {
	return &plugin.Plugin{Manifest: Manifest(), Image: image, Serve: Serve}
}

// Delivery is what the sink recorded of one delivery.
type Delivery struct {
	Seq         int    `json:"seq"`
	Signal      string `json:"signal"`
	ContentType string `json:"content_type"`
	Bytes       int    `json:"bytes"`
	SHA256      string `json:"sha256"`
	// The identity the daemon gave, from the headers.
	Caller      string `json:"caller"`
	Environment string `json:"environment"`
	Machine     string `json:"machine"`
	Source      string `json:"source"`
	// Resources are the resources of the request as the sink keeps them: the guest's attributes without its `wei.*` ones, and the identity stamped.
	Resources []map[string]string `json:"resources"`
	// GuestWei is how many `wei.*` attributes the guest's resources had, which were dropped.
	GuestWei int `json:"guest_wei_dropped"`
	// Violations are what of the contract this delivery did not meet.
	Violations []string `json:"violations,omitempty"`
	// Refused is the status the sink answered when it did not take it (a mode of a test, or a body that does not decode).
	Refused int `json:"refused,omitempty"`
}

// Received is the answer of GET /v1/received.
type Received struct {
	Total      int        `json:"total"`
	Refused    int        `json:"refused"`
	Violations int        `json:"violations"`
	Deliveries []Delivery `json:"deliveries"`
}

// Mode makes the next Count deliveries be answered with Status.
type Mode struct {
	Status     int `json:"status"`
	Count      int `json:"count"`
	RetryAfter int `json:"retry_after,omitempty"`
}

type handler struct {
	mu    sync.Mutex
	seq   int
	kept  []Delivery
	total int
	refd  int
	viol  int
	mode  Mode
}

// Serve runs the plugin: its HTTP API on ln.
func Serve(ctx context.Context, ln net.Listener, _ plugin.ServeEnv) error {
	srv := &http.Server{Handler: &handler{}, ReadHeaderTimeout: 10 * time.Second}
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

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case plugin.SinkPathLogs:
		h.ingest(w, r, api.TelemetrySignalLogs)
	case "/v1/traces":
		h.ingest(w, r, api.TelemetrySignalTraces)
	case "/v1/metrics":
		h.ingest(w, r, api.TelemetrySignalMetrics)
	case "/v1/received":
		h.mu.Lock()
		defer h.mu.Unlock()
		if r.Method == http.MethodDelete {
			h.kept, h.total, h.refd, h.viol = nil, 0, 0, 0
			writeJSON(w, 200, map[string]int{"total": 0})
			return
		}
		out := Received{Total: h.total, Refused: h.refd, Violations: h.viol, Deliveries: append([]Delivery{}, h.kept...)}
		writeJSON(w, 200, out)
	case "/v1/mode":
		var m Mode
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&m); err != nil || m.Status < 100 || m.Status > 599 {
			writeJSON(w, 400, map[string]string{"error": "the body is {status, count, retry_after}"})
			return
		}
		h.mu.Lock()
		h.mode = m
		h.mu.Unlock()
		writeJSON(w, 200, m)
	case "/v1/health":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(plugin.Report{Status: api.PluginHealthOK, Checks: []plugin.Check{{Name: "memory", State: api.PluginHealthOK, Detail: "keeps the last deliveries in memory"}}})
	default:
		writeJSON(w, 404, map[string]string{"error": "no such path"})
	}
}

func (h *handler) ingest(w http.ResponseWriter, r *http.Request, signal string) {
	d := Delivery{Signal: signal, ContentType: r.Header.Get("Content-Type"), Caller: r.Header.Get("Wei-Caller"), Environment: r.Header.Get("Wei-Environment"),
		Machine: r.Header.Get("Wei-Machine"), Source: r.Header.Get("Wei-Log-Source"), Resources: []map[string]string{}}
	bad := func(format string, args ...any) { d.Violations = append(d.Violations, fmt.Sprintf(format, args...)) }
	if d.Caller != api.PluginCallerDaemon {
		bad("Wei-Caller is %q, not daemon", d.Caller)
	}
	if d.Environment == "" {
		bad("Wei-Environment is missing")
	}
	if d.Machine == "" {
		bad("Wei-Machine is missing")
	}
	switch d.Source {
	case "otlp", "journal", "console":
	default:
		bad("Wei-Log-Source is %q, not otlp, journal or console", d.Source)
	}
	if r.Header.Get(FixedHeader) != FixedValue {
		bad("the header the manifest fixes (%s) is missing", FixedHeader)
	}
	if r.Header.Get("Wei-Person") != "" {
		bad("Wei-Person is set on a delivery")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20+1))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "the body could not be read"})
		return
	}
	sum := sha256.Sum256(body)
	d.Bytes, d.SHA256 = len(body), hex.EncodeToString(sum[:])
	mt, _, _ := mime.ParseMediaType(d.ContentType)

	h.mu.Lock()
	forced := h.mode.Count > 0
	var mode Mode
	if forced {
		mode = h.mode
		h.mode.Count--
	}
	h.mu.Unlock()
	if forced {
		d.Refused = mode.Status
		if mode.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(mode.RetryAfter))
		}
		h.record(d)
		writeJSON(w, mode.Status, map[string]string{"error": "answering as a test asked"})
		return
	}

	var res []map[string]string
	var dropped int
	switch mt {
	case "application/x-protobuf":
		res, dropped, err = fromProto(signal, body)
	case "application/json":
		res, dropped, err = fromJSON(signal, body)
	default:
		err = fmt.Errorf("the content type is %q", d.ContentType)
	}
	if err != nil {
		d.Refused = http.StatusBadRequest
		h.record(d)
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	d.GuestWei = dropped
	for _, m := range res {
		m["wei.environment"], m["wei.machine"], m["wei.log.source"] = d.Environment, d.Machine, d.Source
		d.Resources = append(d.Resources, m)
	}
	h.record(d)
	writeJSON(w, 200, map[string]any{})
}

func (h *handler) record(d Delivery) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	d.Seq = h.seq
	h.total++
	if d.Refused != 0 {
		h.refd++
	}
	if len(d.Violations) > 0 {
		h.viol++
	}
	h.kept = append(h.kept, d)
	if len(h.kept) > MaxKept {
		h.kept = h.kept[len(h.kept)-MaxKept:]
	}
}

const weiPrefix = "wei."

func anyString(v *commonv1.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return x.StringValue
	case *commonv1.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *commonv1.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	}
	return ""
}

func fromProto(signal string, body []byte) ([]map[string]string, int, error) {
	var out []map[string]string
	dropped := 0
	one := func(attrs []*commonv1.KeyValue) {
		m := map[string]string{}
		for _, kv := range attrs {
			if strings.HasPrefix(kv.GetKey(), weiPrefix) {
				dropped++
				continue
			}
			m[kv.GetKey()] = anyString(kv.GetValue())
		}
		out = append(out, m)
	}
	opts := proto.UnmarshalOptions{DiscardUnknown: true}
	switch signal {
	case api.TelemetrySignalLogs:
		var m logsv1.LogsData
		if err := opts.Unmarshal(body, &m); err != nil {
			return nil, 0, fmt.Errorf("the body is not an OTLP logs request: %v", err)
		}
		for _, rl := range m.ResourceLogs {
			one(rl.GetResource().GetAttributes())
		}
	case api.TelemetrySignalTraces:
		var m tracev1.TracesData
		if err := opts.Unmarshal(body, &m); err != nil {
			return nil, 0, fmt.Errorf("the body is not an OTLP traces request: %v", err)
		}
		for _, rs := range m.ResourceSpans {
			one(rs.GetResource().GetAttributes())
		}
	default:
		var m metricsv1.MetricsData
		if err := opts.Unmarshal(body, &m); err != nil {
			return nil, 0, fmt.Errorf("the body is not an OTLP metrics request: %v", err)
		}
		for _, rm := range m.ResourceMetrics {
			one(rm.GetResource().GetAttributes())
		}
	}
	return out, dropped, nil
}

func fromJSON(signal string, body []byte) ([]map[string]string, int, error) {
	key := map[string]string{api.TelemetrySignalLogs: "resourceLogs", api.TelemetrySignalTraces: "resourceSpans", api.TelemetrySignalMetrics: "resourceMetrics"}[signal]
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, 0, fmt.Errorf("the body is not JSON: %v", err)
	}
	var arr []struct {
		Resource struct {
			Attributes []struct {
				Key   string `json:"key"`
				Value struct {
					String *string `json:"stringValue"`
					Int    *string `json:"intValue"`
				} `json:"value"`
			} `json:"attributes"`
		} `json:"resource"`
	}
	if raw, ok := top[key]; ok {
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, 0, fmt.Errorf("%s is not a list of resources: %v", key, err)
		}
	}
	var out []map[string]string
	dropped := 0
	for _, r := range arr {
		m := map[string]string{}
		for _, a := range r.Resource.Attributes {
			if strings.HasPrefix(a.Key, weiPrefix) {
				dropped++
				continue
			}
			switch {
			case a.Value.String != nil:
				m[a.Key] = *a.Value.String
			case a.Value.Int != nil:
				m[a.Key] = *a.Value.Int
			}
		}
		out = append(out, m)
	}
	return out, dropped, nil
}

// Keys is the sorted keys of an attribute map (for a test that compares).
func Keys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

package manifest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// The `otlp-sink` capability (.agents/docs/design/observability-plugins.md, "O1 as built"): a plugin that takes the OpenTelemetry of the machines it
// serves. The daemon is the caller; it forwards what an application sent without reading it, so the sink is the parser of hostile bytes, and the
// identity of the machine is not in the payload but in headers that the daemon sets from the connection (SinkHeader*). A sink must stamp them on
// what it keeps and drop every `wei.*` attribute that came with the payload.

// The paths of a sink's endpoints: OTLP/HTTP's own, so that a backend that speaks it needs no adapter.
const (
	SinkPathLogs    = "/v1/logs"
	SinkPathTraces  = "/v1/traces"
	SinkPathMetrics = "/v1/metrics"
)

// The headers of a delivery that the daemon sets (the plugin package has the same names for every call; Wei-Log-Source is the sink's alone).
const (
	SinkHeaderCaller      = "Wei-Caller"
	SinkHeaderEnvironment = "Wei-Environment"
	SinkHeaderMachine     = "Wei-Machine"
	SinkHeaderLogSource   = "Wei-Log-Source"
)

// The values of Wei-Log-Source: where the bytes came from. `otlp` is an application's OpenTelemetry; the journal and the console are for later phases.
const (
	SinkSourceOTLP    = "otlp"
	SinkSourceJournal = "journal"
	SinkSourceConsole = "console"
)

// MaxSinkHeaders bounds the fixed headers of a sink.
const MaxSinkHeaders = 4

// OTLPSink says which endpoints of a manifest take which signal. Each is the name of an http endpoint that is a `POST` at the signal's own path,
// for the daemon alone.
type OTLPSink struct {
	Logs    string `json:"logs,omitempty"`
	Traces  string `json:"traces,omitempty"`
	Metrics string `json:"metrics,omitempty"`
	// Headers are added to every delivery (a bearer token that a backend insists on). They are in the manifest, which is public: no secret.
	Headers map[string]string `json:"headers,omitempty"`
}

// Signals lists the signals the sink takes, in the order logs, traces, metrics.
func (o OTLPSink) Signals() []string {
	var out []string
	if o.Logs != "" {
		out = append(out, api.TelemetrySignalLogs)
	}
	if o.Traces != "" {
		out = append(out, api.TelemetrySignalTraces)
	}
	if o.Metrics != "" {
		out = append(out, api.TelemetrySignalMetrics)
	}
	return out
}

// Endpoint returns the name of the endpoint that takes a signal ("" when it takes none).
func (o OTLPSink) Endpoint(signal string) string {
	switch signal {
	case api.TelemetrySignalLogs:
		return o.Logs
	case api.TelemetrySignalTraces:
		return o.Traces
	case api.TelemetrySignalMetrics:
		return o.Metrics
	}
	return ""
}

// SinkPath is the path of a signal's endpoint.
func SinkPath(signal string) string {
	switch signal {
	case api.TelemetrySignalLogs:
		return SinkPathLogs
	case api.TelemetrySignalTraces:
		return SinkPathTraces
	case api.TelemetrySignalMetrics:
		return SinkPathMetrics
	}
	return ""
}

// IsSinkEndpoint says whether the named endpoint is one of the sink's.
func (m Manifest) IsSinkEndpoint(name string) bool {
	if m.OTLPSink == nil || name == "" {
		return false
	}
	return name == m.OTLPSink.Logs || name == m.OTLPSink.Traces || name == m.OTLPSink.Metrics
}

// PermOTLPSink is the id of the permission of a sink: `otlp-sink:logs+traces+metrics`, naming the signals it takes.
func PermOTLPSink(o OTLPSink) string {
	return api.PermissionOTLPSink + ":" + strings.Join(o.Signals(), "+")
}

func (m Manifest) checkOTLPSink() error {
	o := m.OTLPSink
	if o == nil {
		return nil
	}
	if len(o.Signals()) == 0 {
		return fmt.Errorf("otlp_sink: names no endpoint; a sink takes logs, traces or metrics")
	}
	n := m.Normalize()
	used := map[string]string{}
	for _, signal := range o.Signals() {
		at := "otlp_sink/" + signal
		name := o.Endpoint(signal)
		e, ok := n.EndpointNamed(name)
		if !ok {
			return fmt.Errorf("%s: %q is not an endpoint of the manifest", at, name)
		}
		if other, dup := used[name]; dup {
			return fmt.Errorf("%s: the endpoint %q takes %s already: one endpoint, one signal", at, name, other)
		}
		used[name] = signal
		switch {
		case e.Kind != api.PluginEndpointHTTP:
			return fmt.Errorf("%s: the endpoint %q is not an http endpoint", at, name)
		case !slices.Equal(e.Methods, []string{"POST"}):
			return fmt.Errorf("%s: the endpoint %q answers %s, and a sink's endpoint is a POST and nothing else", at, name, strings.Join(e.Methods, ", "))
		case e.Path != SinkPath(signal):
			return fmt.Errorf("%s: the endpoint %q is at %q, and OTLP's path for %s is %s", at, name, e.Path, signal, SinkPath(signal))
		case !slices.Equal(e.Callers, []string{api.PluginCallerDaemon}):
			return fmt.Errorf("%s: the endpoint %q is for %s; a sink's endpoint is for the daemon alone (a machine that could call it would write its own identity)", at, name, strings.Join(e.Callers, ", "))
		case e.MCP != nil:
			return fmt.Errorf("%s: the endpoint %q is an MCP tool", at, name)
		}
	}
	if len(o.Headers) > MaxSinkHeaders {
		return fmt.Errorf("otlp_sink/headers: more than %d", MaxSinkHeaders)
	}
	for _, k := range slices.Sorted(maps.Keys(o.Headers)) {
		if err := checkSinkHeader(k, o.Headers[k]); err != nil {
			return fmt.Errorf("otlp_sink/headers/%s: %w", k, err)
		}
	}
	return nil
}

// sinkHeaderNotAllowed are the headers a manifest may not fix: the daemon's own, the ones that are about the connection or the body.
var sinkHeaderNotAllowed = []string{"host", "content-type", "content-length", "content-encoding", "transfer-encoding", "connection", "keep-alive", "te", "trailer", "upgrade",
	"expect", "proxy-authorization", "proxy-authenticate", "proxy-connection", "cookie", "cookie2", "accept-encoding"}

func checkSinkHeader(name, value string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("is not a header name of 1 to 64 characters")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return fmt.Errorf("is not a header name (letters, digits and hyphens)")
		}
	}
	l := strings.ToLower(name)
	if strings.HasPrefix(l, "wei-") || slices.Contains(sinkHeaderNotAllowed, l) {
		return fmt.Errorf("is a header that the daemon sets or that belongs to the connection or the body")
	}
	if value == "" || len(value) > 256 {
		return fmt.Errorf("has a value that is not 1 to 256 characters")
	}
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x20 || c >= 0x7f {
			return fmt.Errorf("has a value with a character that is not printable ASCII")
		}
	}
	return nil
}

// sinkWords is the permission of a sink as a person reads it.
func sinkWords(o *OTLPSink) string {
	if o == nil {
		return "Receives telemetry."
	}
	return fmt.Sprintf("Receives the OpenTelemetry (%s) of the machines it serves: what their applications write, which can hold secrets. The daemon passes it on as the application sent it, without reading it, "+
		"and says which environment and machine it came from in headers; the plugin must stamp that on what it keeps. It has no network, so it can't send it elsewhere, but what it keeps in its volume is readable through its own endpoints.",
		strings.Join(o.Signals(), ", "))
}

func cloneSink(o *OTLPSink) *OTLPSink {
	if o == nil {
		return nil
	}
	c := *o
	c.Headers = maps.Clone(o.Headers)
	return &c
}

// View is the API's form.
func (o *OTLPSink) View() *api.PluginOTLPSink {
	if o == nil {
		return nil
	}
	return &api.PluginOTLPSink{Logs: o.Logs, Traces: o.Traces, Metrics: o.Metrics, Headers: maps.Clone(o.Headers)}
}

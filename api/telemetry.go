package api

import (
	"strings"
	"time"
)

// Telemetry of machines: the OpenTelemetry logs, traces and metrics that applications in a machine send to
// 127.0.0.1:4318 inside it, when a person turned that on for the machine (.agents/docs/design/observability.md,
// step 3). The guest agent hands the bytes to the daemon, which decodes and checks them (a guest is not
// trusted), stamps the machine on every record, and keeps them in the same store as the journal's logs.
// The logs go into the logs of the machine (source "otlp"); traces and metrics have their own endpoints.

// Limits of what one machine may send. The agent keeps them and the daemon keeps them again.
const (
	TelemetryMaxBody           = 2 << 20 // bytes of a request (after gzip)
	TelemetryBytesPerSecond    = 1 << 20
	TelemetryBytesBurst        = 8 << 20
	TelemetryItemsPerSecond    = 2000 // log records, spans and data points a second
	TelemetryItemsBurst        = 10000
	TelemetryMaxAttributes     = 32  // attributes of a resource, a span, a record or a point; more are dropped
	TelemetryMaxAttrKey        = 128 // bytes
	TelemetryMaxAttrValue      = 1 << 10
	TelemetryMaxName           = 256  // bytes of a span's or a metric's name
	TelemetryMaxEvents         = 32   // events of a span (links too); more are dropped
	TelemetryMaxSeries         = 1000 // distinct series (a metric and its attributes) a machine may have
	TelemetryMaxBuckets        = 256  // buckets of a histogram point
	TelemetryMaxItemsPerReq    = 10000
	TelemetryDefaultStep       = 15 * time.Second
	TelemetryMaxQueryPoints    = 3000 // points of a series of a range query
	TelemetryMaxQuerySeries    = 200
	TelemetryDefaultTraceLimit = 50
	TelemetryMaxTraceLimit     = 500
	TelemetryMaxSpansPerTrace  = 5000
)

// Names of the attributes the daemon sets on everything a machine sends. A guest's own attributes with these
// names (or with the prefix) are removed: the machine on a record is never the guest's word.
const (
	TelemetryAttrPrefix      = "wei."
	TelemetryAttrEnvironment = "wei.environment"
	TelemetryAttrMachine     = "wei.machine"
	TelemetryAttrSkewed      = "wei.time_skewed"
	TelemetryAttrOrigTime    = "wei.original_time_unix_nano"
)

// LogSource says where a record came from.
type LogRecordSource string

const (
	LogFromJournal LogRecordSource = "journal"
	LogFromOTLP    LogRecordSource = "otlp"
)

// TelemetryState says how receiving a machine's telemetry goes.
type TelemetryState string

const (
	TelemetryOff         TelemetryState = "off"
	TelemetryListening   TelemetryState = "listening" // the agent has the port
	TelemetryWaiting     TelemetryState = "waiting"   // the machine is stopped, or its agent can't be reached
	TelemetryUnsupported TelemetryState = "unsupported"
	TelemetryFailing     TelemetryState = "failing"
	// TelemetryNoDestination: nothing would keep what the machine sends (the daemon keeps no traces and metrics itself, and no OTLP sink of the
	// environment serves the machine), so nothing listens in the machine.
	TelemetryNoDestination TelemetryState = "no_destination"
)

// TelemetrySettings is the body of setMachineTelemetry and of setMachineTelemetryEbpf. Enabled null forgets the person's choice.
type TelemetrySettings struct {
	Enabled *bool `json:"enabled"`
}

// TelemetryEbpfState says how eBPF tracing (OpenTelemetry eBPF Instrumentation, OBI; .agents/docs/design/obi.md) of a machine goes.
type TelemetryEbpfState string

const (
	TelemetryEbpfOff           TelemetryEbpfState = "off"
	TelemetryEbpfTracing       TelemetryEbpfState = "tracing"        // OBI runs for the machine
	TelemetryEbpfStarting      TelemetryEbpfState = "starting"       // being started, or started again after a failure
	TelemetryEbpfWaiting       TelemetryEbpfState = "waiting"        // the machine is stopped, telemetry is off for it, or its agent can't be reached
	TelemetryEbpfUnsupported   TelemetryEbpfState = "unsupported"    // this machine or this computer can't run it; the reason says which
	TelemetryEbpfFailing       TelemetryEbpfState = "failing"        // it keeps failing; the reason is what it said
	TelemetryEbpfNoDestination TelemetryEbpfState = "no_destination" // no sink of the environment keeps the machine's telemetry
)

// TelemetryEbpfMode says where OBI runs for a machine.
type TelemetryEbpfMode string

const (
	// TelemetryEbpfContainer: on the host, in the container's PID namespace, started by the host's helper wei-obi.
	TelemetryEbpfContainer TelemetryEbpfMode = "container"
	// TelemetryEbpfVM: in the machine, started by its guest agent.
	TelemetryEbpfVM TelemetryEbpfMode = "vm"
)

// TelemetryEbpf is the status of a machine's eBPF tracing.
type TelemetryEbpf struct {
	Enabled  bool               `json:"enabled"`
	Source   LogSource          `json:"source"`
	State    TelemetryEbpfState `json:"state"`
	Reason   string             `json:"reason,omitempty"`
	Mode     TelemetryEbpfMode  `json:"mode,omitempty"`
	Version  string             `json:"version,omitempty"`
	Restarts int                `json:"restarts,omitempty"`
	Since    *time.Time         `json:"since,omitempty"`
}

// TelemetryDropped counts what the limits on a machine left out, since the daemon began to follow.
type TelemetryDropped struct {
	// The agent's: requests it refused.
	Rate   int64 `json:"rate,omitempty"`
	Queue  int64 `json:"queue,omitempty"`
	Size   int64 `json:"size,omitempty"`
	Format int64 `json:"format,omitempty"`
	Busy   int64 `json:"busy,omitempty"`
	// The daemon's: items it left out of requests it took.
	Invalid    int64 `json:"invalid,omitempty"`    // items that were not valid OTLP (a trace id of the wrong size, a bad value) or a request that did not decode
	Attributes int64 `json:"attributes,omitempty"` // attributes over the limits
	Items      int64 `json:"items,omitempty"`      // items over the rate or the size of a request
	Series     int64 `json:"series,omitempty"`     // data points of series beyond the machine's share
	Store      int64 `json:"store,omitempty"`      // refused by the store (full, or not running)
	Limited    int64 `json:"limited,omitempty"`    // requests the daemon did not pass to the sinks: over its byte, size or rate caps (it reads nothing of them)
	Skewed     int64 `json:"skewed,omitempty"`     // not dropped: given the arrival time (see time_skewed)
}

// Zero says nothing was left out.
func (d TelemetryDropped) Zero() bool { d.Skewed = 0; return d == TelemetryDropped{} }

// TelemetryTotals is what was taken since the daemon began to follow.
type TelemetryTotals struct {
	Requests int64 `json:"requests"`
	Bytes    int64 `json:"bytes"`
	Logs     int64 `json:"logs"`
	Spans    int64 `json:"spans"`
	Points   int64 `json:"points"`
}

// TelemetryStatus is the state of one machine's telemetry.
type TelemetryStatus struct {
	Machine    Name              `json:"machine"`
	Enabled    bool              `json:"enabled"`
	Source     LogSource         `json:"source"`
	State      TelemetryState    `json:"state"`
	Reason     string            `json:"reason,omitempty"`
	Listen     []string          `json:"listen,omitempty"`
	LastAt     *time.Time        `json:"last_at,omitempty"`
	Taken      TelemetryTotals   `json:"taken"`
	Dropped    *TelemetryDropped `json:"dropped,omitempty"`
	StoreBytes int64             `json:"store_bytes,omitempty"`
	// Sinks are what the daemon's router did with the machine's telemetry for each OTLP sink plugin that serves it and each signal.
	Sinks []TelemetrySinkCounters `json:"sinks,omitempty"`
	// Ebpf is eBPF tracing of the machine's services (OBI), when the engine has it.
	Ebpf *TelemetryEbpf `json:"ebpf,omitempty"`
}

// TelemetrySignal names a signal in the counters of a sink.
const (
	TelemetrySignalLogs    = "logs"
	TelemetrySignalTraces  = "traces"
	TelemetrySignalMetrics = "metrics"
)

// TelemetrySinkCounters is what the daemon's router did, since the daemon started, with the requests of one machine's one signal for one sink
// plugin. The daemon reads no payload, so the unit is the request an application made (a delivery may carry several, joined); Bytes are theirs.
type TelemetrySinkCounters struct {
	Plugin  string `json:"plugin"`
	Machine string `json:"machine"`
	Signal  string `json:"signal"`
	// Sent are requests the sink took (a 2xx); Retries are the deliveries it did not take and that were tried again (429, 503, plugin down).
	Sent    int64 `json:"sent"`
	Retries int64 `json:"retries"`
	// Failed are requests the sink refused for good (another status), or that the daemon could not deliver (too large for the endpoint).
	Failed int64 `json:"failed"`
	// Dropped are requests left out because the sink's queue was full; Expired those that waited longer than the limit for a sink that was away or slow.
	Dropped int64 `json:"dropped"`
	Expired int64 `json:"expired"`
	// Bytes are those of the requests sent; Queued the requests waiting now.
	Bytes  int64 `json:"bytes"`
	Queued int64 `json:"queued"`
	// LastError is the last thing that went wrong, in the daemon's words (clipped); LastAt when a request was last sent.
	LastError string     `json:"last_error,omitempty"`
	LastAt    *time.Time `json:"last_at,omitempty"`
}

// TraceSummary is one trace in a list.
type TraceSummary struct {
	TraceID    string    `json:"trace_id"`
	RootName   string    `json:"root_name,omitempty"`
	Service    string    `json:"service,omitempty"`
	Start      time.Time `json:"start"`
	DurationNs int64     `json:"duration_ns"`
	Spans      int       `json:"spans"`
	Errors     int       `json:"errors,omitempty"`
}

// TracePage is the answer of searchMachineTraces.
type TracePage struct {
	Traces []TraceSummary `json:"traces"`
	// Truncated says there are more than the limit.
	Truncated bool `json:"truncated,omitempty"`
}

// SpanEvent is an event of a span.
type SpanEvent struct {
	Time       time.Time         `json:"time"`
	Name       string            `json:"name"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// Span is one span of a trace.
type Span struct {
	TraceID       string            `json:"trace_id"`
	SpanID        string            `json:"span_id"`
	ParentSpanID  string            `json:"parent_span_id,omitempty"`
	Name          string            `json:"name"`
	Kind          string            `json:"kind,omitempty"`
	Service       string            `json:"service,omitempty"`
	Start         time.Time         `json:"start"`
	DurationNs    int64             `json:"duration_ns"`
	StatusCode    string            `json:"status_code,omitempty"`
	StatusMessage string            `json:"status_message,omitempty"`
	Attributes    map[string]string `json:"attributes,omitempty"`
	Resource      map[string]string `json:"resource,omitempty"`
	Events        []SpanEvent       `json:"events,omitempty"`
	TimeSkewed    bool              `json:"time_skewed,omitempty"`
}

// Trace is the spans of one trace, in order of start.
type Trace struct {
	TraceID string `json:"trace_id"`
	Spans   []Span `json:"spans"`
	// Truncated says the trace has more spans than TelemetryMaxSpansPerTrace.
	Truncated bool `json:"truncated,omitempty"`
}

// AppMetricInfo is one metric a machine has sent.
type AppMetricInfo struct {
	Name string `json:"name"`
	// Kind is gauge, sum or histogram.
	Kind   string `json:"kind"`
	Unit   string `json:"unit,omitempty"`
	Series int    `json:"series"`
}

// AppMetricList is the answer of listMachineMetrics.
type AppMetricList struct {
	Metrics []AppMetricInfo `json:"metrics"`
}

// AppMetricPoint is a value at a time.
type AppMetricPoint struct {
	Time  time.Time `json:"time"`
	Value float64   `json:"value"`
	// Count is the number of observations of a histogram point (Value is then their mean).
	Count *uint64 `json:"count,omitempty"`
}

// AppMetricSeries is one series: a metric with one set of attributes.
type AppMetricSeries struct {
	Labels map[string]string `json:"labels,omitempty"`
	Points []AppMetricPoint  `json:"points"`
}

// AppMetricRange is the answer of queryMachineMetric.
type AppMetricRange struct {
	Name   string            `json:"name"`
	Kind   string            `json:"kind"`
	Unit   string            `json:"unit,omitempty"`
	Start  time.Time         `json:"start"`
	End    time.Time         `json:"end"`
	StepMs int64             `json:"step_ms"`
	Series []AppMetricSeries `json:"series"`
	// Truncated says there was more than was read: more series than TelemetryMaxQuerySeries, or more points than
	// one query reads (the newest are kept).
	Truncated bool `json:"truncated,omitempty"`
}

// IsDaemonAttr reports whether an attribute key is in the daemon's own namespace.
func IsDaemonAttr(k string) bool {
	return strings.HasPrefix(k, TelemetryAttrPrefix)
}

// LogsPlugin is the name of the plugin that keeps an environment's logs, traces and metrics (IMBH inside): the one bundled observability plugin
// (.agents/docs/design/observability-plugins.md, "O2 plan"). Its settings are the retention and the size of what it keeps.
const (
	LogsPlugin = "imbh"
	// LogsSettingRetentionHours, LogsSettingMaxMiB and LogsSettingMemoryMiB are its settings (what a person sets on its card; the program reads them as
	// WEI_SETTING_RETENTION_HOURS, WEI_SETTING_MAX_MIB and WEI_SETTING_MEMORY_MIB). The last is the memory of its container; the daemon applies it, and the program
	// sizes its buffers to what the container has.
	LogsSettingRetentionHours = "retention-hours"
	LogsSettingMaxMiB         = "max-mib"
	LogsSettingMemoryMiB      = "memory-mib"
)

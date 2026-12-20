package logstore

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Telemetry is what a store that also keeps the traces and metrics of applications offers (step 3 of
// .agents/docs/design/observability.md). A Store may implement it; the daemon asks with a type assertion, and a
// store that does not answers "unsupported" for these endpoints. The logs OTLP carries go through Store.Append, as
// records with source "otlp".
type Telemetry interface {
	// IngestTelemetry keeps an OTLP request of traces ('T') or metrics ('M') that the daemon has checked and rebuilt
	// (package otlpintake): protobuf, with the machine's identity in the resource.
	IngestTelemetry(ctx context.Context, k Key, signal byte, otlp []byte) error
	// SearchTraces lists traces, newest first.
	SearchTraces(ctx context.Context, k Key, q TraceQuery) (api.TracePage, error)
	// GetTrace gives the spans of a trace; no spans when there is none.
	GetTrace(ctx context.Context, k Key, traceID string) (api.Trace, error)
	// ListMetrics names the metrics a machine has sent.
	ListMetrics(ctx context.Context, k Key) (api.AppMetricList, error)
	// QueryMetric gives the series of one metric over a time, one point for each step (the last in it).
	QueryMetric(ctx context.Context, k Key, q MetricQuery) (api.AppMetricRange, error)
	// TelemetryUsage is the bytes of traces and metrics a machine has on disk.
	TelemetryUsage(ctx context.Context, k Key) (int64, error)
}

// TraceQuery selects traces by what any of their spans has.
type TraceQuery struct {
	// Since and Until bound the start of the trace's first span.
	Since, Until time.Time
	// Service is the service.name of a span.
	Service string
	// Name is a plain string a span's name contains (not case sensitive).
	Name string
	// MinDuration: traces at least this long.
	MinDuration time.Duration
	// Errors: only traces with a span whose status is error.
	Errors bool
	Limit  int
}

// MetricQuery selects one metric.
type MetricQuery struct {
	Name         string
	Since, Until time.Time
	Step         time.Duration
	// Labels selects series whose attributes have these values.
	Labels map[string]string
}

// ErrNoTelemetry is what a store without traces and metrics answers (the daemon turns it into "unsupported").
var ErrNoTelemetry = errors.New("this log store does not keep traces and metrics")

// Downsample makes at most max points of pts (in time order) by keeping the last one of each step, and drops the ones
// outside [since, until).
func Downsample(pts []api.AppMetricPoint, since, until time.Time, step time.Duration) []api.AppMetricPoint {
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].Time.Before(pts[j].Time) })
	var out []api.AppMetricPoint
	var bucket int64 = -1
	for _, p := range pts {
		if (!since.IsZero() && p.Time.Before(since)) || (!until.IsZero() && !p.Time.Before(until)) {
			continue
		}
		b := p.Time.UnixNano() / int64(step)
		if b == bucket && len(out) > 0 {
			out[len(out)-1] = p
			continue
		}
		bucket = b
		out = append(out, p)
	}
	return out
}

// StepFor chooses the step of a range: the one asked for, else one that makes about 300 points, never under a second,
// and never so small that the range would need more than api.TelemetryMaxQueryPoints.
func StepFor(asked time.Duration, since, until time.Time) time.Duration {
	span := until.Sub(since)
	step := asked
	if step <= 0 {
		step = max(span/300, time.Second)
		if step > time.Second {
			step = step.Round(time.Second)
		}
	}
	if span > 0 && span/step > api.TelemetryMaxQueryPoints {
		step = span/api.TelemetryMaxQueryPoints + 1
	}
	return max(step, time.Second)
}

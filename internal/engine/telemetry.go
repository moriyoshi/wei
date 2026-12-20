package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Telemetry is what an engine that takes the OpenTelemetry of machines offers (step 3 of
// .agents/docs/design/observability.md). The logs OTLP carries are in Logs, as records with source "otlp"; this is the
// switch, the status, and the traces and metrics. The REST layer answers 501 for an engine that doesn't have it, and the
// engine answers Unsupported when the daemon has no store, or the store keeps no traces and metrics.
type Telemetry interface {
	// MachineTelemetryStatus says whether the machine's receiver is on, from where, and how it goes.
	MachineTelemetryStatus(ctx context.Context, env, machine string) (api.TelemetryStatus, error)
	// SetMachineTelemetry records a person's choice and acts on it at once.
	SetMachineTelemetry(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error)
	// SetMachineTelemetryEbpf records a person's choice about eBPF tracing (OBI) and acts on it at once. Turning it on while telemetry is off
	// for the machine is refused (an engine.Invalid naming /enabled).
	SetMachineTelemetryEbpf(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error)
	// SearchTraces lists the traces kept for a machine, newest first.
	SearchTraces(ctx context.Context, env, machine string, q logstore.TraceQuery) (api.TracePage, error)
	// GetTrace gives one trace's spans; ErrNotFound when there are none.
	GetTrace(ctx context.Context, env, machine, traceID string) (api.Trace, error)
	// ListMachineMetrics names the metrics a machine sent.
	ListMachineMetrics(ctx context.Context, env, machine string) (api.AppMetricList, error)
	// QueryMachineMetric reads the series of one metric.
	QueryMachineMetric(ctx context.Context, env, machine string, q logstore.MetricQuery) (api.AppMetricRange, error)
}

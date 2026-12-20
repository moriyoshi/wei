package client

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The OpenTelemetry of machines (step 3 of .agents/docs/design/observability.md). What it returns is what a machine's
// applications said: show names, attributes and messages as text, with control characters made visible.

// MachineTelemetryStatus says whether a machine takes telemetry and how it goes.
func (c *Client) MachineTelemetryStatus(ctx context.Context, env, machine string) (api.TelemetryStatus, error) {
	var out api.TelemetryStatus
	err := c.do(ctx, "GET", machinePath(env, machine)+"/telemetry/status", nil, &out)
	return out, err
}

// SetMachineTelemetry records a person's choice: Enabled true or false, or nil to forget it.
func (c *Client) SetMachineTelemetry(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error) {
	var out api.TelemetryStatus
	err := c.do(ctx, "PUT", machinePath(env, machine)+"/telemetry/settings", s, &out)
	return out, err
}

// SetMachineTelemetryEbpf records a person's choice about eBPF tracing (OBI): Enabled true or false, or nil to forget it.
func (c *Client) SetMachineTelemetryEbpf(ctx context.Context, env, machine string, s api.TelemetrySettings) (api.TelemetryStatus, error) {
	var out api.TelemetryStatus
	err := c.do(ctx, "PUT", machinePath(env, machine)+"/telemetry/ebpf", s, &out)
	return out, err
}

// TracesQuery is a search of a machine's traces. Zero fields take the daemon's defaults.
type TracesQuery struct {
	Service, Name string
	Errors        bool
	MinDuration   time.Duration
	Since, Until  time.Time
	Limit         int
}

// SearchTraces lists the traces kept for a machine, newest first.
func (c *Client) SearchTraces(ctx context.Context, env, machine string, q TracesQuery) (api.TracePage, error) {
	v := url.Values{}
	if q.Service != "" {
		v.Set("service", q.Service)
	}
	if q.Name != "" {
		v.Set("name", q.Name)
	}
	if q.Errors {
		v.Set("errors", "true")
	}
	if q.MinDuration > 0 {
		v.Set("min_duration_ms", strconv.FormatInt(q.MinDuration.Milliseconds(), 10))
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	path := machinePath(env, machine) + "/telemetry/traces"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out api.TracePage
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// GetTrace gives the spans of one trace.
func (c *Client) GetTrace(ctx context.Context, env, machine, traceID string) (api.Trace, error) {
	var out api.Trace
	err := c.do(ctx, "GET", machinePath(env, machine)+"/telemetry/traces/"+url.PathEscape(traceID), nil, &out)
	return out, err
}

// ListAppMetrics names the metrics a machine's applications sent.
func (c *Client) ListAppMetrics(ctx context.Context, env, machine string) (api.AppMetricList, error) {
	var out api.AppMetricList
	err := c.do(ctx, "GET", machinePath(env, machine)+"/telemetry/metrics", nil, &out)
	return out, err
}

// AppMetricQuery is a read of one application metric.
type AppMetricQuery struct {
	Name         string
	Since, Until time.Time
	Step         time.Duration
	// Labels is key=value pairs a series must have.
	Labels []string
}

// QueryAppMetric reads the series of one metric.
func (c *Client) QueryAppMetric(ctx context.Context, env, machine string, q AppMetricQuery) (api.AppMetricRange, error) {
	v := url.Values{"name": {q.Name}}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}
	if q.Step > 0 {
		v.Set("step_ms", strconv.FormatInt(q.Step.Milliseconds(), 10))
	}
	for _, l := range q.Labels {
		v.Add("label", l)
	}
	var out api.AppMetricRange
	err := c.do(ctx, "GET", machinePath(env, machine)+"/telemetry/metrics/range?"+v.Encode(), nil, &out)
	return out, err
}

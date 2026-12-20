package remote

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// The operations of logstore.Telemetry (step 3 of .agents/docs/design/observability.md). They are additions to
// protocol 1: a program of the store that does not know one answers "unknown operation", which the client turns
// into logstore.ErrNoTelemetry.
const (
	OpTelIngest  = "tel_ingest"
	OpTelTraces  = "tel_traces"
	OpTelTrace   = "tel_trace"
	OpTelMetrics = "tel_metrics"
	OpTelMetric  = "tel_metric"
	OpTelUsage   = "tel_usage"
)

type telIngestParams struct {
	Key    logstore.Key `json:"key"`
	Signal string       `json:"signal"`
	Data   []byte       `json:"data"` // base64 in the JSON
}

type telTracesParams struct {
	Key   logstore.Key        `json:"key"`
	Query logstore.TraceQuery `json:"query"`
}

type telTraceParams struct {
	Key     logstore.Key `json:"key"`
	TraceID string       `json:"trace_id"`
}

type telMetricParams struct {
	Key   logstore.Key         `json:"key"`
	Query logstore.MetricQuery `json:"query"`
}

type telUsageResult struct {
	Bytes int64 `json:"bytes"`
}

// handleTelemetry serves the operations; ok is false for an operation that is not one of these.
func (s *Server) handleTelemetry(ctx context.Context, req Request) (res any, ok bool, err error) {
	switch req.Op {
	case OpTelIngest, OpTelTraces, OpTelTrace, OpTelMetrics, OpTelMetric, OpTelUsage:
	default:
		return nil, false, nil
	}
	bad := func(err error) (any, bool, error) { return nil, true, &WireError{Code: CodeBadReq, Msg: err.Error()} }
	t, has := s.Store.(logstore.Telemetry)
	if !has {
		return nil, true, &WireError{Code: CodeBadReq, Msg: "unknown operation " + req.Op + ": " + logstore.ErrNoTelemetry.Error()}
	}
	switch req.Op {
	case OpTelIngest:
		var p telIngestParams
		if err := json.Unmarshal(req.Params, &p); err != nil || len(p.Signal) != 1 {
			return bad(errNeed("a signal and data"))
		}
		return struct{}{}, true, t.IngestTelemetry(ctx, p.Key, p.Signal[0], p.Data)
	case OpTelTraces:
		var p telTracesParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return bad(err)
		}
		r, err := t.SearchTraces(ctx, p.Key, p.Query)
		return r, true, err
	case OpTelTrace:
		var p telTraceParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return bad(err)
		}
		r, err := t.GetTrace(ctx, p.Key, p.TraceID)
		return r, true, err
	case OpTelMetrics:
		var p keyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return bad(err)
		}
		r, err := t.ListMetrics(ctx, p.Key)
		return r, true, err
	case OpTelMetric:
		var p telMetricParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return bad(err)
		}
		r, err := t.QueryMetric(ctx, p.Key, p.Query)
		return r, true, err
	case OpTelUsage:
		var p keyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return bad(err)
		}
		n, err := t.TelemetryUsage(ctx, p.Key)
		return telUsageResult{Bytes: n}, true, err
	}
	return nil, false, nil
}

type errNeed string

func (e errNeed) Error() string { return "the request needs " + string(e) }

// noTel turns the answer of a store program that has no such operation into ErrNoTelemetry.
func noTel(err error) error {
	if we, ok := err.(*WireError); ok && we.Code == CodeBadReq && strings.HasPrefix(we.Msg, "unknown operation") {
		return logstore.ErrNoTelemetry
	}
	return err
}

// IngestTelemetry implements logstore.Telemetry.
func (c *Client) IngestTelemetry(ctx context.Context, k logstore.Key, signal byte, data []byte) error {
	return noTel(c.call(ctx, OpTelIngest, telIngestParams{Key: k, Signal: string([]byte{signal}), Data: data}, nil))
}

// SearchTraces implements logstore.Telemetry.
func (c *Client) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	var r api.TracePage
	err := c.call(ctx, OpTelTraces, telTracesParams{k, q}, &r)
	return r, noTel(err)
}

// GetTrace implements logstore.Telemetry.
func (c *Client) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	var r api.Trace
	err := c.call(ctx, OpTelTrace, telTraceParams{k, id}, &r)
	return r, noTel(err)
}

// ListMetrics implements logstore.Telemetry.
func (c *Client) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	var r api.AppMetricList
	err := c.call(ctx, OpTelMetrics, keyParams{k}, &r)
	return r, noTel(err)
}

// QueryMetric implements logstore.Telemetry.
func (c *Client) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	var r api.AppMetricRange
	err := c.call(ctx, OpTelMetric, telMetricParams{k, q}, &r)
	return r, noTel(err)
}

// TelemetryUsage implements logstore.Telemetry.
func (c *Client) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	var r telUsageResult
	err := c.call(ctx, OpTelUsage, keyParams{k}, &r)
	return r.Bytes, noTel(err)
}

var _ logstore.Telemetry = (*Client)(nil)

// ---- Auto ----

// IngestTelemetry implements logstore.Telemetry.
func (a *Auto) IngestTelemetry(ctx context.Context, k logstore.Key, signal byte, data []byte) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	return a.after(c, c.IngestTelemetry(ctx, k, signal, data))
}

// SearchTraces implements logstore.Telemetry.
func (a *Auto) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	c, err := a.client()
	if err != nil {
		return api.TracePage{}, err
	}
	r, err := c.SearchTraces(ctx, k, q)
	return r, a.after(c, err)
}

// GetTrace implements logstore.Telemetry.
func (a *Auto) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	c, err := a.client()
	if err != nil {
		return api.Trace{}, err
	}
	r, err := c.GetTrace(ctx, k, id)
	return r, a.after(c, err)
}

// ListMetrics implements logstore.Telemetry.
func (a *Auto) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	c, err := a.client()
	if err != nil {
		return api.AppMetricList{}, err
	}
	r, err := c.ListMetrics(ctx, k)
	return r, a.after(c, err)
}

// QueryMetric implements logstore.Telemetry.
func (a *Auto) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	c, err := a.client()
	if err != nil {
		return api.AppMetricRange{}, err
	}
	r, err := c.QueryMetric(ctx, k, q)
	return r, a.after(c, err)
}

// TelemetryUsage implements logstore.Telemetry.
func (a *Auto) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	c, err := a.client()
	if err != nil {
		return 0, err
	}
	n, err := c.TelemetryUsage(ctx, k)
	return n, a.after(c, err)
}

var _ logstore.Telemetry = (*Auto)(nil)

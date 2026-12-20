package memstore

import (
	"context"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/otlpintake"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// The memory implementation of Telemetry, for tests and for a daemon with `logs: {store: memory}`. Nothing here is
// kept after the process; it holds at most memMaxSpans spans and memMaxPoints points for a machine.
const (
	memMaxSpans  = 100000
	memMaxPoints = 200000
)

type memTel struct {
	spans   []api.Span
	metrics map[string]*memMetric
	points  int
	bytes   int64
}

type memMetric struct {
	kind, unit string
	series     map[string]*memSeries
}

type memSeries struct {
	labels map[string]string
	points []api.AppMetricPoint
}

func (s *Memory) tel(k logstore.Key) *memTel {
	if s.tels == nil {
		s.tels = map[logstore.Key]*memTel{}
	}
	t := s.tels[k]
	if t == nil {
		t = &memTel{metrics: map[string]*memMetric{}}
		s.tels[k] = t
	}
	return t
}

func attrMap(kvs []*commonv1.KeyValue) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[kv.Key] = otlpintake.AnyString(kv.Value, api.TelemetryMaxAttrValue)
	}
	return m
}

func kindName(k tracev1.Span_SpanKind) string {
	if k == tracev1.Span_SPAN_KIND_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(k.String(), "SPAN_KIND_"))
}

func skewedOf(kvs []*commonv1.KeyValue) bool {
	for _, kv := range kvs {
		if kv.Key == api.TelemetryAttrSkewed {
			return true
		}
	}
	return false
}

// IngestTelemetry implements Telemetry.
func (s *Memory) IngestTelemetry(ctx context.Context, k logstore.Key, signal byte, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return logstore.ErrClosed
	}
	t := s.tel(k)
	t.bytes += int64(len(data))
	switch signal {
	case 'T':
		return otlpintake.ParseProto(data, func() proto.Message { return &tracev1.ResourceSpans{} }, func(m proto.Message) {
			rs := m.(*tracev1.ResourceSpans)
			res := attrMap(rs.Resource.GetAttributes())
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					o := api.Span{TraceID: hex.EncodeToString(sp.TraceId), SpanID: hex.EncodeToString(sp.SpanId), Name: sp.Name,
						Kind: kindName(sp.Kind), Service: res["service.name"],
						Start: time.Unix(0, int64(sp.StartTimeUnixNano)).UTC(), DurationNs: int64(sp.EndTimeUnixNano - sp.StartTimeUnixNano),
						Attributes: attrMap(sp.Attributes), Resource: res, TimeSkewed: skewedOf(sp.Attributes)}
					if len(sp.ParentSpanId) > 0 {
						o.ParentSpanID = hex.EncodeToString(sp.ParentSpanId)
					}
					if sp.Status != nil {
						if sp.Status.Code != tracev1.Status_STATUS_CODE_UNSET {
							o.StatusCode = strings.TrimPrefix(sp.Status.Code.String(), "STATUS_CODE_")
						}
						o.StatusMessage = sp.Status.Message
					}
					for _, ev := range sp.Events {
						o.Events = append(o.Events, api.SpanEvent{Time: time.Unix(0, int64(ev.TimeUnixNano)).UTC(), Name: ev.Name, Attributes: attrMap(ev.Attributes)})
					}
					t.spans = append(t.spans, o)
				}
			}
			if len(t.spans) > memMaxSpans {
				t.spans = t.spans[len(t.spans)-memMaxSpans:]
			}
		})
	case 'M':
		return otlpintake.ParseProto(data, func() proto.Message { return &metricsv1.ResourceMetrics{} }, func(m proto.Message) {
			rm := m.(*metricsv1.ResourceMetrics)
			res := attrMap(rm.Resource.GetAttributes())
			for _, sm := range rm.ScopeMetrics {
				for _, mt := range sm.Metrics {
					t.addMetric(mt, res)
				}
			}
		})
	}
	return nil
}

func (t *memTel) add(name, kind, unit string, res, labels map[string]string, at int64, v float64, count *uint64) {
	m := t.metrics[name]
	if m == nil {
		m = &memMetric{kind: kind, unit: unit, series: map[string]*memSeries{}}
		t.metrics[name] = m
	}
	all := map[string]string{}
	for k, v := range res {
		if api.IsDaemonAttr(k) {
			continue
		}
		all[k] = v
	}
	for k, v := range labels {
		all[k] = v
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "\x00" + all[k] + "\x00")
	}
	se := m.series[b.String()]
	if se == nil {
		se = &memSeries{labels: all}
		m.series[b.String()] = se
	}
	se.points = append(se.points, api.AppMetricPoint{Time: time.Unix(0, at).UTC(), Value: v, Count: count})
	t.points++
	if t.points > memMaxPoints {
		for _, mm := range t.metrics {
			for _, ss := range mm.series {
				if len(ss.points) > 1 {
					t.points -= len(ss.points) / 2
					ss.points = ss.points[len(ss.points)/2:]
				}
			}
		}
	}
}

func (t *memTel) addMetric(mt *metricsv1.Metric, res map[string]string) {
	switch d := mt.Data.(type) {
	case *metricsv1.Metric_Gauge:
		for _, p := range d.Gauge.DataPoints {
			t.add(mt.Name, "gauge", mt.Unit, res, attrMap(p.Attributes), int64(p.TimeUnixNano), numberValue(p), nil)
		}
	case *metricsv1.Metric_Sum:
		for _, p := range d.Sum.DataPoints {
			t.add(mt.Name, "sum", mt.Unit, res, attrMap(p.Attributes), int64(p.TimeUnixNano), numberValue(p), nil)
		}
	case *metricsv1.Metric_Histogram:
		for _, p := range d.Histogram.DataPoints {
			c := p.Count
			mean := 0.0
			if p.Count > 0 && p.Sum != nil {
				mean = *p.Sum / float64(p.Count)
			}
			t.add(mt.Name, "histogram", mt.Unit, res, attrMap(p.Attributes), int64(p.TimeUnixNano), mean, &c)
		}
	case *metricsv1.Metric_ExponentialHistogram:
		for _, p := range d.ExponentialHistogram.DataPoints {
			c := p.Count
			mean := 0.0
			if p.Count > 0 && p.Sum != nil {
				mean = *p.Sum / float64(p.Count)
			}
			t.add(mt.Name, "histogram", mt.Unit, res, attrMap(p.Attributes), int64(p.TimeUnixNano), mean, &c)
		}
	case *metricsv1.Metric_Summary:
		for _, p := range d.Summary.DataPoints {
			c := p.Count
			mean := 0.0
			if p.Count > 0 {
				mean = p.Sum / float64(p.Count)
			}
			t.add(mt.Name, "histogram", mt.Unit, res, attrMap(p.Attributes), int64(p.TimeUnixNano), mean, &c)
		}
	}
}

func numberValue(p *metricsv1.NumberDataPoint) float64 {
	switch v := p.Value.(type) {
	case *metricsv1.NumberDataPoint_AsDouble:
		return v.AsDouble
	case *metricsv1.NumberDataPoint_AsInt:
		return float64(v.AsInt)
	}
	return 0
}

// SearchTraces implements Telemetry.
func (s *Memory) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.TracePage{}, logstore.ErrClosed
	}
	t := s.tels[k]
	if t == nil {
		return api.TracePage{Traces: []api.TraceSummary{}}, nil
	}
	type agg struct {
		sum      api.TraceSummary
		end      time.Time
		rootTime time.Time
		match    bool
		hasRoot  bool
	}
	by := map[string]*agg{}
	for _, sp := range t.spans {
		a := by[sp.TraceID]
		if a == nil {
			a = &agg{sum: api.TraceSummary{TraceID: sp.TraceID, Start: sp.Start}}
			by[sp.TraceID] = a
		}
		a.sum.Spans++
		if sp.StatusCode == "ERROR" {
			a.sum.Errors++
		}
		if sp.Start.Before(a.sum.Start) {
			a.sum.Start = sp.Start
		}
		if e := sp.Start.Add(time.Duration(sp.DurationNs)); e.After(a.end) {
			a.end = e
		}
		if sp.ParentSpanID == "" && (!a.hasRoot || sp.Start.Before(a.rootTime)) {
			a.hasRoot, a.rootTime, a.sum.RootName, a.sum.Service = true, sp.Start, sp.Name, sp.Service
		} else if !a.hasRoot && a.sum.RootName == "" {
			a.sum.RootName, a.sum.Service = sp.Name, sp.Service
		}
		if (q.Service == "" || sp.Service == q.Service) && (q.Name == "" || containsFold(sp.Name, q.Name)) {
			a.match = true
		}
	}
	var out []api.TraceSummary
	for _, a := range by {
		a.sum.DurationNs = a.end.Sub(a.sum.Start).Nanoseconds()
		if !a.match || (q.Errors && a.sum.Errors == 0) || a.sum.DurationNs < q.MinDuration.Nanoseconds() ||
			(!q.Since.IsZero() && a.sum.Start.Before(q.Since)) || (!q.Until.IsZero() && !a.sum.Start.Before(q.Until)) {
			continue
		}
		out = append(out, a.sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.After(out[j].Start)
		}
		return out[i].TraceID < out[j].TraceID
	})
	limit := q.Limit
	if limit <= 0 {
		limit = api.TelemetryDefaultTraceLimit
	}
	page := api.TracePage{Traces: out}
	if len(out) > limit {
		page.Traces, page.Truncated = out[:limit], true
	}
	if page.Traces == nil {
		page.Traces = []api.TraceSummary{}
	}
	return page, nil
}

// GetTrace implements Telemetry.
func (s *Memory) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.Trace{}, logstore.ErrClosed
	}
	tr := api.Trace{TraceID: id, Spans: []api.Span{}}
	if t := s.tels[k]; t != nil {
		for _, sp := range t.spans {
			if sp.TraceID == id {
				if len(tr.Spans) >= api.TelemetryMaxSpansPerTrace {
					tr.Truncated = true
					break
				}
				tr.Spans = append(tr.Spans, sp)
			}
		}
	}
	sort.SliceStable(tr.Spans, func(i, j int) bool { return tr.Spans[i].Start.Before(tr.Spans[j].Start) })
	return tr, nil
}

// ListMetrics implements Telemetry.
func (s *Memory) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.AppMetricList{}, logstore.ErrClosed
	}
	out := api.AppMetricList{Metrics: []api.AppMetricInfo{}}
	if t := s.tels[k]; t != nil {
		for name, m := range t.metrics {
			out.Metrics = append(out.Metrics, api.AppMetricInfo{Name: name, Kind: m.kind, Unit: m.unit, Series: len(m.series)})
		}
	}
	sort.Slice(out.Metrics, func(i, j int) bool { return out.Metrics[i].Name < out.Metrics[j].Name })
	return out, nil
}

// QueryMetric implements Telemetry.
func (s *Memory) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return api.AppMetricRange{}, logstore.ErrClosed
	}
	step := logstore.StepFor(q.Step, q.Since, q.Until)
	out := api.AppMetricRange{Name: q.Name, Start: q.Since, End: q.Until, StepMs: step.Milliseconds(), Series: []api.AppMetricSeries{}}
	t := s.tels[k]
	if t == nil || t.metrics[q.Name] == nil {
		return out, nil
	}
	m := t.metrics[q.Name]
	out.Kind, out.Unit = m.kind, m.unit
	keys := make([]string, 0, len(m.series))
	for key := range m.series {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		se := m.series[key]
		match := true
		for lk, lv := range q.Labels {
			if se.labels[lk] != lv {
				match = false
			}
		}
		if !match {
			continue
		}
		if len(out.Series) >= api.TelemetryMaxQuerySeries {
			out.Truncated = true
			break
		}
		pts := logstore.Downsample(append([]api.AppMetricPoint(nil), se.points...), q.Since, q.Until, step)
		if len(pts) > 0 {
			out.Series = append(out.Series, api.AppMetricSeries{Labels: se.labels, Points: pts})
		}
	}
	return out, nil
}

// TelemetryUsage implements Telemetry.
func (s *Memory) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tels[k]; t != nil {
		return t.bytes, nil
	}
	return 0, nil
}

var _ logstore.Telemetry = (*Memory)(nil)
var _ = sync.Mutex{}

package otlpintake

import (
	"encoding/hex"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logtext"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// Slack is how much more than the guest's own limits the daemon allows, so that an honest agent never meets it.
const Slack = 1.25

// Signals, as the agent names them.
const (
	Logs    byte = 'L'
	Traces  byte = 'T'
	Metrics byte = 'M'
)

// Intake takes in the telemetry of one machine. It is safe for concurrent use.
type Intake struct {
	env, machine string
	now          func() time.Time

	mu      sync.Mutex
	bytes   bucket
	items   bucket
	series  map[uint64]struct{}
	Dropped api.TelemetryDropped
	Totals  api.TelemetryTotals
	last    time.Time
}

type bucket struct {
	tokens, rate, burst float64
	at                  time.Time
}

func (b *bucket) fill(now time.Time) {
	if dt := now.Sub(b.at).Seconds(); dt > 0 {
		b.tokens = math.Min(b.burst, b.tokens+dt*b.rate)
		b.at = now
	}
}

// New makes the intake of a machine. now may be nil.
func New(env, machine string, now func() time.Time) *Intake {
	if now == nil {
		now = time.Now
	}
	t := now()
	return &Intake{env: env, machine: machine, now: now, series: map[uint64]struct{}{},
		bytes: bucket{tokens: api.TelemetryBytesBurst * Slack, rate: api.TelemetryBytesPerSecond * Slack, burst: api.TelemetryBytesBurst * Slack, at: t},
		items: bucket{tokens: api.TelemetryItemsBurst * Slack, rate: api.TelemetryItemsPerSecond * Slack, burst: api.TelemetryItemsBurst * Slack, at: t}}
}

// Result is what a request gives once it has been checked.
type Result struct {
	Signal byte
	// Logs are the records of an OTLP logs request.
	Logs []api.LogRecord
	// Data is a traces or metrics request, rebuilt from what passed (nil when nothing did).
	Data []byte
	// Items is the log records, spans or data points that passed.
	Items int
}

// Snapshot is the figures so far.
func (in *Intake) Snapshot() (api.TelemetryTotals, api.TelemetryDropped, time.Time) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.Totals, in.Dropped, in.last
}

// Series is the number of different series seen.
func (in *Intake) Series() int {
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.series)
}

// Take checks one request: sig is Logs, Traces or Metrics, isJSON says the body is OTLP/JSON. The returned
// error is for a body that does not decode at all (nothing is taken); items that don't pass are counted.
func (in *Intake) Take(sig byte, isJSON bool, body []byte) (Result, error) {
	now := in.now()
	in.mu.Lock()
	defer in.mu.Unlock()
	in.bytes.fill(now)
	if float64(len(body)) > in.bytes.tokens || len(body) > api.TelemetryMaxBody {
		in.Dropped.Items++
		return Result{Signal: sig}, nil
	}
	in.bytes.tokens -= float64(len(body))
	in.items.fill(now)
	in.Totals.Requests++
	in.Totals.Bytes += int64(len(body))
	in.last = now
	res := Result{Signal: sig}
	var err error
	switch sig {
	case Logs:
		err = in.takeLogs(&res, isJSON, body, now)
	case Traces:
		err = in.takeTraces(&res, isJSON, body, now)
	case Metrics:
		err = in.takeMetrics(&res, isJSON, body, now)
	default:
		err = ErrNotOTLP
	}
	if err != nil {
		in.Dropped.Invalid++
	}
	return res, err
}

// allow says how many of n items the rate lets through (and takes them).
func (in *Intake) allow(n int) int {
	if n > api.TelemetryMaxItemsPerReq {
		in.Dropped.Items += int64(n - api.TelemetryMaxItemsPerReq)
		n = api.TelemetryMaxItemsPerReq
	}
	ok := min(n, int(in.items.tokens))
	in.items.tokens -= float64(ok)
	in.Dropped.Items += int64(n - ok)
	return ok
}

// when checks a time (nanoseconds since 1970) against the arrival: a time more than the skew ahead, or more than
// the retention behind, is replaced by the arrival time, and flagged.
func (in *Intake) when(ns uint64, now time.Time) (uint64, bool) {
	t := time.Unix(0, int64(ns))
	if ns == 0 || ns > math.MaxInt64 || t.Sub(now) > api.LogSkew || now.Sub(t) > api.LogDefaultRetention {
		in.Dropped.Skewed++
		return uint64(now.UnixNano()), true
	}
	return ns, false
}

func hexID(b []byte, n int) string {
	if len(b) != n {
		return ""
	}
	for _, c := range b {
		if c != 0 {
			return hex.EncodeToString(b)
		}
	}
	return ""
}

// ---- logs ----

var otlpSeverities = [...]api.LogSeverity{
	0: "", 1: api.LogDebug, 2: api.LogDebug, 3: api.LogDebug, 4: api.LogDebug, 5: api.LogDebug, 6: api.LogDebug, 7: api.LogDebug, 8: api.LogDebug,
	9: api.LogInfo, 10: api.LogInfo, 11: api.LogNotice, 12: api.LogNotice,
	13: api.LogWarning, 14: api.LogWarning, 15: api.LogWarning, 16: api.LogWarning,
	17: api.LogErr, 18: api.LogErr, 19: api.LogErr, 20: api.LogErr,
	21: api.LogCrit, 22: api.LogCrit, 23: api.LogCrit, 24: api.LogCrit,
}

func severityOf(num int32, text string) api.LogSeverity {
	if num > 0 && int(num) < len(otlpSeverities) {
		return otlpSeverities[num]
	}
	for _, s := range api.LogSeverities {
		if string(s) == text {
			return s
		}
	}
	switch text {
	case "WARN", "WARNING", "warn":
		return api.LogWarning
	case "ERROR", "error":
		return api.LogErr
	case "INFO":
		return api.LogInfo
	case "DEBUG", "TRACE":
		return api.LogDebug
	case "FATAL", "fatal":
		return api.LogCrit
	}
	return ""
}

func (in *Intake) takeLogs(res *Result, isJSON bool, body []byte, now time.Time) error {
	var rls []*logsv1.ResourceLogs
	bad, err := decodeResources(Logs, isJSON, body, func() proto.Message { return &logsv1.ResourceLogs{} },
		func(m proto.Message) { rls = append(rls, m.(*logsv1.ResourceLogs)) })
	if err != nil {
		return err
	}
	in.Dropped.Invalid += int64(bad)
	n := 0
	for _, rl := range rls {
		for _, sl := range rl.ScopeLogs {
			n += len(sl.LogRecords)
		}
	}
	budget := in.allow(n)
	for _, rl := range rls {
		var svc, inst string
		var rd api.TelemetryDropped
		if rl.Resource != nil {
			svc = cut(attrValue(rl.Resource.Attributes, "service.name"), api.LogMaxUnit)
			inst = cut(attrValue(rl.Resource.Attributes, "service.instance.id"), api.TelemetryMaxAttrValue)
		}
		for _, sl := range rl.ScopeLogs {
			ident := ""
			if sl.Scope != nil {
				ident = cut(sl.Scope.Name, api.LogMaxUnit)
			}
			for _, lr := range sl.LogRecords {
				if budget == 0 {
					break
				}
				budget--
				res.Logs = append(res.Logs, in.logRecord(lr, svc, inst, ident, now, &rd))
			}
		}
		in.Dropped.Attributes += rd.Attributes
	}
	res.Items = len(res.Logs)
	in.Totals.Logs += int64(res.Items)
	return nil
}

func (in *Intake) logRecord(lr *logsv1.LogRecord, svc, inst, ident string, now time.Time, d *api.TelemetryDropped) api.LogRecord {
	r := api.LogRecord{Kind: api.LogKindEntry, Source: api.LogFromOTLP, ReceivedAt: now, Time: now,
		Unit: scrub(svc), Identifier: scrub(ident), Severity: severityOf(int32(lr.SeverityNumber), lr.SeverityText)}
	ns := lr.TimeUnixNano
	if ns == 0 {
		ns = lr.ObservedTimeUnixNano
	}
	if ns != 0 {
		t := time.Unix(0, int64(min(ns, math.MaxInt64)))
		r.Time = t
		if diff := t.Sub(now); diff > api.LogSkew || diff < -api.LogSkew {
			r.TimeSkewed = true
			in.Dropped.Skewed++
		}
	}
	msg := cut(anyString(lr.Body, api.LogMaxMessage*4), api.LogMaxMessage*4)
	if len(msg) > api.LogMaxMessage {
		msg = cut(msg, api.LogMaxMessage)
		r.Truncated = true
	}
	r.Message = msg
	r.Control = logtext.Count(msg)
	r.TraceID = hexID(lr.TraceId, 16)
	r.SpanID = hexID(lr.SpanId, 8)
	kvs := attrs(lr.Attributes, api.LogMaxFields, d)
	for _, kv := range kvs {
		if kv.Key == "process.pid" {
			if v, ok := kv.Value.Value.(*commonv1.AnyValue_IntValue); ok && v.IntValue > 0 && v.IntValue < 1<<31 {
				r.PID = int(v.IntValue)
				continue
			}
		}
		if r.Fields == nil {
			r.Fields = map[string]string{}
		}
		r.Fields[scrub(kv.Key)] = scrub(anyString(kv.Value, api.LogMaxFieldValue))
	}
	if inst != "" && len(r.Fields) < api.LogMaxFields {
		if r.Fields == nil {
			r.Fields = map[string]string{}
		}
		if _, ok := r.Fields["service.instance.id"]; !ok {
			r.Fields["service.instance.id"] = scrub(cut(inst, api.LogMaxFieldValue))
		}
	}
	return r
}

// scrub makes a unit, an identifier, a field name or a value plain: control characters become "?".
func scrub(s string) string {
	if logtext.Count(s) == 0 {
		return s
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if logtext.Hidden(r) {
			r = '?'
		}
		out = append(out, r)
	}
	return string(out)
}

// ---- traces ----

func (in *Intake) takeTraces(res *Result, isJSON bool, body []byte, now time.Time) error {
	var rss []*tracev1.ResourceSpans
	bad, err := decodeResources(Traces, isJSON, body, func() proto.Message { return &tracev1.ResourceSpans{} },
		func(m proto.Message) { rss = append(rss, m.(*tracev1.ResourceSpans)) })
	if err != nil {
		return err
	}
	in.Dropped.Invalid += int64(bad)
	n := 0
	for _, rs := range rss {
		for _, ss := range rs.ScopeSpans {
			n += len(ss.Spans)
		}
	}
	budget := in.allow(n)
	var parts [][]byte
	for _, rs := range rss {
		out := &tracev1.ResourceSpans{Resource: in.resource(rs.Resource, &in.Dropped)}
		for _, ss := range rs.ScopeSpans {
			o := &tracev1.ScopeSpans{Scope: scope(ss.Scope)}
			for _, sp := range ss.Spans {
				if budget == 0 {
					break
				}
				budget--
				if s := in.span(sp, now); s != nil {
					o.Spans = append(o.Spans, s)
					res.Items++
				}
			}
			if len(o.Spans) > 0 {
				out.ScopeSpans = append(out.ScopeSpans, o)
			}
		}
		if len(out.ScopeSpans) > 0 {
			b, err := proto.Marshal(out)
			if err == nil {
				parts = append(parts, b)
			}
		}
	}
	if len(parts) > 0 {
		res.Data = wrap(parts)
	}
	in.Totals.Spans += int64(res.Items)
	return nil
}

func validID(b []byte, n int) bool { return hexID(b, n) != "" }

func (in *Intake) span(sp *tracev1.Span, now time.Time) *tracev1.Span {
	if sp == nil || !validID(sp.TraceId, 16) || !validID(sp.SpanId, 8) || (len(sp.ParentSpanId) != 0 && !validID(sp.ParentSpanId, 8)) || sp.StartTimeUnixNano == 0 {
		in.Dropped.Invalid++
		return nil
	}
	o := &tracev1.Span{TraceId: sp.TraceId, SpanId: sp.SpanId, ParentSpanId: sp.ParentSpanId,
		Name: cut(sp.Name, api.TelemetryMaxName), Flags: 0}
	if sp.Kind >= 0 && sp.Kind <= tracev1.Span_SPAN_KIND_CONSUMER {
		o.Kind = sp.Kind
	}
	start, end := sp.StartTimeUnixNano, sp.EndTimeUnixNano
	if end < start {
		end = start
	}
	dur := end - start
	skewed := false
	if s, sk := in.when(start, now); sk {
		start, end, skewed = s, s+min(dur, uint64(api.LogDefaultRetention)), true
	}
	o.StartTimeUnixNano, o.EndTimeUnixNano = start, end
	var d api.TelemetryDropped
	o.Attributes = attrs(sp.Attributes, api.TelemetryMaxAttributes, &d)
	if skewed {
		o.Attributes = append(o.Attributes, strAttr(api.TelemetryAttrSkewed, "true"), strAttr(api.TelemetryAttrOrigTime, strconv.FormatUint(sp.StartTimeUnixNano, 10)))
	}
	for i, ev := range sp.Events {
		if ev == nil {
			continue
		}
		if i >= api.TelemetryMaxEvents {
			d.Items += int64(len(sp.Events) - i)
			break
		}
		t := ev.TimeUnixNano
		if t == 0 || t < start || t > end+uint64(time.Hour) {
			t = start
		}
		o.Events = append(o.Events, &tracev1.Span_Event{TimeUnixNano: t, Name: cut(ev.Name, api.TelemetryMaxName), Attributes: attrs(ev.Attributes, 8, &d)})
	}
	for i, l := range sp.Links {
		if l == nil || !validID(l.TraceId, 16) || !validID(l.SpanId, 8) {
			continue
		}
		if i >= api.TelemetryMaxEvents {
			d.Items += int64(len(sp.Links) - i)
			break
		}
		o.Links = append(o.Links, &tracev1.Span_Link{TraceId: l.TraceId, SpanId: l.SpanId, Attributes: attrs(l.Attributes, 8, &d)})
	}
	if sp.Status != nil && sp.Status.Code >= 0 && sp.Status.Code <= tracev1.Status_STATUS_CODE_ERROR {
		o.Status = &tracev1.Status{Code: sp.Status.Code, Message: cut(sp.Status.Message, api.TelemetryMaxName)}
	}
	in.Dropped.Attributes += d.Attributes
	in.Dropped.Items += d.Items
	return o
}

// ---- metrics ----

func (in *Intake) takeMetrics(res *Result, isJSON bool, body []byte, now time.Time) error {
	var rms []*metricsv1.ResourceMetrics
	bad, err := decodeResources(Metrics, isJSON, body, func() proto.Message { return &metricsv1.ResourceMetrics{} },
		func(m proto.Message) { rms = append(rms, m.(*metricsv1.ResourceMetrics)) })
	if err != nil {
		return err
	}
	in.Dropped.Invalid += int64(bad)
	n := 0
	for _, rm := range rms {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				n += pointCount(m)
			}
		}
	}
	budget := in.allow(n)
	var parts [][]byte
	for _, rm := range rms {
		resource := in.resource(rm.Resource, &in.Dropped)
		out := &metricsv1.ResourceMetrics{Resource: resource}
		for _, sm := range rm.ScopeMetrics {
			o := &metricsv1.ScopeMetrics{Scope: scope(sm.Scope)}
			for _, m := range sm.Metrics {
				if m == nil || m.Name == "" || budget <= 0 {
					if m != nil && m.Name == "" {
						in.Dropped.Invalid++
					}
					continue
				}
				if nm, used := in.metric(m, resource.Attributes, now, &budget); nm != nil {
					o.Metrics = append(o.Metrics, nm)
					res.Items += used
				}
			}
			if len(o.Metrics) > 0 {
				out.ScopeMetrics = append(out.ScopeMetrics, o)
			}
		}
		if len(out.ScopeMetrics) > 0 {
			if b, err := proto.Marshal(out); err == nil {
				parts = append(parts, b)
			}
		}
	}
	if len(parts) > 0 {
		res.Data = wrap(parts)
	}
	in.Totals.Points += int64(res.Items)
	return nil
}

func pointCount(m *metricsv1.Metric) int {
	if m == nil {
		return 0
	}
	switch d := m.Data.(type) {
	case *metricsv1.Metric_Gauge:
		return len(d.Gauge.GetDataPoints())
	case *metricsv1.Metric_Sum:
		return len(d.Sum.GetDataPoints())
	case *metricsv1.Metric_Histogram:
		return len(d.Histogram.GetDataPoints())
	case *metricsv1.Metric_ExponentialHistogram:
		return len(d.ExponentialHistogram.GetDataPoints())
	case *metricsv1.Metric_Summary:
		return len(d.Summary.GetDataPoints())
	}
	return 0
}

// seriesOK says whether a point of a series may be kept: a series seen before always, a new one while the machine
// has fewer than TelemetryMaxSeries.
func (in *Intake) seriesOK(name string, res, pt []*commonv1.KeyValue) bool {
	k := seriesKey(name, res, pt)
	if _, ok := in.series[k]; ok {
		return true
	}
	if len(in.series) >= api.TelemetryMaxSeries {
		in.Dropped.Series++
		return false
	}
	in.series[k] = struct{}{}
	return true
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// point checks what every kind of point has: its attributes, series and time. It returns the new attributes and
// time, and false when the point is not kept.
func (in *Intake) point(name string, res, attrsIn []*commonv1.KeyValue, start, t uint64, now time.Time, budget *int) ([]*commonv1.KeyValue, uint64, uint64, bool) {
	if *budget <= 0 {
		return nil, 0, 0, false
	}
	*budget--
	a := attrs(attrsIn, api.TelemetryMaxAttributes, &in.Dropped)
	if !in.seriesOK(name, res, a) {
		return nil, 0, 0, false
	}
	nt, skewed := in.when(t, now)
	if skewed {
		a = append(a, strAttr(api.TelemetryAttrSkewed, "true"))
	}
	if start != 0 && (start > nt || skewed) {
		start = 0
	}
	return a, start, nt, true
}

func (in *Intake) metric(m *metricsv1.Metric, res []*commonv1.KeyValue, now time.Time, budget *int) (*metricsv1.Metric, int) {
	name := cut(m.Name, api.TelemetryMaxName)
	o := &metricsv1.Metric{Name: name, Unit: cut(m.Unit, 64)}
	used := 0
	switch d := m.Data.(type) {
	case *metricsv1.Metric_Gauge:
		g := &metricsv1.Gauge{}
		for _, p := range d.Gauge.GetDataPoints() {
			if np := in.numberPoint(name, res, p, now, budget); np != nil {
				g.DataPoints = append(g.DataPoints, np)
				used++
			}
		}
		o.Data = &metricsv1.Metric_Gauge{Gauge: g}
	case *metricsv1.Metric_Sum:
		s := &metricsv1.Sum{AggregationTemporality: d.Sum.GetAggregationTemporality(), IsMonotonic: d.Sum.GetIsMonotonic()}
		for _, p := range d.Sum.GetDataPoints() {
			if np := in.numberPoint(name, res, p, now, budget); np != nil {
				s.DataPoints = append(s.DataPoints, np)
				used++
			}
		}
		o.Data = &metricsv1.Metric_Sum{Sum: s}
	case *metricsv1.Metric_Histogram:
		h := &metricsv1.Histogram{AggregationTemporality: d.Histogram.GetAggregationTemporality()}
		for _, p := range d.Histogram.GetDataPoints() {
			if len(p.BucketCounts) > api.TelemetryMaxBuckets || len(p.ExplicitBounds) > api.TelemetryMaxBuckets {
				in.Dropped.Invalid++
				*budget--
				continue
			}
			a, st, t, ok := in.point(name, res, p.Attributes, p.StartTimeUnixNano, p.TimeUnixNano, now, budget)
			if !ok {
				continue
			}
			np := &metricsv1.HistogramDataPoint{Attributes: a, StartTimeUnixNano: st, TimeUnixNano: t, Count: p.Count,
				BucketCounts: p.BucketCounts, ExplicitBounds: p.ExplicitBounds}
			if p.Sum != nil && finite(*p.Sum) {
				np.Sum = p.Sum
			}
			if p.Min != nil && finite(*p.Min) {
				np.Min = p.Min
			}
			if p.Max != nil && finite(*p.Max) {
				np.Max = p.Max
			}
			h.DataPoints = append(h.DataPoints, np)
			used++
		}
		o.Data = &metricsv1.Metric_Histogram{Histogram: h}
	case *metricsv1.Metric_ExponentialHistogram:
		h := &metricsv1.ExponentialHistogram{AggregationTemporality: d.ExponentialHistogram.GetAggregationTemporality()}
		for _, p := range d.ExponentialHistogram.GetDataPoints() {
			if len(p.GetPositive().GetBucketCounts()) > api.TelemetryMaxBuckets || len(p.GetNegative().GetBucketCounts()) > api.TelemetryMaxBuckets {
				in.Dropped.Invalid++
				*budget--
				continue
			}
			a, st, t, ok := in.point(name, res, p.Attributes, p.StartTimeUnixNano, p.TimeUnixNano, now, budget)
			if !ok {
				continue
			}
			np := &metricsv1.ExponentialHistogramDataPoint{Attributes: a, StartTimeUnixNano: st, TimeUnixNano: t, Count: p.Count,
				Scale: p.Scale, ZeroCount: p.ZeroCount, Positive: p.Positive, Negative: p.Negative, ZeroThreshold: p.ZeroThreshold}
			if p.Sum != nil && finite(*p.Sum) {
				np.Sum = p.Sum
			}
			if p.Min != nil && finite(*p.Min) {
				np.Min = p.Min
			}
			if p.Max != nil && finite(*p.Max) {
				np.Max = p.Max
			}
			h.DataPoints = append(h.DataPoints, np)
			used++
		}
		o.Data = &metricsv1.Metric_ExponentialHistogram{ExponentialHistogram: h}
	case *metricsv1.Metric_Summary:
		s := &metricsv1.Summary{}
		for _, p := range d.Summary.GetDataPoints() {
			if len(p.QuantileValues) > 64 {
				in.Dropped.Invalid++
				*budget--
				continue
			}
			a, st, t, ok := in.point(name, res, p.Attributes, p.StartTimeUnixNano, p.TimeUnixNano, now, budget)
			if !ok {
				continue
			}
			np := &metricsv1.SummaryDataPoint{Attributes: a, StartTimeUnixNano: st, TimeUnixNano: t, Count: p.Count}
			if finite(p.Sum) {
				np.Sum = p.Sum
			}
			for _, q := range p.QuantileValues {
				if q != nil && finite(q.Value) && finite(q.Quantile) {
					np.QuantileValues = append(np.QuantileValues, q)
				}
			}
			s.DataPoints = append(s.DataPoints, np)
			used++
		}
		o.Data = &metricsv1.Metric_Summary{Summary: s}
	default:
		in.Dropped.Invalid++
		return nil, 0
	}
	if used == 0 {
		return nil, 0
	}
	return o, used
}

func (in *Intake) numberPoint(name string, res []*commonv1.KeyValue, p *metricsv1.NumberDataPoint, now time.Time, budget *int) *metricsv1.NumberDataPoint {
	if p == nil {
		return nil
	}
	if d, ok := p.Value.(*metricsv1.NumberDataPoint_AsDouble); ok && !finite(d.AsDouble) {
		in.Dropped.Invalid++
		*budget--
		return nil
	}
	a, st, t, ok := in.point(name, res, p.Attributes, p.StartTimeUnixNano, p.TimeUnixNano, now, budget)
	if !ok {
		return nil
	}
	return &metricsv1.NumberDataPoint{Attributes: a, StartTimeUnixNano: st, TimeUnixNano: t, Value: p.Value}
}

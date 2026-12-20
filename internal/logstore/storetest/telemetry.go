package storetest

import (
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/otlpintake"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resv1 "go.opentelemetry.io/proto/otlp/resource/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func sv(s string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: s}}
}
func kv(k, v string) *commonv1.KeyValue { return &commonv1.KeyValue{Key: k, Value: sv(v)} }

func resource(service string) *resv1.Resource {
	return &resv1.Resource{Attributes: []*commonv1.KeyValue{kv("service.name", service), kv(api.TelemetryAttrMachine, "m1"), kv(api.TelemetryAttrEnvironment, "e")}}
}

func wrapMsgs(msgs ...proto.Message) []byte {
	var out []byte
	for _, m := range msgs {
		b, _ := proto.Marshal(m)
		out = append(out, 0x0a)
		for n := uint64(len(b)); ; n >>= 7 {
			if n < 0x80 {
				out = append(out, byte(n))
				break
			}
			out = append(out, byte(n)|0x80)
		}
		out = append(out, b...)
	}
	return out
}

func tid(b byte) []byte { x := make([]byte, 16); x[0] = b; return x }
func sid(b byte) []byte { return []byte{b, 1, 1, 1, 1, 1, 1, 1} }

// RunTelemetry is the conformance suite of logstore.Telemetry. The now of the store's clock must be near the real time
// (a store keeps by time).
func RunTelemetry(t *testing.T, newStore New) {
	open := func(t *testing.T) logstore.Telemetry {
		s := newStore(t, logstore.Options{})
		t.Cleanup(func() { _ = s.Close() })
		tel, ok := s.(logstore.Telemetry)
		if !ok {
			t.Fatal("the store has no Telemetry")
		}
		return tel
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ns := func(d time.Duration) uint64 { return uint64(now.Add(d).UnixNano()) }

	t.Run("traces", func(t *testing.T) {
		tel := open(t)
		slow := &tracev1.ResourceSpans{Resource: resource("shop"), ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{
			{TraceId: tid(1), SpanId: sid(1), Name: "GET /checkout", Kind: tracev1.Span_SPAN_KIND_SERVER, StartTimeUnixNano: ns(-time.Minute), EndTimeUnixNano: ns(-time.Minute + 2*time.Second),
				Attributes: []*commonv1.KeyValue{kv("http.method", "GET")}},
			{TraceId: tid(1), SpanId: sid(2), ParentSpanId: sid(1), Name: "db query", StartTimeUnixNano: ns(-time.Minute + 100*time.Millisecond), EndTimeUnixNano: ns(-time.Minute + time.Second),
				Status: &tracev1.Status{Code: tracev1.Status_STATUS_CODE_ERROR, Message: "timeout"}},
		}}}}
		fast := &tracev1.ResourceSpans{Resource: resource("auth"), ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{
			{TraceId: tid(2), SpanId: sid(3), Name: "POST /login", StartTimeUnixNano: ns(-10 * time.Second), EndTimeUnixNano: ns(-10*time.Second + 5*time.Millisecond)},
		}}}}
		if err := tel.IngestTelemetry(ctx, k1, 'T', wrapMsgs(slow)); err != nil {
			t.Fatal(err)
		}
		if err := tel.IngestTelemetry(ctx, k1, 'T', wrapMsgs(fast)); err != nil {
			t.Fatal(err)
		}
		flush(tel)
		page, err := tel.SearchTraces(ctx, k1, logstore.TraceQuery{})
		if err != nil || len(page.Traces) != 2 {
			t.Fatalf("%+v %v", page, err)
		}
		if p := page.Traces; p[0].TraceID != hex16(2) || p[1].TraceID != hex16(1) { // newest first
			t.Fatalf("the order: %+v", p)
		}
		sl := page.Traces[1]
		if sl.RootName != "GET /checkout" || sl.Service != "shop" || sl.Spans != 2 || sl.Errors != 1 || sl.DurationNs != int64(2*time.Second) {
			t.Fatalf("%+v", sl)
		}
		for name, q := range map[string]logstore.TraceQuery{
			"service": {Service: "auth"}, "name": {Name: "LOGIN"}, "child name": {Name: "DB"}, "errors": {Errors: true}, "duration": {MinDuration: time.Second},
		} {
			p, err := tel.SearchTraces(ctx, k1, q)
			want := 1
			if err != nil || len(p.Traces) != want {
				t.Errorf("%s: %+v %v", name, p, err)
			}
		}
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{Service: "nope"}); len(p.Traces) != 0 {
			t.Errorf("%+v", p)
		}
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{Since: now.Add(-30 * time.Second)}); len(p.Traces) != 1 || p.Traces[0].TraceID != hex16(2) {
			t.Errorf("since: %+v", p)
		}
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{Until: now.Add(-30 * time.Second)}); len(p.Traces) != 1 || p.Traces[0].TraceID != hex16(1) {
			t.Errorf("until: %+v", p)
		}
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{Limit: 1}); len(p.Traces) != 1 || !p.Truncated {
			t.Errorf("limit: %+v", p)
		}
		tr, err := tel.GetTrace(ctx, k1, hex16(1))
		if err != nil || len(tr.Spans) != 2 {
			t.Fatalf("%+v %v", tr, err)
		}
		root, child := tr.Spans[0], tr.Spans[1]
		if root.Name != "GET /checkout" || root.ParentSpanID != "" || root.Kind != "server" || root.Service != "shop" || root.Attributes["http.method"] != "GET" ||
			!root.Start.Equal(now.Add(-time.Minute)) || root.DurationNs != int64(2*time.Second) {
			t.Fatalf("%+v", root)
		}
		if child.ParentSpanID != root.SpanID || child.StatusCode != "ERROR" || child.StatusMessage != "timeout" {
			t.Fatalf("%+v", child)
		}
		if root.Resource[api.TelemetryAttrMachine] != "m1" {
			t.Fatalf("%+v", root.Resource)
		}
		if tr, err := tel.GetTrace(ctx, k1, hex16(9)); err != nil || len(tr.Spans) != 0 {
			t.Fatalf("an unknown trace: %+v %v", tr, err)
		}
		// another machine has nothing
		if p, err := tel.SearchTraces(ctx, k2, logstore.TraceQuery{}); err != nil || len(p.Traces) != 0 {
			t.Fatalf("%+v %v", p, err)
		}
		if tr, _ := tel.GetTrace(ctx, k2, hex16(1)); len(tr.Spans) != 0 {
			t.Fatal("the trace of another machine")
		}
	})

	t.Run("metrics", func(t *testing.T) {
		tel := open(t)
		pt := func(at time.Duration, v float64, labels ...*commonv1.KeyValue) *metricsv1.NumberDataPoint {
			return &metricsv1.NumberDataPoint{TimeUnixNano: ns(at), Attributes: labels, Value: &metricsv1.NumberDataPoint_AsDouble{AsDouble: v}}
		}
		rm := &metricsv1.ResourceMetrics{Resource: resource("shop"), ScopeMetrics: []*metricsv1.ScopeMetrics{{Metrics: []*metricsv1.Metric{
			{Name: "queue.depth", Unit: "1", Data: &metricsv1.Metric_Gauge{Gauge: &metricsv1.Gauge{DataPoints: []*metricsv1.NumberDataPoint{
				pt(-50*time.Second, 1, kv("queue", "a")), pt(-40*time.Second, 2, kv("queue", "a")), pt(-30*time.Second, 3, kv("queue", "a")), pt(-40*time.Second, 10, kv("queue", "b"))}}}},
			{Name: "requests", Unit: "{request}", Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{IsMonotonic: true, AggregationTemporality: 2, DataPoints: []*metricsv1.NumberDataPoint{
				{TimeUnixNano: ns(-20 * time.Second), Value: &metricsv1.NumberDataPoint_AsInt{AsInt: 7}}}}}},
			{Name: "latency", Unit: "s", Data: &metricsv1.Metric_Histogram{Histogram: &metricsv1.Histogram{AggregationTemporality: 2, DataPoints: []*metricsv1.HistogramDataPoint{
				{TimeUnixNano: ns(-20 * time.Second), Count: 4, Sum: ptr(2.0), BucketCounts: []uint64{1, 3}, ExplicitBounds: []float64{0.5}}}}}},
		}}}}
		if err := tel.IngestTelemetry(ctx, k1, 'M', wrapMsgs(rm)); err != nil {
			t.Fatal(err)
		}
		flush(tel)
		l, err := tel.ListMetrics(ctx, k1)
		if err != nil || len(l.Metrics) != 3 {
			t.Fatalf("%+v %v", l, err)
		}
		want := []api.AppMetricInfo{{Name: "latency", Kind: "histogram", Unit: "s", Series: 1}, {Name: "queue.depth", Kind: "gauge", Unit: "1", Series: 2}, {Name: "requests", Kind: "sum", Unit: "{request}", Series: 1}}
		for i, w := range want {
			if l.Metrics[i] != w {
				t.Errorf("metric %d: %+v, want %+v", i, l.Metrics[i], w)
			}
		}
		r, err := tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "queue.depth", Since: now.Add(-time.Minute), Until: now, Step: time.Second})
		if err != nil || r.Kind != "gauge" || r.Unit != "1" || len(r.Series) != 2 {
			t.Fatalf("%+v %v", r, err)
		}
		var a api.AppMetricSeries
		for _, s := range r.Series {
			if s.Labels["queue"] == "a" {
				a = s
			}
			if s.Labels["service.name"] != "shop" || s.Labels[api.TelemetryAttrMachine] != "" {
				t.Errorf("labels: %+v", s.Labels)
			}
		}
		if len(a.Points) != 3 || a.Points[0].Value != 1 || a.Points[2].Value != 3 || !a.Points[0].Time.Equal(now.Add(-50*time.Second)) {
			t.Fatalf("%+v", a)
		}
		// with a coarse step, the last point of each step
		r, _ = tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "queue.depth", Since: now.Add(-time.Minute), Until: now, Step: time.Hour, Labels: map[string]string{"queue": "a"}})
		if len(r.Series) != 1 || len(r.Series[0].Points) != 1 || r.Series[0].Points[0].Value != 3 {
			t.Fatalf("%+v", r)
		}
		// a window without points
		r, _ = tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "queue.depth", Since: now.Add(-10 * time.Second), Until: now, Step: time.Second})
		if len(r.Series) != 0 {
			t.Fatalf("%+v", r)
		}
		r, _ = tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "requests", Since: now.Add(-time.Minute), Until: now, Step: time.Second})
		if r.Kind != "sum" || len(r.Series) != 1 || r.Series[0].Points[0].Value != 7 {
			t.Fatalf("%+v", r)
		}
		r, _ = tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "latency", Since: now.Add(-time.Minute), Until: now, Step: time.Second})
		if r.Kind != "histogram" || len(r.Series) != 1 || r.Series[0].Points[0].Value != 0.5 || r.Series[0].Points[0].Count == nil || *r.Series[0].Points[0].Count != 4 {
			t.Fatalf("%+v", r)
		}
		if r, err := tel.QueryMetric(ctx, k1, logstore.MetricQuery{Name: "nope", Since: now.Add(-time.Minute), Until: now}); err != nil || len(r.Series) != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		if l, _ := tel.ListMetrics(ctx, k2); len(l.Metrics) != 0 {
			t.Fatalf("%+v", l)
		}
	})

	t.Run("deleting a machine deletes its traces and metrics", func(t *testing.T) {
		s := newStore(t, logstore.Options{})
		defer func() { _ = s.Close() }()
		tel := s.(logstore.Telemetry)
		sp := &tracev1.ResourceSpans{Resource: resource("shop"), ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{
			{TraceId: tid(1), SpanId: sid(1), Name: "x", StartTimeUnixNano: ns(-time.Second), EndTimeUnixNano: ns(0)}}}}}
		if err := tel.IngestTelemetry(ctx, k1, 'T', wrapMsgs(sp)); err != nil {
			t.Fatal(err)
		}
		flush(tel)
		if tr, _ := tel.GetTrace(ctx, k1, hex16(1)); len(tr.Spans) != 1 {
			t.Fatalf("%+v", tr)
		}
		if _, err := s.DeleteMachine(ctx, k1); err != nil {
			t.Fatal(err)
		}
		if tr, _ := tel.GetTrace(ctx, k1, hex16(1)); len(tr.Spans) != 0 {
			t.Fatalf("still there: %+v", tr)
		}
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{}); len(p.Traces) != 0 {
			t.Fatalf("still there: %+v", p)
		}
	})

	t.Run("what the intake builds is what a store takes", func(t *testing.T) {
		tel := open(t)
		in := otlpintake.New("e", "m1", time.Now)
		span := &tracev1.ResourceSpans{Resource: resource("shop"), ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{
			{TraceId: tid(5), SpanId: sid(5), Name: "from intake", StartTimeUnixNano: ns(-time.Second), EndTimeUnixNano: ns(0)}}}}}
		r, err := in.Take(otlpintake.Traces, false, wrapMsgs(span))
		if err != nil || r.Data == nil {
			t.Fatal(err)
		}
		if err := tel.IngestTelemetry(ctx, k1, 'T', r.Data); err != nil {
			t.Fatal(err)
		}
		flush(tel)
		if p, _ := tel.SearchTraces(ctx, k1, logstore.TraceQuery{Name: "from intake"}); len(p.Traces) != 1 {
			t.Fatalf("%+v", p)
		}
	})
}

func ptr[T any](v T) *T { return &v }

func hex16(b byte) string {
	const d = "0123456789abcdef"
	out := []byte("00000000000000000000000000000000")
	out[0], out[1] = d[b>>4], d[b&15]
	return string(out)
}

// flush lets a store that buffers make what it took readable (IMBH reads sealed data and the buffer, but a test
// should not depend on that); a store with a Flush method gets it called.
func flush(tel logstore.Telemetry) {
	if f, ok := tel.(interface{ FlushTelemetry() }); ok {
		f.FlushTelemetry()
	}
}

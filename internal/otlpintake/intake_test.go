package otlpintake

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resv1 "go.opentelemetry.io/proto/otlp/resource/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

var t0 = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func sv(s string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: s}}
}
func kv(k, v string) *commonv1.KeyValue { return &commonv1.KeyValue{Key: k, Value: sv(v)} }

func newIntake() *Intake { return New("env", "web", func() time.Time { return t0 }) }

func res(extra ...*commonv1.KeyValue) *resv1.Resource {
	return &resv1.Resource{Attributes: append([]*commonv1.KeyValue{kv("service.name", "shop")}, extra...)}
}

func traceID(b byte) []byte {
	out := make([]byte, 16)
	out[0] = b
	return out
}

func spanReq(spans ...*tracev1.Span) []byte {
	rs := &tracev1.ResourceSpans{Resource: res(), ScopeSpans: []*tracev1.ScopeSpans{{Scope: &commonv1.InstrumentationScope{Name: "lib"}, Spans: spans}}}
	b, _ := proto.Marshal(rs)
	return wrap([][]byte{b})
}

func span(id byte, name string) *tracev1.Span {
	return &tracev1.Span{TraceId: traceID(1), SpanId: []byte{id, 1, 1, 1, 1, 1, 1, 1}, Name: name,
		StartTimeUnixNano: uint64(t0.UnixNano()), EndTimeUnixNano: uint64(t0.Add(time.Millisecond).UnixNano())}
}

func decodeSpans(t *testing.T, data []byte) []*tracev1.ResourceSpans {
	t.Helper()
	parts, err := splitProto(data)
	if err != nil {
		t.Fatal(err)
	}
	var out []*tracev1.ResourceSpans
	for _, p := range parts {
		rs := &tracev1.ResourceSpans{}
		if err := proto.Unmarshal(p, rs); err != nil {
			t.Fatal(err)
		}
		out = append(out, rs)
	}
	return out
}

func TestTheMachineOnATraceIsTheDaemons(t *testing.T) {
	in := newIntake()
	// a guest that claims to be another machine, and sets the daemon's attributes itself
	rs := &tracev1.ResourceSpans{
		Resource:   res(kv(api.TelemetryAttrMachine, "other"), kv(api.TelemetryAttrEnvironment, "prod"), kv("wei.extra", "x"), kv("host.name", "db1")),
		ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{span(1, "GET /")}}},
	}
	b, _ := proto.Marshal(rs)
	r, err := in.Take(Traces, false, wrap([][]byte{b}))
	if err != nil || r.Items != 1 {
		t.Fatal(r.Items, err)
	}
	got := decodeSpans(t, r.Data)
	if len(got) != 1 {
		t.Fatal(len(got))
	}
	var m, e, extra, host int
	for _, a := range got[0].Resource.Attributes {
		switch a.Key {
		case api.TelemetryAttrMachine:
			m++
			if a.Value.GetStringValue() != "web" {
				t.Fatalf("machine %q", a.Value.GetStringValue())
			}
		case api.TelemetryAttrEnvironment:
			e++
			if a.Value.GetStringValue() != "env" {
				t.Fatalf("environment %q", a.Value.GetStringValue())
			}
		case "wei.extra":
			extra++
		case "host.name":
			host++ // the guest's claim stays as data
		}
	}
	if m != 1 || e != 1 || extra != 0 || host != 1 {
		t.Fatalf("m=%d e=%d extra=%d host=%d", m, e, extra, host)
	}
	if _, d, _ := in.Snapshot(); d.Attributes != 3 {
		t.Fatalf("%+v", d)
	}
}

func TestSpansThatAreNotValidAreCounted(t *testing.T) {
	in := newIntake()
	bad1 := span(1, "a")
	bad1.TraceId = make([]byte, 16) // all zero
	bad2 := span(2, "b")
	bad2.SpanId = []byte{1, 2}
	bad3 := span(3, "c")
	bad3.ParentSpanId = []byte{1}
	bad4 := span(4, "d")
	bad4.StartTimeUnixNano = 0
	ok := span(5, "e")
	r, err := in.Take(Traces, false, spanReq(bad1, bad2, bad3, bad4, ok))
	if err != nil || r.Items != 1 {
		t.Fatal(r.Items, err)
	}
	if _, d, _ := in.Snapshot(); d.Invalid != 4 {
		t.Fatalf("%+v", d)
	}
}

func TestSpanLimits(t *testing.T) {
	in := newIntake()
	s := span(1, strings.Repeat("n", 1000))
	for i := 0; i < 100; i++ {
		s.Attributes = append(s.Attributes, kv(fmt.Sprintf("k%d", i), strings.Repeat("v", 5000)))
		s.Events = append(s.Events, &tracev1.Span_Event{Name: "ev", TimeUnixNano: s.StartTimeUnixNano})
		s.Links = append(s.Links, &tracev1.Span_Link{TraceId: traceID(2), SpanId: []byte{9, 9, 9, 9, 9, 9, 9, 9}})
	}
	s.EndTimeUnixNano = s.StartTimeUnixNano - 5 // ends before it starts
	r, _ := in.Take(Traces, false, spanReq(s))
	o := decodeSpans(t, r.Data)[0].ScopeSpans[0].Spans[0]
	if len(o.Name) != api.TelemetryMaxName || len(o.Attributes) != api.TelemetryMaxAttributes || len(o.Events) != api.TelemetryMaxEvents || len(o.Links) != api.TelemetryMaxEvents {
		t.Fatalf("%d %d %d %d", len(o.Name), len(o.Attributes), len(o.Events), len(o.Links))
	}
	for _, a := range o.Attributes {
		if len(a.Value.GetStringValue()) != api.TelemetryMaxAttrValue {
			t.Fatalf("value of %d bytes", len(a.Value.GetStringValue()))
		}
	}
	if o.EndTimeUnixNano != o.StartTimeUnixNano {
		t.Fatal("end before start")
	}
	if _, d, _ := in.Snapshot(); d.Attributes != 68 || d.Items < 136 {
		t.Fatalf("%+v", d)
	}
}

func TestFarTimesGetTheArrivalTimeAndAreFlagged(t *testing.T) {
	in := newIntake()
	future := span(1, "future")
	future.StartTimeUnixNano = uint64(t0.Add(48 * time.Hour).UnixNano())
	future.EndTimeUnixNano = future.StartTimeUnixNano + 1000
	past := span(2, "past")
	past.StartTimeUnixNano = uint64(t0.Add(-30 * 24 * time.Hour).UnixNano())
	past.EndTimeUnixNano = past.StartTimeUnixNano + 5000
	r, _ := in.Take(Traces, false, spanReq(future, past, span(3, "fine")))
	spans := decodeSpans(t, r.Data)[0].ScopeSpans[0].Spans
	if len(spans) != 3 {
		t.Fatal(len(spans))
	}
	for _, s := range spans[:2] {
		if s.StartTimeUnixNano != uint64(t0.UnixNano()) || attrValue(s.Attributes, api.TelemetryAttrSkewed) != "true" || attrValue(s.Attributes, api.TelemetryAttrOrigTime) == "" {
			t.Fatalf("%s: %+v", s.Name, s)
		}
	}
	if spans[1].EndTimeUnixNano-spans[1].StartTimeUnixNano != 5000 {
		t.Fatal("the duration is kept")
	}
	if attrValue(spans[2].Attributes, api.TelemetryAttrSkewed) != "" {
		t.Fatal("a span in time is not flagged")
	}
	if _, d, _ := in.Snapshot(); d.Skewed != 2 {
		t.Fatalf("%+v", d)
	}
}

func TestTheRateLimitsTheItemsOfABurst(t *testing.T) {
	in := newIntake()
	var spans []*tracev1.Span
	for i := 0; i < 9000; i++ {
		s := span(byte(i), "s")
		spans = append(spans, s)
	}
	total := 0
	for round := 0; round < 3; round++ {
		r, err := in.Take(Traces, false, spanReq(spans...))
		if err != nil {
			t.Fatal(err)
		}
		total += r.Items
	}
	want := int(api.TelemetryItemsBurst * Slack)
	if total != want {
		t.Fatalf("took %d spans of 27000 at once, the burst is %d", total, want)
	}
	if _, d, _ := in.Snapshot(); d.Items != int64(27000-want) {
		t.Fatalf("%+v", d)
	}
	// and it fills again
	in.now = func() time.Time { return t0.Add(time.Minute) }
	if r, _ := in.Take(Traces, false, spanReq(span(1, "x"))); r.Items != 1 {
		t.Fatal("no refill")
	}
}

func TestTheBytesLimit(t *testing.T) {
	in := newIntake()
	big := make([]byte, api.TelemetryMaxBody+1)
	r, err := in.Take(Traces, false, big)
	if err != nil || r.Data != nil {
		t.Fatal(err)
	}
	if _, d, _ := in.Snapshot(); d.Items != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestABodyThatIsNotOTLPIsRefused(t *testing.T) {
	in := newIntake()
	for _, b := range [][]byte{{0xff, 0xff, 0xff}, []byte("{not json")} {
		if _, err := in.Take(Traces, b[0] == '{', b); err == nil {
			t.Errorf("%q was taken", b)
		}
	}
	if _, d, _ := in.Snapshot(); d.Invalid != 2 {
		t.Fatalf("%+v", d)
	}
	if r, err := in.Take('X', false, nil); err == nil || r.Data != nil {
		t.Fatal("an unknown signal")
	}
}

func TestDeepValuesAreRefused(t *testing.T) {
	in := newIntake()
	v := sv("leaf")
	for i := 0; i < 200; i++ {
		v = &commonv1.AnyValue{Value: &commonv1.AnyValue_ArrayValue{ArrayValue: &commonv1.ArrayValue{Values: []*commonv1.AnyValue{v}}}}
	}
	s := span(1, "deep")
	s.Attributes = []*commonv1.KeyValue{{Key: "deep", Value: v}}
	r, _ := in.Take(Traces, false, spanReq(s))
	if r.Items != 0 {
		t.Fatal("a value 200 deep was taken")
	}
	if _, d, _ := in.Snapshot(); d.Invalid == 0 {
		t.Fatalf("%+v", d)
	}
}

func TestTracesInJSONWithHexIds(t *testing.T) {
	in := newIntake()
	body := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},
	 "scopeSpans":[{"scope":{"name":"lib"},"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174",
	 "parentSpanId":"eee19b7ec3c1b173","name":"GET /","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d",
	 "attributes":[{"key":"http.status","value":{"intValue":"200"}}],"status":{"code":1},
	 "links":[{"traceId":"5b8efff798038103d269b633813fc60d","spanId":"eee19b7ec3c1b175"}]}]}]}]}`, t0.UnixNano(), t0.Add(time.Second).UnixNano())
	r, err := in.Take(Traces, true, []byte(body))
	if err != nil || r.Items != 1 {
		t.Fatal(r.Items, err)
	}
	s := decodeSpans(t, r.Data)[0].ScopeSpans[0].Spans[0]
	if fmt.Sprintf("%x", s.TraceId) != "5b8efff798038103d269b633813fc60c" || fmt.Sprintf("%x", s.SpanId) != "eee19b7ec3c1b174" ||
		fmt.Sprintf("%x", s.ParentSpanId) != "eee19b7ec3c1b173" || s.Kind != tracev1.Span_SPAN_KIND_SERVER || len(s.Links) != 1 {
		t.Fatalf("%+v", s)
	}
	if s.Attributes[0].Value.GetIntValue() != 200 {
		t.Fatalf("%+v", s.Attributes)
	}
}

func TestEmptyRequestsAreFine(t *testing.T) {
	in := newIntake()
	for _, sig := range []byte{Logs, Traces, Metrics} {
		for _, js := range []bool{false, true} {
			body := []byte(nil)
			if js {
				body = []byte("{}")
			}
			r, err := in.Take(sig, js, body)
			if err != nil || r.Items != 0 || r.Data != nil || len(r.Logs) != 0 {
				t.Fatalf("%c json=%v: %+v %v", sig, js, r, err)
			}
		}
	}
}

// ---- logs ----

func logsReq(lrs ...*logsv1.LogRecord) []byte {
	rl := &logsv1.ResourceLogs{Resource: res(kv("service.instance.id", "i-1")), ScopeLogs: []*logsv1.ScopeLogs{{Scope: &commonv1.InstrumentationScope{Name: "mylogger"}, LogRecords: lrs}}}
	b, _ := proto.Marshal(rl)
	return wrap([][]byte{b})
}

func TestLogsBecomeRecordsOfTheMachinesLog(t *testing.T) {
	in := newIntake()
	lr := &logsv1.LogRecord{TimeUnixNano: uint64(t0.Add(-time.Second).UnixNano()), SeverityNumber: logsv1.SeverityNumber_SEVERITY_NUMBER_ERROR,
		Body: sv("it broke\x1b[31m"), TraceId: traceID(7), SpanId: []byte{1, 2, 3, 4, 5, 6, 7, 8},
		Attributes: []*commonv1.KeyValue{kv("http.route", "/x"), {Key: "process.pid", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: 42}}}}}
	r, err := in.Take(Logs, false, logsReq(lr))
	if err != nil || len(r.Logs) != 1 {
		t.Fatal(err, r)
	}
	g := r.Logs[0]
	if g.Source != api.LogFromOTLP || g.Kind != api.LogKindEntry || g.Severity != api.LogErr || g.Unit != "shop" || g.Identifier != "mylogger" ||
		g.PID != 42 || g.Control != 1 || !g.ReceivedAt.Equal(t0) || !g.Time.Equal(t0.Add(-time.Second)) || g.TimeSkewed ||
		g.TraceID != fmt.Sprintf("%x", traceID(7)) || g.SpanID != "0102030405060708" ||
		g.Fields["http.route"] != "/x" || g.Fields["service.instance.id"] != "i-1" || g.Message != "it broke\x1b[31m" {
		t.Fatalf("%+v", g)
	}
}

func TestLogLimits(t *testing.T) {
	in := newIntake()
	lr := &logsv1.LogRecord{Body: sv(strings.Repeat("x", 200<<10)), TimeUnixNano: uint64(t0.Add(time.Hour).UnixNano()), SeverityText: "WARN"}
	for i := 0; i < 40; i++ {
		lr.Attributes = append(lr.Attributes, kv(fmt.Sprintf("a%d", i), "v"))
	}
	r, _ := in.Take(Logs, false, logsReq(lr))
	g := r.Logs[0]
	if len(g.Message) != api.LogMaxMessage || !g.Truncated || len(g.Fields) > api.LogMaxFields || !g.TimeSkewed || g.Severity != api.LogWarning {
		t.Fatalf("%d %v %d %v %q", len(g.Message), g.Truncated, len(g.Fields), g.TimeSkewed, g.Severity)
	}
}

func TestLogsInJSON(t *testing.T) {
	in := newIntake()
	body := fmt.Sprintf(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},"scopeLogs":[{"logRecords":[
	 {"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"hello"},"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174"}]}]}]}`, t0.UnixNano())
	r, err := in.Take(Logs, true, []byte(body))
	if err != nil || len(r.Logs) != 1 || r.Logs[0].Message != "hello" || r.Logs[0].TraceID != "5b8efff798038103d269b633813fc60c" || r.Logs[0].Unit != "api" {
		t.Fatalf("%+v %v", r.Logs, err)
	}
}

// ---- metrics ----

func gauge(name string, v float64, attrs ...*commonv1.KeyValue) *metricsv1.Metric {
	return &metricsv1.Metric{Name: name, Unit: "1", Data: &metricsv1.Metric_Gauge{Gauge: &metricsv1.Gauge{DataPoints: []*metricsv1.NumberDataPoint{
		{TimeUnixNano: uint64(t0.UnixNano()), Attributes: attrs, Value: &metricsv1.NumberDataPoint_AsDouble{AsDouble: v}}}}}}
}

func metricsReq(ms ...*metricsv1.Metric) []byte {
	rm := &metricsv1.ResourceMetrics{Resource: res(), ScopeMetrics: []*metricsv1.ScopeMetrics{{Metrics: ms}}}
	b, _ := proto.Marshal(rm)
	return wrap([][]byte{b})
}

func TestMetricsPassAndNonFiniteValuesDoNot(t *testing.T) {
	in := newIntake()
	nan := gauge("m.nan", 0)
	nan.Data.(*metricsv1.Metric_Gauge).Gauge.DataPoints[0].Value = &metricsv1.NumberDataPoint_AsDouble{AsDouble: nan0()}
	r, err := in.Take(Metrics, false, metricsReq(gauge("app.requests", 3.5, kv("route", "/")), nan))
	if err != nil || r.Items != 1 {
		t.Fatal(r.Items, err)
	}
	parts, _ := splitProto(r.Data)
	rm := &metricsv1.ResourceMetrics{}
	if err := proto.Unmarshal(parts[0], rm); err != nil || len(rm.ScopeMetrics[0].Metrics) != 1 || rm.ScopeMetrics[0].Metrics[0].Name != "app.requests" {
		t.Fatalf("%v %+v", err, rm)
	}
	if _, d, _ := in.Snapshot(); d.Invalid != 1 {
		t.Fatalf("%+v", d)
	}
}

func nan0() float64 { var z float64; return z / z }

func TestTheNumberOfSeriesOfAMachineIsLimited(t *testing.T) {
	in := newIntake()
	kept := 0
	for i := 0; i < 5; i++ {
		var ms []*metricsv1.Metric
		for j := 0; j < 400; j++ {
			ms = append(ms, gauge("req", 1, kv("user", fmt.Sprintf("u%d-%d", i, j))))
		}
		r, _ := in.Take(Metrics, false, metricsReq(ms...))
		kept += r.Items
	}
	if kept != api.TelemetryMaxSeries || in.Series() != api.TelemetryMaxSeries {
		t.Fatalf("%d points of %d series", kept, in.Series())
	}
	if _, d, _ := in.Snapshot(); d.Series != 1000 {
		t.Fatalf("%+v", d)
	}
	// a point of a series it has goes on being taken
	in.now = func() time.Time { return t0.Add(time.Hour) }
	if r, _ := in.Take(Metrics, false, metricsReq(gauge("req", 2, kv("user", "u0-0")))); r.Items != 1 {
		t.Fatal("an old series was refused")
	}
}

func TestHistogramsWithTooManyBucketsAreDropped(t *testing.T) {
	in := newIntake()
	h := &metricsv1.Metric{Name: "lat", Data: &metricsv1.Metric_Histogram{Histogram: &metricsv1.Histogram{DataPoints: []*metricsv1.HistogramDataPoint{
		{TimeUnixNano: uint64(t0.UnixNano()), Count: 3, BucketCounts: make([]uint64, 1000), ExplicitBounds: make([]float64, 999)},
		{TimeUnixNano: uint64(t0.UnixNano()), Count: 3, BucketCounts: []uint64{1, 2}, ExplicitBounds: []float64{5}, Attributes: []*commonv1.KeyValue{kv("a", "b")}},
	}}}}
	r, _ := in.Take(Metrics, false, metricsReq(h))
	if r.Items != 1 {
		t.Fatal(r.Items)
	}
}

func TestMetricsInJSON(t *testing.T) {
	in := newIntake()
	body := fmt.Sprintf(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"temp","unit":"C","gauge":{"dataPoints":[{"timeUnixNano":"%d","asDouble":21.5,"attributes":[{"key":"room","value":{"stringValue":"a"}}]}]}}]}]}]}`, t0.UnixNano())
	r, err := in.Take(Metrics, true, []byte(body))
	if err != nil || r.Items != 1 {
		t.Fatal(r.Items, err)
	}
}

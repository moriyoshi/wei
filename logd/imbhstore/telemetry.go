package imbhstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Traces and metrics (step 3 of .agents/docs/design/observability.md): they go into the machine's own database,
// next to its logs, and so share its retention (days, and the disk limit the janitor keeps). The daemon has
// decoded, checked and rebuilt what arrives here; this only stores and reads.

const (
	opIngestTraces  = 2
	opIngestMetrics = 3
	// maxMetricRows is how many points one range query reads.
	maxMetricRows = 100000
)

var _ logstore.Telemetry = (*Store)(nil)

// IngestTelemetry implements logstore.Telemetry.
func (s *Store) IngestTelemetry(ctx context.Context, k logstore.Key, signal byte, data []byte) error {
	var op uint32
	switch signal {
	case 'T':
		op = opIngestTraces
	case 'M':
		op = opIngestMetrics
	default:
		return fmt.Errorf("telemetry signal %q is not a trace or a metric", signal)
	}
	if len(data) == 0 {
		return nil
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return logstore.ErrClosed
	}
	m, err := s.machine(k)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	m.users++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		m.users--
		s.mu.Unlock()
	}()
	m.wmu.Lock()
	defer m.wmu.Unlock()
	s.mu.Lock()
	eng := m.eng
	s.mu.Unlock()
	if eng == nil {
		return errors.New("the machine's data were deleted while it was written")
	}
	select {
	case s.ingest <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	out, err := eng.call(ctx, op, data)
	<-s.ingest
	if err != nil {
		return err
	}
	var rc struct {
		Accepted, Rejected int
		Durable            bool
	}
	_ = json.Unmarshal(out, &rc)
	if rc.Accepted == 0 && rc.Rejected > 0 {
		return fmt.Errorf("imbh refused %d items", rc.Rejected)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[k] != m || m.eng == nil {
		return errors.New("the machine's data were deleted while it was written")
	}
	cost := batchCostKiB + int(3*int64(len(data))/1024)
	m.pending += cost
	s.pendTotal += cost
	s.sealIfTooMany(m)
	return nil
}

// ---- reading ----

// telEngine pins the machine's database for a read; ok is false when the machine has none.
func (s *Store) telEngine(k logstore.Key) (m *mach, eng *engine, ok bool, err error) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil, nil, false, logstore.ErrClosed
	}
	m = s.m[k]
	s.mu.Unlock()
	if m == nil {
		return nil, nil, false, nil
	}
	eng, _, err = s.pin(m)
	if err != nil {
		return nil, nil, false, err
	}
	return m, eng, true, nil
}

func strOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}

func intOf(raw json.RawMessage) int64 {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		if i, err := n.Int64(); err == nil {
			return i
		}
		if f, err := n.Float64(); err == nil {
			return int64(f)
		}
	}
	return 0
}

func floatOf(raw json.RawMessage) float64 {
	var f float64
	_ = json.Unmarshal(raw, &f)
	return f
}

// attrsAny decodes a column that holds a JSON object as text, making every value a string.
func attrsAny(raw json.RawMessage) map[string]string {
	var s string
	if json.Unmarshal(raw, &s) != nil || s == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		switch x := v.(type) {
		case string:
			out[k] = x
		case nil:
		default:
			b, _ := json.Marshal(x)
			out[k] = string(b)
		}
	}
	return out
}

func nsTime(ns int64) time.Time { return time.Unix(0, ns).UTC() }

// SearchTraces implements logstore.Telemetry.
func (s *Store) SearchTraces(ctx context.Context, k logstore.Key, q logstore.TraceQuery) (api.TracePage, error) {
	page := api.TracePage{Traces: []api.TraceSummary{}}
	m, eng, ok, err := s.telEngine(k)
	if err != nil || !ok {
		return page, err
	}
	defer s.unpin(m)
	limit := q.Limit
	if limit <= 0 {
		limit = api.TelemetryDefaultTraceLimit
	}
	limit = min(limit, api.TelemetryMaxTraceLimit)
	var having []string
	if q.Service != "" || q.Name != "" {
		c := []string{"1=1"}
		if q.Service != "" {
			c = append(c, `service = `+lit(q.Service))
		}
		if q.Name != "" {
			c = append(c, `strpos(lower(name), lower(`+lit(q.Name)+`)) > 0`)
		}
		having = append(having, `sum(CASE WHEN `+strings.Join(c, " AND ")+` THEN 1 ELSE 0 END) > 0`)
	}
	if q.Errors {
		having = append(having, `sum(CASE WHEN status_code = 'ERROR' THEN 1 ELSE 0 END) > 0`)
	}
	if !q.Since.IsZero() {
		having = append(having, `min(CAST(start_time AS BIGINT)) >= `+strconv.FormatInt(q.Since.UnixNano(), 10))
	}
	if !q.Until.IsZero() {
		having = append(having, `min(CAST(start_time AS BIGINT)) < `+strconv.FormatInt(q.Until.UnixNano(), 10))
	}
	if q.MinDuration > 0 {
		having = append(having, `max(CAST(start_time AS BIGINT) + duration_ns) - min(CAST(start_time AS BIGINT)) >= `+strconv.FormatInt(q.MinDuration.Nanoseconds(), 10))
	}
	sql := `SELECT trace_id, count(*) AS n, min(CAST(start_time AS BIGINT)) AS s, max(CAST(start_time AS BIGINT) + duration_ns) AS e, ` +
		`sum(CASE WHEN status_code = 'ERROR' THEN 1 ELSE 0 END) AS errs, min(service) AS svc FROM spans GROUP BY trace_id`
	if len(having) > 0 {
		sql += ` HAVING ` + strings.Join(having, " AND ")
	}
	sql += ` ORDER BY s DESC, trace_id LIMIT ` + strconv.Itoa(limit+1)
	rows, _, err := eng.rows(ctx, sql, limit+1)
	if err != nil {
		return page, tableMissing(err)
	}
	if len(rows) > limit {
		rows, page.Truncated = rows[:limit], true
	}
	ids := make([]string, 0, len(rows))
	byID := map[string]int{}
	for _, r := range rows {
		id := strOf(r["trace_id"])
		st := intOf(r["s"])
		page.Traces = append(page.Traces, api.TraceSummary{TraceID: id, Start: nsTime(st), DurationNs: intOf(r["e"]) - st,
			Spans: int(intOf(r["n"])), Errors: int(intOf(r["errs"])), Service: strOf(r["svc"])})
		byID[id] = len(page.Traces) - 1
		if b := binLit(id); b != "" {
			ids = append(ids, b)
		}
	}
	if len(ids) > 0 { // the root spans name the traces
		rr, _, err := eng.rows(ctx, `SELECT trace_id, name, service, parent_span_id FROM spans WHERE (parent_span_id IS NULL OR parent_span_id = X'0000000000000000') AND trace_id IN (`+
			strings.Join(ids, ",")+`)`, limit*s.rootRows())
		if err == nil {
			for _, r := range rr { // earliest last, so that it wins
				if p := strOf(r["parent_span_id"]); strings.Trim(p, "0") != "" {
					continue // not a root
				}
				if i, ok := byID[strOf(r["trace_id"])]; ok {
					page.Traces[i].RootName = strOf(r["name"])
					if svc := strOf(r["service"]); svc != "" {
						page.Traces[i].Service = svc
					}
				}
			}
		}
	}
	return page, nil
}

// binLit is a trace id as the binary literal the spans table compares with (its ids are 16 bytes, not text); "" when id is
// not 32 hexadecimal digits.
func binLit(id string) string {
	if len(id) != 32 || strings.Trim(strings.ToLower(id), "0123456789abcdef") != "" {
		return "X'00000000000000000000000000000000'" // matches nothing real; keeps the query valid
	}
	return "X'" + strings.ToLower(id) + "'"
}

func (s *Store) rootRows() int { return 4 }

// tableMissing: a machine that never sent a trace has no spans table yet; that is an empty answer.
func tableMissing(err error) error {
	if err != nil && strings.Contains(err.Error(), "not found") {
		return nil
	}
	return err
}

// GetTrace implements logstore.Telemetry.
func (s *Store) GetTrace(ctx context.Context, k logstore.Key, id string) (api.Trace, error) {
	tr := api.Trace{TraceID: id, Spans: []api.Span{}}
	m, eng, ok, err := s.telEngine(k)
	if err != nil || !ok {
		return tr, err
	}
	defer s.unpin(m)
	n := api.TelemetryMaxSpansPerTrace
	rows, trunc, err := eng.rows(ctx, `SELECT * FROM spans WHERE trace_id = `+binLit(id)+` LIMIT `+strconv.Itoa(n+1), n+1)
	if err != nil {
		return tr, tableMissing(err)
	}
	if len(rows) > n || trunc {
		rows, tr.Truncated = rows[:min(len(rows), n)], true
	}
	sortSpans := func() {
		sort.SliceStable(tr.Spans, func(i, j int) bool {
			if !tr.Spans[i].Start.Equal(tr.Spans[j].Start) {
				return tr.Spans[i].Start.Before(tr.Spans[j].Start)
			}
			return tr.Spans[i].SpanID < tr.Spans[j].SpanID
		})
	}
	for _, r := range rows {
		sp := api.Span{TraceID: strOf(r["trace_id"]), SpanID: strOf(r["span_id"]), ParentSpanID: strOf(r["parent_span_id"]), Name: strOf(r["name"]),
			Kind: strings.ToLower(strOf(r["kind"])), Service: strOf(r["service"]), Start: parseTime(r["start_time"]), DurationNs: intOf(r["duration_ns"]),
			StatusCode: strOf(r["status_code"]), StatusMessage: strOf(r["status_message"]), Attributes: attrsAny(r["attributes"]), Resource: attrsAny(r["resource"])}
		if sp.Kind == "unspecified" {
			sp.Kind = ""
		}
		if sp.StatusCode == "UNSET" {
			sp.StatusCode = ""
		}
		if sp.Attributes[api.TelemetryAttrSkewed] == "true" {
			sp.TimeSkewed = true
		}
		sp.Events = decodeEvents(r["events"])
		tr.Spans = append(tr.Spans, sp)
	}
	sortSpans()
	return tr, nil
}

// decodeEvents reads the events column: a JSON array as text, each with a name, a time and attributes.
func decodeEvents(raw json.RawMessage) []api.SpanEvent {
	var s string
	if json.Unmarshal(raw, &s) != nil || s == "" {
		return nil
	}
	var evs []map[string]any
	if json.Unmarshal([]byte(s), &evs) != nil {
		return nil
	}
	var out []api.SpanEvent
	for _, e := range evs {
		ev := api.SpanEvent{}
		ev.Name, _ = e["name"].(string)
		for _, key := range []string{"time_unix_nano", "timeUnixNano", "time", "ts"} {
			switch v := e[key].(type) {
			case float64:
				ev.Time = nsTime(int64(v))
			case string:
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					ev.Time = nsTime(n)
				} else if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
					ev.Time = t.UTC()
				}
			}
			if !ev.Time.IsZero() {
				break
			}
		}
		if at, ok := e["attributes"].(map[string]any); ok && len(at) > 0 {
			ev.Attributes = map[string]string{}
			for k, v := range at {
				ev.Attributes[k] = fmt.Sprint(v)
			}
		}
		out = append(out, ev)
	}
	return out
}

// the metric tables, and what they are for the API
var metricTables = []struct{ table, kind string }{
	{"metrics_gauge", "gauge"}, {"metrics_sum", "sum"}, {"metrics_histogram", "histogram"},
	{"metrics_exp_histogram", "histogram"}, {"metrics_summary", "histogram"},
}

// ListMetrics implements logstore.Telemetry.
func (s *Store) ListMetrics(ctx context.Context, k logstore.Key) (api.AppMetricList, error) {
	out := api.AppMetricList{Metrics: []api.AppMetricInfo{}}
	m, eng, ok, err := s.telEngine(k)
	if err != nil || !ok {
		return out, err
	}
	defer s.unpin(m)
	for _, t := range metricTables {
		rows, _, err := eng.rows(ctx, `SELECT metric, min(unit) AS unit, count(DISTINCT concat(attributes, resource)) AS series FROM `+t.table+` GROUP BY metric ORDER BY metric LIMIT 5000`, 5000)
		if err != nil {
			if tableMissing(err) == nil {
				continue
			}
			return out, err
		}
		for _, r := range rows {
			out.Metrics = append(out.Metrics, api.AppMetricInfo{Name: strOf(r["metric"]), Kind: t.kind, Unit: strOf(r["unit"]), Series: int(intOf(r["series"]))})
		}
	}
	sort.SliceStable(out.Metrics, func(i, j int) bool { return out.Metrics[i].Name < out.Metrics[j].Name })
	return out, nil
}

// QueryMetric implements logstore.Telemetry.
func (s *Store) QueryMetric(ctx context.Context, k logstore.Key, q logstore.MetricQuery) (api.AppMetricRange, error) {
	step := logstore.StepFor(q.Step, q.Since, q.Until)
	out := api.AppMetricRange{Name: q.Name, Start: q.Since, End: q.Until, StepMs: step.Milliseconds(), Series: []api.AppMetricSeries{}}
	m, eng, ok, err := s.telEngine(k)
	if err != nil || !ok {
		return out, err
	}
	defer s.unpin(m)
	where := []string{`metric = ` + lit(q.Name)}
	if !q.Since.IsZero() {
		where = append(where, `CAST(time AS BIGINT) >= `+strconv.FormatInt(q.Since.UnixNano(), 10))
	}
	if !q.Until.IsZero() {
		where = append(where, `CAST(time AS BIGINT) < `+strconv.FormatInt(q.Until.UnixNano(), 10))
	}
	for _, t := range metricTables {
		rows, trunc, err := eng.rows(ctx, `SELECT * FROM `+t.table+` WHERE `+strings.Join(where, " AND ")+` ORDER BY time DESC LIMIT `+strconv.Itoa(maxMetricRows), maxMetricRows)
		if err != nil {
			if tableMissing(err) == nil {
				continue
			}
			return out, err
		}
		if len(rows) == 0 {
			continue
		}
		out.Kind, out.Unit = t.kind, strOf(rows[0]["unit"])
		out.Truncated = trunc
		type ser struct {
			labels map[string]string
			pts    []api.AppMetricPoint
		}
		by := map[string]*ser{}
		var order []string
		for i := len(rows) - 1; i >= 0; i-- { // oldest first
			r := rows[i]
			labels := map[string]string{}
			for lk, lv := range attrsAny(r["resource"]) {
				if !strings.HasPrefix(lk, api.TelemetryAttrPrefix) {
					labels[lk] = lv
				}
			}
			for lk, lv := range attrsAny(r["attributes"]) {
				if lk != api.TelemetryAttrSkewed {
					labels[lk] = lv
				}
			}
			match := true
			for lk, lv := range q.Labels {
				if labels[lk] != lv {
					match = false
				}
			}
			if !match {
				continue
			}
			key := labelKey(labels)
			se := by[key]
			if se == nil {
				if len(by) >= api.TelemetryMaxQuerySeries {
					out.Truncated = true
					continue
				}
				se = &ser{labels: labels}
				by[key] = se
				order = append(order, key)
			}
			p := api.AppMetricPoint{Time: parseTime(r["time"])}
			switch t.kind {
			case "histogram":
				c := uint64(intOf(r["count"]))
				p.Count = &c
				if c > 0 {
					p.Value = floatOf(r["sum"]) / float64(c)
				}
			default:
				p.Value = floatOf(r["value"])
			}
			se.pts = append(se.pts, p)
		}
		sort.Strings(order)
		for _, key := range order {
			se := by[key]
			if pts := logstore.Downsample(se.pts, q.Since, q.Until, step); len(pts) > 0 {
				out.Series = append(out.Series, api.AppMetricSeries{Labels: se.labels, Points: pts})
			}
		}
		return out, nil
	}
	return out, nil
}

func labelKey(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "\x00" + m[k] + "\x00")
	}
	return b.String()
}

// TelemetryUsage implements logstore.Telemetry: the bytes the machine's database takes on disk (logs too, which
// are in the same files).
func (s *Store) TelemetryUsage(ctx context.Context, k logstore.Key) (int64, error) {
	s.mu.Lock()
	m := s.m[k]
	s.mu.Unlock()
	if m == nil {
		return 0, nil
	}
	return dirSize(m.dir), nil
}

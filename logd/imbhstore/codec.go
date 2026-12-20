package imbhstore

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	resv1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// A record is kept as one OTLP log record: ReceivedAt is its time, the message its body, the rest attributes
// (all strings). Rows of a second kind, row=c, hold a checkpoint; they are not records and are not counted.
//
//	row    r (record) or c (checkpoint); the same is in the column flags (0 or 1), and the id is also the column
//	       observed_time, as a number: the queries of the log page read these columns and not the attributes
//	id     the record's id, 16 hex digits (compares as a string)
//	size   logstore.Size of the record
//	kind, t (time, RFC 3339), skew, sev (syslog rank, empty without), ukey (unit, else identifier), unit,
//	ident, pid, boot, trunc, ctl, f (fields as JSON), g (gap as JSON), d (dropped as JSON)
//	cp     (row c) the checkpoint as JSON

func str(s string) *common.AnyValue {
	return &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: strings.ToValidUTF8(s, "�")}}
}

func kv(k, v string) *common.KeyValue { return &common.KeyValue{Key: k, Value: str(v)} }

// otlpSeverity maps a syslog rank to an OTLP severity number (for IMBH's own use; the rank is kept apart).
var otlpSeverity = [8]logsv1.SeverityNumber{24, 22, 21, 17, 13, 10, 9, 5}

// checkpointFlag is the flags of a checkpoint row.
const checkpointFlag = 1

func idNumber(id string) uint64 {
	n, _ := strconv.ParseUint(id, 16, 64)
	return n
}

func idOf(n uint64) string { return fmt.Sprintf("%016x", n) }

func isID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func recordRow(r api.LogRecord, id string, size int64) *logsv1.LogRecord {
	a := []*common.KeyValue{kv("row", "r"), kv("id", id), kv("size", strconv.FormatInt(size, 10)), kv("kind", string(r.Kind))}
	if !r.Time.IsZero() {
		a = append(a, kv("t", r.Time.UTC().Format(time.RFC3339Nano)))
	}
	if r.TimeSkewed {
		a = append(a, kv("skew", "1"))
	}
	sev := ""
	if rank := r.Severity.Rank(); rank >= 0 {
		sev = strconv.Itoa(rank)
	}
	a = append(a, kv("sev", sev))
	ukey := r.Unit
	if ukey == "" {
		ukey = r.Identifier
	}
	a = append(a, kv("ukey", ukey))
	if r.Unit != "" {
		a = append(a, kv("unit", r.Unit))
	}
	if r.Identifier != "" {
		a = append(a, kv("ident", r.Identifier))
	}
	if r.PID != 0 {
		a = append(a, kv("pid", strconv.Itoa(r.PID)))
	}
	if r.Boot != "" {
		a = append(a, kv("boot", r.Boot))
	}
	if r.Truncated {
		a = append(a, kv("trunc", "1"))
	}
	if r.Source == api.LogFromOTLP {
		a = append(a, kv("src", "otlp"))
	}
	if r.TraceID != "" {
		a = append(a, kv("tid", r.TraceID))
	}
	if r.SpanID != "" {
		a = append(a, kv("sid", r.SpanID))
	}
	if r.Control != 0 {
		a = append(a, kv("ctl", strconv.Itoa(r.Control)))
	}
	if len(r.Fields) > 0 {
		b, _ := json.Marshal(r.Fields)
		a = append(a, kv("f", string(b)))
	}
	if r.Gap != nil {
		b, _ := json.Marshal(r.Gap)
		a = append(a, kv("g", string(b)))
	}
	if r.Dropped != nil {
		b, _ := json.Marshal(r.Dropped)
		a = append(a, kv("d", string(b)))
	}
	lr := &logsv1.LogRecord{
		TimeUnixNano:         uint64(r.ReceivedAt.UnixNano()),
		ObservedTimeUnixNano: idNumber(id), // the id as a number, in a column of its own: a query orders and cuts by it without reading the attributes
		Body:                 str(r.Message),
		Attributes:           a,
	}
	if rank := r.Severity.Rank(); rank >= 0 {
		lr.SeverityNumber = otlpSeverity[rank]
		lr.SeverityText = string(r.Severity)
	}
	return lr
}

func checkpointRow(cp logstore.Checkpoint, id string, at time.Time) *logsv1.LogRecord {
	b, _ := json.Marshal(cp)
	return &logsv1.LogRecord{
		TimeUnixNano:         uint64(at.UnixNano()),
		ObservedTimeUnixNano: idNumber(id),
		Flags:                checkpointFlag, // a record has 0: a query tells the two apart without reading the attributes
		Attributes:           []*common.KeyValue{kv("row", "c"), kv("id", id), kv("cp", string(b))},
	}
}

func otlpBatch(machine string, rows []*logsv1.LogRecord) ([]byte, error) {
	return proto.Marshal(&collogs.ExportLogsServiceRequest{ResourceLogs: []*logsv1.ResourceLogs{{
		Resource:  &resv1.Resource{Attributes: []*common.KeyValue{kv("service.name", machine)}},
		ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: rows}},
	}}})
}

// parseTime reads a timestamp as the library prints it.
func parseTime(raw json.RawMessage) time.Time {
	var s string
	if json.Unmarshal(raw, &s) != nil || s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t
		}
	}
	return time.Time{}
}

// attrs decodes the attributes column (a JSON object inside a JSON string).
func attrs(raw json.RawMessage) map[string]string {
	var s string
	m := map[string]string{}
	if json.Unmarshal(raw, &s) == nil {
		var any map[string]any
		if json.Unmarshal([]byte(s), &any) == nil {
			for k, v := range any {
				if sv, ok := v.(string); ok {
					m[k] = sv
				}
			}
		}
	}
	return m
}

func decodeRecord(row map[string]json.RawMessage) api.LogRecord {
	a := attrs(row["attributes"])
	var body string
	_ = json.Unmarshal(row["body"], &body)
	r := api.LogRecord{ID: a["id"], Kind: api.LogKind(a["kind"]), ReceivedAt: parseTime(row["time"]), Message: body,
		Unit: a["unit"], Identifier: a["ident"], Boot: a["boot"], TimeSkewed: a["skew"] == "1", Truncated: a["trunc"] == "1"}
	if a["src"] == "otlp" {
		r.Source = api.LogFromOTLP
	}
	r.TraceID, r.SpanID = a["tid"], a["sid"]
	if t, err := time.Parse(time.RFC3339Nano, a["t"]); err == nil {
		r.Time = t
	}
	if n, err := strconv.Atoi(a["sev"]); err == nil && n >= 0 && n < len(api.LogSeverities) {
		r.Severity = api.LogSeverities[n]
	}
	r.PID, _ = strconv.Atoi(a["pid"])
	r.Control, _ = strconv.Atoi(a["ctl"])
	if f := a["f"]; f != "" {
		_ = json.Unmarshal([]byte(f), &r.Fields)
	}
	if g := a["g"]; g != "" {
		r.Gap = &api.LogGapInfo{}
		_ = json.Unmarshal([]byte(g), r.Gap)
	}
	if d := a["d"]; d != "" {
		r.Dropped = &api.LogDropped{}
		_ = json.Unmarshal([]byte(d), r.Dropped)
	}
	return r
}

// lit is a SQL string literal. Guests are untrusted, and the filters come from people: every value that
// goes into a statement goes through here. A quote is doubled, a NUL is dropped (the SQL dialect of the
// library takes backslash literally; the tests check a value with both).
func lit(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

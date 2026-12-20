package imbhstore

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

func countRows(t *testing.T, e *engine) int64 {
	t.Helper()
	rows, _, err := e.rows(ctx, `SELECT count(*) AS n FROM logs`, 1)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	_ = json.Unmarshal(rows[0]["n"], &n)
	return n
}

func batch(day time.Time, n int, tag string) []byte {
	var rows []api.LogRecord
	for i := 0; i < n; i++ {
		rows = append(rows, api.LogRecord{Kind: api.LogKindEntry, ReceivedAt: day.Add(time.Duration(i) * time.Millisecond), Message: fmt.Sprintf("%s line %d %s", tag, i, "some more text to make it a bit longer than a few bytes"), Unit: "u"})
	}
	var lrs = make([]*logsv1.LogRecord, len(rows))
	for i, r := range rows {
		lrs[i] = recordRow(r, idOf(uint64(i+1)), logstore.Size(r))
	}
	b, _ := otlpBatch("m", lrs)
	return b
}

// What IMBH does by itself: it drops segments (whole), by age and by disk size, when maintain runs.
func TestEngineRetentionByAge(t *testing.T) {
	dir := t.TempDir()
	e, err := openEngine(EngineOptions{Path: dir, RetentionDays: 2, WorkerThreads: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	now := time.Now().UTC()
	for _, d := range []int{5, 4, 3, 1, 0} { // days ago; each batch is sealed into its own segment
		if _, err := e.call(ctx, opIngestLogs, batch(now.Add(-time.Duration(d)*24*time.Hour), 1000, fmt.Sprint("d", d))); err != nil {
			t.Fatal(err)
		}
		if _, err := e.call(ctx, opFlush, nil); err != nil {
			t.Fatal(err)
		}
	}
	before := countRows(t, e)
	if _, err := e.call(ctx, opMaintain, nil); err != nil {
		t.Fatal(err)
	}
	after := countRows(t, e)
	t.Logf("retention 2 days: %d rows before maintain, %d after (1000 rows each of 5, 4, 3, 1, 0 days old)", before, after)
	if before != 5000 || after != 2000 {
		t.Errorf("want 5000 then 2000 (the segments of 1 and 0 days old)")
	}
}

func TestEngineRetentionBySize(t *testing.T) {
	dir := t.TempDir()
	e, err := openEngine(EngineOptions{Path: dir, MaxDiskBytes: 400 << 10, WorkerThreads: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	now := time.Now().UTC()
	for i := 0; i < 10; i++ {
		if _, err := e.call(ctx, opIngestLogs, batch(now.Add(time.Duration(i)*time.Minute), 3000, fmt.Sprint("b", i))); err != nil {
			t.Fatal(err)
		}
		if _, err := e.call(ctx, opFlush, nil); err != nil {
			t.Fatal(err)
		}
	}
	before := dirSize(dir)
	rowsBefore := countRows(t, e)
	if _, err := e.call(ctx, opMaintain, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("disk limit 400 KiB: %d KiB and %d rows before maintain, %d KiB and %d rows after", before>>10, rowsBefore, dirSize(dir)>>10, countRows(t, e))
	rows, _, _ := e.rows(ctx, `SELECT body FROM logs ORDER BY time DESC LIMIT 1`, 1)
	t.Logf("newest row: %s", rows[0]["body"])
	if dirSize(dir) > 600<<10 {
		t.Errorf("the disk limit did not work: %d bytes", dirSize(dir))
	}
}

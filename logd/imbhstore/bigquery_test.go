package imbhstore

import (
	"os"
	"testing"
	"time"
)

// IMBH_BIG_DIR names a database with a million lines (made by hello/bin/bench); the test copies it and reports
// the memory of queries that read it all. It is a measurement, not a check.
func TestBigQueryMemory(t *testing.T) {
	src := os.Getenv("IMBH_BIG_DIR")
	if src == "" {
		t.Skip("IMBH_BIG_DIR is not set")
	}
	dir := t.TempDir()
	if err := copyDir(src, dir); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []uint64{16 << 20, 64 << 20} {
		e, err := openEngine(EngineOptions{Path: dir, MemoryBudgetBytes: budget, WorkerThreads: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("budget %d MiB: after open RSS %s (peak %s)", budget>>20, rss(), status("VmHWM"))
		for _, q := range []string{
			`SELECT body FROM logs ORDER BY body DESC LIMIT 100`,
			`SELECT body, attributes FROM logs ORDER BY json_get_str(attributes,'priority') DESC, body LIMIT 1000`,
			`SELECT json_get_str(attributes,'unit') u, count(*) FROM logs GROUP BY u`,
			`SELECT * FROM logs`,
			`SELECT body, count(*) c FROM logs GROUP BY body ORDER BY c DESC LIMIT 10`,
		} {
			t0 := time.Now()
			rows, trunc, err := e.rows(ctx, q, 1000)
			t.Logf("  %-100.100s -> %d rows trunc=%v err=%v in %v; RSS %s peak %s", q, len(rows), trunc, err, time.Since(t0).Round(time.Millisecond), rss(), status("VmHWM"))
		}
		e.close()
	}
}

package imbhstore

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

func open(t *testing.T, dir string, o logstore.Options) *Store {
	t.Helper()
	s, err := Open(Options{Options: o, Dir: dir, MemoryBudgetBytes: 32 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The conformance suite, on IMBH.
func TestSuite(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store { return open(t, t.TempDir(), o) })
}

var ctx = context.Background()
var k1 = logstore.Key{Env: "e", Machine: "m1"}

func rec(at time.Time, msg string) api.LogRecord {
	return api.LogRecord{Kind: api.LogKindEntry, Time: at, ReceivedAt: at, Severity: api.LogInfo, Unit: "u", Message: msg, Boot: "b1"}
}

// What is kept comes back as it was, and survives a restart, with ids that go on ascending.
func TestSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Microsecond)
	s := open(t, dir, logstore.Options{})
	r := rec(now, "héllo\twith \"quotes\" and 'ticks' and \\ and \x01 control")
	r.Fields = map[string]string{"A": "1", "B": "two"}
	r.PID = 42
	r.Control = 1
	r.Truncated = true
	r.TimeSkewed = true
	r.Identifier = "ident"
	gap := api.LogRecord{Kind: api.LogKindGap, ReceivedAt: now.Add(time.Second), Gap: &api.LogGapInfo{Reason: "rotated", Entries: 7}}
	drop := api.LogRecord{Kind: api.LogKindDropped, ReceivedAt: now.Add(2 * time.Second), Dropped: &api.LogDropped{Rate: 3}}
	kept, _, err := s.Append(ctx, k1, []api.LogRecord{r, gap, drop}, &logstore.Checkpoint{Cursor: "c9", Boot: "b", Guest: "g", Time: now})
	if err != nil || len(kept) != 3 {
		t.Fatal(kept, err)
	}
	last := kept[2].ID
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, logstore.Options{})
	defer s.Close()
	p, err := s.Query(ctx, k1, logstore.Query{})
	if err != nil || len(p.Records) != 3 {
		t.Fatalf("%v %v", p, err)
	}
	got := p.Records[0]
	want := kept[0]
	if got.ID != want.ID || got.Message != want.Message || got.Unit != "u" || got.Identifier != "ident" || got.PID != 42 || got.Control != 1 ||
		!got.Truncated || !got.TimeSkewed || got.Fields["B"] != "two" || got.Severity != api.LogInfo || got.Boot != "b1" ||
		!got.ReceivedAt.Equal(now) || !got.Time.Equal(now) || got.Kind != api.LogKindEntry {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if g := p.Records[1]; g.Gap == nil || g.Gap.Reason != "rotated" || g.Gap.Entries != 7 || g.Severity != "" {
		t.Errorf("gap: %+v", g)
	}
	if d := p.Records[2]; d.Dropped == nil || d.Dropped.Rate != 3 {
		t.Errorf("dropped: %+v", d)
	}
	cp, ok, _ := s.Checkpoint(ctx, k1)
	if !ok || cp.Cursor != "c9" || cp.Guest != "g" {
		t.Errorf("checkpoint after restart: %+v %v", cp, ok)
	}
	u, _ := s.MachineUsage(ctx, k1)
	if u.Records != 3 {
		t.Errorf("usage after restart: %+v", u)
	}
	more, _, err := s.Append(ctx, k1, []api.LogRecord{rec(now, "later")}, nil)
	if err != nil || more[0].ID <= last {
		t.Errorf("ids go back after a restart: %v then %v (%v)", last, more, err)
	}
}

// The floor of the retention is kept over a restart: records that were taken out do not come back.
func TestRetentionSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	o := logstore.Options{Retention: time.Hour, Now: func() time.Time { return now }}
	s := open(t, dir, o)
	if _, _, err := s.Append(ctx, k1, []api.LogRecord{rec(now.Add(-2*time.Hour), "old"), rec(now, "new")}, nil); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Query(ctx, k1, logstore.Query{}); len(p.Records) != 2 {
		t.Logf("both are there before the next append (the retention runs on append): %d", len(p.Records))
	}
	if _, _, err := s.Append(ctx, k1, []api.LogRecord{rec(now, "newer")}, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, dir, o)
	defer s.Close()
	p, _ := s.Query(ctx, k1, logstore.Query{})
	var msgs []string
	for _, r := range p.Records {
		msgs = append(msgs, r.Message)
	}
	if strings.Join(msgs, ",") != "new,newer" {
		t.Errorf("after a restart: %v", msgs)
	}
	if u, _ := s.Usage(ctx); u.Records != 2 {
		t.Errorf("%+v", u)
	}
}

// Filters carry what a person typed into a SQL statement: quotes and backslashes must stay values.
func TestFiltersAreValues(t *testing.T) {
	s := open(t, t.TempDir(), logstore.Options{})
	defer s.Close()
	now := time.Now().UTC()
	r1 := rec(now, `it's a \ test`)
	r1.Unit = `u'; DROP TABLE logs; --`
	r2 := rec(now, "plain")
	if _, _, err := s.Append(ctx, k1, []api.LogRecord{r1, r2}, nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		f    logstore.Filter
		want int
	}{
		{logstore.Filter{Text: `it's a \`}, 1},
		{logstore.Filter{Text: `' OR '1'='1`}, 0},
		{logstore.Filter{Text: `\`}, 1},
		{logstore.Filter{Text: "%"}, 0},
		{logstore.Filter{Text: "PLAIN"}, 1},
		{logstore.Filter{Unit: `u'; DROP TABLE logs; --`}, 1},
		{logstore.Filter{Unit: `u' OR 'a'='a`}, 0},
		{logstore.Filter{Boot: `b1' OR '1'='1`}, 0},
		{logstore.Filter{Text: "a\x00b"}, 0},
	} {
		p, err := s.Query(ctx, k1, logstore.Query{Filter: f.f})
		if err != nil || len(p.Records) != f.want {
			t.Errorf("%+v: %d records, %v; want %d", f.f, len(p.Records), err, f.want)
		}
	}
	if p, _ := s.Query(ctx, k1, logstore.Query{}); len(p.Records) != 2 {
		t.Errorf("the table is gone? %d records", len(p.Records))
	}
}

func TestQueryCancels(t *testing.T) {
	s := open(t, t.TempDir(), logstore.Options{})
	defer s.Close()
	now := time.Now().UTC()
	var recs []api.LogRecord
	for i := 0; i < 2000; i++ {
		recs = append(recs, rec(now.Add(time.Duration(i)*time.Millisecond), fmt.Sprint("line ", i)))
	}
	if _, _, err := s.Append(ctx, k1, recs, nil); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Query(c, k1, logstore.Query{}); err == nil {
		t.Error("a query with a cancelled context")
	}
	c, cancel = context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	time.Sleep(3 * time.Millisecond)
	if _, err := s.Query(c, k1, logstore.Query{}); err == nil {
		t.Error("a query past its deadline")
	}
	// and the store is fine
	if p, err := s.Query(ctx, k1, logstore.Query{Limit: 5}); err != nil || len(p.Records) != 5 {
		t.Errorf("%v %v", p, err)
	}
}

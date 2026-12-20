// Package storetest is the conformance suite of logstore.Store: every
// implementation, the memory one and the real one, passes it.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// New makes an empty store with the options (the clock is Options.Now).
type New func(t *testing.T, o logstore.Options) logstore.Store

var epoch = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func rec(at time.Time, sev api.LogSeverity, unit, msg string) api.LogRecord {
	return api.LogRecord{Kind: api.LogKindEntry, Time: at, ReceivedAt: at, Severity: sev, Unit: unit, Message: msg, Boot: "b1"}
}

var ctx = context.Background()
var k1, k2 = logstore.Key{Env: "e", Machine: "m1"}, logstore.Key{Env: "e", Machine: "m2"}

func mustAppend(t *testing.T, s logstore.Store, k logstore.Key, cp *logstore.Checkpoint, recs ...api.LogRecord) []api.LogRecord {
	t.Helper()
	kept, not, err := s.Append(ctx, k, recs, cp)
	if err != nil || not != 0 || len(kept) != len(recs) {
		t.Fatalf("Append: %d kept, %d not, %v", len(kept), not, err)
	}
	return kept
}

func messages(p logstore.Page) string {
	var b []string
	for _, r := range p.Records {
		b = append(b, r.Message)
	}
	return strings.Join(b, ",")
}

// Run runs every test of the suite.
func Run(t *testing.T, mk New) {
	setup := func(t *testing.T, o logstore.Options) (logstore.Store, *clock) {
		c := &clock{t: epoch}
		o.Now = c.now
		s := mk(t, o)
		t.Cleanup(func() { _ = s.Close() })
		return s, c
	}
	t.Run("order and ids", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		var recs []api.LogRecord
		for i := 0; i < 5; i++ {
			recs = append(recs, rec(epoch.Add(time.Duration(i)*time.Second), api.LogInfo, "u", fmt.Sprint("m", i)))
		}
		kept := mustAppend(t, s, k1, nil, recs...)
		for i := 1; i < len(kept); i++ {
			if kept[i].ID == "" || kept[i].ID <= kept[i-1].ID {
				t.Fatalf("ids do not ascend: %q then %q", kept[i-1].ID, kept[i].ID)
			}
		}
		more := mustAppend(t, s, k2, nil, rec(epoch, api.LogInfo, "u", "other"))
		if more[0].ID <= kept[4].ID {
			t.Errorf("an id of a later append is not later across machines: %q %q", kept[4].ID, more[0].ID)
		}
		asc, err := s.Query(ctx, k1, logstore.Query{})
		if err != nil {
			t.Fatal(err)
		}
		_ = asc
		p, _ := s.Query(ctx, k1, logstore.Query{Desc: true})
		if messages(p) != "m4,m3,m2,m1,m0" {
			t.Errorf("newest first: %s", messages(p))
		}
		p, _ = s.Query(ctx, k1, logstore.Query{})
		if messages(p) != "m0,m1,m2,m3,m4" {
			t.Errorf("oldest first: %s", messages(p))
		}
		if p2, _ := s.Query(ctx, k2, logstore.Query{}); messages(p2) != "other" {
			t.Errorf("machines are apart: %s", messages(p2))
		}
		if p3, err := s.Query(ctx, logstore.Key{Env: "e", Machine: "none"}, logstore.Query{}); err != nil || len(p3.Records) != 0 {
			t.Errorf("a machine with nothing: %v %v", p3, err)
		}
	})
	t.Run("paging", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		var recs []api.LogRecord
		for i := 0; i < 25; i++ {
			recs = append(recs, rec(epoch.Add(time.Duration(i)*time.Second), api.LogInfo, "u", fmt.Sprintf("m%02d", i)))
		}
		mustAppend(t, s, k1, nil, recs...)
		for _, desc := range []bool{false, true} {
			var got []string
			page := ""
			for n := 0; ; n++ {
				if n > 10 {
					t.Fatal("paging does not end")
				}
				p, err := s.Query(ctx, k1, logstore.Query{Desc: desc, Limit: 10, Page: page})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range p.Records {
					got = append(got, r.Message)
				}
				if p.Next == "" {
					break
				}
				if len(p.Records) != 10 {
					t.Fatalf("a page with a next has %d records", len(p.Records))
				}
				page = p.Next
			}
			if len(got) != 25 {
				t.Fatalf("desc=%v: %d records in all: %v", desc, len(got), got)
			}
			for i := 1; i < len(got); i++ {
				if (got[i] > got[i-1]) == desc {
					t.Fatalf("desc=%v: out of order: %v", desc, got)
				}
			}
		}
		// New records between pages don't move a page of an ascending query.
		p, _ := s.Query(ctx, k1, logstore.Query{Limit: 10})
		mustAppend(t, s, k1, nil, rec(epoch, api.LogInfo, "u", "late"))
		p2, _ := s.Query(ctx, k1, logstore.Query{Limit: 10, Page: p.Next})
		if p2.Records[0].Message != "m10" {
			t.Errorf("a page after an append starts at %s", p2.Records[0].Message)
		}
		if _, err := s.Query(ctx, k1, logstore.Query{Page: "garbage"}); !errors.Is(err, logstore.ErrBadPage) {
			t.Errorf("a page that is not a page: %v", err)
		}
		if p, _ := s.Query(ctx, k1, logstore.Query{Limit: 100000}); len(p.Records) > api.LogMaxPageSize {
			t.Errorf("a limit over the maximum gave %d", len(p.Records))
		}
	})
	t.Run("filters", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		r1 := rec(epoch.Add(1*time.Second), api.LogErr, "sshd.service", "Failed password for root")
		r2 := rec(epoch.Add(2*time.Second), api.LogInfo, "cron.service", "job done")
		r3 := rec(epoch.Add(3*time.Second), api.LogWarning, "", "disk almost FULL")
		r3.Identifier = "kernel"
		r4 := rec(epoch.Add(4*time.Second), api.LogDebug, "sshd.service", "noise")
		r4.Boot = "b2"
		gap := api.LogRecord{Kind: api.LogKindGap, Time: epoch.Add(5 * time.Second), ReceivedAt: epoch.Add(5 * time.Second), Gap: &api.LogGapInfo{Reason: "vacuumed"}}
		mustAppend(t, s, k1, nil, r1, r2, r3, r4, gap)
		warn, err3 := 4, 4
		_ = err3
		cases := []struct {
			name string
			f    logstore.Filter
			want string
		}{
			{"text", logstore.Filter{Text: "password"}, "Failed password for root"},
			{"text case", logstore.Filter{Text: "FAILED"}, "Failed password for root"},
			{"text none", logstore.Filter{Text: "zzz"}, ""},
			{"severity", logstore.Filter{MinSeverity: &warn}, "Failed password for root,disk almost FULL,"},
			{"unit", logstore.Filter{Unit: "sshd.service"}, "Failed password for root,noise"},
			{"unit by identifier", logstore.Filter{Unit: "kernel"}, "disk almost FULL"},
			{"boot", logstore.Filter{Boot: "b2"}, "noise"},
			{"since", logstore.Filter{Since: epoch.Add(3 * time.Second)}, "disk almost FULL,noise,"},
			{"until", logstore.Filter{Until: epoch.Add(3 * time.Second)}, "Failed password for root,job done"},
			{"all", logstore.Filter{}, "Failed password for root,job done,disk almost FULL,noise,"},
		}
		for _, c := range cases {
			p, err := s.Query(ctx, k1, logstore.Query{Filter: c.f})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got := messages(p); got != c.want {
				t.Errorf("%s: %q, want %q", c.name, got, c.want)
			}
		}
		// After: what was kept later.
		all, _ := s.Query(ctx, k1, logstore.Query{})
		p, _ := s.Query(ctx, k1, logstore.Query{Filter: logstore.Filter{After: all.Records[2].ID}})
		if messages(p) != "noise," {
			t.Errorf("after: %q", messages(p))
		}
		if p.Records[1].Kind != api.LogKindGap || p.Records[1].Gap.Reason != "vacuumed" {
			t.Errorf("a gap is a record: %+v", p.Records[1])
		}
	})
	t.Run("checkpoint is atomic with its records", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		if _, ok, _ := s.Checkpoint(ctx, k1); ok {
			t.Fatal("a checkpoint of a machine that has none")
		}
		mustAppend(t, s, k1, &logstore.Checkpoint{Cursor: "c1", Boot: "b", Guest: "g", Time: epoch}, rec(epoch, api.LogInfo, "u", "a"))
		cp, ok, err := s.Checkpoint(ctx, k1)
		if err != nil || !ok || cp.Cursor != "c1" || cp.Guest != "g" || !cp.Time.Equal(epoch) {
			t.Fatalf("%+v %v %v", cp, ok, err)
		}
		// A checkpoint alone (a cursor that advanced over records that were not kept).
		mustAppend(t, s, k1, &logstore.Checkpoint{Cursor: "c2"})
		if cp, _, _ := s.Checkpoint(ctx, k1); cp.Cursor != "c2" {
			t.Errorf("%+v", cp)
		}
		// An append with no checkpoint leaves it.
		mustAppend(t, s, k1, nil, rec(epoch, api.LogInfo, "u", "b"))
		if cp, _, _ := s.Checkpoint(ctx, k1); cp.Cursor != "c2" {
			t.Errorf("%+v", cp)
		}
		if _, ok, _ := s.Checkpoint(ctx, k2); ok {
			t.Error("the checkpoint of another machine")
		}
	})
	t.Run("delete a machine", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		mustAppend(t, s, k1, &logstore.Checkpoint{Cursor: "c"}, rec(epoch, api.LogInfo, "u", "a"), rec(epoch, api.LogInfo, "u", "b"))
		mustAppend(t, s, k2, nil, rec(epoch, api.LogInfo, "u", "x"))
		u1, _ := s.MachineUsage(ctx, k1)
		if u1.Records != 2 || u1.Bytes <= 0 || !u1.Oldest.Equal(epoch) {
			t.Fatalf("%+v", u1)
		}
		d, err := s.DeleteMachine(ctx, k1)
		if err != nil || d.Records != 2 || d.Bytes != u1.Bytes {
			t.Fatalf("%+v %v", d, err)
		}
		if p, _ := s.Query(ctx, k1, logstore.Query{}); len(p.Records) != 0 {
			t.Errorf("records after delete: %d", len(p.Records))
		}
		if _, ok, _ := s.Checkpoint(ctx, k1); ok {
			t.Error("a checkpoint after delete")
		}
		if p, _ := s.Query(ctx, k2, logstore.Query{}); len(p.Records) != 1 {
			t.Errorf("another machine lost records")
		}
		if d, err := s.DeleteMachine(ctx, k1); err != nil || d.Records != 0 {
			t.Errorf("deleting twice: %+v %v", d, err)
		}
		u, _ := s.Usage(ctx)
		u2, _ := s.MachineUsage(ctx, k2)
		if u.Records != 1 || u.Bytes != u2.Bytes {
			t.Errorf("usage after delete: %+v vs %+v", u, u2)
		}
	})
	t.Run("retention by age", func(t *testing.T) {
		s, c := setup(t, logstore.Options{Retention: time.Hour})
		mustAppend(t, s, k1, nil, rec(c.now(), api.LogInfo, "u", "old"))
		c.add(90 * time.Minute)
		mustAppend(t, s, k1, nil, rec(c.now(), api.LogInfo, "u", "new"))
		p, _ := s.Query(ctx, k1, logstore.Query{})
		if messages(p) != "new" {
			t.Errorf("after the retention: %q", messages(p))
		}
		u, _ := s.Usage(ctx)
		if u.Records != 1 || u.RetentionHours != 1 {
			t.Errorf("%+v", u)
		}
	})
	t.Run("retention by bytes gives a noisy machine less than a quiet one", func(t *testing.T) {
		s, c := setup(t, logstore.Options{MaxBytes: 20000})
		mustAppend(t, s, k2, nil, rec(c.now(), api.LogInfo, "u", "quiet 1"), rec(c.now(), api.LogInfo, "u", "quiet 2"))
		for i := 0; i < 200; i++ {
			c.add(time.Millisecond)
			mustAppend(t, s, k1, nil, rec(c.now(), api.LogInfo, "u", fmt.Sprintf("noisy %03d %s", i, strings.Repeat("x", 200))))
		}
		u, _ := s.Usage(ctx)
		if u.Bytes > 20000 || u.LimitBytes != 20000 {
			t.Errorf("over the limit: %+v", u)
		}
		if q, _ := s.Query(ctx, k2, logstore.Query{}); messages(q) != "quiet 1,quiet 2" {
			t.Errorf("the quiet machine lost records: %q", messages(q))
		}
		n, _ := s.Query(ctx, k1, logstore.Query{Desc: true, Limit: 1})
		if len(n.Records) != 1 || !strings.HasPrefix(n.Records[0].Message, "noisy 199") {
			t.Errorf("the noisy machine lost its newest")
		}
		mu, _ := s.MachineUsage(ctx, k1)
		if mu.Records >= 200 || mu.Records == 0 {
			t.Errorf("the noisy machine has %d records", mu.Records)
		}
	})
	t.Run("a record larger than the store can take is not kept, and is counted", func(t *testing.T) {
		s, c := setup(t, logstore.Options{MaxBytes: 4096})
		big := rec(c.now(), api.LogInfo, "u", strings.Repeat("y", 8000))
		kept, not, err := s.Append(ctx, k1, []api.LogRecord{big, rec(c.now(), api.LogInfo, "u", "small")}, nil)
		if err != nil || not != 1 || len(kept) != 1 || kept[0].Message != "small" {
			t.Fatalf("%d kept, %d not, %v", len(kept), not, err)
		}
	})
	t.Run("concurrent use", func(t *testing.T) {
		s, c := setup(t, logstore.Options{})
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				k := logstore.Key{Env: "e", Machine: fmt.Sprint("m", g%3)}
				for i := 0; i < 50; i++ {
					if _, _, err := s.Append(ctx, k, []api.LogRecord{rec(c.now(), api.LogInfo, "u", "x")}, &logstore.Checkpoint{Cursor: "c"}); err != nil {
						t.Error(err)
						return
					}
					_, _ = s.Query(ctx, k, logstore.Query{Limit: 5, Desc: true})
					_, _ = s.Usage(ctx)
				}
			}()
		}
		wg.Wait()
		u, _ := s.Usage(ctx)
		if u.Records != 400 {
			t.Errorf("%d records", u.Records)
		}
	})
	t.Run("closed", func(t *testing.T) {
		s, _ := setup(t, logstore.Options{})
		_ = s.Close()
		if _, _, err := s.Append(ctx, k1, []api.LogRecord{rec(epoch, api.LogInfo, "u", "a")}, nil); !errors.Is(err, logstore.ErrClosed) {
			t.Errorf("Append: %v", err)
		}
		if _, err := s.Query(ctx, k1, logstore.Query{}); !errors.Is(err, logstore.ErrClosed) {
			t.Errorf("Query: %v", err)
		}
		if _, err := s.Usage(ctx); !errors.Is(err, logstore.ErrClosed) {
			t.Errorf("Usage: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("a second Close: %v", err)
		}
	})
}

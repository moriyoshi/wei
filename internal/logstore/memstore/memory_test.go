package memstore_test

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/api"
	"testing"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

func TestMemoryPassesTheSuite(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store { return memstore.New(o) })
}

func TestAPageWithANextSaysHowFarTheSearchGot(t *testing.T) {
	ctx := context.Background()
	s := memstore.New(logstore.Options{})
	k := logstore.Key{Env: "e", Machine: "m"}
	base := time.Now().Add(-time.Hour)
	var recs []api.LogRecord
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		recs = append(recs, api.LogRecord{Kind: api.LogKindEntry, Time: at, ReceivedAt: at, Message: "x"})
	}
	if _, _, err := s.Append(ctx, k, recs, nil); err != nil {
		t.Fatal(err)
	}
	pg, err := s.Query(ctx, k, logstore.Query{Desc: true, Limit: 2})
	if err != nil || pg.Next == "" {
		t.Fatalf("%v %q", err, pg.Next)
	}
	if want := pg.Records[len(pg.Records)-1].ReceivedAt; !pg.SearchedTo.Equal(want) {
		t.Errorf("searched to %v, the page ends at %v", pg.SearchedTo, want)
	}
	pg, err = s.Query(ctx, k, logstore.Query{Desc: true, Limit: 10})
	if err != nil || pg.Next != "" || !pg.SearchedTo.IsZero() {
		t.Errorf("the last page: next %q, searched to %v, %v", pg.Next, pg.SearchedTo, err)
	}
}

// With a scan budget a search that matches little hands back short pages (even empty ones) with a Next, and goes on from
// where it stopped, in either order, without missing or repeating a record.
func TestAScanBudgetGivesShortPagesThatAddUpToTheAnswer(t *testing.T) {
	ctx := context.Background()
	s := memstore.New(logstore.Options{})
	s.SetScanBudget(4)
	k := logstore.Key{Env: "e", Machine: "m"}
	base := time.Now().Add(-time.Hour)
	var recs []api.LogRecord
	for i := 0; i < 50; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		msg := "plain"
		if i%17 == 3 {
			msg = "needle"
		}
		recs = append(recs, api.LogRecord{Kind: api.LogKindEntry, Time: at, ReceivedAt: at, Message: msg})
	}
	if _, _, err := s.Append(ctx, k, recs, nil); err != nil {
		t.Fatal(err)
	}
	for _, desc := range []bool{true, false} {
		var got []string
		short, last := 0, time.Time{}
		page := ""
		for n := 0; n < 100; n++ {
			pg, err := s.Query(ctx, k, logstore.Query{Filter: logstore.Filter{Text: "needle"}, Desc: desc, Limit: 10, Page: page})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range pg.Records {
				got = append(got, r.ReceivedAt.Format(time.RFC3339Nano))
			}
			if pg.Next == "" {
				if !pg.SearchedTo.IsZero() {
					t.Errorf("desc=%v: the last page says searched to %v", desc, pg.SearchedTo)
				}
				page = ""
				break
			}
			if len(pg.Records) < 10 {
				short++
			}
			if pg.SearchedTo.IsZero() {
				t.Errorf("desc=%v: a page with a next that doesn't say how far it got", desc)
			}
			if !last.IsZero() && (desc && !pg.SearchedTo.Before(last) || !desc && !pg.SearchedTo.After(last)) {
				t.Errorf("desc=%v: the search didn't move: %v after %v", desc, pg.SearchedTo, last)
			}
			last = pg.SearchedTo
			page = pg.Next
		}
		if page != "" || short == 0 {
			t.Fatalf("desc=%v: ended with page %q after %d short pages", desc, page, short)
		}
		if len(got) != 3 {
			t.Errorf("desc=%v: %d needles found, want 3: %v", desc, len(got), got)
		}
	}
}

func TestMemoryPassesTheTelemetrySuite(t *testing.T) {
	storetest.RunTelemetry(t, func(t *testing.T, o logstore.Options) logstore.Store { return memstore.New(o) })
}

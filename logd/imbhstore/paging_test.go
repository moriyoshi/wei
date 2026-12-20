package imbhstore

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// pages reads a whole query page by page; every page is at most limit long and the sequence is the answer.
func pages(t *testing.T, s *Store, k logstore.Key, q logstore.Query, limit int) []api.LogRecord {
	t.Helper()
	var all []api.LogRecord
	q.Limit = limit
	for i := 0; ; i++ {
		p, err := s.Query(ctx, k, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Records) > limit {
			t.Fatalf("a page of %d records, limit %d", len(p.Records), limit)
		}
		all = append(all, p.Records...)
		if p.Next == "" {
			if !p.SearchedTo.IsZero() {
				t.Fatal("SearchedTo on the last page")
			}
			return all
		}
		if p.SearchedTo.IsZero() {
			t.Fatalf("a page with a Next (%d records) does not say how far it has searched", len(p.Records))
		}
		if i > 100000 {
			t.Fatal("pages do not end")
		}
		q.Page = p.Next
	}
}

func inOrder(t *testing.T, recs []api.LogRecord, desc bool) {
	t.Helper()
	for i := 1; i < len(recs); i++ {
		if (!desc && recs[i-1].ID >= recs[i].ID) || (desc && recs[i-1].ID <= recs[i].ID) {
			t.Fatalf("not in order or twice: %s then %s", recs[i-1].ID, recs[i].ID)
		}
	}
}

// Several machines write between each other (their ids are far apart), with severities and a clock that sometimes
// goes back; every way of asking gives what a plain filter over all the records gives, in pages of any size, also
// when the search is allowed so little time that it hands back short pages.
func TestSearchWindows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
		back   bool
	}{{"clock runs on", 0, false}, {"clock goes back", 0, true}, {"short of time", time.Nanosecond, false}, {"short of time, clock goes back", time.Nanosecond, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(Options{Options: logstore.Options{}, Dir: t.TempDir(), MemoryBudgetBytes: 32 << 20, QueryBudget: tc.budget})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			rng := rand.New(rand.NewSource(7))
			ks := []logstore.Key{{Env: "e", Machine: "a"}, {Env: "e", Machine: "b"}, {Env: "e", Machine: "c"}}
			base := time.Now().Add(-10 * time.Hour).UTC().Truncate(time.Microsecond)
			var mine []api.LogRecord // what machine a holds, in order
			at := base
			for round := 0; round < 60; round++ {
				k := ks[rng.Intn(3)]
				if rng.Intn(5) == 0 {
					k = ks[0]
				}
				var batch []api.LogRecord
				for i := 0; i < 1+rng.Intn(40); i++ {
					at = at.Add(time.Duration(1+rng.Intn(45000)) * time.Millisecond)
					ra := at
					if tc.back && rng.Intn(50) == 0 {
						ra = ra.Add(-time.Hour)
					}
					r := rec(ra, fmt.Sprintf("line %d of %s %s", round*100+i, k.Machine, []string{"alpha", "beta", "gamma"}[rng.Intn(3)]))
					r.Severity = api.LogSeverities[rng.Intn(len(api.LogSeverities))]
					batch = append(batch, r)
				}
				kept, _, err := s.Append(ctx, k, batch, &logstore.Checkpoint{Cursor: fmt.Sprint(round)})
				if err != nil {
					t.Fatal(err)
				}
				if k == ks[0] {
					mine = append(mine, kept...)
				}
				if round%20 == 19 {
					if err := s.Maintain(ctx); err != nil { // some of it in segment files, some not
						t.Fatal(err)
					}
				}
			}
			all := pages(t, s, ks[0], logstore.Query{}, 1000)
			if len(all) != len(mine) || len(all) < 100 {
				t.Fatalf("%d records, wrote %d", len(all), len(mine))
			}
			since, until := base.Add(2*time.Hour), base.Add(6*time.Hour)
			sev := 3
			for _, f := range []logstore.Filter{{}, {Text: "BETA"}, {Since: since}, {Until: until}, {Since: since, Until: until}, {Since: since, Until: until, Text: "gamma"},
				{MinSeverity: &sev}, {Text: "no such text"}, {Unit: "u"}, {Unit: "x"}, {Boot: "b1"}, {Since: base.Add(48 * time.Hour)}} {
				var want []api.LogRecord
				for _, r := range all {
					if f.Matches(r) {
						want = append(want, r)
					}
				}
				for _, desc := range []bool{false, true} {
					for _, limit := range []int{1, 7, 100} {
						got := pages(t, s, ks[0], logstore.Query{Filter: f, Desc: desc}, limit)
						inOrder(t, got, desc)
						if len(got) != len(want) {
							t.Fatalf("filter %+v desc=%v limit=%d: %d records, want %d", f, desc, limit, len(got), len(want))
						}
					}
				}
			}
		})
	}
}

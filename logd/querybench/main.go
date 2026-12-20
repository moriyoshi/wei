// querybench opens a store that storebench filled and times the queries of the log page.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/logd/imbhstore"
)

func main() {
	dir := flag.String("dir", "", "store directory")
	flag.Parse()
	st, err := imbhstore.Open(imbhstore.Options{Options: logstore.Options{MaxBytes: 1 << 40}, Dir: *dir})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer st.Close()
	ctx := context.Background()
	k := logstore.Key{Env: "env", Machine: "m000"}
	u, _ := st.MachineUsage(ctx, k)
	fmt.Printf("machine has %d records, %.0f MiB\n", u.Records, float64(u.Bytes)/(1<<20))
	sev := 3
	now := time.Now()
	cases := []struct {
		name string
		q    logstore.Query
	}{
		{"last 100", logstore.Query{Limit: 100, Desc: true}},
		{"last 100 again", logstore.Query{Limit: 100, Desc: true}},
		{"first 100", logstore.Query{Limit: 100}},
		{"last 100, text that matches rarely (1 in 100000)", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Text: "items/7777"}}},
		{"last 100, text that matches nothing", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Text: "zzzz-no-such-text"}}},
		{"last 100, unit that matches every line", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Unit: "app.service"}}},
		{"last 100, unit that matches nothing", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Unit: "nothing.service"}}},
		{"last 100, severity worse than 3 (matches nothing)", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{MinSeverity: &sev}}},
		{"last 100, the last 10 minutes", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Since: now.Add(-10 * time.Minute)}}},
		{"last 100 of a window with nothing in it", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Since: now.Add(-48 * time.Hour), Until: now.Add(-47 * time.Hour)}}},
	}
	whole := func(name string, q logstore.Query) {
		t0, n, recs := time.Now(), 0, 0
		for {
			p, err := st.Query(ctx, k, q)
			if err != nil {
				fmt.Println(name, err)
				return
			}
			n++
			recs += len(p.Records)
			if p.Next == "" {
				break
			}
			q.Page = p.Next
		}
		fmt.Printf("%-52s %5d records  %8v  in %d pages, to the end\n", name, recs, time.Since(t0).Round(time.Millisecond), n)
	}
	defer func() {
		whole("search to the end: text in no line", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Text: "zzzz-no-such-text"}})
		whole("search to the end: severity matching nothing", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{MinSeverity: &sev}})
		whole("search to the end: unit matching nothing", logstore.Query{Limit: 100, Desc: true, Filter: logstore.Filter{Unit: "nothing.service"}})
	}()
	for _, c := range cases {
		t0 := time.Now()
		p, err := st.Query(ctx, k, c.q)
		fmt.Printf("%-52s %5d records  %8v  err=%v\n", c.name, len(p.Records), time.Since(t0).Round(time.Millisecond), err)
	}
}

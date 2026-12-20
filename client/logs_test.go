package client_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

type journalWriter interface {
	WriteJournal(env, machine string, pri int, unit, ident, msg string)
}

func TestLogsThroughTheClient(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	if _, err := c.PutEnvironment(ctx, "shop", testSpec()); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Follow(ctx, nil); err != nil {
		t.Fatal(err)
	}
	st, err := c.MachineLogStatus(ctx, "shop", "web")
	if err != nil || st.Enabled || st.State != api.LogsOff || st.Source != api.LogSourceDefault {
		t.Fatalf("%+v %v", st, err)
	}
	on := true
	if st, err = c.SetMachineLogs(ctx, "shop", "web", api.LogSettings{Enabled: &on}); err != nil || !st.Enabled || st.Source != api.LogSourcePerson {
		t.Fatalf("%+v %v", st, err)
	}
	w := r.d.Fake().(journalWriter)
	for i := 0; i < 5; i++ {
		w.WriteJournal("shop", "web", 6, "a.service", "a", fmt.Sprint("line ", i))
	}
	w.WriteJournal("shop", "web", 3, "b.service", "b", "an error")

	var all []api.LogRecord
	q := client.LogsQuery{Asc: true, Limit: 3}
	for {
		pg, err := c.QueryLogs(ctx, "shop", "web", q)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, pg.Records...)
		if pg.Next == "" {
			break
		}
		q.Page = pg.Next
	}
	if len(all) != 7 { // started + 6
		t.Fatalf("%d records", len(all))
	}
	// The records that are not lines (the start) have no severity and pass the filter.
	pg, _ := c.QueryLogs(ctx, "shop", "web", client.LogsQuery{Severity: api.LogErr})
	var errs int
	for _, r := range pg.Records {
		if r.Kind == api.LogKindEntry {
			errs++
		}
	}
	if errs != 1 {
		t.Errorf("severity: %+v", pg.Records)
	}
	if pg, _ := c.QueryLogs(ctx, "shop", "web", client.LogsQuery{Text: "LINE 3"}); len(pg.Records) != 1 {
		t.Errorf("text: %+v", pg.Records)
	}
	if _, err := c.QueryLogs(ctx, "shop", "web", client.LogsQuery{Severity: "loud"}); err == nil {
		t.Error("a severity that is not one")
	}
	es, err := c.EnvironmentLogStatus(ctx, "shop", "web")
	if err != nil || len(es.Machines) != 1 || es.Machines[0].Records != 7 {
		t.Fatalf("%+v %v", es, err)
	}

	// Following from a record: what is kept after it, then what comes.
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var got []string
	done := make(chan error, 1)
	go func() {
		done <- c.FollowLogs(fctx, "shop", "web", client.LogsQuery{}, all[4].ID, func(ev client.LogEvent) error {
			if ev.Record != nil {
				mu.Lock()
				got = append(got, ev.Record.Message)
				mu.Unlock()
			}
			return nil
		})
	}()
	waitFor := func(n int) {
		t.Helper()
		for i := 0; i < 500; i++ {
			mu.Lock()
			ok := len(got) >= n
			mu.Unlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the follow did not deliver")
	}
	waitFor(2)
	w.WriteJournal("shop", "web", 6, "a.service", "a", "live")
	waitFor(3)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "|") != "line 4|an error|live" {
		t.Errorf("%v", got)
	}

	d, err := c.DeleteMachineLogs(ctx, "shop", "web")
	if err != nil || d.Records < 7 {
		t.Fatalf("%+v %v", d, err)
	}
	if st, _ = c.SetMachineLogs(ctx, "shop", "web", api.LogSettings{}); st.Source != api.LogSourceDefault {
		t.Errorf("forgetting: %+v", st)
	}
}

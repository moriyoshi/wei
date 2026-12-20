package provision_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

func TestLogsEndpoints(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	base := "/environments/shop/machines/web/logs"

	// Off until somebody turns it on.
	r := e.do("GET", base+"/status", nil)
	if r.status != 200 || r.meta()["enabled"] != false || r.meta()["state"] != "off" || r.meta()["source"] != "default" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e.fake.WriteJournal("shop", "web", 6, "a.service", "a", "written while off")

	// The body is checked, naming the field.
	for body, field := range map[string]string{`{}`: "/enabled", `{"enabled":true,"nope":1}`: "", `{"enabled":false,"from_start":true}`: "/from_start", `[]`: "", `{"enabled":"yes"}`: ""} {
		got := e.do("PUT", base+"/settings", body)
		if got.status != 400 {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
			continue
		}
		if field != "" && !strings.Contains(string(got.raw), field) {
			t.Errorf("%s: the field is not named: %s", body, got.raw)
		}
	}
	if r := e.do("PUT", "/environments/shop/machines/nope/logs/settings", `{"enabled":true}`); r.status != 404 {
		t.Errorf("an unknown machine: %d", r.status)
	}

	r = e.do("PUT", base+"/settings", `{"enabled":true}`)
	if r.status != 200 || r.meta()["enabled"] != true || r.meta()["source"] != "person" || r.meta()["state"] != "following" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for i := 0; i < 5; i++ {
		e.fake.WriteJournal("shop", "web", 6, "a.service", "a", fmt.Sprint("line ", i))
	}
	e.fake.WriteJournal("shop", "web", 3, "b.service", "b", "bad \x1b[2J thing")

	r = e.do("GET", base+"?order=asc", nil)
	recs, _ := r.meta()["records"].([]any)
	if r.status != 200 || len(recs) != 7 { // started + 5 + 1
		t.Fatalf("%d records: %s", len(recs), r.raw)
	}
	if recs[0].(map[string]any)["kind"] != "started" {
		t.Errorf("%v", recs[0])
	}
	bad := recs[6].(map[string]any)
	if bad["control"].(float64) != 1 || !strings.Contains(bad["message"].(string), "\x1b") || bad["severity"] != "err" {
		t.Errorf("the record keeps the facts and counts them: %v", bad)
	}
	if strings.Contains(string(r.raw), "written while off") {
		t.Error("a line written while logs were off")
	}

	// Filters.
	for q, want := range map[string]int{"?severity=err": 2, "?unit=b.service": 1, "?q=LINE%203": 1, "?q=nothing": 0, "?limit=2": 2} {
		got := e.do("GET", base+q, nil)
		n := len(got.meta()["records"].([]any))
		if got.status != 200 || n < want || (q != "?severity=err" && n != want) {
			t.Errorf("%s: %d %d: %s", q, got.status, n, got.raw)
		}
	}
	// Paging.
	p1 := e.do("GET", base+"?order=asc&limit=3", nil)
	next, _ := p1.meta()["next"].(string)
	if next == "" {
		t.Fatalf("%s", p1.raw)
	}
	p2 := e.do("GET", base+"?order=asc&limit=3&page="+next, nil)
	if p2.status != 200 || len(p2.meta()["records"].([]any)) != 3 {
		t.Errorf("%d %s", p2.status, p2.raw)
	}
	for _, bad := range []string{"?severity=loud", "?limit=0", "?limit=5000", "?order=sideways", "?since=yesterday", "?q=" + strings.Repeat("x", 300)} {
		if got := e.do("GET", base+bad, nil); got.status != 400 {
			t.Errorf("%s: %d", bad, got.status)
		}
	}

	// The status of the environment.
	env := e.do("GET", "/environments/shop/logs/status", nil)
	ms, _ := env.meta()["machines"].([]any)
	if env.status != 200 || len(ms) != 2 || env.meta()["store"] == nil {
		t.Fatalf("%d %s", env.status, env.raw)
	}
	if one := e.do("GET", "/environments/shop/logs/status?machines=db", nil); len(one.meta()["machines"].([]any)) != 1 {
		t.Errorf("%s", one.raw)
	}

	// Delete.
	d := e.do("DELETE", base, nil)
	if d.status != 200 || d.meta()["records"].(float64) < 7 {
		t.Fatalf("%d %s", d.status, d.raw)
	}
	if got := e.do("GET", base, nil); len(got.meta()["records"].([]any)) != 0 {
		t.Errorf("%s", got.raw)
	}

	// Off again; null forgets.
	if r := e.do("PUT", base+"/settings", `{"enabled":false}`); r.meta()["state"] != "off" {
		t.Errorf("%s", r.raw)
	}
	if r := e.do("PUT", base+"/settings", `{"enabled":null}`); r.meta()["source"] != "default" {
		t.Errorf("%s", r.raw)
	}
}

func TestFollowingLogsOverSSEResumesWithLastEventID(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	base := "/environments/shop/machines/web/logs"
	e.do("PUT", base+"/settings", `{"enabled":true}`)
	for i := 0; i < 3; i++ {
		e.fake.WriteJournal("shop", "web", 6, "a.service", "a", fmt.Sprint("old ", i))
	}
	all := e.do("GET", base+"?order=asc", nil).meta()["records"].([]any)
	second := all[1].(map[string]any)["id"].(string)

	s := e.stream(base+"/follow", "Last-Event-ID", second)
	first, ok := s.next()
	for ok && first.event == "" { // the opening comment
		first, ok = s.next()
	}
	if !ok || first.event != "status" || !strings.Contains(first.data, `"following"`) {
		t.Fatalf("%+v", first)
	}
	var got []string
	deadline := time.After(5 * time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for len(got) < 3 {
			ev, ok := s.next()
			if !ok {
				return
			}
			if ev.event == "record" {
				if ev.id == "" {
					t.Error("a record event without an id")
				}
				got = append(got, ev.data)
			}
		}
	}()
	time.Sleep(50 * time.Millisecond)
	e.fake.WriteJournal("shop", "web", 6, "a.service", "a", "live one")
	select {
	case <-done:
	case <-deadline:
		t.Fatalf("got %d: %v", len(got), got)
	}
	// Replay after the second record: old 1 and old 2 (records 3 and 4 of 4), then the live one.
	if !strings.Contains(got[0], "old 1") || !strings.Contains(got[1], "old 2") || !strings.Contains(got[2], "live one") {
		t.Errorf("%v", got)
	}
	if r := e.do("GET", base+"/follow?severity=loud", nil); r.status != 400 {
		t.Errorf("%d", r.status)
	}
}

package provision_test

import (
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

func TestMetricsEndpoints(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	base := "/environments/shop/machines/web/metrics"
	r := e.do("GET", base, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	m := r.meta()
	times, _ := m["times"].([]any)
	series, _ := m["series"].([]any)
	if len(times) < 200 || len(series) == 0 || m["step_seconds"].(float64) != 15 {
		t.Fatalf("%d points, %d series, step %v", len(times), len(series), m["step_seconds"])
	}
	first := series[0].(map[string]any)
	if first["name"] != "system.cpu.usage" || len(first["values"].([]any)) != len(times) {
		t.Fatalf("%v", first)
	}
	if ops, _ := m["operations"].([]any); len(ops) == 0 {
		t.Errorf("the up is not in the window: %s", r.raw)
	}

	// since, until and step.
	now := time.Now().UTC()
	q := "?since=" + now.Add(-2*time.Hour).Format(time.RFC3339) + "&step=60"
	if r := e.do("GET", base+q, nil); r.status != 200 || r.meta()["step_seconds"].(float64) != 60 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, bad := range []string{"?since=yesterday", "?until=1", "?step=0", "?step=x", "?since=" + now.Add(-48*time.Hour).Format(time.RFC3339),
		"?since=" + now.Format(time.RFC3339) + "&until=" + now.Add(-time.Hour).Format(time.RFC3339)} {
		if r := e.do("GET", base+bad, nil); r.status != 400 {
			t.Errorf("%s: %d", bad, r.status)
		}
	}
	if e.do("GET", "/environments/shop/machines/nope/metrics", nil).status != 404 {
		t.Error("an unknown machine")
	}

	// The latest values of the machines of an environment.
	l := e.do("GET", "/environments/shop/metrics", nil)
	if l.status != 200 {
		t.Fatalf("%d %s", l.status, l.raw)
	}
	ms := l.meta()["machines"].([]any)
	if len(ms) != 2 || ms[0].(map[string]any)["machine"] != "web" || len(ms[0].(map[string]any)["values"].([]any)) == 0 {
		t.Fatalf("%s", l.raw)
	}
	// db was not started: no values, and a reason.
	if db := ms[1].(map[string]any); len(db["values"].([]any)) != 0 || len(db["unavailable"].([]any)) == 0 {
		t.Errorf("%v", db)
	}
	if r := e.do("GET", "/environments/shop/metrics?machines=web", nil); len(r.meta()["machines"].([]any)) != 1 {
		t.Errorf("%s", r.raw)
	}
	if r := e.do("GET", "/environments/shop/metrics?machines=nobody", nil); r.status != 200 || len(r.meta()["machines"].([]any)) != 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if e.do("GET", "/environments/none/metrics", nil).status != 404 {
		t.Error("an unknown environment")
	}

	// A machine that is not running has no figures, and says why.
	e.waitOp(e.do("POST", "/environments/shop/:halt", `{}`))
	h := e.do("GET", base, nil).meta()
	if len(h["series"].([]any)) != 0 || len(h["unavailable"].([]any)) == 0 || h["unavailable"].([]any)[0].(map[string]any)["reason"] == "" {
		t.Errorf("%v", h)
	}

	// The trend: one answer for the machines that run, with processors, memory, disk and network.
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	tr := e.do("GET", "/environments/shop/metrics/trend?since="+time.Now().UTC().Add(-30*time.Minute).Format(time.RFC3339)+"&step=30", nil)
	if tr.status != 200 {
		t.Fatalf("%d %s", tr.status, tr.raw)
	}
	tm := tr.meta()["machines"].([]any)
	if len(tm) != 1 || tm[0].(map[string]any)["machine"] != "web" || tr.meta()["step_seconds"].(float64) != 30 {
		t.Fatalf("only web runs: %s", tr.raw)
	}
	w := tm[0].(map[string]any)
	if n := len(w["times"].([]any)); n < 50 || len(w["cpu"].([]any)) != n || len(w["memory"].([]any)) != n {
		t.Errorf("%d times, %d cpu, %d memory", n, len(w["cpu"].([]any)), len(w["memory"].([]any)))
	}
	for _, k := range []string{"disk_read", "disk_write", "network_receive", "network_transmit"} {
		if a, ok := w[k].([]any); !ok || (len(a) != 0 && len(a) != len(w["times"].([]any))) {
			t.Errorf("%s: %v", k, w[k])
		}
	}
	for _, bad := range []string{"?since=yesterday", "?step=0"} {
		if r := e.do("GET", "/environments/shop/metrics/trend"+bad, nil); r.status != 400 {
			t.Errorf("%s: %d", bad, r.status)
		}
	}
	if e.do("GET", "/environments/none/metrics/trend", nil).status != 404 {
		t.Error("an unknown environment")
	}
}

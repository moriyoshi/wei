package provision_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/introspect"
	"github.com/moriyoshi/wei/internal/introspect/catalog"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// twoMachines offers machines web and db of the environment shop to the service, and attaches nothing.
type twoMachines struct{}

func (twoMachines) IntrospectMachines(context.Context) ([]engine.IntrospectMachine, error) {
	var out []engine.IntrospectMachine
	for _, m := range []string{"web", "db"} {
		out = append(out, engine.IntrospectMachine{Env: "shop", Machine: m, ID: m, Running: false})
	}
	return out, nil
}
func (twoMachines) RelayAttach(context.Context, string, string, string, agentapi.RelayConfig) (*mux.Session, error) {
	return nil, engine.Conflict("not running")
}
func (twoMachines) RelayDetach(context.Context, string, string, string) error { return nil }

func introspectEnv(t *testing.T, origin string, cfg introspect.Config) *env {
	t.Helper()
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		cfg.Enabled = true
		cfg.MaxScope = catalog.Environment
		svc, err := introspect.New(introspect.Options{Dir: t.TempDir(), Config: cfg, Engine: twoMachines{}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(svc.Close)
		d.Introspect = svc
	})
	e.put("shop")
	return e
}

func TestIntrospectionOffAnswersAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("GET", "/introspection", nil)
	if r.status != 200 || r.meta()["enabled"] != false {
		t.Errorf("%d %s", r.status, r.raw)
	}
	r = e.do("POST", "/environments/shop/machines/web/introspection/grants", `{"tool":"observe","scope":"self"}`)
	if r.status != 409 || r.meta()["code"] != api.CodeIntrospectionOff {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/introspection/log", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestIntrospectionGrantsThroughTheAPI(t *testing.T) {
	e := introspectEnv(t, "", introspect.Config{})
	base := "/environments/shop/machines/web/introspection"
	r := e.do("GET", base, nil)
	if r.status != 200 || r.meta()["endpoint"].(map[string]any)["on"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("POST", base+"/grants", `{"tool":"observe","scope":"self"}`)
	if r.status != 200 || len(r.meta()["grants"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// What is wrong is refused, naming the field; what can never be granted says so with a code.
	for body, want := range map[string][2]string{
		`{"tool":"token_create","scope":"self"}`:                     {"/tool", api.CodeIntrospectionNever},
		`{"tool":"egress_allow","scope":"self"}`:                     {"/tool", api.CodeIntrospectionNever},
		`{"tool":"nothing_like_it","scope":"self"}`:                  {"/tool", ""},
		`{"tool":"terminal","scope":"environment"}`:                  {"/scope", ""},
		`{"tool":"observe","scope":"universe"}`:                      {"/scope", ""},
		`{"tool":"observe","scope":"machines","machines":["ghost"]}`: {"/machines/0", ""},
		`{"tool":"observe","scope":"machines"}`:                      {"/machines", ""},
	} {
		r := e.do("POST", base+"/grants", body)
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != want[0] || (want[1] != "" && fs[0]["code"] != want[1]) {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("POST", base+"/grants", `{"tool":"observe","scope":"self","bogus":1}`); r.status < 400 {
		t.Errorf("an unknown field: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/machines/ghost/introspection/grants", `{"tool":"observe","scope":"self"}`); r.status != 404 {
		t.Errorf("a machine that is not there: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/proposals", `{"decision":"adopt","id":"ip_000000000000"}`); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/proposals", `{"decision":"whatever"}`); r.status != 400 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	r = e.do("PUT", base, `{"enabled":true}`)
	if r.status != 200 || r.meta()["endpoint"].(map[string]any)["on"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("DELETE", base+"/grants?tool=observe", nil)
	if r.status != 200 || len(r.meta()["grants"].([]any)) != 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base+"/grants", nil); r.status != 400 {
		t.Errorf("a revocation names the tool: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/introspection/log?machine=web", nil); r.status != 400 {
		t.Errorf("machine needs environment: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/introspection", nil)
	if r.status != 200 || len(r.meta()["groups"].([]any)) != 8 || len(r.meta()["never_grantable"].([]any)) == 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestIntrospectionHonorsTheDaemonsCaps(t *testing.T) {
	e := introspectEnv(t, "", introspect.Config{AllowTools: []string{"observe"}, MaxScope: catalog.Self})
	base := "/environments/shop/machines/web/introspection/grants"
	if r := e.do("POST", base, `{"tool":"terminal","scope":"self"}`); r.status != 409 || r.meta()["code"] != api.CodeIntrospectionCap {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// What machines' AI agents may use is not decided over plain http from another computer.
func TestIntrospectionDecisionsNeedASecureOrigin(t *testing.T) {
	e := introspectEnv(t, "http://192.0.2.7:8460", introspect.Config{})
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/environments/shop/machines/web/introspection/grants", `{"tool":"observe","scope":"self"}`},
		{"DELETE", "/environments/shop/machines/web/introspection/grants?tool=observe", ``},
		{"PUT", "/environments/shop/machines/web/introspection", `{"enabled":true}`},
		{"POST", "/environments/shop/machines/web/introspection/proposals", `{"decision":"adopt"}`},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		r := e.do(c.method, c.path, body)
		if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	// Looking is fine.
	if r := e.do("GET", "/environments/shop/machines/web/introspection", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// The state stream carries `introspection` after the snapshot, and again when a grant, an endpoint or a decision changes what the
// overview says: the web UI's tray and machine page follow it instead of asking again and again.
func TestIntrospectionEventFollowsGrantsAndEndpoint(t *testing.T) {
	e := introspectEnv(t, "", introspect.Config{})
	s := e.stream("/events")
	// next reads until an `introspection` event comes and gives its machines (by name) as the overview lists them.
	next := func() map[string]map[string]any {
		t.Helper()
		for range 40 {
			ev, ok := s.next()
			if !ok {
				t.Fatal("the stream ended")
			}
			if ev.event != "introspection" {
				continue
			}
			var body struct {
				Kind          string `json:"kind"`
				Introspection struct {
					Enabled bool             `json:"enabled"`
					Groups  []map[string]any `json:"groups"`
					Never   []map[string]any `json:"never_grantable"`
					Machine []map[string]any `json:"machines"`
				} `json:"introspection"`
			}
			if err := json.Unmarshal([]byte(ev.data), &body); err != nil {
				t.Fatalf("%v: %s", err, ev.data)
			}
			if body.Kind != "introspection" || !body.Introspection.Enabled || len(body.Introspection.Groups) != 8 || len(body.Introspection.Never) == 0 {
				t.Fatalf("not the overview: %s", ev.data)
			}
			out := map[string]map[string]any{}
			for _, m := range body.Introspection.Machine {
				out[m["machine"].(string)] = m
			}
			return out
		}
		t.Fatal("no introspection event")
		return nil
	}
	if got := next(); len(got) != 0 {
		t.Fatalf("nothing is granted yet: %v", got)
	}
	base := "/environments/shop/machines/web/introspection"
	if r := e.do("POST", base+"/grants", `{"tool":"observe","scope":"self"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := next(); got["web"] == nil || got["web"]["grants"] != float64(1) {
		t.Fatalf("a grant does not show: %v", got)
	}
	if r := e.do("PUT", base, `{"enabled":true}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := next(); got["web"] == nil || got["web"]["endpoint"].(map[string]any)["on"] != true {
		t.Fatalf("the endpoint turned on does not show: %v", got)
	}
	if r := e.do("DELETE", base+"/grants?tool=observe", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := next(); got["web"] == nil || got["web"]["grants"] != float64(0) {
		t.Fatalf("a revocation does not show: %v", got)
	}
}

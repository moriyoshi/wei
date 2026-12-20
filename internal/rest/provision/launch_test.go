package provision_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

func (e *env) boxID(name, typ string) string {
	e.t.Helper()
	body := map[string]any{"name": name}
	if typ != "" {
		body["type"] = typ
	}
	e.waitOp(e.do("POST", "/boxes", body))
	for _, b := range e.do("GET", "/boxes", nil).body["metadata"].([]any) {
		m := b.(map[string]any)
		if m["name"] == name && (typ == "" || m["type"] == typ) {
			return m["id"].(string)
		}
	}
	e.t.Fatalf("box %s not listed", name)
	return ""
}

func TestLaunchBoxEndpoint(t *testing.T) {
	e := newEnv(t, provision.Socket)
	id := e.boxID("team/web", "vm")

	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{
		"name": "scratch", "cpus": 2, "memory_mib": 512,
		"forwarded_ports": []any{map[string]any{"type": "forwarded_port", "guest": 80, "host": 18080}},
	})
	op := e.waitOp(r)
	if op["action"] != "up" || op["status"] != "succeeded" || op["environment"] != "scratch" {
		t.Fatalf("%v", op)
	}
	env := e.do("GET", "/environments/scratch", nil).meta()
	if env["launched_from"] != "team/web" {
		t.Fatalf("%v", env)
	}
	if _, has := env["project_path"]; has {
		t.Fatalf("a launched environment must have no project_path: %v", env)
	}
	m := env["machines"].([]any)[0].(map[string]any)
	if m["name"] != "scratch" || m["type"] != "vm" || m["box"] != "team/web" || m["state"] != "running" {
		t.Fatalf("%v", m)
	}
	if ports := m["ports"].([]any); len(ports) != 1 || ports[0].(map[string]any)["host"] != float64(18080) {
		t.Fatalf("%v", m["ports"])
	}
	list := e.do("GET", "/environments", nil).body["metadata"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["launched_from"] != "team/web" {
		t.Fatalf("%v", list)
	}
	spec := e.do("GET", "/environments/scratch/spec", nil).meta()
	if _, has := spec["project_path"]; has || spec["owner"].(map[string]any)["uid"] != float64(1000) {
		t.Fatalf("%v", spec)
	}

	// Destroying the machine forgets the environment, and the log stays.
	d := e.waitOp(e.do("POST", "/environments/scratch/:destroy", map[string]any{}))
	if d["status"] != "succeeded" {
		t.Fatalf("%v", d)
	}
	if r := e.do("GET", "/environments/scratch", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	if r := e.do("GET", "/operations/"+d["id"].(string), nil); r.status != 200 {
		t.Fatalf("the operation vanished: %d", r.status)
	}
	if r := e.do("GET", "/operations/"+d["id"].(string)+"/events", nil, "Accept", "text/event-stream"); r.status != 200 || !strings.Contains(string(r.raw), "event: done") {
		t.Fatalf("the log is unreadable: %d %s", r.status, r.raw)
	}
}

func TestLaunchBoxEndpointErrors(t *testing.T) {
	e := newEnv(t, provision.Socket)
	id := e.boxID("team/web", "")
	path := "/boxes/" + id + "/:launch"

	if r := e.do("POST", "/boxes/not-an-id/:launch", map[string]any{"name": "x"}); r.status != 400 {
		t.Fatalf("bad id: %d", r.status)
	}
	if r := e.do("POST", "/boxes/abcdef012345/:launch", map[string]any{"name": "x"}); r.status != 404 {
		t.Fatalf("unknown box: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", path, nil); r.status != 400 {
		t.Fatalf("no body: %d", r.status)
	}
	if r := e.do("POST", path, `[]`); r.status != 400 {
		t.Fatalf("array: %d", r.status)
	}
	r := e.do("POST", path, map[string]any{"name": "bad name", "cpus": 0, "image": "x"})
	if r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	got := map[string]bool{}
	for _, f := range r.fields() {
		got[f["pointer"].(string)] = true
	}
	for _, p := range []string{"/name", "/cpus", "/image"} {
		if !got[p] {
			t.Fatalf("no error at %s: %v", p, r.fields())
		}
	}
	// Reserved and duplicated ports are reported against the launch's fields.
	r = e.do("POST", path, map[string]any{"name": "ports", "forwarded_ports": []any{
		map[string]any{"type": "forwarded_port", "guest": 80, "host": 8460},
		map[string]any{"type": "forwarded_port", "guest": 80, "host": 8081},
	}})
	got = map[string]bool{}
	for _, f := range r.fields() {
		got[f["pointer"].(string)] = true
	}
	if r.status != 400 || !got["/forwarded_ports/0/host"] || !got["/forwarded_ports/1/guest"] {
		t.Fatalf("%d %v", r.status, r.fields())
	}
	if r := e.do("GET", "/environments/ports", nil); r.status != 404 {
		t.Fatalf("a refused launch left an environment: %d", r.status)
	}

	if r := e.do("POST", path, `{"name":"x"}`, "Content-Type", "text/plain"); r.status != 415 {
		t.Fatalf("%d", r.status)
	}
	e.waitOp(e.do("POST", path, map[string]any{"name": "scratch"}))
	if r := e.do("POST", path, map[string]any{"name": "scratch"}); r.status != 409 {
		t.Fatalf("name taken: %d %s", r.status, r.raw)
	}
	e.put("shop")
	if r := e.do("POST", path, map[string]any{"name": "shop"}); r.status != 409 {
		t.Fatalf("name of an ordinary environment: %d", r.status)
	}
	if r := e.do("GET", path, nil); r.status != 405 || r.header.Get("Allow") != "POST" {
		t.Fatalf("%d %q", r.status, r.header.Get("Allow"))
	}
}

// A spec PUT without project_path or owner, for an environment without
// synced folders, is accepted; with folders it is not.
func TestPutWithoutProjectPath(t *testing.T) {
	e := newEnv(t, provision.Socket)
	body := map[string]any{"machines": []any{map[string]any{"name": "web", "box": "debian"}}}
	if r := e.do("PUT", "/environments/bare", body); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	body["machines"].([]any)[0].(map[string]any)["synced_folders"] = []any{map[string]any{"host": "/h", "guest": "/g"}}
	r := e.do("PUT", "/environments/bare", body)
	if r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	got := map[string]bool{}
	for _, f := range r.fields() {
		got[f["pointer"].(string)] = true
	}
	if !got["/project_path"] || !got["/owner"] {
		t.Fatalf("%v", r.fields())
	}
}

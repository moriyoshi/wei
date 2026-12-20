package provision_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

// POST :restart-app is an operation; a machine with no application of its box, or one that does not run, is refused 409 naming
// /machine/lifecycle/launcher; the body is optional and strict; :reload takes no restart_app (400 at /restart_app) and :up takes only a boolean.
func TestRestartAppRefusesWhatCannotBeRestartedNamingTheField(t *testing.T) {
	e := newEnvAt(t, provision.Socket, "")
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", map[string]any{"machines": []string{"web"}}))
	const url = "/environments/shop/machines/web/:restart-app"
	r := e.do("POST", url, nil)
	if r.status != 409 || !strings.Contains(string(r.raw), "/machine/lifecycle/launcher") {
		t.Fatalf("a machine with no application: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", url, map[string]any{"force": true}); r.status != 400 {
		t.Fatalf("an unknown field: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/machines/nope/:restart-app", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/:reload", map[string]any{"restart_app": true}); r.status != 400 || !strings.Contains(string(r.raw), "/restart_app") {
		t.Fatalf("reload took restart_app: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/:up", map[string]any{"restart_app": "yes"}); r.status != 400 {
		t.Fatalf("a restart_app that is not a boolean: %d %s", r.status, r.raw)
	}
	// The operation is waited for: left running, it wrote into the test's folder while the folder was being removed.
	e.waitOp(e.do("POST", "/environments/shop/:up", map[string]any{"restart_app": true}))
}

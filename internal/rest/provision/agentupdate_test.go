package provision_test

import (
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

func updateEnv(t *testing.T) *env {
	t.Helper()
	e := newEnvAt(t, provision.Socket, "")
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", map[string]any{"machines": []string{"web"}}))
	return e
}

// "Update now": the state comes back; a Windows machine with a terminal open is refused by name unless force is said; a machine
// that is not running or unknown is refused; the body is optional and strict.
func TestUpdateNowAnswersWithTheStateAndRefusesWithATerminalOpenUnlessForced(t *testing.T) {
	e := updateEnv(t)
	const url = "/environments/shop/machines/web/:update-agent"
	e.fake.SetAgentUpdate("shop", "web", &api.AgentUpdate{State: api.AgentUpdateFailed, Reason: api.AgentReasonError, Detail: "boom"})
	if m := e.do("GET", "/environments/shop/machines/web", nil); m.meta()["agent"].(map[string]any)["update"].(map[string]any)["state"] != "failed" {
		t.Fatalf("%s", m.raw)
	}
	r := e.do("POST", url, nil)
	if r.status != 200 || r.meta()["state"] != "updating" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e.fake.SetTerminalOpen("shop", "web", true)
	r = e.do("POST", url, map[string]any{})
	if r.status != 409 || r.meta()["code"] != api.CodeTerminalOpen {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("POST", url, map[string]any{"force": true})
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := e.fake.AgentUpdates("shop", "web"); len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("%v", got)
	}
	if r = e.do("POST", url, map[string]any{"force": "yes"}); r.status != 400 {
		t.Fatalf("a body that is not the request: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", url, map[string]any{"froce": true}); r.status != 400 {
		t.Fatalf("an unknown field: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/machines/nope/:update-agent", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

package provision_test

import (
	"net/http"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/service"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// sshAgentEnv is a daemon with the ssh-agent service on (no machines of its own: the policy and the questions need none) and an environment shop.
func sshAgentEnv(t *testing.T, origin string, cfg sshagent.Config) *env {
	t.Helper()
	e, _ := sshAgentEnvSvc(t, origin, cfg)
	return e
}

// sshAgentEnvSvc is sshAgentEnv, and the service too.
func sshAgentEnvSvc(t *testing.T, origin string, cfg sshagent.Config) (*env, *sshagent.Service) {
	t.Helper()
	var svc *sshagent.Service
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		cfg.Enabled = true
		var err error
		svc, err = sshagent.New(sshagent.Options{Config: cfg, Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(svc.Close)
		d.SSHAgent = svc
		d.Services = service.NewHub(nil) // what the daemon does: the service is told what happens to the spec and the machines
		d.Services.Add(svc)
	})
	e.put("shop")
	return e, svc
}

func TestSSHAgentOffAnswersAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	// The overview and a machine say that it is off; what needs the service is refused with a code.
	for _, p := range []string{"/ssh-agent", "/environments/shop/machines/web/ssh-agent"} {
		r := e.do("GET", p, nil)
		if r.status != 200 || r.meta()["enabled"] != false {
			t.Errorf("%s: %d %s", p, r.status, r.raw)
		}
	}
	for _, c := range [][2]string{{"GET", "/environments/shop/ssh-agent/pending"}, {"PUT", "/environments/shop/machines/web/ssh-agent"}} {
		r := e.do(c[0], c[1], map[string]any{"enabled": true})
		if r.status != 409 || r.meta()["code"] != api.CodeSSHAgentOff {
			t.Errorf("%s %s: %d %s", c[0], c[1], r.status, r.raw)
		}
	}
}

func TestSSHAgentPolicyThroughTheAPI(t *testing.T) {
	e := sshAgentEnv(t, "", sshagent.Config{})
	base := "/environments/shop/machines/web/ssh-agent"
	r := e.do("GET", base, nil)
	if r.status != 200 || r.meta()["enabled"] != false {
		t.Fatalf("a machine that did not ask has no forwarding: %d %s", r.status, r.raw)
	}
	fp := "SHA256:" + "B0123456789abcdefghijklmnopqrstuvwxyzABCDE" + "A"[:1]
	r = e.do("PUT", base, `{"enabled":true,"confirm":"each","keys":["`+fp+`"]}`)
	if r.status != 200 || r.meta()["enabled"] != true || r.meta()["origin"] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// What is wrong is refused, naming the field.
	for body, pointer := range map[string]string{
		`{"enabled":true,"keys":["nope"]}`:      "/keys/0",
		`{"enabled":true,"confirm":"maybe"}`:    "/confirm",
		`{"enabled":true,"source":"somewhere"}`: "/source",
	} {
		r := e.do("PUT", base, body)
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != pointer {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("PUT", base, `{"enabled":true,"bogus":1}`); r.status < 400 {
		t.Errorf("an unknown field: %d %s", r.status, r.raw)
	}
	// An answer to a question that was never asked, and an environment that does not exist.
	if r := e.do("POST", "/environments/shop/ssh-agent/pending/sa_0000", `{"decision":"allow"}`); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/nope/ssh-agent/pending", nil); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base, nil); r.status != 200 || r.meta()["enabled"] != false {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// The environment's spec and its deletion reach the service through the service contract (internal/service), not through the handlers: the
// Vagrantfile's policy is applied by the PUT of the spec, and the deletion of the environment forgets every machine's.
func TestSSHAgentFollowsTheSpecAndTheEnvironmentsDeletion(t *testing.T) {
	e := sshAgentEnv(t, "", sshagent.Config{})
	spec := specBody()
	spec["machines"].([]any)[0].(map[string]any)["ssh"] = map[string]any{"forward_agent": true}
	if r := e.do("PUT", "/environments/shop", spec); r.status != 200 {
		t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
	base := "/environments/shop/machines/web/ssh-agent"
	if r := e.do("GET", base, nil); r.status != 200 || r.meta()["enabled"] != true || r.meta()["origin"] != "vagrantfile" {
		t.Fatalf("the spec's forwarding was not applied: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", base, `{"enabled":true,"confirm":"never"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/environments/shop?volumes=delete", nil); r.status != 200 && r.status != 204 {
		t.Fatalf("DELETE: %d %s", r.status, r.raw)
	}
	e.put("shop")
	if r := e.do("GET", base, nil); r.status != 200 || r.meta()["enabled"] != false || r.meta()["origin"] == "person" {
		t.Errorf("a deleted environment's policy came back: %d %s", r.status, r.raw)
	}
}

// What machines may sign is not decided over plain http from another computer, as a secret isn't set.
func TestSSHAgentDecisionsNeedASecureOrigin(t *testing.T) {
	e := sshAgentEnv(t, "http://192.0.2.7:8460", sshagent.Config{})
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/environments/shop/machines/web/ssh-agent", `{"enabled":true}`},
		{"DELETE", "/environments/shop/machines/web/ssh-agent", ``},
		{"POST", "/environments/shop/ssh-agent/pending/sa_1", `{"decision":"allow"}`},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		r := e.do(c.method, c.path, body)
		if r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	// Reading is not deciding.
	if r := e.do("GET", "/environments/shop/ssh-agent/pending", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// A machine that forwards, whose session (a web terminal) has no agent to use, says so through the API: that is how a person learns why
// SSH_AUTH_SOCK is not set.
func TestSSHAgentMachineSaysWhyASessionHasNoSocket(t *testing.T) {
	e, svc := sshAgentEnvSvc(t, "", sshagent.Config{})
	base := "/environments/shop/machines/web/ssh-agent"
	if r := e.do("PUT", base, `{"enabled":true,"confirm":"never"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", base, nil); r.status != 200 || r.meta()["last_session"] != nil || r.meta()["global"] != "absent" {
		t.Fatalf("before a session: %d %s", r.status, r.raw)
	}
	if s, err := svc.Begin(t.Context(), "shop", "web", "dev", ""); s != nil || err != nil {
		t.Fatalf("Begin = %v, %v", s, err)
	}
	r := e.do("GET", base, nil)
	ls, _ := r.meta()["last_session"].(map[string]any)
	if r.status != 200 || ls == nil || ls["socket"] != false || ls["why"] != api.SSHAgentWhyNoAgent || ls["at"] == nil {
		t.Fatalf("last_session: %d %s", r.status, r.raw)
	}
	if msg, _ := ls["message"].(string); msg == "" {
		t.Errorf("last_session has no message: %s", r.raw)
	}
}

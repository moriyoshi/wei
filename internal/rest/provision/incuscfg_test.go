package provision_test

import (
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/incuscfg"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/service"
)

func incusConfigEnv(t *testing.T, origin string, force api.Isolation) *env {
	t.Helper()
	return newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		svc, err := incuscfg.New(incuscfg.Options{Dir: t.TempDir(), Force: force})
		if err != nil {
			t.Fatal(err)
		}
		fake := d.Engine.(*enginetest.Fake)
		svc.Bind(d.Engine, fake.RefreshEnvironment)
		fake.SetIncusConfig(svc)
		d.IncusConfig = svc
		d.ForceIsolation = force
		d.Services = service.NewHub(nil)
		d.Services.Add(svc)
	})
}

func incusSpec(cfg map[string]any, egress map[string]any) map[string]any {
	m := map[string]any{"name": "web", "box": "images:debian/13/cloud", "incus_config": cfg}
	if egress != nil {
		m["egress"] = egress
	}
	return map[string]any{"project_path": "/home/u/shop", "owner": map[string]any{"uid": 1000, "gid": 1000}, "machines": []any{m}}
}

func TestIncusConfigProposalFlowThroughTheAPI(t *testing.T) {
	e := incusConfigEnv(t, "", "")
	spec := incusSpec(map[string]any{"user.note": "x", "raw.lxc": "lxc.cap.drop=", "security.nesting": "true"}, nil)
	if r := e.do("PUT", "/environments/shop", spec); r.status != 200 {
		t.Fatalf("a spec with keys that are only not on the list is refused: %d %s", r.status, r.raw)
	}
	base := "/environments/shop/machines/web/incus-config"
	r := e.do("GET", base, nil)
	if r.status != 200 || len(r.meta()["applied"].([]any)) != 1 || len(r.meta()["held"].([]any)) != 2 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	held := r.meta()["held"].([]any)[0].(map[string]any)
	if held["state"] != "pending" || held["reason"] == "" || held["class"] == "" {
		t.Errorf("a held key shows no reason: %v", held)
	}
	// The machine's view in the environment carries the card too.
	env := e.do("GET", "/environments/shop", nil).meta()
	ms := env["machines"].([]any)[0].(map[string]any)
	ic, _ := ms["incus_config"].(map[string]any)
	if len(ic["held"].([]any)) != 2 {
		t.Errorf("the machine's view: %v", ms)
	}
	// A value that is not what was shown is 409 and changes nothing.
	r = e.do("POST", base+"/:decide", `{"decision":"allow","keys":[{"key":"raw.lxc","value":"something else"}]}`)
	if r.status != 409 || r.meta()["code"] != api.CodeIncusConfigChanged {
		t.Errorf("%d %s", r.status, r.raw)
	}
	r = e.do("POST", base+"/:decide", `{"decision":"allow","keys":[{"key":"security.nesting","value":"true"}]}`)
	if r.status != 200 || len(r.meta()["allowed"].([]any)) != 1 || len(r.meta()["applied"].([]any)) != 2 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The machine is out of date only when it exists; here it is not made yet, so the view just says what it holds.
	r = e.do("POST", base+"/:decide", `{"decision":"revoke","keys":[{"key":"security.nesting","value":"true"}]}`)
	if r.status != 200 || len(r.meta()["allowed"].([]any)) != 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// What is wrong is refused naming the field.
	for body, ptr := range map[string]string{
		`{"decision":"allow","keys":[]}`:                                       "/keys",
		`{"decision":"maybe","keys":[{"key":"a","value":"b"}]}`:                "/decision",
		`{"decision":"allow","keys":[{"key":"user.wei.managed","value":"x"}]}`: "/keys/0/key",
		`{"decision":"allow","keys":[{"key":"volatile.x","value":"x"}]}`:       "/keys/0/key",
	} {
		r := e.do("POST", base+"/:decide", body)
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != ptr {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r := e.do("GET", "/environments/shop/machines/ghost/incus-config", nil); r.status != 404 {
		t.Errorf("a machine that is not there: %d", r.status)
	}
}

// A hostile Vagrantfile: the daemon's own labels are refused naming the field, raw.lxc on an isolated machine too (and nothing can allow it),
// and with force_isolation the machine that says nothing is judged as an isolated one.
func TestIncusConfigHostileSpecsAreRefusedNamingTheField(t *testing.T) {
	e := incusConfigEnv(t, "", "")
	for _, k := range []string{"user.wei.managed", "user.wei.environment", "volatile.eth0.hwaddr", "image.os"} {
		r := e.do("PUT", "/environments/shop", incusSpec(map[string]any{k: "x"}, nil))
		fs := r.fields()
		if r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != "/machines/0/incus_config/"+k {
			t.Errorf("%s: %d %s", k, r.status, r.raw)
		}
	}
	r := e.do("PUT", "/environments/shop", incusSpec(map[string]any{"raw.lxc": "lxc.net.1.type=phys"}, map[string]any{"isolation": "alone"}))
	if fs := r.fields(); r.status != 400 || len(fs) == 0 || fs[0]["pointer"] != "/machines/0/incus_config/raw.lxc" || fs[0]["code"] != api.CodeIncusConfigRefused {
		t.Errorf("raw.lxc on an isolated machine: %d %s", r.status, r.raw)
	}
	f := incusConfigEnv(t, "", api.IsolationPeers)
	if r := f.do("PUT", "/environments/shop", incusSpec(map[string]any{"raw.qemu": "-netdev user,id=n"}, nil)); r.status != 400 {
		t.Errorf("raw.qemu under force_isolation: %d %s", r.status, r.raw)
	}
	// The same key on a machine that is not isolated is a proposal.
	if r := e.do("PUT", "/environments/shop", incusSpec(map[string]any{"raw.lxc": "lxc.cap.drop="}, nil)); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestIncusConfigDecisionsNeedASecureOrigin(t *testing.T) {
	e := incusConfigEnv(t, "http://192.0.2.7:8460", "")
	if r := e.do("PUT", "/environments/shop", incusSpec(map[string]any{"raw.lxc": "x"}, nil)); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("POST", "/environments/shop/machines/web/incus-config/:decide", `{"decision":"allow","keys":[{"key":"raw.lxc","value":"x"}]}`)
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/machines/web/incus-config", nil); r.status != 200 {
		t.Errorf("looking is fine: %d %s", r.status, r.raw)
	}
}

func TestIncusConfigAllowlistRoute(t *testing.T) {
	e := incusConfigEnv(t, "", "")
	r := e.do("GET", "/incus-config/allowlist", nil)
	m := r.meta()
	if r.status != 200 || len(m["safe"].([]any)) == 0 || len(m["held"].([]any)) == 0 || len(m["never"].([]any)) == 0 || len(m["isolated_never"].([]any)) == 0 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// A daemon with no service answers the built-in list and 501 for a machine.
	n := newEnv(t, provision.Socket)
	n.put("shop")
	if r := n.do("GET", "/incus-config/allowlist", nil); r.status != 200 {
		t.Errorf("%d", r.status)
	}
	if r := n.do("GET", "/environments/shop/machines/web/incus-config", nil); r.status != 501 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

var _ engine.IncusConfigGate = (*incuscfg.Service)(nil)

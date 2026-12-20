package provision_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// pluginEgressEnv is a daemon with the egress service and one plugin (`gossip`, in the environment shop) that has a way out: its subject is a running
// "machine" with a real guest agent, and its manifest asks for pypi.org:443 and for the daemon's rules.
func pluginEgressEnv(t *testing.T, origin string) (*env, *egress.Service) {
	t.Helper()
	var svc *egress.Service
	host := egresstest.NewHost(t)
	host.Add("shop", api.PluginSubject("gossip"))
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		ref := egress.NewRefuserWith(nil)
		var err error
		svc, err = egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: host, Refuser: ref, Dialer: egresstest.NewInternet(t).Dialer(ref), ReconcileEvery: 50 * time.Millisecond,
			Dir: filepath.Join(t.TempDir(), "egress")})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		t.Cleanup(svc.Close)
		d.Egress = svc
	})
	e.put("shop")
	svc.SetDeclared("shop", "gossip", egress.Declared{Entries: []string{"pypi.org:443"}, Daemon: true})
	waitFor(t, func() bool { _, ok := svc.PluginEgress("shop", "gossip"); return ok })
	return e, svc
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it did not happen")
}

func TestAPluginsWayOutAndItsRulesThroughTheAPI(t *testing.T) {
	e, svc := pluginEgressEnv(t, "")
	base := "/environments/shop/plugins/gossip/egress"
	r := e.do("GET", base, nil)
	if r.status != 200 || r.meta()["plugin"] != "gossip" || r.meta()["daemon_rules"] != true || r.meta()["kind"] != "first_party" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got, _ := r.meta()["declared"].([]any); len(got) != 1 || got[0] != "pypi.org:443" {
		t.Errorf("declared: %s", r.raw)
	}
	// A plugin with no way out of its own has no route, and so does a name that is not one.
	if r := e.do("GET", "/environments/shop/plugins/certs/egress", nil); r.status != 404 {
		t.Errorf("a plugin with none: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/plugins/Bad Name/egress", nil); r.status != 400 && r.status != 404 {
		t.Errorf("a bad name: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/nope/plugins/gossip/egress", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}

	// A destination the manifest asks for; one it does not (naming /host); one that names a machine (naming /machine).
	r = e.do("POST", base+"/rules", `{"host":"pypi.org","ports":[443]}`)
	if r.status != 200 || r.meta()["plugin"] != "gossip" || r.meta()["source"] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id, _ := r.meta()["id"].(string)
	r = e.do("POST", base+"/rules", `{"host":"evil.example","ports":[443]}`)
	f := firstField(r)
	if r.status != 400 || f["pointer"] != "/host" || f["code"] != api.CodeEgressNotDeclared {
		t.Errorf("%d %s", r.status, r.raw)
	}
	r = e.do("POST", base+"/rules", `{"host":"pypi.org","machine":"web"}`)
	if f := firstField(r); r.status != 400 || f["pointer"] != "/machine" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// A deny for anything is the person's to make.
	if r := e.do("POST", base+"/rules", `{"host":"ads.example","action":"deny"}`); r.status != 200 {
		t.Errorf("a deny: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/rules", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	} else if list, _ := r.body["metadata"].([]any); len(list) != 2 {
		t.Errorf("the plugin's rules: %s", r.raw)
	}
	// The environment's own rule list has them too, with who they are for; a machine's rule is not the plugin's.
	if r := e.do("POST", "/environments/shop/egress/rules", `{"host":"mirror.example","ports":[443]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/rules", nil); len(r.body["metadata"].([]any)) != 2 {
		t.Errorf("an environment's rule is in the plugin's list: %s", r.raw)
	}
	if r := e.do("PATCH", base+"/rules/"+id, `{"host":"pypi.org","ports":[80]}`); r.status != 400 {
		t.Errorf("a port the manifest did not ask for: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base+"/rules/"+id, nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base+"/rules/"+id, nil); r.status != 200 { // (as for a machine's rule: removing what is gone is not an error)
		t.Errorf("twice: %d %s", r.status, r.raw)
	}

	// The daemon's rule is the daemon's: neither route changes it.
	if errs := svc.SyncPluginDaemon("shop", "gossip", "remote:origin", "gossip remote origin", []egress.DaemonRule{{Rule: egress.Rule{Action: egress.Allow, Host: "git.example.org", Ports: []int{443}, Proto: "tcp"}}}, "Gossip remote origin"); len(errs) > 0 {
		t.Fatal(errs)
	}
	var daemonID string
	for _, x := range e.do("GET", base+"/rules", nil).body["metadata"].([]any) {
		if m := x.(map[string]any); m["source"] == "daemon" {
			daemonID = m["id"].(string)
			if m["plugin"] != "gossip" {
				t.Errorf("a daemon rule for a plugin has no plugin: %v", m)
			}
		}
	}
	if daemonID == "" {
		t.Fatal("no daemon rule is listed")
	}
	for _, c := range []struct{ method, path, body string }{
		{"DELETE", base + "/rules/" + daemonID, ""}, {"PATCH", base + "/rules/" + daemonID, `{"host":"git.example.org","ports":[22]}`},
		{"DELETE", "/environments/shop/egress/rules/" + daemonID, ""}, {"PATCH", "/environments/shop/egress/rules/" + daemonID, `{"host":"x.example.org"}`},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != http.StatusConflict || r.meta()["code"] != api.CodeRuleFromDaemon {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
}

func TestOnlyAPersonChangesAPluginsRules(t *testing.T) {
	e, _ := pluginEgressEnv(t, "http://192.0.2.7:8460")
	base := "/environments/shop/plugins/gossip/egress"
	if r := e.do("GET", base, nil); r.status != 200 {
		t.Errorf("reading is for anyone who reaches the API: %d %s", r.status, r.raw)
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", base + "/rules", `{"host":"pypi.org","ports":[443]}`}, {"PATCH", base + "/rules/r_1", `{"host":"pypi.org"}`}, {"DELETE", base + "/rules/r_1", ""},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s: %d %s", c.method, r.status, r.raw)
		}
	}
}

func firstField(r reply) map[string]any {
	fs, _ := r.meta()["fields"].([]any)
	if len(fs) == 0 {
		return nil
	}
	f, _ := fs[0].(map[string]any)
	return f
}

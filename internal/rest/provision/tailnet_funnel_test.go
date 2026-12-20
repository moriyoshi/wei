package provision_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/service"
	"github.com/moriyoshi/wei/internal/tailnet"
)

const funnelPath = "/environments/shop/machines/web/tailnet/funnel/"

// idHolder is a fake engine whose machines can be made again: the identity is what Incus's volatile.uuid is.
type idHolder struct {
	*enginetest.Fake
	gen map[string]string
}

func (w *idHolder) MachineID(_ context.Context, env, machine string) (string, error) {
	if g := w.gen[env+"/"+machine]; g != "" {
		return g, nil
	}
	return "id-" + env + "-" + machine, nil
}

// funnelEnv is a daemon with the feature on, a member machine web whose device is up under the name web-shop.tail1234.ts.net, and the spec hub.
func funnelEnv(t *testing.T, kind provision.ListenerKind, origin string, forbid bool) (*env, *tailnet.Service, *idHolder) {
	t.Helper()
	var svc *tailnet.Service
	var ids *idHolder
	e := newEnvAt(t, kind, origin, func(d *provision.Deps) {
		ids = &idHolder{Fake: d.Engine.(*enginetest.Fake), gen: map[string]string{}}
		var err error
		svc, err = tailnet.Open(tailnet.Options{Path: filepath.Join(t.TempDir(), "tailnet.json"), Engine: ids, FunnelForbidden: forbid})
		if err != nil {
			t.Fatal(err)
		}
		d.Tailnet = svc
		d.Services = service.NewHub(nil)
		d.Services.Add(svc)
	})
	e.put("shop")
	if r := e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`)); r == nil {
		t.Fatal("up")
	}
	if r := e.do("PUT", "/environments/shop/machines/web/tailnet", `{}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	programSays(svc, ids, "id-shop-web")
	return e, svc, ids
}

func programSays(svc *tailnet.Service, ids *idHolder, id string, fs ...narrow.FunnelStatus) {
	svc.Seen()
	svc.Report(narrow.StatusReport{Tailnet: "tail1234.ts.net", Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "web", ID: id, State: "up", Assigned: "web-shop", Tailnet: "tail1234.ts.net", IP4: "100.64.0.9", Funnel: fs}}})
}

func TestFunnelOpenNeedsTheTypedAddress(t *testing.T) {
	e, svc, ids := funnelEnv(t, provision.Socket, "", false)
	// GET says the address, the sentence, and that nothing is open.
	r := e.do("GET", funnelPath+"443", nil)
	m := r.meta()
	if r.status != 200 || m["url"] != "https://web-shop.tail1234.ts.net/" || m["notice"] != api.FunnelNotice || m["rule"] != nil || m["public_port"] != float64(443) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m = e.do("GET", funnelPath+"8443", nil).meta(); m["url"] != "https://web-shop.tail1234.ts.net:8443/" {
		t.Fatalf("%v", m)
	}
	// Without it, with another, with the right one for another port: a 400 naming the field, and nothing is open.
	for _, body := range []string{`{"machine_port":8080}`, `{"machine_port":8080,"confirm_url":""}`, `{"machine_port":8080,"confirm_url":"yes"}`,
		`{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net:8443/"}`} {
		r = e.do("PUT", funnelPath+"443", body)
		if r.status != 400 {
			t.Fatalf("%s: %d %s", body, r.status, r.raw)
		}
		if f := r.fields(); len(f) == 0 || !strings.Contains(f[0]["pointer"].(string), "confirm_url") {
			t.Fatalf("%s: the field is not named: %s", body, r.raw)
		}
	}
	if r = e.do("PUT", funnelPath+"443", `{"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 400 || !strings.Contains(r.fields()[0]["pointer"].(string), "machine_port") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, body := range []string{`{"machine_port":0,"confirm_url":"https://web-shop.tail1234.ts.net/"}`, `{"machine_port":70000,"confirm_url":"https://web-shop.tail1234.ts.net/"}`,
		`{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/","force":true}`, `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/","all_ports":true}`} {
		if r = e.do("PUT", funnelPath+"443", body); r.status != 400 {
			t.Fatalf("%s: %d %s", body, r.status, r.raw)
		}
	}
	if r = e.do("PUT", funnelPath+"80", `{"machine_port":8080,"confirm_url":"x"}`); r.status != 400 || !strings.Contains(r.fields()[0]["pointer"].(string), "public_port") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m = e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("a refused request opened a rule: %v", m)
	}
	// The right address opens it: pending until the program says, then up.
	r = e.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`)
	if m = r.meta(); r.status != 200 || m["state"] != "pending" || m["machine_port"] != float64(8080) || m["source"] != "person" || m["opened_by"] != "socket" || m["url"] != "https://web-shop.tail1234.ts.net/" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	pol, _ := svc.Policy()
	rev := pol.Machines[0].Funnel[0].Rev
	programSays(svc, ids, "id-shop-web", narrow.FunnelStatus{PublicPort: 443, Rev: rev, State: "up"})
	// The machine's tailnet view and the overview both say Public.
	mach := e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta()
	fs, _ := mach["funnel"].([]any)
	if len(fs) != 1 || fs[0].(map[string]any)["state"] != "up" {
		t.Fatalf("%v", mach)
	}
	o := e.do("GET", "/tailnet", nil).meta()
	if ms := o["machines"].([]any); len(ms) != 1 || ms[0].(map[string]any)["funnel"] == nil {
		t.Fatalf("%v", o)
	}
	// A third port of the machine: one rule per public port, the second PUT changes it.
	if r = e.do("PUT", funnelPath+"443", `{"machine_port":9090,"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 200 || r.meta()["machine_port"] != float64(9090) || r.meta()["state"] != "pending" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Closing needs no address and is safe to repeat.
	if r = e.do("DELETE", funnelPath+"443", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", funnelPath+"443", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m = e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("%v", m)
	}
}

func TestFunnelRefusals(t *testing.T) {
	// The feature is off: the same answer as for the rest of the feature.
	e := newEnv(t, provision.Socket)
	e.put("shop")
	if r := e.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"x"}`); r.status != 409 || r.meta()["code"] != api.CodeTailnetOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", funnelPath+"443", nil); r.status != 200 || r.meta()["url"] != nil || r.meta()["notice"] == "" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", funnelPath+"443", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/machines/nope/tailnet/funnel/443", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}

	// A machine that is not a member, and one whose device has not come up.
	e2, svc, ids := tailnetFunnelBare(t)
	if r := e2.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 400 || !strings.Contains(r.fields()[0]["pointer"].(string), "tailnet") {
		t.Fatalf("not a member: %d %s", r.status, r.raw)
	}
	if r := e2.do("PUT", "/environments/shop/machines/web/tailnet", `{}`); r.status != 200 {
		t.Fatal(r.raw)
	}
	if r := e2.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 409 || r.meta()["code"] != api.CodeFunnelAddressUnknown {
		t.Fatalf("no address yet: %d %s", r.status, r.raw)
	}
	programSays(svc, ids, "id-shop-web")
	if r := e2.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func tailnetFunnelBare(t *testing.T) (*env, *tailnet.Service, *idHolder) {
	t.Helper()
	var svc *tailnet.Service
	var ids *idHolder
	e := newEnv(t, provision.Socket, func(d *provision.Deps) {
		ids = &idHolder{Fake: d.Engine.(*enginetest.Fake), gen: map[string]string{}}
		var err error
		svc, err = tailnet.Open(tailnet.Options{Path: filepath.Join(t.TempDir(), "tailnet.json"), Engine: ids})
		if err != nil {
			t.Fatal(err)
		}
		d.Tailnet = svc
	})
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	return e, svc, ids
}

// A rule is the machine's: destroyed or made again, it is gone, whatever follow_recreate says; and the membership turned off takes it too.
func TestFunnelRuleDoesNotOutliveTheMachine(t *testing.T) {
	e, svc, ids := funnelEnv(t, provision.Socket, "", false)
	body := `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`
	if r := e.do("PUT", funnelPath+"443", body); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// A machine made again under the same name has another identity.
	ids.gen["shop/web"] = "id-new"
	svc.MachineGone("shop", "web")
	if m := e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("a destroyed machine keeps a rule: %v", m)
	}
	// A person disables the membership: its rules go, and enabling again brings none back.
	ids.gen["shop/web"] = ""
	programSays(svc, ids, "id-shop-web")
	if r := e.do("PUT", funnelPath+"443", body); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e.do("DELETE", "/environments/shop/machines/web/tailnet", nil)
	e.do("PUT", "/environments/shop/machines/web/tailnet", `{}`)
	programSays(svc, ids, "id-shop-web")
	if m := e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("%v", m)
	}
}

// Only a person: not over plain http from another computer, and the membership's request has no field for it.
func TestFunnelIsNotOpenedOverPlainHTTP(t *testing.T) {
	e, _, _ := funnelEnv(t, provision.Web, "http://devbox.example:8460", false)
	r := e.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`)
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", funnelPath+"443/decline", nil); r.status != 403 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The membership request can't carry a Funnel rule.
	if r = e.do("PUT", "/environments/shop/machines/web/tailnet", `{"funnel":[{"public_port":443,"machine_port":8080}]}`); r.status != 400 || !strings.Contains(r.fields()[0]["pointer"].(string), "funnel") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// At the loopback address (the web UI's own), a person's login does it, and the rule says how it was opened.
	e2, _, _ := funnelEnv(t, provision.Web, "loopback", false)
	if r = e2.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`); r.status != 200 || r.meta()["opened_by"] != "web" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

// A Vagrantfile asks, and the ask is held until a person allows it with the typed address; a daemon that forbids Funnel says so.
func TestAVagrantfileAsksForFunnelAndItIsHeld(t *testing.T) {
	e, svc, ids := funnelEnv(t, provision.Socket, "", false)
	spec := specBody()
	spec["machines"].([]any)[0].(map[string]any)["tailnet"] = map[string]any{"funnel": []any{map[string]any{"public_port": 443, "machine_port": 8080}}}
	if r := e.do("PUT", "/environments/shop", spec); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	o := e.do("GET", "/tailnet", nil).meta()
	reqs, _ := o["funnel_requests"].([]any)
	if len(reqs) != 1 || reqs[0].(map[string]any)["state"] != "pending" || reqs[0].(map[string]any)["machine_port"] != float64(8080) {
		t.Fatalf("%v", o)
	}
	// It is held: nothing is open and the machine is not Public.
	if m := e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("an ask opened a rule: %v", m)
	}
	if m := e.do("GET", funnelPath+"443", nil).meta(); m["ask"] == nil || m["rule"] != nil {
		t.Fatalf("%v", m)
	}
	// Decline is kept, and a person can still allow it.
	if r := e.do("POST", funnelPath+"443/decline", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", funnelPath+"8443/decline", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if reqs = e.do("GET", "/tailnet", nil).meta()["funnel_requests"].([]any); reqs[0].(map[string]any)["state"] != "declined" {
		t.Fatalf("%v", reqs)
	}
	r := e.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`)
	if r.status != 200 || r.meta()["source"] != "vagrantfile" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The Vagrantfile stops asking: the rule ends with the ask.
	if r := e.do("PUT", "/environments/shop", specBody()); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m := e.do("GET", "/environments/shop/machines/web/tailnet", nil).meta(); m["funnel"] != nil {
		t.Fatalf("a rule outlived the ask: %v", m)
	}
	_ = svc
	_ = ids
}

func TestAMachineSpecRefusesAFunnelPortThatIsNotOne(t *testing.T) {
	e, _, _ := funnelEnv(t, provision.Socket, "", false)
	for _, ask := range []map[string]any{{"public_port": 80, "machine_port": 8080}, {"public_port": 443, "machine_port": 0}, {"public_port": 443, "machine_port": 70000}} {
		spec := specBody()
		spec["machines"].([]any)[0].(map[string]any)["tailnet"] = map[string]any{"funnel": []any{ask}}
		r := e.do("PUT", "/environments/shop", spec)
		if r.status != 400 || len(r.fields()) == 0 || !strings.Contains(r.fields()[0]["pointer"].(string), "/tailnet/funnel/0/") {
			t.Fatalf("%v: %d %s", ask, r.status, r.raw)
		}
	}
	spec := specBody()
	spec["machines"].([]any)[0].(map[string]any)["tailnet"] = map[string]any{"enabled": true}
	if r := e.do("PUT", "/environments/shop", spec); r.status != 400 || !strings.Contains(r.fields()[0]["pointer"].(string), "tailnet") {
		t.Fatalf("a spec can't make a machine a member: %d %s", r.status, r.raw)
	}
}

func TestFunnelForbiddenByTheConfiguration(t *testing.T) {
	e, _, _ := funnelEnv(t, provision.Socket, "", true)
	r := e.do("PUT", funnelPath+"443", `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`)
	if r.status != 409 || r.meta()["code"] != api.CodeFunnelForbidden {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if o := e.do("GET", "/tailnet", nil).meta(); o["funnel_forbidden"] != true {
		t.Fatalf("%v", o)
	}
}

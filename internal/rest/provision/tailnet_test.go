package provision_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/tailnet"
)

// withIDs gives the fake engine the identity that Incus gives a machine.
type withIDs struct{ *enginetest.Fake }

func (w withIDs) MachineID(_ context.Context, env, machine string) (string, error) {
	return "id-" + env + "-" + machine, nil
}

func tailnetEnv(t *testing.T) (*env, *tailnet.Service) {
	t.Helper()
	var svc *tailnet.Service
	e := newEnv(t, provision.Socket, func(d *provision.Deps) {
		var err error
		svc, err = tailnet.Open(tailnet.Options{Path: filepath.Join(t.TempDir(), "tailnet.json"), Engine: withIDs{d.Engine.(*enginetest.Fake)}})
		if err != nil {
			t.Fatal(err)
		}
		d.Tailnet = svc
	})
	return e, svc
}

func TestTailnetOffAnswersAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("GET", "/tailnet", nil)
	if r.status != 200 || r.meta()["configured"] != false || len(r.meta()["problems"].([]any)) != 1 || len(r.meta()["machines"].([]any)) != 0 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/machines/web/tailnet", nil)
	if r.status != 200 || r.meta()["state"] != "off" || r.meta()["enabled"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/machines/nope/tailnet", nil); r.status != 404 {
		t.Fatalf("a machine that does not exist: %d %s", r.status, r.raw)
	}
	r = e.do("PUT", "/environments/shop/machines/web/tailnet", `{}`)
	if r.status != 409 || r.meta()["code"] != api.CodeTailnetOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", "/environments/shop/machines/web/tailnet", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The events of a daemon that has it off say nothing about it.
	s := e.stream("/events")
	s.next()
	if snap, _ := s.next(); snap.event != "snapshot" {
		t.Fatalf("%+v", snap)
	}
	e.put("other")
	for range 4 {
		ev, ok := s.next()
		if !ok {
			t.Fatal("stream ended")
		}
		if ev.event == "tailnet" {
			t.Fatalf("a tailnet event although the feature is off: %+v", ev)
		}
		if ev.event == "environment" {
			break
		}
	}
}

func TestTailnetEnableChangeDisable(t *testing.T) {
	e, _ := tailnetEnv(t)
	e.put("shop")
	if r := e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`)); r == nil {
		t.Fatal("up")
	}
	path := "/environments/shop/machines/web/tailnet"
	r := e.do("PUT", path, `{"incoming_only":true,"ssh":true}`)
	m := r.meta()
	if r.status != 200 || m["enabled"] != true || m["incoming_only"] != true || m["ssh"] != true || m["dns"] != true || m["follow_recreate"] != false || m["node"] != "web-shop" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m["state"] == "off" || m["state"] == "up" {
		t.Fatalf("nothing has said the device is up yet: %s", r.raw)
	}
	r = e.do("PUT", path, `{"dns":false}`)
	if m = r.meta(); m["dns"] != false || m["ssh"] != false || m["incoming_only"] != false {
		t.Fatalf("a PUT replaces the choices: %s", r.raw)
	}
	r = e.do("GET", "/tailnet", nil)
	if ms := r.meta()["machines"].([]any); r.meta()["configured"] != true || len(ms) != 1 {
		t.Fatalf("%s", r.raw)
	}
	if r = e.do("DELETE", path, nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", path, nil); r.meta()["state"] != "off" || r.meta()["enabled"] != false {
		t.Fatalf("%s", r.raw)
	}
	if r = e.do("DELETE", path, nil); r.status != 200 {
		t.Fatalf("disabling twice: %d %s", r.status, r.raw)
	}
}

func TestTailnetRefusals(t *testing.T) {
	e, _ := tailnetEnv(t)
	e.put("shop")
	path := "/environments/shop/machines/web/tailnet"
	// Not made yet.
	r := e.do("PUT", path, `{}`)
	if r.status != 409 || r.meta()["code"] != api.CodeMachineNotCreated {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// A field that is not there is named, also the ones a Vagrantfile or an AI client might want to set.
	for _, body := range []string{`{"funnel":true}`, `{"authkey":"tskey-x"}`, `{"ssh":"yes"}`, `{"incoming_only":1}`, ``, `[]`} {
		r = e.do("PUT", path, body)
		if r.status != 400 {
			t.Fatalf("%q: %d %s", body, r.status, r.raw)
		}
	}
	r = e.do("PUT", path, `{"funnel":true}`)
	if f := r.fields(); len(f) != 1 || !strings.Contains(f[0]["pointer"].(string), "funnel") {
		t.Fatalf("the field is not named: %s", r.raw)
	}
	if r = e.do("PUT", "/environments/shop/machines/nope/tailnet", `{}`); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestTailnetEventsCarryTheOverview(t *testing.T) {
	e, svc := tailnetEnv(t)
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`))
	s := e.stream("/events")
	s.next() // the opening comment
	if snap, _ := s.next(); snap.event != "snapshot" {
		t.Fatalf("%+v", snap)
	}
	overview := func() api.TailnetOverview {
		t.Helper()
		done := make(chan api.TailnetOverview, 1)
		go func() {
			for {
				ev, ok := s.next()
				if !ok {
					close(done)
					return
				}
				if ev.event == "tailnet" {
					var se api.StateEvent
					if err := json.Unmarshal([]byte(ev.data), &se); err != nil || se.Tailnet == nil {
						t.Errorf("%s %v", ev.data, err)
					}
					done <- *se.Tailnet
					return
				}
			}
		}()
		select {
		case o, ok := <-done:
			if !ok {
				t.Fatal("stream ended")
			}
			return o
		case <-time.After(5 * time.Second):
			t.Fatal("no tailnet event")
		}
		return api.TailnetOverview{}
	}
	if o := overview(); !o.Configured || o.Program.Connected || len(o.Machines) != 0 {
		t.Fatalf("first: %+v", o)
	}
	if r := e.do("PUT", "/environments/shop/machines/web/tailnet", `{}`); r.status != 200 {
		t.Fatalf("%s", r.raw)
	}
	if o := overview(); len(o.Machines) != 1 || o.Machines[0].State != api.TailnetProgramAway {
		t.Fatalf("after enabling: %+v", o)
	}
	svc.Seen()
	svc.Report(narrow.StatusReport{Tailnet: "x.ts.net", Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "id-shop-web", State: "up", IP4: "100.64.0.9"}}})
	var o api.TailnetOverview
	for range 3 { // the program coming and its report are two changes
		if o = overview(); len(o.Machines) == 1 && o.Machines[0].State == api.TailnetUp {
			break
		}
	}
	if len(o.Machines) != 1 || o.Machines[0].State != api.TailnetUp || o.Machines[0].IP4 != "100.64.0.9" || o.Tailnet != "x.ts.net" {
		t.Fatalf("after the report: %+v", o)
	}
}

// The sentinel is a key of the right form that no log, answer, event or error may contain.
const sentinelKey = "tskey-auth-kSENTINEL1CNTRL-0123456789abcdefSENTINELzzzz"

func authKeyEnv(t *testing.T, origin string) (*env, *bytes.Buffer, string) {
	t.Helper()
	logs := &bytes.Buffer{}
	file := filepath.Join(t.TempDir(), "etc", "tailscale.authkey")
	e := newEnvAt(t, provision.Web, origin, func(d *provision.Deps) {
		svc, err := tailnet.Open(tailnet.Options{Path: filepath.Join(t.TempDir(), "tailnet.json"), Engine: withIDs{d.Engine.(*enginetest.Fake)},
			AuthKeyFile: file, Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
		if err != nil {
			t.Fatal(err)
		}
		d.Tailnet = svc
		d.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	return e, logs, file
}

func TestAuthKeyIsWriteOnlyAndKeptWithMode0600(t *testing.T) {
	e, logs, file := authKeyEnv(t, "")
	if r := e.do("GET", "/tailnet/auth-key", nil); r.status != 200 || r.meta()["auth_key_set"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("PUT", "/tailnet/auth-key", map[string]any{"auth_key": sentinelKey})
	if r.status != 200 || r.meta()["auth_key_set"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v %v", st, err)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), sentinelKey) {
		t.Fatalf("the file does not hold the key")
	}
	// Nothing says the key again: not GET, not the overview, not the events, not a log.
	seen := []string{string(r.raw)}
	for _, p := range []string{"/tailnet/auth-key", "/tailnet", "/"} {
		seen = append(seen, string(e.do("GET", p, nil).raw))
	}
	// Refusals that see the key must not repeat it: a bad form, a wrong type, an unknown field.
	for _, body := range []string{`{"auth_key":"` + sentinelKey + `x y"}`, `{"auth_key":["` + sentinelKey + `"]}`, `{"auth_key":"` + sentinelKey + `","other":"` + sentinelKey + `"}`, `{"auth_key":"not-a-key-` + sentinelKey + `"}`} {
		rr := e.do("PUT", "/tailnet/auth-key", body)
		if rr.status < 400 {
			t.Fatalf("%s: %d %s", body, rr.status, rr.raw)
		}
		seen = append(seen, string(rr.raw))
	}
	seen = append(seen, logs.String())
	for i, s := range seen {
		if strings.Contains(s, "SENTINEL") {
			t.Fatalf("the key (or a part of it) is in output %d: %s", i, s)
		}
	}
	if r = e.do("GET", "/tailnet", nil); r.meta()["auth_key_set"] != true {
		t.Fatalf("the overview does not say a key is kept: %s", r.raw)
	}
	if r = e.do("DELETE", "/tailnet/auth-key", nil); r.status != 200 || r.meta()["auth_key_set"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the key file is still there: %v", err)
	}
}

func TestAuthKeyOfAnotherFormIsRefusedNamingTheField(t *testing.T) {
	e, _, file := authKeyEnv(t, "")
	r := e.do("PUT", "/tailnet/auth-key", `{"auth_key":"hunter2"}`)
	if r.status != 400 || len(r.fields()) != 1 || !strings.Contains(r.fields()[0]["pointer"].(string), "auth_key") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a key of another form was kept")
	}
}

func TestAuthKeyIsNotTakenOverPlainHTTPOutsideLoopback(t *testing.T) {
	e, _, file := authKeyEnv(t, "http://devbox.example:8460")
	r := e.do("PUT", "/tailnet/auth-key", map[string]any{"auth_key": sentinelKey})
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the key was kept over plain http")
	}
	for _, origin := range []string{"https://devbox.example", "loopback"} {
		e, _, _ := authKeyEnv(t, origin)
		if r := e.do("PUT", "/tailnet/auth-key", map[string]any{"auth_key": sentinelKey}); r.status != 200 {
			t.Fatalf("%s: %d %s", origin, r.status, r.raw)
		}
	}
}

func TestAuthKeyAttemptsAreLimited(t *testing.T) {
	e, _, _ := authKeyEnv(t, "")
	var last reply
	for i := 0; i < 8; i++ {
		last = e.do("PUT", "/tailnet/auth-key", `{"auth_key":"no"}`)
	}
	if last.status != 429 || last.meta()["code"] != api.CodeTooManyAttempts {
		t.Fatalf("%d %s", last.status, last.raw)
	}
}

func TestAuthKeyWhenTheFeatureIsOffIsRefused(t *testing.T) {
	e := newEnv(t, provision.Socket)
	for _, m := range []string{"GET", "DELETE"} {
		if r := e.do(m, "/tailnet/auth-key", nil); r.status != 409 || r.meta()["code"] != api.CodeTailnetOff {
			t.Fatalf("%s: %d %s", m, r.status, r.raw)
		}
	}
	if r := e.do("PUT", "/tailnet/auth-key", map[string]any{"auth_key": sentinelKey}); r.status != 409 || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestTailnetWholeEnvironmentAtOnce(t *testing.T) {
	e, _ := tailnetEnv(t)
	e.put("shop")
	if r := e.waitOp(e.do("POST", "/environments/shop/:up", `{"machines":["web"],"provision":"never"}`)); r == nil {
		t.Fatal("up")
	}
	path := "/environments/shop/tailnet/members"
	r := e.do("PUT", path, `{"settings":{"ssh":true},"include_future":true}`)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	res := r.meta()["results"].([]any)
	var web map[string]any
	failed := 0
	for _, x := range res {
		m := x.(map[string]any)
		if m["machine"] == "web" {
			web = m
		} else if m["ok"] == false && m["error"].(map[string]any)["code"] == api.CodeMachineNotCreated {
			failed++
		}
	}
	if web == nil || web["ok"] != true || web["member"].(map[string]any)["ssh"] != true || failed != len(res)-1 {
		t.Fatalf("one done, the others say why: %s", r.raw)
	}
	if d := r.meta()["default"].(map[string]any); d["environment"] != "shop" || d["settings"].(map[string]any)["ssh"] != true || d["settings"].(map[string]any)["dns"] != true {
		t.Fatalf("%s", r.raw)
	}
	o := e.do("GET", "/tailnet", nil).meta()
	if len(o["environment_defaults"].([]any)) != 1 || len(o["machines"].([]any)) != 1 {
		t.Fatalf("%v", o)
	}
	// Unknown fields are named; an environment that is not there is a 404.
	if r = e.do("PUT", path, `{"settings":{"funnel":true}}`); r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/nope/tailnet/members", `{"settings":{}}`); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Only the default goes: the machine stays.
	if r = e.do("DELETE", "/environments/shop/tailnet/default", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	o = e.do("GET", "/tailnet", nil).meta()
	if len(o["environment_defaults"].([]any)) != 0 || len(o["machines"].([]any)) != 1 {
		t.Fatalf("%v", o)
	}
	// Everyone off, and the default with them.
	e.do("PUT", path, `{"settings":{},"include_future":true}`)
	r = e.do("DELETE", path, nil)
	if r.status != 200 || len(r.meta()["results"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	o = e.do("GET", "/tailnet", nil).meta()
	if len(o["environment_defaults"].([]any)) != 0 || len(o["machines"].([]any)) != 0 {
		t.Fatalf("%v", o)
	}
}

func TestTailnetWholeEnvironmentWhenOffIsRefused(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	if r := e.do("PUT", "/environments/shop/tailnet/members", `{"settings":{}}`); r.status != 409 || r.meta()["code"] != api.CodeTailnetOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/environments/shop/tailnet/members", nil); r.status != 409 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

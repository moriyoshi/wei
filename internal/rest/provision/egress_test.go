package provision_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// egressEnv is a daemon with the egress service on and one proxy machine (shop/web) that has a real guest agent.
func egressEnv(t *testing.T, origin string, cfg egress.Config) (*env, *egress.Service, *egresstest.Guest) {
	t.Helper()
	e, svc, g, _ := egressEnvWithCerts(t, origin, cfg)
	return e, svc, g
}

// egressEnvWithCerts is egressEnv with the environment's certificate manager (its `certs` plugin) in the hands of the test.
func egressEnvWithCerts(t *testing.T, origin string, cfg egress.Config) (*env, *egress.Service, *egresstest.Guest, *egresstest.Authority) {
	t.Helper()
	var svc *egress.Service
	auth := egresstest.NewAuthority(t, nil)
	host := egresstest.NewHost(t)
	g := host.Add("shop", "web")
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		cfg.Enabled, cfg.Ask = true, true
		ref := egress.NewRefuserWith(nil)
		var err error
		svc, err = egress.New(egress.Options{Config: cfg, Host: host, Refuser: ref, Dialer: egresstest.NewInternet(t).Dialer(ref), ReconcileEvery: 50 * time.Millisecond, Dir: filepath.Join(t.TempDir(), "egress"), Authority: auth})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		t.Cleanup(svc.Close)
		d.Egress = svc
		d.Certs = auth
	})
	e.put("shop")
	return e, svc, g, auth
}

func TestEgressOffAnswersAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("GET", "/egress", nil)
	if r.status != 200 || r.meta()["helper"] == nil {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, p := range []string{"/environments/shop/egress", "/environments/shop/egress/rules", "/environments/shop/egress/pending", "/environments/shop/egress/log"} {
		r := e.do("GET", p, nil)
		if r.status != 409 || r.meta()["code"] != api.CodeEgressUnavailable {
			t.Errorf("%s: %d %s", p, r.status, r.raw)
		}
	}
	r = e.do("GET", "/environments/shop/machines/web/egress", nil)
	if r.status != 200 || r.meta()["state"] != "off" || r.meta()["via"] != "none" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestEgressRulesThroughTheAPI(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{Cap: egress.Cap{Deny: []string{"*.banned.example"}}})
	base := "/environments/shop/egress/rules"
	r := e.do("POST", base, `{"host":"pypi.org","ports":[443],"machine":"web"}`)
	if r.status != 200 || r.meta()["host"] != "pypi.org" || r.meta()["created_by"] != "socket" || r.meta()["source"] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	// the refusals name the field and carry a code
	for body, code := range map[string]string{
		`{"host":"10.0.0.0/8"}`:                 api.CodeEgressRefusedDestination,
		`{"host":"localhost"}`:                  api.CodeEgressRefusedDestination,
		`{"host":"*.banned.example"}`:           api.CodeEgressCap,
		`{"host":"x.example","machine":"nope"}`: "",
	} {
		r := e.do("POST", base, body)
		if r.status != 422 && r.status != 400 {
			t.Errorf("%s: %d %s", body, r.status, r.raw)
			continue
		}
		fs := r.fields()
		if len(fs) != 1 || (code != "" && fs[0]["code"] != code) || fs[0]["pointer"] == "" {
			t.Errorf("%s: %s", body, r.raw)
		}
	}
	if r := e.do("POST", base, `{"host":"x.example","ports":[0]}`); r.status < 400 {
		t.Errorf("port 0: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base, `{"host":"x.example","bogus":1}`); r.status < 400 {
		t.Errorf("unknown field: %d %s", r.status, r.raw)
	}
	r = e.do("PATCH", base+"/"+id, `{"host":"pypi.org","ports":[443,80]}`)
	if r.status != 200 || len(r.meta()["ports"].([]any)) != 2 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", base, nil); r.status != 200 || len(r.body["metadata"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", base+"/"+id, nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", base+"/"+id, nil); r.status != 200 {
		t.Fatalf("a rule that is gone is not an error: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/nope/egress", nil); r.status != 404 {
		t.Fatalf("an environment that does not exist: %d %s", r.status, r.raw)
	}
}

func TestEgressDecisionsAreOnePersonsAtATime(t *testing.T) {
	e, svc, g := egressEnv(t, "", egress.Config{HoldSeconds: 30})
	// wait until the daemon is attached
	for i := 0; i < 400; i++ {
		if m, ok := svc.MachineEgress("shop", "web"); ok && m.State == "ok" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	done := make(chan int, 1)
	go func() {
		resp, err := g.ProxyClient().Get("http://pypi.org/")
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	var id string
	for i := 0; i < 400 && id == ""; i++ {
		r := e.do("GET", "/environments/shop/egress/pending", nil)
		if l, _ := r.body["metadata"].([]any); len(l) == 1 {
			id = l[0].(map[string]any)["id"].(string)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("no question")
	}
	path := "/environments/shop/egress/pending/" + id
	if r := e.do("POST", path, `{"decision":"maybe","scope":"once"}`); r.status < 400 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", path, `{"decision":"deny","scope":"machine","rule":{"host":"10.0.0.1"}}`); r.status < 400 {
		t.Errorf("a rule override that is never reachable: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", path, `{"decision":"allow","scope":"machine","machine":"db"}`); r.status != 400 || len(r.fields()) != 1 || r.fields()[0]["pointer"] != "/machine" {
		t.Errorf("a machine that did not ask: %d %s", r.status, r.raw)
	}
	r := e.do("POST", path, `{"decision":"deny","scope":"machine","machine":"web"}`)
	if r.status != 200 || r.meta()["pending"].(map[string]any)["decision"] != "deny" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if st := <-done; st != 403 {
		t.Errorf("the program got %d", st)
	}
	r = e.do("POST", path, `{"decision":"allow","scope":"machine"}`)
	if r.status != 409 || r.meta()["code"] != api.CodeAlreadyDecided {
		t.Errorf("the second window: %d %s", r.status, r.raw)
	}
	// The refusal says which answer stands, so that the window can say it.
	if st, _ := r.meta()["pending"].(map[string]any); st == nil || st["decision"] != "deny" || st["scope"] != "machine" || st["decided_by"] != "socket" || st["state"] != "decided" {
		t.Errorf("the standing decision is not in the 409: %s", r.raw)
	}
	if r = e.do("POST", path, `{"decision":"deny","scope":"machine"}`); r.status != 200 {
		t.Errorf("the same answer again: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/egress/pending/p_nope", `{"decision":"deny","scope":"once"}`); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/egress/log", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/egress/log?limit=0", nil); r.status != 400 && r.status != 422 {
		t.Errorf("limit 0: %d %s", r.status, r.raw)
	}
}

// What machines may reach is not decided over plain http from another computer, as a secret isn't set.
func TestEgressDecisionsNeedASecureOrigin(t *testing.T) {
	e, _, _ := egressEnv(t, "http://192.0.2.7:8460", egress.Config{})
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/environments/shop/egress/rules", `{"host":"pypi.org"}`},
		{"POST", "/environments/shop/egress/adopt", ``},
		{"POST", "/environments/shop/egress/forget", ``},
		{"POST", "/environments/shop/egress/pending/p_1", `{"decision":"allow","scope":"once"}`},
		{"POST", "/environments/shop/machines/web/egress/unmute", ``},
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
	if r := e.do("GET", "/environments/shop/egress/rules", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestEgressSpecValidationAndEvents(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{Cap: egress.Cap{Deny: []string{"*.banned.example"}}})
	spec := func(egress string) string {
		return `{"project_path":"/home/u/shop","owner":{"uid":1000,"gid":1000},"machines":[{"name":"web","box":"images:debian/13/cloud","egress":` + egress + `}]}`
	}
	ok := e.do("PUT", "/environments/shop", spec(`{"isolation":"alone","via":"proxy","allow":[{"host":"pypi.org","ports":[443]}],"ask":false}`))
	if ok.status != 200 {
		t.Fatalf("%d %s", ok.status, ok.raw)
	}
	for name, eg := range map[string]string{
		"private":           `{"isolation":"alone","via":"proxy","allow":[{"host":"10.0.0.1"}]}`,
		"capped":            `{"isolation":"alone","via":"proxy","allow":[{"host":"*.banned.example"}]}`,
		"bad port":          `{"isolation":"alone","via":"proxy","proxy_port":80}`,
		"transparent":       `{"isolation":"alone","via":"transparent"}`,
		"lower-case method": `{"isolation":"alone","via":"proxy","allow":[{"host":"x.example","methods":["get"]}]}`,
		"no isolation":      `{"via":"proxy"}`,
	} {
		r := e.do("PUT", "/environments/shop", spec(eg))
		if r.status < 400 || !strings.Contains(string(r.raw), "egress") {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	// The rule of the spec shows as a spec rule and can't be deleted.
	rules := e.do("GET", "/environments/shop/egress/rules", nil).body["metadata"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["source"] != "spec" {
		t.Fatalf("%v", rules)
	}
	if r := e.do("DELETE", "/environments/shop/egress/rules/"+rules[0].(map[string]any)["id"].(string), nil); r.status != 409 || r.meta()["code"] != api.CodeRuleFromVagrantfile {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// The event stream carries `egress` when it changes.
	s := e.stream("/events")
	s.next()
	if snap, _ := s.next(); snap.event != "snapshot" {
		t.Fatalf("%+v", snap)
	}
	e.do("POST", "/environments/shop/egress/rules", `{"host":"pypi.org"}`)
	for range 20 {
		ev, ok := s.next()
		if !ok {
			t.Fatal("stream ended")
		}
		if ev.event == "egress" {
			return
		}
	}
	t.Fatal("no egress event")
}

// R7: the value of a header that a rule adds is write-only. Nothing the API says (a rule, a list, the environment, the overview,
// the events) has it, and a spec, which is a file of the project, has no place for one.
func TestEgressCredentialsAreWriteOnlyAndRefusedWhereTheyDoNotBelong(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{})
	base := "/environments/shop/egress/rules"
	const secret = "Bearer REST-SECRET-VALUE"
	s := e.stream("/events")
	s.next()
	r := e.do("POST", base, `{"host":"api.example.org","ports":[443],"inspect":true,"methods":["GET"],"credentials":[{"header":"Authorization","value":"`+secret+`"}]}`)
	if r.status != 200 || strings.Contains(string(r.raw), "REST-SECRET") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	cr := r.meta()["credentials"].([]any)
	if len(cr) != 1 || cr[0].(map[string]any)["header"] != "Authorization" || cr[0].(map[string]any)["set"] != true || r.meta()["inspect"] != true {
		t.Fatalf("%s", r.raw)
	}
	id := r.meta()["id"].(string)
	for _, p := range []string{base, "/environments/shop/egress", "/egress", "/environments/shop/egress/log", "/environments/shop/egress/ca", "/environments/shop/machines/web/egress"} {
		got := e.do("GET", p, nil)
		if got.status != 200 || strings.Contains(string(got.raw), "REST-SECRET") {
			t.Errorf("%s: %d %s", p, got.status, got.raw)
		}
	}
	// A change that keeps the value (a header without one), and one that clears.
	r = e.do("PATCH", base+"/"+id, `{"host":"api.example.org","ports":[443],"inspect":true,"credentials":[{"header":"authorization"}]}`)
	if r.status != 200 || len(r.meta()["credentials"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("PATCH", base+"/"+id, `{"host":"api.example.org","ports":[443],"inspect":true,"credentials":[]}`)
	if r.status != 200 || r.meta()["credentials"] != nil && len(r.meta()["credentials"].([]any)) != 0 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The events never have it.
	for range 12 {
		ev, ok := s.next()
		if !ok {
			break
		}
		if strings.Contains(ev.data, "REST-SECRET") {
			t.Fatalf("an event says the value: %s", ev.data)
		}
	}
	// The refusals name the field, and do not say what was sent.
	for name, c := range map[string]struct{ body, field string }{
		"not inspected":  {`{"host":"api.example.org","ports":[443],"protocol":"tls","credentials":[{"header":"Authorization","value":"` + secret + `"}]}`, "/credentials"},
		"every host":     {`{"host":"*","inspect":true,"credentials":[{"header":"Authorization","value":"` + secret + `"}]}`, "/credentials"},
		"bad header":     {`{"host":"api.example.org","inspect":true,"credentials":[{"header":"Host","value":"` + secret + `"}]}`, "/credentials/0/header"},
		"no value":       {`{"host":"api.example.org","inspect":true,"credentials":[{"header":"X-A"}]}`, "/credentials/0/value"},
		"a line break":   {`{"host":"api.example.org","inspect":true,"credentials":[{"header":"X-A","value":"a\r\nX-B: ` + secret + `"}]}`, "/credentials/0/value"},
		"unknown member": {`{"host":"api.example.org","inspect":true,"credentials":[{"header":"X-A","value":"` + secret + `","scope":"all"}]}`, ""},
	} {
		r := e.do("POST", base, c.body)
		if r.status < 400 || r.status >= 500 {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
			continue
		}
		if strings.Contains(string(r.raw), "REST-SECRET") {
			t.Errorf("%s: the answer says the value: %s", name, r.raw)
		}
		if c.field != "" {
			if fs := r.fields(); len(fs) == 0 || !strings.HasPrefix(fs[0]["pointer"].(string), c.field) {
				t.Errorf("%s: %s", name, r.raw)
			}
		}
	}
	// A spec carries no credentials: there is no such member, and the answer does not repeat the value.
	spec := func(rule string) string {
		return `{"project_path":"/home/u/shop","owner":{"uid":1000,"gid":1000},"machines":[{"name":"web","box":"images:debian/13/cloud","egress":{"isolation":"alone","via":"proxy","allow":[` + rule + `]}}]}`
	}
	r = e.do("PUT", "/environments/shop", spec(`{"host":"api.example.org","ports":[443],"inspect":true,"credentials":[{"header":"Authorization","value":"`+secret+`"}]}`))
	if r.status < 400 || strings.Contains(string(r.raw), "REST-SECRET") || !strings.Contains(string(r.raw), "credentials") {
		t.Fatalf("a spec with credentials: %d %s", r.status, r.raw)
	}
	// ... but it may inspect.
	if r = e.do("PUT", "/environments/shop", spec(`{"host":"api.example.org","ports":[443],"inspect":true,"methods":["GET"]}`)); r.status != 200 {
		t.Fatalf("a spec that inspects: %d %s", r.status, r.raw)
	}
	// ... but not where inspection means nothing.
	for _, bad := range []string{`{"host":"api.example.org","action":"deny","inspect":true}`, `{"host":"api.example.org","inspect":true,"protocol":"ssh"}`, `{"host":"10.0.0.0/8","inspect":true}`} {
		if r = e.do("PUT", "/environments/shop", spec(bad)); r.status < 400 || !strings.Contains(string(r.raw), "inspect") && !strings.Contains(string(r.raw), "egress") {
			t.Errorf("%s: %d %s", bad, r.status, r.raw)
		}
	}
}

func TestEgressCAIsShownWithoutItsKeyAndRotatedOnlyByAPerson(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{})
	r := e.do("GET", "/environments/shop/egress/ca", nil)
	// The plugin makes both CAs when it is first asked (the machines trust the environment CA at once), but no rule inspects, so the inspection CA is not in use.
	if r.status != 200 || r.meta()["in_use"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true}`)
	r = e.do("GET", "/environments/shop/egress/ca", nil)
	if r.status != 200 || r.meta()["present"] != true || r.meta()["in_use"] != true || strings.Contains(string(r.raw), "PRIVATE") || !strings.Contains(r.meta()["certificate"].(string), "BEGIN CERTIFICATE") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	fp := r.meta()["fingerprint"]
	r = e.do("POST", "/environments/shop/egress/ca/rotate", nil)
	if r.status != 200 || r.meta()["fingerprint"] == fp || strings.Contains(string(r.raw), "PRIVATE") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/nope/egress/ca/rotate", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Not over plain http from another computer.
	o, _, _ := egressEnv(t, "http://192.0.2.7:8460", egress.Config{})
	if r := o.do("POST", "/environments/shop/egress/ca/rotate", nil); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := o.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","inspect":true,"credentials":[{"header":"Authorization","value":"x"}]}`); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("a secret over plain http: %d %s", r.status, r.raw)
	}
	if r := o.do("GET", "/environments/shop/egress/ca", nil); r.status != 200 {
		t.Fatalf("reading the CA certificate: %d %s", r.status, r.raw)
	}
}

func TestTheOptOutOfServingCachedLeavesIsReadByAnyoneAndSetOnlyByAPerson(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{})
	r := e.do("GET", "/environments/shop/egress/inspection", nil)
	if r.status != 200 || r.meta()["serve_cached_leaves"] != true {
		t.Fatalf("the default serves the cache: %d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/shop/egress/inspection", `{}`); r.status != 400 || !strings.Contains(string(r.raw), "/serve_cached_leaves") {
		t.Fatalf("a body without the field: %d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/shop/egress/inspection", `{"serve_cached_leaves":false}`); r.status != 200 || r.meta()["serve_cached_leaves"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/egress", nil); r.status != 200 || r.meta()["inspection"].(map[string]any)["serve_cached_leaves"] != false {
		t.Fatalf("the environment's egress says so: %d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/nope/egress/inspection", `{"serve_cached_leaves":true}`); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	o, _, _ := egressEnv(t, "http://192.0.2.7:8460", egress.Config{})
	if r := o.do("PUT", "/environments/shop/egress/inspection", `{"serve_cached_leaves":false}`); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("over plain http from another computer: %d %s", r.status, r.raw)
	}
	if r := o.do("GET", "/environments/shop/egress/inspection", nil); r.status != 200 {
		t.Fatalf("reading it: %d %s", r.status, r.raw)
	}
}

// A rule that a person deletes, adds or changes (here through the API, as the CLI does) reaches every open window as an `egress`
// event: the overview carries no rules, and the stream sends an event only when the overview differs from the last one it sent,
// so the overview has to change with the rules (rules_revision). Without it the table of rules stayed as it was.
func TestEgressRuleChangesReachTheEventStream(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{})
	s := e.stream("/events")
	revision := func(ev sseEvent) int64 {
		var o struct {
			Egress struct {
				Rev *int64 `json:"rules_revision"`
			} `json:"egress"`
		}
		if err := json.Unmarshal([]byte(ev.data), &o); err != nil || o.Egress.Rev == nil {
			t.Fatalf("an egress event without rules_revision: %s (%v)", ev.data, err)
		}
		return *o.Egress.Rev
	}
	// next egress event; others (the snapshot, operations) are skipped
	nextEgress := func() int64 {
		t.Helper()
		for range 40 {
			ev, ok := s.next()
			if !ok {
				t.Fatal("stream ended")
			}
			if ev.event == "egress" {
				return revision(ev)
			}
		}
		t.Fatal("no egress event")
		return 0
	}
	last := nextEgress() // the stream opens with the overview
	r := e.do("POST", "/environments/shop/egress/rules", `{"host":"pypi.org","ports":[443]}`)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	if got := nextEgress(); got == last {
		t.Fatalf("adding a rule: revision %d again", got)
	} else {
		last = got
	}
	if r := e.do("PATCH", "/environments/shop/egress/rules/"+id, `{"host":"pypi.org","ports":[443,80]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := nextEgress(); got == last {
		t.Fatalf("changing a rule: revision %d again", got)
	} else {
		last = got
	}
	if r := e.do("DELETE", "/environments/shop/egress/rules/"+id, nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := nextEgress(); got == last {
		t.Fatalf("deleting a rule: revision %d again", got)
	}
}

// The destinations typed in the launch form are the launching person's rules: a launched environment has no Vagrantfile, so a rule
// of source spec could never be changed or deleted, and egress.spec_rules would apply to what the person just asked for.
func TestLaunchedMachinesDestinationsAreThePersonsOwnRules(t *testing.T) {
	e, _, _ := egressEnv(t, "", egress.Config{SpecRules: egress.SpecIgnore})
	id := e.boxID("team/web", "")
	op := e.waitOp(e.do("POST", "/boxes/"+id+"/:launch", map[string]any{
		"name": "scratch",
		"egress": map[string]any{"isolation": "alone", "via": "proxy",
			"allow": []any{map[string]any{"host": "pypi.org", "ports": []any{443}}, map[string]any{"host": "ads.example", "action": "deny"}}},
	}))
	if op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
	base := "/environments/scratch/egress/rules"
	rules := e.do("GET", base, nil).body["metadata"].([]any)
	if len(rules) != 2 {
		t.Fatalf("%v", rules)
	}
	for _, x := range rules {
		r := x.(map[string]any)
		if r["source"] != "person" || r["created_by"] != "socket" || r["machine"] != "scratch" {
			t.Errorf("a launch rule must be the person's, for the machine: %v", r)
		}
		if _, has := r["state"]; has {
			t.Errorf("egress.spec_rules: ignore must not touch a person's rule: %v", r)
		}
	}
	// ... and the person can change and delete them
	id0 := rules[0].(map[string]any)["id"].(string)
	if r := e.do("PATCH", base+"/"+id0, `{"host":"pypi.org","ports":[443,80],"machine":"scratch"}`); r.status != 200 {
		t.Fatalf("change: %d %s", r.status, r.raw)
	}
	for _, x := range rules {
		if r := e.do("DELETE", base+"/"+x.(map[string]any)["id"].(string), nil); r.status != 200 {
			t.Fatalf("delete: %d %s", r.status, r.raw)
		}
	}
	if left := e.do("GET", base, nil).body["metadata"].([]any); len(left) != 0 {
		t.Fatalf("%v", left)
	}
	// a Vagrantfile's rules stay the spec's (the other way in)
	if r := e.do("PUT", "/environments/shop", `{"project_path":"/home/u/shop","owner":{"uid":1000,"gid":1000},"machines":[{"name":"web","box":"images:debian/13/cloud","egress":{"isolation":"alone","via":"proxy","allow":[{"host":"pypi.org"}]}}]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if rs := e.do("GET", "/environments/shop/egress/rules", nil).body["metadata"].([]any); len(rs) != 1 || rs[0].(map[string]any)["source"] != "spec" {
		t.Fatalf("%v", rs)
	}
}

// A launch with destinations is a decision about what a machine may reach, and is not made over plain http, as no other rule is.
func TestLaunchedMachinesDestinationsNeedASecureOrigin(t *testing.T) {
	e, _, _ := egressEnv(t, "http://192.0.2.7:8460", egress.Config{})
	id := e.boxID("team/web", "")
	r := e.do("POST", "/boxes/"+id+"/:launch", map[string]any{"name": "scratch", "egress": map[string]any{"isolation": "alone", "via": "proxy",
		"allow": []any{map[string]any{"host": "pypi.org"}}}})
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

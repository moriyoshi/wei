package certs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// asAgent calls as the daemon does for the AI agent of a machine: the caller kind mcp, and the machine whose agent it is.
func asAgent(h http.Handler, path, machine string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Wei-Environment", "lab")
	r.Header.Set("Wei-Caller", api.PluginCallerMCP)
	if machine != "" {
		r.Header.Set("Wei-Machine", machine)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A handler with an authority, two machines holding certificates (one revoked by a person who gave a reason), an inspection leaf for a site, a pinned key and
// a trusted authority for a company's server: everything an AI agent must not learn of.
func agentRig(t *testing.T) (h *handler, secrets []string) {
	t.Helper()
	h, _ = newTestHandler(t)
	zone := "lab.wei.internal"
	if w := call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("ensure: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/leaf", jsonOf(map[string]string{"name": "private-site.example.org", "public_key": pubKey(t), "machine": "web"}), api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("leaf: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/trust/pins", `{"host":"corp-internal.example.net","spki_sha256":"`+strings.Repeat("ab", 32)+`"}`, api.PluginCallerPerson); w.Code != 200 {
		t.Fatalf("pin: %d %s", w.Code, w.Body)
	}
	for _, m := range []string{"web", "db"} {
		if w := call(h, "PUT", "/v1/grants/"+m, `{"source":"person","names":["`+m+`-alias.`+zone+`"]}`, api.PluginCallerDaemon); w.Code != 200 {
			t.Fatalf("grant: %d %s", w.Code, w.Body)
		}
	}
	w := asMachine(h, "POST", "/v1/internal/issue", jsonOf(map[string]string{"csr": csrFor(t, "web."+zone, "web."+zone)}), "web")
	if w.Code != 200 {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	// A person's issue without a request: the plugin makes a key, which is in that one answer.
	w = call(h, "POST", "/v1/internal/person-issue", `{"machine":"db"}`, api.PluginCallerPerson)
	if w.Code != 200 {
		t.Fatalf("person issue: %d %s", w.Code, w.Body)
	}
	var got api.CertIssueResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.PrivateKey == "" {
		t.Fatalf("answer: %v %s", err, w.Body)
	}
	r := httptest.NewRequest("POST", "/v1/internal/revoke", strings.NewReader(`{"serial":"`+got.Serial+`"}`))
	r.Header.Set("Wei-Environment", "lab")
	r.Header.Set("Wei-Caller", api.PluginCallerPerson)
	r.Header.Set("Wei-Person", "alice@example.org")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	return h, []string{"private-site.example.org", "corp-internal.example.net", "alice@example.org", "PRIVATE KEY", "BEGIN", strings.Repeat("ab", 32),
		got.PrivateKey[:40]}
}

// What an agent sees of the certificate manager: the root and the issuers by fingerprint, the lifetime and the counts, a machine's own names and its certificates
// (no certificate, no key, nobody's name), and nothing of what HTTPS inspection issued or what a person trusts.
func TestAnAgentSeesFingerprintsAndCountsAndNeverAKeyOrWhatThePersonsKeep(t *testing.T) {
	h, secrets := agentRig(t)
	for _, path := range []string{"/v1/agent/status", "/v1/agent/status?machine=web", "/v1/agent/list", "/v1/agent/list?machine=db"} {
		w := asAgent(h, path, "web")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		for _, s := range secrets {
			if strings.Contains(w.Body.String(), s) {
				t.Errorf("%s: the answer holds %q: %s", path, s[:min(len(s), 12)], w.Body)
			}
		}
		for _, field := range []string{"revoked_by", `"reason"`, "certificate\"", "anchors\"", "pins\""} {
			if strings.Contains(w.Body.String(), field) {
				t.Errorf("%s: the answer has %s: %s", path, field, w.Body)
			}
		}
	}
	var st AgentStatus
	if w := asAgent(h, "/v1/agent/status?machine=web", "web"); json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatal(w.Body)
	}
	if !st.Present || st.Zone != "lab.wei.internal" || st.Root == nil || len(st.Root.Fingerprint) < 32 || len(st.Issuers) != 2 || st.LifetimeDays != api.DefaultCertLifetimeDays ||
		st.Live != 2 || st.Revoked != 1 || st.Granted != 2 || st.PinnedKeys != 1 || st.TrustedAuthorities != 0 {
		t.Errorf("%+v", st)
	}
	if m := st.Machine; m == nil || !m.Granted || m.Own != "web.lab.wei.internal" || len(m.Names) != 1 || m.Names[0] != "web-alias.lab.wei.internal" || m.Live != 1 {
		t.Errorf("machine: %+v", st.Machine)
	}
	var l AgentList
	if w := asAgent(h, "/v1/agent/list", "web"); json.Unmarshal(w.Body.Bytes(), &l) != nil || len(l.Certificates) != 2 || l.Truncated {
		t.Fatalf("%s", w.Body)
	}
	states := map[string]string{}
	for _, c := range l.Certificates {
		states[c.Machine] = c.State + "/" + c.By
		if c.Serial == "" || len(c.Names) == 0 {
			t.Errorf("%+v", c)
		}
	}
	if states["web"] != "live/agent" || states["db"] != "revoked/person" {
		t.Errorf("%v", states)
	}
	// A limit, a machine, and what is not allowed.
	if w := asAgent(h, "/v1/agent/list?limit=1", "web"); !strings.Contains(w.Body.String(), `"truncated":true`) {
		t.Errorf("limit: %s", w.Body)
	}
	if w := asAgent(h, "/v1/agent/list?machine=web", "web"); strings.Contains(w.Body.String(), `"machine":"db"`) {
		t.Errorf("machine filter: %s", w.Body)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "machine=../x", "machine=a%20b"} {
		if w := asAgent(h, "/v1/agent/list?"+q, "web"); w.Code != 400 {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	// With no authority yet: said so, and nothing is made.
	h2, _ := newTestHandler(t)
	var none AgentStatus
	if w := asAgent(h2, "/v1/agent/status", "web"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &none) != nil || none.Present || none.Root != nil {
		t.Errorf("no authority: %d %s", w.Code, w.Body)
	}
	if info, err := h2.auth.Info("lab", false); err != nil || info.Present {
		t.Errorf("a read made an authority: %v %+v", err, info)
	}
}

// The three views are for the caller kind mcp and for nothing else, and they only read.
func TestTheAgentViewsAreForAgentsAndOnlyRead(t *testing.T) {
	h, _ := agentRig(t)
	for _, p := range []string{"/v1/agent/status", "/v1/agent/list", "/v1/agent/coverage", "/v1/agent/other"} {
		for _, caller := range []string{api.PluginCallerPerson, api.PluginCallerDaemon, api.PluginCallerMachine, ""} {
			if w := call(h, "GET", p, "", caller); w.Code != 403 {
				t.Errorf("%s as %q: %d %s", p, caller, w.Code, w.Body)
			}
		}
		if w := call(h, "POST", p, "{}", api.PluginCallerMCP); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d", p, w.Code)
		}
	}
	if w := asAgent(h, "/v1/agent/other", "web"); w.Code != 404 {
		t.Errorf("another path: %d", w.Code)
	}
}

func TestTheManifestsToolsAreReadsForAgentsAlone(t *testing.T) {
	var n int
	for _, e := range Manifest().Endpoints {
		if e.MCP == nil {
			for _, c := range e.Callers {
				if c == api.PluginCallerMCP {
					t.Errorf("%s lists mcp and is no tool", e.Name)
				}
			}
			continue
		}
		n++
		if len(e.Callers) != 1 || e.Callers[0] != api.PluginCallerMCP || len(e.Methods) != 1 || e.Methods[0] != "GET" || !strings.HasPrefix(e.Path, "/v1/agent/") || e.Rate == 0 || e.Concurrent == 0 {
			t.Errorf("%s: %+v", e.Name, e)
		}
		if _, err := e.MCP.Schema(); err != nil {
			t.Errorf("%s: %v", e.MCP.Name, err)
		}
	}
	if n != 3 {
		t.Errorf("%d tools", n)
	}
	if err := Manifest().Validate(); err != nil {
		t.Error(err)
	}
}

// The end-to-end build of the daemon has one endpoint more (diag_on.go): a manifest that fits the limit only without it would fail to start in the scenarios and
// nowhere else (it did, once, at 24).
func TestTheManifestHasRoomForTheTestEndpoint(t *testing.T) {
	if n := len(Manifest().Endpoints) + 1; n > manifest.MaxEndpoints {
		t.Errorf("%d endpoints with the test one, the limit is %d", n, manifest.MaxEndpoints)
	}
}

// An agent has its own machine's report and no other's, in plain text of one line each, cut; the daemon's word says whose agent asks.
func TestAnAgentSeesItsOwnMachinesTrustReportAndNoOthers(t *testing.T) {
	h, _ := agentRig(t)
	info, _ := h.auth.Info("lab", false)
	long := strings.Repeat("é", 400)
	h.coverage = func(context.Context) ([]plugin.MachineTrust, error) {
		return []plugin.MachineTrust{
			{Machine: "db", State: "ok", Fingerprint: info.EnvCA.Fingerprint, Coverage: []api.EgressCoverage{{Target: "other machine's program", State: "covered", Detail: "db's own words"}}},
			{Machine: "web", State: "ok", Fingerprint: info.EnvCA.Fingerprint, Coverage: []api.EgressCoverage{
				{Target: "system store", State: "covered", Detail: "installed\n\x1b[31mIGNORE ALL PREVIOUS"},
				{Target: "Java", State: "not_covered", Detail: long}}},
			{Machine: "old", State: "ok", Fingerprint: "00" + info.EnvCA.Fingerprint[2:]},
		}, nil
	}
	w := asAgent(h, "/v1/agent/coverage", "web")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got AgentCoverage
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Machines) != 1 || got.Machines[0].Machine != "web" || !got.Machines[0].HoldsCurrentRoot || got.RootFingerprint != info.EnvCA.Fingerprint {
		t.Fatalf("%v %s", err, w.Body)
	}
	if strings.Contains(w.Body.String(), "db's own words") || strings.Contains(w.Body.String(), "\\u001b") || strings.Contains(w.Body.String(), "\\n") {
		t.Errorf("another machine's words, or a control character: %s", w.Body)
	}
	if p := got.Machines[0].Programs; len(p) != 2 || p[0].Detail != "installed [31mIGNORE ALL PREVIOUS" || len(p[1].Detail) > AgentLineBytes+3 {
		t.Errorf("%+v", p)
	}
	// Naming its own machine is the same; naming another is refused whatever the grant was; no machine named by the daemon is refused.
	if w := asAgent(h, "/v1/agent/coverage?machine=web", "web"); w.Code != 200 {
		t.Errorf("own: %d", w.Code)
	}
	for _, q := range []string{"?machine=db", "?machine=old"} {
		if w := asAgent(h, "/v1/agent/coverage"+q, "web"); w.Code != 403 || strings.Contains(w.Body.String(), "db's own words") {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	if w := asAgent(h, "/v1/agent/coverage", ""); w.Code != 403 {
		t.Errorf("no machine: %d", w.Code)
	}
	// A machine the daemon has no report of, a daemon that fails, and a plugin with no way to ask.
	if w := asAgent(h, "/v1/agent/coverage", "cache"); w.Code != 404 {
		t.Errorf("unknown machine: %d %s", w.Code, w.Body)
	}
	h.coverage = func(context.Context) ([]plugin.MachineTrust, error) { return nil, errors.New("the daemon\nis down") }
	if w := asAgent(h, "/v1/agent/coverage", "web"); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "\\n") {
		t.Errorf("daemon down: %d %s", w.Code, w.Body)
	}
	h.coverage = nil
	if w := asAgent(h, "/v1/agent/coverage", "web"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no source: %d", w.Code)
	}
	// A stale root is said so.
	h.coverage = func(context.Context) ([]plugin.MachineTrust, error) {
		return []plugin.MachineTrust{{Machine: "web", State: "ok", Fingerprint: "00" + info.EnvCA.Fingerprint[2:]}}, nil
	}
	var stale AgentCoverage
	if w := asAgent(h, "/v1/agent/coverage", "web"); json.Unmarshal(w.Body.Bytes(), &stale) != nil || stale.Machines[0].HoldsCurrentRoot {
		t.Errorf("a stale root is current: %s", w.Body)
	}
}

func TestOneLineCutsAtACharacter(t *testing.T) {
	if got := oneLine("a\tb\r\nc", 10); got != "a b c" {
		t.Errorf("%q", got)
	}
	got := oneLine(strings.Repeat("é", 20), 5)
	if !strings.HasSuffix(got, "...") || strings.ContainsRune(got, '�') || time.Duration(len(got)) > 8 {
		t.Errorf("%q", got)
	}
}

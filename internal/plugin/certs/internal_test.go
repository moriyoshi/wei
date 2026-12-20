package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// asMachine calls as the daemon does for a machine of the environment: the caller and the machine are the daemon's words, not the request's.
func asMachine(h http.Handler, method, path, body, machine string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Wei-Environment", "lab")
	r.Header.Set("Wei-Caller", api.PluginCallerMachine)
	if machine != "" {
		r.Header.Set("Wei-Machine", machine)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func csrFor(t *testing.T, cn string, dns ...string) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}, DNSNames: dns}, k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

// The names of a certificate are the grant's and the machine the daemon names, never what the request claims; a caller that is not a machine
// is refused at the endpoint a machine uses.
func TestAMachineGetsTheNamesOfItsGrantAndNothingItClaims(t *testing.T) {
	h, _ := newTestHandler(t)
	zone := "lab.wei.internal"
	if w := call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("ensure: %d %s", w.Code, w.Body)
	}
	body := jsonOf(map[string]string{"csr": csrFor(t, "web."+zone, "web."+zone)})

	// Not a machine, or a machine the daemon did not name.
	if w := call(h, "POST", "/v1/internal/issue", body, api.PluginCallerPerson); w.Code != 403 {
		t.Errorf("a person at the machine's endpoint: %d %s", w.Code, w.Body)
	}
	if w := asMachine(h, "POST", "/v1/internal/issue", body, ""); w.Code != 403 {
		t.Errorf("a machine without a name: %d %s", w.Code, w.Body)
	}
	if w := asMachine(h, "GET", "/v1/internal/mine", "", ""); w.Code != 403 {
		t.Errorf("mine without a name: %d %s", w.Code, w.Body)
	}
	// No grant: refused, and the refusal says so.
	if w := asMachine(h, "POST", "/v1/internal/issue", body, "web"); w.Code != 400 || !strings.Contains(w.Body.String(), "grant") {
		t.Errorf("no grant: %d %s", w.Code, w.Body)
	}
	// A person grants web, and web may ask.
	if w := call(h, "PUT", "/v1/grants/web", `{"source":"person","names":["api.`+zone+`"]}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("grant: %d %s", w.Code, w.Body)
	}
	w := asMachine(h, "POST", "/v1/internal/issue", body, "web")
	if w.Code != 200 {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	var got api.CertIssueResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Serial == "" || got.PrivateKey != "" {
		t.Fatalf("answer: %v %s", err, w.Body)
	}
	if strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Errorf("the answer to a machine holds a key")
	}
	// The same request from another machine: the CSR claims web's name, and db has no grant for it.
	if w := asMachine(h, "POST", "/v1/internal/issue", body, "db"); w.Code == 200 {
		t.Errorf("db got web's name: %s", w.Body)
	}
	// A request for a name outside the grant names the field.
	bad := jsonOf(map[string]string{"csr": csrFor(t, "x."+zone, "other."+zone)})
	w = asMachine(h, "POST", "/v1/internal/issue", bad, "web")
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"field":`) {
		t.Errorf("a name outside the grant: %d %s", w.Code, w.Body)
	}
	// mine lists what web holds, and the zone.
	w = asMachine(h, "GET", "/v1/internal/mine", "", "web")
	if w.Code != 200 || !strings.Contains(w.Body.String(), got.Serial) || !strings.Contains(w.Body.String(), zone) {
		t.Errorf("mine: %d %s", w.Code, w.Body)
	}
}

func TestGrantsRevokeAndTheCodesOfTheRefusals(t *testing.T) {
	h, _ := newTestHandler(t)
	zone := "lab.wei.internal"
	call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon)
	if w := call(h, "PUT", "/v1/grants/web", `{"source":"person","names":["api.`+zone+`"]}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("grant: %d %s", w.Code, w.Body)
	}
	// A name another machine holds is a 409 with the code, and the field.
	w := call(h, "PUT", "/v1/grants/db", `{"source":"person","names":["api.`+zone+`"]}`, api.PluginCallerDaemon)
	if w.Code != 409 || !strings.Contains(w.Body.String(), api.CodeCertNameTaken) || !strings.Contains(w.Body.String(), `"field":"names`) {
		t.Errorf("a name that is taken: %d %s", w.Code, w.Body)
	}
	// Outside the zone, a wildcard, and an unknown field are refused.
	for _, c := range []struct{ name, body string }{
		{"outside the zone", `{"source":"person","names":["api.example.org"]}`},
		{"a wildcard", `{"source":"person","names":["*.` + zone + `"]}`},
		{"an unknown field", `{"source":"person","names":[],"admin":true}`},
	} {
		w := call(h, "PUT", "/v1/grants/web", c.body, api.PluginCallerDaemon)
		if w.Code != 400 {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if w := call(h, "PUT", "/v1/grants/web", `{"source":"person","names":["api.`+zone+`"]}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("regrant: %d %s", w.Code, w.Body)
	}
	if w := call(h, "PUT", "/v1/grants/A%20B", `{"source":"person","names":[]}`, api.PluginCallerDaemon); w.Code != 400 {
		t.Errorf("a bad machine name: %d %s", w.Code, w.Body)
	}
	// The list of the grants, and the policy.
	if w := call(h, "GET", "/v1/grants", "", api.PluginCallerPerson); w.Code != 200 || !strings.Contains(w.Body.String(), `"web"`) {
		t.Errorf("grants: %d %s", w.Code, w.Body)
	}
	if w := call(h, "PUT", "/v1/policy", `{"lifetime_days":91}`, api.PluginCallerDaemon); w.Code != 400 || !strings.Contains(w.Body.String(), "lifetime_days") {
		t.Errorf("a policy of 91 days: %d %s", w.Code, w.Body)
	}
	if w := call(h, "PUT", "/v1/policy", `{"lifetime_days":30}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Errorf("a policy of 30 days: %d %s", w.Code, w.Body)
	}
	// Revoking a serial that is not there is a 404 with a code; one that is there is revoked.
	if w := call(h, "POST", "/v1/internal/revoke", `{"serial":"deadbeef"}`, api.PluginCallerDaemon); w.Code != 404 || !strings.Contains(w.Body.String(), api.CodeNoSuchCertificate) {
		t.Errorf("revoke of nothing: %d %s", w.Code, w.Body)
	}
	body := jsonOf(map[string]string{"csr": csrFor(t, "web."+zone, "web."+zone)})
	w = asMachine(h, "POST", "/v1/internal/issue", body, "web")
	var got api.CertIssueResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/internal/revoke", `{"serial":"`+got.Serial+`"}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Errorf("revoke: %d %s", w.Code, w.Body)
	}
	if w := asMachine(h, "GET", "/v1/internal/mine", "", "web"); !strings.Contains(w.Body.String(), `"revoked"`) {
		t.Errorf("mine after the revoke: %s", w.Body)
	}
	// Revoking the grant revokes what the machine holds (it was revoked already: the list is of the live ones).
	if w := call(h, "DELETE", "/v1/grants/web", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Errorf("revoke the grant: %d %s", w.Code, w.Body)
	}
	if w := asMachine(h, "POST", "/v1/internal/issue", body, "web"); w.Code == 200 {
		t.Errorf("web issued after its grant was revoked: %s", w.Body)
	}
}

// A person's issue without a request makes the key, shows it once and says that it must not be kept; with a request, no key is in the answer.
func TestAPersonsIssueHoldsTheKeyOnceAndIsNotCached(t *testing.T) {
	h, dir := newTestHandler(t)
	zone := "lab.wei.internal"
	call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon)
	if w := call(h, "PUT", "/v1/grants/web", `{"source":"person","names":[]}`, api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("grant: %d %s", w.Code, w.Body)
	}
	w := call(h, "POST", "/v1/internal/person-issue", `{"machine":"web"}`, api.PluginCallerDaemon)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatalf("person issue: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if !strings.Contains(w.Body.String(), "web."+zone) {
		t.Errorf("the certificate lacks the machine's own name: %s", w.Body)
	}
	// Nothing the plugin keeps holds the key it made.
	for _, f := range []string{"issued.jsonl", "internal.json", "grants.json"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil && strings.Contains(string(b), "PRIVATE KEY") {
			t.Errorf("%s holds the key that was shown once", f)
		}
	}
	for _, p := range []string{"/v1/internal", "/v1/issued", "/v1/grants"} {
		if w := call(h, "GET", p, "", api.PluginCallerPerson); strings.Contains(w.Body.String(), "PRIVATE KEY") {
			t.Errorf("%s shows the key", p)
		}
	}
	// With a request of the person's, there is no key in the answer.
	w = call(h, "POST", "/v1/internal/person-issue", jsonOf(map[string]string{"machine": "web", "csr": csrFor(t, "web."+zone, "web."+zone)}), api.PluginCallerDaemon)
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Errorf("person issue with a request: %d %s", w.Code, w.Body)
	}
	// A name that is not the machine's is refused naming the field.
	w = call(h, "POST", "/v1/internal/person-issue", `{"machine":"web","names":["db.`+zone+`"]}`, api.PluginCallerDaemon)
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"field":"names`) {
		t.Errorf("a name of another machine: %d %s", w.Code, w.Body)
	}
}

// The endpoint that signs a service's request is the daemon's alone: a person, a machine or the mcp caller is refused, and the service named is the
// daemon's word; the request's names must be that service's one name.
func TestOnlyTheDaemonSignsAServiceRequest(t *testing.T) {
	h, _ := newTestHandler(t)
	zone := "lab.wei.internal"
	if w := call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("ensure: %d %s", w.Code, w.Body)
	}
	body := jsonOf(ServiceIssueRequest{Service: "gossip", CSR: csrFor(t, "gossip."+zone, "gossip."+zone)})
	for _, who := range []string{api.PluginCallerPerson, api.PluginCallerMachine} {
		if w := call(h, "POST", "/v1/internal/service-issue", body, who); w.Code != 403 {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
	w := call(h, "POST", "/v1/internal/service-issue", body, api.PluginCallerDaemon)
	if w.Code != 200 {
		t.Fatalf("the daemon's: %d %s", w.Code, w.Body)
	}
	var got api.CertIssueResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Serial == "" || got.PrivateKey != "" || got.Root == "" || len(got.Names) != 1 || got.Names[0] != "gossip."+zone {
		t.Fatalf("answer: %v %s", err, w.Body)
	}
	// The name is the service's: gossip does not get certs's.
	other := jsonOf(ServiceIssueRequest{Service: "gossip", CSR: csrFor(t, "certs."+zone, "certs."+zone)})
	if w := call(h, "POST", "/v1/internal/service-issue", other, api.PluginCallerDaemon); w.Code != 400 || !strings.Contains(w.Body.String(), "csr/dns_names") {
		t.Errorf("another service's name: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/internal/service-issue", `{"service":"gossip","csr":"x","extra":1}`, api.PluginCallerDaemon); w.Code != 400 {
		t.Errorf("an unknown field: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/internal/service-issue", jsonOf(ServiceIssueRequest{Service: "gossip"}), api.PluginCallerDaemon); w.Code != 400 {
		t.Errorf("no request: %d %s", w.Code, w.Body)
	}
}

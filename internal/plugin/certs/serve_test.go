package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/machine"
)

func newTestHandler(t *testing.T) (*handler, string) {
	t.Helper()
	dir := t.TempDir()
	h, err := newHandler(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return h, dir
}

func call(h http.Handler, method, path, body, caller string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Wei-Environment", "lab")
	r.Header.Set("Wei-Caller", caller)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func pubKey(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

// The manifest is what the daemon enforces: a machine may call only the two endpoints for its own certificate, the calls that change anything
// else are a person's, the calls that cost the most have limits, and a shipped plugin has no endpoint that exists for tests.
func TestManifestShape(t *testing.T) {
	m := Manifest()
	for _, e := range m.Endpoints {
		for _, c := range e.Callers {
			if c == api.PluginCallerMachine && e.Name != "internal-issue" && e.Name != "internal-mine" {
				t.Errorf("endpoint %s is open to machines", e.Name)
			}
			if c == api.PluginCallerMachine && (len(e.Callers) != 1 || e.Rate == 0 || e.MaxRequest == 0 && e.Methods[0] != "GET" || e.Concurrent == 0) {
				t.Errorf("endpoint %s is a machine's and has no limits, or lets another caller in: %+v", e.Name, e)
			}
		}
		if e.Path == "/v1/crash" && !diagBuilt {
			t.Errorf("a shipped plugin has the test endpoint %s", e.Name)
		}
		if e.Methods[0] != "GET" {
			persons := len(e.Callers) == 1
			if e.Name != "ensure" && e.Name != "leaf" && e.Name != "internal-issue" && e.Name != "service-issue" && !(persons && e.Callers[0] == api.PluginCallerPerson) {
				t.Errorf("endpoint %s changes things and is not a person's: %v", e.Name, e.Callers)
			}
		}
	}
	var leaf, anchors bool
	for _, e := range m.Endpoints {
		switch e.Name {
		case "leaf":
			leaf = true
			if e.Callers[0] != api.PluginCallerDaemon || e.Rate != LeafRate || e.Concurrent != LeafConcurrent || e.MaxRequest != LeafMaxRequest || e.MaxResponse != LeafMaxResponse {
				t.Errorf("leaf endpoint: %+v", e)
			}
		case "anchors":
			anchors = true
			if e.Rate == 0 || e.MaxRequest == 0 {
				t.Errorf("anchors has no limits: %+v", e)
			}
		}
	}
	if !leaf || !anchors {
		t.Fatal("endpoints are missing")
	}
}

func TestLeafAndAnswersHoldNoKey(t *testing.T) {
	h, dir := newTestHandler(t)
	if w := call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("ensure: %d %s", w.Code, w.Body)
	}
	body, _ := json.Marshal(map[string]string{"name": "api.example.org", "public_key": pubKey(t), "machine": "web"})
	w := call(h, "POST", "/v1/leaf", string(body), api.PluginCallerDaemon)
	if w.Code != 200 {
		t.Fatalf("leaf: %d %s", w.Code, w.Body)
	}
	var out struct {
		Certificates []string `json:"certificates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Certificates) != 2 {
		t.Fatalf("leaf answer: %v %s", err, w.Body)
	}
	for _, p := range []string{"/v1/status", "/v1/ca", "/v1/issued", "/v1/trust"} {
		w := call(h, "GET", p, "", api.PluginCallerPerson)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "PRIVATE KEY") || strings.Contains(w.Body.String(), "BEGIN EC") {
			t.Errorf("%s answers with a key", p)
		}
	}
	w = call(h, "GET", "/v1/issued?kind=inspection", "", api.PluginCallerPerson)
	if !strings.Contains(w.Body.String(), "api.example.org") || !strings.Contains(w.Body.String(), `"machine":"web"`) {
		t.Errorf("the log lacks the leaf: %s", w.Body)
	}
	// The keys are in the volume, with a mode that says so, and nowhere else.
	st, err := os.Stat(filepath.Join(dir, "ca.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("ca.json: %v %v", st, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "issued.jsonl")); strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), "BEGIN") {
		t.Errorf("the log holds a key or a certificate: %s", b)
	}
}

// offCurveKey is a P-256 key in PKIX form whose point is not on the curve.
func offCurveKey(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	der[len(der)-1] ^= 0x01
	return base64.StdEncoding.EncodeToString(der)
}

func TestLeafRefusals(t *testing.T) {
	h, _ := newTestHandler(t)
	key := pubKey(t)
	for _, c := range []struct{ name, body, field string }{
		{"zone", `{"name":"` + machine.Zone("lab") + `","public_key":"` + key + `"}`, "name"},
		{"under the zone", `{"name":"web.` + machine.Zone("lab") + `","public_key":"` + key + `"}`, "name"},
		{"not a name", `{"name":"a b","public_key":"` + key + `"}`, "name"},
		{"off the curve", `{"name":"api.example.org","public_key":"` + offCurveKey(t) + `"}`, "public_key"},
		{"no key", `{"name":"api.example.org"}`, "public_key"},
		{"unknown field", `{"name":"api.example.org","public_key":"` + key + `","ca":true}`, ""},
		{"two values", `{"name":"api.example.org","public_key":"` + key + `"} {}`, ""},
	} {
		w := call(h, "POST", "/v1/leaf", c.body, api.PluginCallerDaemon)
		if w.Code != 400 {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
			continue
		}
		if c.field != "" && !strings.Contains(w.Body.String(), `"field":"`+c.field+`"`) {
			t.Errorf("%s: the refusal does not name %s: %s", c.name, c.field, w.Body)
		}
	}
}

func TestTrustEndpoints(t *testing.T) {
	h, _ := newTestHandler(t)
	// A pin: added by a person, listed, removed; a bad id is refused, naming it.
	w := call(h, "POST", "/v1/trust/pins", `{"host":"api.example.org","spki_sha256":"`+strings.Repeat("ab", 32)+`"}`, api.PluginCallerPerson)
	if w.Code != 200 {
		t.Fatalf("pin: %d %s", w.Code, w.Body)
	}
	var pin api.CertPin
	if err := json.Unmarshal(w.Body.Bytes(), &pin); err != nil || pin.ID == "" {
		t.Fatalf("pin answer: %v %s", err, w.Body)
	}
	if w := call(h, "POST", "/v1/trust/pins", `{"host":"*","spki_sha256":"`+strings.Repeat("ab", 32)+`"}`, api.PluginCallerPerson); w.Code != 400 {
		t.Errorf("a pin for every name: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/v1/trust/anchors", `{"certificate":"x","hosts":["*"]}`, api.PluginCallerPerson); w.Code != 400 {
		t.Errorf("an anchor for every name: %d %s", w.Code, w.Body)
	}
	if w := call(h, "DELETE", "/v1/trust/a/b", "", api.PluginCallerPerson); w.Code != 400 {
		t.Errorf("a bad id: %d", w.Code)
	}
	if w := call(h, "DELETE", "/v1/trust/"+pin.ID, "", api.PluginCallerPerson); w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
		t.Errorf("remove: %d %s", w.Code, w.Body)
	}
	w = call(h, "GET", "/v1/issued?kind=trust", "", api.PluginCallerPerson)
	if strings.Count(w.Body.String(), `"kind":"trust"`) < 2 {
		t.Errorf("the trust changes are not in the log: %s", w.Body)
	}
	if w := call(h, "GET", "/v1/issued?since=yesterday", "", api.PluginCallerPerson); w.Code != 400 {
		t.Errorf("a bad time: %d", w.Code)
	}
	if w := call(h, "GET", "/v1/nothing", "", api.PluginCallerPerson); w.Code != 404 {
		t.Errorf("no such path: %d", w.Code)
	}
}

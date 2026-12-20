package provision_test

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/testtls"
)

func serverPEM(t *testing.T, name string) string {
	t.Helper()
	c := testtls.Cert(t, name)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]}))
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestACertsRuleNeedsThePluginAndNamesTheField(t *testing.T) {
	e, _, _, auth := egressEnvWithCerts(t, "", egress.Config{})
	auth.Disable("shop")
	r := e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true}`)
	fields, _ := r.meta()["fields"].([]any)
	if r.status != 400 || len(fields) != 1 || fields[0].(map[string]any)["pointer"] != "/inspect" || fields[0].(map[string]any)["code"] != api.CodePluginOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The refusal says how to turn certs on: the command (which shows what the plugin requires), and the web UI's action.
	if why, _ := fields[0].(map[string]any)["reason"].(string); !strings.Contains(why, "wei plugin enable certs") || !strings.Contains(why, "Turn on certs") {
		t.Fatalf("the refusal does not say how to turn certs on: %q", why)
	}
	// A Vagrantfile that inspects is refused the same way, at the rule.
	spec := `{"machines":[{"name":"web","box":"x","egress":{"allow":[{"host":"api.example.org","ports":[443],"inspect":true}]}}]}`
	r = e.do("PUT", "/environments/shop", spec)
	if r.status != 400 || !strings.Contains(string(r.raw), "/inspect") || !strings.Contains(string(r.raw), api.CodePluginOff) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The way to the CA says why.
	if r = e.do("POST", "/environments/shop/egress/ca/rotate", nil); r.status != 409 || r.meta()["code"] != api.CodePluginOff {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, kind := range []string{"environment", "inspection"} {
		if r = e.do("POST", "/environments/shop/certs/ca/"+kind+"/rotate", nil); r.status != 409 || r.meta()["code"] != api.CodePluginOff {
			t.Fatalf("%s rotate: %d %s", kind, r.status, r.raw)
		}
		if r = e.do("GET", "/environments/shop/certs/ca/"+kind, nil); r.status != 409 || r.meta()["code"] != api.CodePluginOff {
			t.Fatalf("%s get: %d %s", kind, r.status, r.raw)
		}
	}
	auth.Enable("shop")
	if r = e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	auth.SetState("shop", api.PluginStopped)
	if r = e.do("POST", "/environments/shop/egress/ca/rotate", nil); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/ca/environment/rotate", nil); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestCertsOverviewTrustAndTheLogThroughTheAPI(t *testing.T) {
	e, _, _, auth := egressEnvWithCerts(t, "", egress.Config{})
	r := e.do("GET", "/environments/shop/certs", nil)
	if r.status != 200 || r.meta()["plugin"].(map[string]any)["state"] != "running" || r.meta()["inspecting"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if string(r.raw) == "" || strings.Contains(string(r.raw), "null") {
		t.Fatalf("a null where the contract says an array: %s", r.raw)
	}
	e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true}`)
	deadline := 0
	for ; deadline < 100; deadline++ {
		r = e.do("GET", "/environments/shop/certs", nil)
		if r.meta()["authority"].(map[string]any)["present"] == true {
			break
		}
		e.do("GET", "/environments/shop/egress/ca", nil)
	}
	a := r.meta()["authority"].(map[string]any)
	if a["present"] != true || a["zone"] != "shop.wei.internal" || strings.Contains(string(r.raw), "PRIVATE") || a["environment"] == nil || a["inspection"] == nil || r.meta()["inspecting"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	envRoot, inspRoot := a["environment"].(map[string]any), a["inspection"].(map[string]any)
	if envRoot["issuer"] == nil || inspRoot["issuer"] == nil || envRoot["fingerprint"] == inspRoot["fingerprint"] || envRoot["purpose"] != "environment" || inspRoot["purpose"] != "inspection" {
		t.Fatalf("two roots, each with an issuer: %s", r.raw)
	}
	if c := envRoot["constraints"].(map[string]any); len(c["permitted_dns"].([]any)) != 1 || len(c["excluded_dns"].([]any)) != 0 {
		t.Fatalf("the environment CA is limited to the zone: %v", c)
	}
	if c := inspRoot["constraints"].(map[string]any); len(c["excluded_dns"].([]any)) != 1 || len(c["permitted_dns"].([]any)) != 0 {
		t.Fatalf("the inspection CA excludes the zone: %v", c)
	}

	// Each root is downloaded by kind (the certificate, never a key), and made again by a person; the other stays.
	for _, kind := range []string{"environment", "inspection"} {
		g := e.do("GET", "/environments/shop/certs/ca/"+kind, nil)
		if g.status != 200 || g.meta()["purpose"] != kind || !strings.Contains(g.meta()["certificate"].(string), "BEGIN CERTIFICATE") || strings.Contains(string(g.raw), "PRIVATE") {
			t.Fatalf("%s: %d %s", kind, g.status, g.raw)
		}
	}
	if g := e.do("GET", "/environments/shop/certs/ca/other", nil); g.status != 400 || !strings.Contains(string(g.raw), "/kind") {
		t.Fatalf("an unknown kind: %d %s", g.status, g.raw)
	}
	if g := e.do("POST", "/environments/shop/certs/ca/other/rotate", nil); g.status != 400 || !strings.Contains(string(g.raw), "/kind") {
		t.Fatalf("an unknown kind: %d %s", g.status, g.raw)
	}
	rot := e.do("POST", "/environments/shop/certs/ca/environment/rotate", nil)
	if rot.status != 200 || rot.meta()["purpose"] != "environment" || rot.meta()["fingerprint"] == envRoot["fingerprint"] {
		t.Fatalf("rotating the environment CA: %d %s", rot.status, rot.raw)
	}
	if g := e.do("GET", "/environments/shop/certs/ca/inspection", nil); g.meta()["fingerprint"] != inspRoot["fingerprint"] {
		t.Fatalf("rotating the environment CA changed the inspection CA: %s", g.raw)
	}
	rot = e.do("POST", "/environments/shop/certs/ca/inspection/rotate", nil)
	if rot.status != 200 || rot.meta()["purpose"] != "inspection" || rot.meta()["fingerprint"] == inspRoot["fingerprint"] {
		t.Fatalf("rotating the inspection CA: %d %s", rot.status, rot.raw)
	}

	// An authority is trusted for a name: only a person, only a name or one label of one, never everything.
	pemText := serverPEM(t, "internal.example.org")
	for _, bad := range []string{`"*"`, `"**.example.org"`, `"10.0.0.0/8"`, `"a.*.example.org"`} {
		r = e.do("POST", "/environments/shop/certs/trust/anchors", `{"certificate":`+jsonString(pemText)+`,"hosts":[`+bad+`]}`)
		if r.status != 400 || !strings.Contains(string(r.raw), "/hosts") {
			t.Errorf("%s: %d %s", bad, r.status, r.raw)
		}
	}
	r = e.do("POST", "/environments/shop/certs/trust/anchors", `{"certificate":`+jsonString(pemText)+`,"hosts":["internal.example.org"],"note":"the registry"}`)
	if r.status != 200 || r.meta()["by"] != "socket" && r.meta()["by"] != "person (socket)" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	r = e.do("POST", "/environments/shop/certs/trust/pins", `{"host":"*.example.org","spki_sha256":"`+strings.Repeat("0a", 32)+`"}`)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	pinID := r.meta()["id"].(string)
	if r = e.do("POST", "/environments/shop/certs/trust/pins", `{"host":"x.example.org","spki_sha256":"zz"}`); r.status != 400 || !strings.Contains(string(r.raw), "/spki_sha256") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/certs", nil)
	tr := r.meta()["trust"].(map[string]any)
	if len(tr["anchors"].([]any)) != 1 || len(tr["pins"].([]any)) != 1 {
		t.Fatalf("%s", r.raw)
	}
	for _, did := range []string{id, pinID} {
		if r = e.do("DELETE", "/environments/shop/certs/trust/"+did, nil); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	}
	if r = e.do("DELETE", "/environments/shop/certs/trust/"+id, nil); r.status != 200 {
		t.Fatalf("a removal of what is gone: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/certs", nil)
	tr = r.meta()["trust"].(map[string]any)
	if len(tr["anchors"].([]any)) != 0 || len(tr["pins"].([]any)) != 0 {
		t.Fatalf("%s", r.raw)
	}

	// The log has the changes of the trust (and the authority), and no key.
	r = e.do("GET", "/environments/shop/certs/issued?kind=trust", nil)
	entries := r.meta()["entries"].([]any)
	if r.status != 200 || len(entries) < 4 || strings.Contains(string(r.raw), "PRIVATE") || strings.Contains(string(r.raw), "BEGIN") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, q := range []string{"?kind=bogus", "?limit=0", "?since=yesterday"} {
		if r = e.do("GET", "/environments/shop/certs/issued"+q, nil); r.status != 400 {
			t.Errorf("%s: %d %s", q, r.status, r.raw)
		}
	}
	// While the plugin does not run: told so.
	auth.SetState("shop", api.PluginError)
	if r = e.do("GET", "/environments/shop/certs/ca/environment", nil); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Fatalf("the CA while the plugin is down: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/certs/issued", nil); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/certs", nil)
	if r.status != 200 || r.meta()["plugin"].(map[string]any)["state"] != "error" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestCertsRequestsAreAnsweredOnlyByAPersonAndOnlyWhatTheDaemonSaw(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "", egress.Config{})
	if r := e.do("GET", "/environments/shop/certs/requests", nil); r.status != 200 || string(r.raw) == "" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/certs/requests/nope", `{"decision":"trust"}`); r.status != 404 || r.meta()["code"] != api.CodeNoSuchRequest {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// A certificate that comes with the answer is not a field of it.
	if r := e.do("POST", "/environments/shop/certs/requests/nope", `{"decision":"trust","certificate":"x"}`); r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Not over plain http from another computer.
	o, _, _, _ := egressEnvWithCerts(t, "http://192.0.2.7:8460", egress.Config{})
	for _, c := range [][2]string{{"POST", "/environments/shop/certs/trust/anchors"}, {"POST", "/environments/shop/certs/trust/pins"}, {"DELETE", "/environments/shop/certs/trust/x"}, {"POST", "/environments/shop/certs/requests/x"}} {
		if r := o.do(c[0], c[1], `{}`); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c[0], c[1], r.status, r.raw)
		}
	}
	if r := o.do("GET", "/environments/shop/certs", nil); r.status != 200 {
		t.Fatalf("reading: %d %s", r.status, r.raw)
	}
}

// Client certificates (phase 3): the daemon holds the certificate and its key; the key is write-only through the API.
func TestClientCertificatesThroughTheAPIAndTheKeyNeverComesBack(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "", egress.Config{})
	ca := testtls.NewCA(t, "test client CA")
	c := ca.Issue(t, testtls.ClientOpts{Name: "corp-client", Lifetime: 90 * 24 * time.Hour})
	kb, _ := pem.Decode([]byte(c.KeyPEM))
	needle := base64.StdEncoding.EncodeToString(kb.Bytes)[20:60]
	body := `{"name":"corp","certificate":` + jsonString(c.CertPEM) + `,"private_key":` + jsonString(c.KeyPEM) + `}`
	// No such environment, and the field that is wrong, named.
	if r := e.do("POST", "/environments/nope/certs/client", body); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	bad := `{"name":"corp","certificate":` + jsonString(c.CertPEM) + `,"private_key":` + jsonString(ca.Issue(t, testtls.ClientOpts{}).KeyPEM) + `}`
	r := e.do("POST", "/environments/shop/certs/client", bad)
	fields, _ := r.meta()["fields"].([]any)
	if r.status != 400 || len(fields) != 1 || fields[0].(map[string]any)["pointer"] != "/private_key" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/client", `{"name":"corp","certificate":"x","private_key":"y","pkcs12":"z"}`); r.status != 400 || !strings.Contains(string(r.raw), "pkcs12") {
		t.Fatalf("an unknown field: %d %s", r.status, r.raw)
	}
	r = e.do("POST", "/environments/shop/certs/client", body)
	if r.status != 200 || r.meta()["name"] != "corp" || r.meta()["subject"] == "" || r.meta()["chain"] != float64(1) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// A rule must name a certificate that exists, naming the field; with it, it is made and says which.
	r = e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true,"client_cert":"other"}`)
	fields, _ = r.meta()["fields"].([]any)
	if r.status != 400 || len(fields) != 1 || fields[0].(map[string]any)["pointer"] != "/client_cert" || fields[0].(map[string]any)["code"] != api.CodeNoSuchClientCert {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"client_cert":"corp"}`); r.status != 400 || !strings.Contains(string(r.raw), "/client_cert") {
		t.Fatalf("a certificate without inspect: %d %s", r.status, r.raw)
	}
	r = e.do("POST", "/environments/shop/egress/rules", `{"host":"api.example.org","ports":[443],"inspect":true,"client_cert":"corp"}`)
	if r.status != 200 || r.meta()["client_cert"] != "corp" || r.meta()["client_cert_missing"] != nil {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	ruleID := r.meta()["id"].(string)
	// The list, the one, the overview and the rules: no key, and no PEM but in the one.
	var seen []string
	for _, p := range []string{"/environments/shop/certs/client", "/environments/shop/certs", "/environments/shop/egress/rules", "/environments/shop/egress", "/egress"} {
		r := e.do("GET", p, nil)
		if r.status != 200 {
			t.Fatalf("%s: %d %s", p, r.status, r.raw)
		}
		seen = append(seen, string(r.raw))
	}
	r = e.do("GET", "/environments/shop/certs/client/corp", nil)
	if r.status != 200 || !strings.Contains(r.meta()["certificate"].(string), "BEGIN CERTIFICATE") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	seen = append(seen, string(r.raw))
	for _, s := range seen {
		if strings.Contains(s, needle) || strings.Contains(s, "PRIVATE KEY") || strings.Contains(s, "private_key") {
			t.Errorf("an answer has the key: %s", s)
		}
	}
	if !strings.Contains(seen[0], `"rules":[{"id":"`+ruleID) || strings.Contains(seen[0], "BEGIN CERTIFICATE") {
		t.Errorf("the list says which rules use it and has no PEM: %s", seen[0])
	}
	if !strings.Contains(seen[1], `"client_certs":[`) {
		t.Errorf("the overview of the certificate manager lists them: %s", seen[1])
	}
	// Removing it while the rule names it is refused, with the rule named; forced, it goes and the rule says it is missing.
	r = e.do("DELETE", "/environments/shop/certs/client/corp", nil)
	if r.status != 409 || r.meta()["code"] != api.CodeClientCertInUse || !strings.Contains(string(r.raw), "api.example.org") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", "/environments/shop/certs/client/corp?force=maybe", nil); r.status != 400 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", "/environments/shop/certs/client/corp?force=true", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/certs/client/corp", nil); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/egress/rules", nil)
	if !strings.Contains(string(r.raw), `"client_cert_missing":true`) {
		t.Fatalf("%s", r.raw)
	}
	if r = e.do("DELETE", "/environments/shop/certs/client/corp", nil); r.status != 200 {
		t.Fatalf("a name that is gone: %d %s", r.status, r.raw)
	}
	_ = ruleID
}

// What machines present upstream is decided by a person, not over plain http from another computer (the key would cross it).
func TestClientCertificatesNeedASecureOrigin(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "http://192.0.2.7:8460", egress.Config{})
	ca := testtls.NewCA(t, "test client CA")
	c := ca.Issue(t, testtls.ClientOpts{})
	body := `{"name":"corp","certificate":` + jsonString(c.CertPEM) + `,"private_key":` + jsonString(c.KeyPEM) + `}`
	if r := e.do("POST", "/environments/shop/certs/client", body); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/environments/shop/certs/client/corp", nil); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/certs/client", nil); r.status != 200 {
		t.Fatalf("reading: %d %s", r.status, r.raw)
	}
}

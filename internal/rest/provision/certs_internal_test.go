package provision_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// specWithCerts is the environment's spec with web asking for certificates.
func specWithCerts(names ...string) map[string]any {
	s := specBody()
	ns := make([]any, len(names))
	for i, n := range names {
		ns[i] = n
	}
	s["machines"].([]any)[0].(map[string]any)["certificates"] = map[string]any{"names": ns}
	return s
}

// A Vagrantfile asks, a person answers: nothing is granted until then, adopting grants exactly what was asked, and declining keeps it from coming back.
func TestACertificatesRequestIsAProposalUntilAPersonAdopts(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "", egress.Config{})
	if r := e.do("PUT", "/environments/shop", specWithCerts("api")); r.status != 200 {
		t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
	r := e.do("GET", "/environments/shop/certs/grants", nil)
	props, _ := r.meta()["proposals"].([]any)
	grants, _ := r.meta()["grants"].([]any)
	if r.status != 200 || len(props) != 1 || len(grants) != 0 || props[0].(map[string]any)["state"] != "pending" {
		t.Fatalf("proposals: %d %s", r.status, r.raw)
	}
	// It is in the overview too, and nothing is granted.
	r = e.do("GET", "/environments/shop/certs", nil)
	if p, _ := r.meta()["proposals"].([]any); len(p) != 1 {
		t.Fatalf("overview: %s", r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/grants/db/adopt", nil); r.status != 404 || r.meta()["code"] != api.CodeNoSuchProposal {
		t.Errorf("adopt of nothing: %d %s", r.status, r.raw)
	}
	r = e.do("POST", "/environments/shop/certs/grants/web/adopt", nil)
	if r.status != 200 || r.meta()["source"] != "vagrantfile" || len(r.meta()["names"].([]any)) != 1 {
		t.Fatalf("adopt: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/certs/grants", nil)
	if p, _ := r.meta()["proposals"].([]any); len(p) != 0 {
		t.Errorf("the adopted proposal is still there: %s", r.raw)
	}
	// A Vagrantfile that asks for something else asks again; a person declines, and it stays declined.
	if r = e.do("PUT", "/environments/shop", specWithCerts("api", "admin")); r.status != 200 {
		t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/grants/web/decline", nil); r.status != 200 {
		t.Fatalf("decline: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/certs/grants", nil)
	props, _ = r.meta()["proposals"].([]any)
	if len(props) != 1 || props[0].(map[string]any)["state"] != "declined" {
		t.Errorf("declined: %s", r.raw)
	}
	// The grant is the person's to take away.
	if r = e.do("DELETE", "/environments/shop/certs/grants/web", nil); r.status != 200 {
		t.Errorf("revoke the grant: %d %s", r.status, r.raw)
	}
}

func TestACertificatesRequestOutsideTheZoneIsRefusedNamingTheField(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "", egress.Config{})
	r := e.do("PUT", "/environments/shop", specWithCerts("api.example.org"))
	if r.status != 400 || !strings.Contains(string(r.raw), "/machines/0/certificates/names/0") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("PUT", "/environments/shop", specWithCerts("*.shop.wei.internal"))
	if r.status != 400 || !strings.Contains(string(r.raw), "/machines/0/certificates/names/0") {
		t.Fatalf("a wildcard: %d %s", r.status, r.raw)
	}
}

func TestGrantsRevokeIssueAndThePolicyThroughTheAPI(t *testing.T) {
	e, _, _, auth := egressEnvWithCerts(t, "", egress.Config{})
	zone := "shop.wei.internal"
	// Grants: a person's, naming the field of what is wrong, and a name another machine holds is a 409.
	if r := e.do("PUT", "/environments/shop/certs/grants/web", `{"names":["api.example.org"]}`); r.status != 400 || !strings.Contains(string(r.raw), "/names") {
		t.Fatalf("outside the zone: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/environments/shop/certs/grants/web", `{"names":["api"],"admin":true}`); r.status != 400 {
		t.Fatalf("an unknown field: %d %s", r.status, r.raw)
	}
	r := e.do("PUT", "/environments/shop/certs/grants/web", `{"names":["api"]}`)
	if r.status != 200 || r.meta()["source"] != "person" {
		t.Fatalf("grant: %d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/shop/certs/grants/db", `{"names":["api.`+zone+`"]}`); r.status != 409 || r.meta()["code"] != api.CodeCertNameTaken {
		t.Fatalf("a name that is taken: %d %s", r.status, r.raw)
	}
	// A person's issue: the key once, no cache.
	r = e.do("POST", "/environments/shop/certs/issue", `{"machine":"web"}`)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" || r.meta()["private_key"] == nil || r.meta()["serial"] == "" {
		t.Fatalf("issue: %d %v %s", r.status, r.header, r.raw)
	}
	serial := r.meta()["serial"].(string)
	if r = e.do("POST", "/environments/shop/certs/issue", `{"machine":"web","names":["db.`+zone+`"]}`); r.status != 400 || !strings.Contains(string(r.raw), "/names") {
		t.Errorf("a name of another machine: %d %s", r.status, r.raw)
	}
	// The list holds no key; revoking marks it; the log has the line.
	r = e.do("GET", "/environments/shop/certs/internal?machine=web", nil)
	if r.status != 200 || strings.Contains(string(r.raw), "PRIVATE") || !strings.Contains(string(r.raw), serial) {
		t.Fatalf("list: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/certs/internal?machine=A%20B", nil); r.status != 400 || !strings.Contains(string(r.raw), "/machine") {
		t.Errorf("a bad machine: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/internal/"+serial+"/revoke", nil); r.status != 200 {
		t.Fatalf("revoke: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/shop/certs/internal/ffff/revoke", nil); r.status != 404 || r.meta()["code"] != api.CodeNoSuchCertificate {
		t.Errorf("revoke of nothing: %d %s", r.status, r.raw)
	}
	// The policy.
	if r = e.do("PUT", "/environments/shop/certs/policy", `{"lifetime_days":91}`); r.status != 400 || !strings.Contains(string(r.raw), "/lifetime_days") {
		t.Errorf("91 days: %d %s", r.status, r.raw)
	}
	if r = e.do("PUT", "/environments/shop/certs/policy", `{"lifetime_days":30}`); r.status != 200 || r.meta()["lifetime_days"] != float64(30) {
		t.Errorf("30 days: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/certs/policy", nil); r.status != 200 || r.meta()["lifetime_days"] != float64(30) {
		t.Errorf("read: %d %s", r.status, r.raw)
	}
	// With the plugin stopped the routes say so.
	auth.SetState("shop", api.PluginStopped)
	if r = e.do("GET", "/environments/shop/certs/internal", nil); r.status != 503 || r.meta()["code"] != api.CodePluginDown {
		t.Errorf("down: %d %s", r.status, r.raw)
	}
}

func TestWhatChangesTheCertificatesNeedsASecureOrigin(t *testing.T) {
	e, _, _, _ := egressEnvWithCerts(t, "http://192.0.2.7:8460", egress.Config{})
	for _, c := range [][3]string{
		{"PUT", "/environments/shop/certs/grants/web", `{"names":[]}`},
		{"DELETE", "/environments/shop/certs/grants/web", ""},
		{"POST", "/environments/shop/certs/grants/web/adopt", ""},
		{"POST", "/environments/shop/certs/grants/web/decline", ""},
		{"POST", "/environments/shop/certs/internal/ab/revoke", ""},
		{"POST", "/environments/shop/certs/issue", `{"machine":"web"}`},
		{"PUT", "/environments/shop/certs/policy", `{"lifetime_days":7}`},
	} {
		var body any
		if c[2] != "" {
			body = c[2]
		}
		if r := e.do(c[0], c[1], body); r.status != http.StatusForbidden || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c[0], c[1], r.status, r.raw)
		}
	}
	for _, p := range []string{"/environments/shop/certs/grants", "/environments/shop/certs/internal", "/environments/shop/certs/policy"} {
		if r := e.do("GET", p, nil); r.status != 200 {
			t.Errorf("reading %s: %d %s", p, r.status, r.raw)
		}
	}
}

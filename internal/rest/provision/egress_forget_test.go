package provision_test

import (
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// "Forget my rules": the rules people made go, the Vagrantfile's stay, and it can be asked twice.
func TestEgressForgetRemovesWhatPeopleMadeAndKeepsTheVagrantfilesRules(t *testing.T) {
	e, svc, _ := egressEnv(t, "", egress.Config{})
	if errs := svc.SyncSpec("shop", map[string][]api.EgressRuleSpec{"web": {{Host: "archive.example", Ports: []int{443}}}}, map[string]bool{"web": true}); len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, body := range []string{`{"host":"pypi.org","ports":[443]}`, `{"host":"ads.example","action":"deny"}`, `{"host":"api.example","inspect":true,"credentials":[{"header":"Authorization","value":"Bearer sentinel-secret-1"}]}`} {
		if r := e.do("POST", "/environments/shop/egress/rules", body); r.status != 200 {
			t.Fatalf("%s: %d %s", body, r.status, r.raw)
		}
	}
	r := e.do("POST", "/environments/shop/egress/forget", nil)
	if r.status != 200 || r.meta()["forgotten"] != float64(3) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("GET", "/environments/shop/egress/rules", nil)
	list, _ := r.body["metadata"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["source"] != "spec" || list[0].(map[string]any)["host"] != "archive.example" {
		t.Fatalf("only the Vagrantfile's rule is left: %s", r.raw)
	}
	if r = e.do("POST", "/environments/shop/egress/forget", nil); r.status != 200 || r.meta()["forgotten"] != float64(0) {
		t.Errorf("nothing left to forget is not an error: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", "/environments/nope/egress/forget", nil); r.status != 404 {
		t.Errorf("an environment that does not exist: %d %s", r.status, r.raw)
	}
}

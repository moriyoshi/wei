package plugin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/moriyoshi/wei/api"
)

type fixedCoverage map[string][]MachineTrust

func (f fixedCoverage) TrustCoverage(env string) []MachineTrust { return f[env] }

// The callback egress.trust-coverage answers about the environment of the plugin's own socket: never another's, and never a field of the request.
func TestTrustCoverageCallbackIsTheEnvironmentsOwn(t *testing.T) {
	src := fixedCoverage{
		"e":     {{Machine: "web", State: "ok", Fingerprint: "ab", Coverage: []api.EgressCoverage{{Target: "system", State: "covered"}}}},
		"other": {{Machine: "secret", State: "ok"}},
	}
	s := &Service{o: Options{TrustCoverage: func() TrustCoverageSource { return src }}}
	a := s.trustCoverage(context.Background(), &rt{env: "e"})
	if a.Status != 200 {
		t.Fatalf("%d %s", a.Status, a.Body)
	}
	var out struct{ Machines []MachineTrust }
	if err := json.Unmarshal(a.Body, &out); err != nil || len(out.Machines) != 1 || out.Machines[0].Machine != "web" || len(out.Machines[0].Coverage) != 1 {
		t.Fatalf("%v %s", err, a.Body)
	}
	// An environment with none is an empty list, not null; with no source the answer is a refusal.
	if a := s.trustCoverage(context.Background(), &rt{env: "none"}); a.Status != 200 || string(a.Body) != "{\"machines\":[]}\n" {
		t.Errorf("%d %q", a.Status, a.Body)
	}
	if a := (&Service{}).trustCoverage(context.Background(), &rt{env: "e"}); a.Status == 200 {
		t.Error("answered with no source")
	}
	if a := (&Service{o: Options{TrustCoverage: func() TrustCoverageSource { return nil }}}).trustCoverage(context.Background(), &rt{env: "e"}); a.Status == 200 {
		t.Error("answered with a nil source")
	}
}

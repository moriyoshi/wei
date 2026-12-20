package egress

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// What an agent reports of its machine is data: bounded, plain, with states of the three words, and never a path or a command to use.
func TestWhatTheAgentReportsOfTrustCoverageIsBoundedAndPlain(t *testing.T) {
	if coverageOf(nil) != nil {
		t.Fatal("a report from nothing")
	}
	var in []api.EgressCACoverage
	for i := 0; i < 50; i++ {
		in = append(in, api.EgressCACoverage{Target: "t\x1b[31m" + strings.Repeat("x", 400), State: "rm -rf /", Detail: "d\n" + strings.Repeat("y", 4000)})
	}
	in[0].State = api.CoverageCovered
	out := coverageOf(&api.EgressCAStatus{Coverage: in})
	if len(out) != api.MaxEgressCoverage {
		t.Fatalf("%d lines", len(out))
	}
	for i, c := range out {
		want := api.CoverageUnknown
		if i == 0 {
			want = api.CoverageCovered
		}
		if c.State != want || len(c.Target) > 80 || len(c.Detail) > 240 || strings.ContainsAny(c.Target+c.Detail, "\x1b\n") {
			t.Fatalf("%d: %+v", i, c)
		}
	}
}

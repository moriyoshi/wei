package host

import (
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestValidLicense(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	cases := []struct {
		name   string
		in     *api.License
		want   bool // kept
		wantAt bool // end kept
	}{
		{"nil", nil, false, false},
		{"evaluation with an end", &api.License{EditionID: "ServerStandardEval", ExpiresAt: at(100 * 24 * time.Hour)}, true, true},
		{"evaluation just ended", &api.License{EditionID: "ServerStandardEval", ExpiresAt: at(-30 * 24 * time.Hour)}, true, true},
		{"end too far back", &api.License{EditionID: "ServerStandardEval", ExpiresAt: at(-3 * 365 * 24 * time.Hour)}, true, false},
		{"end too far ahead", &api.License{EditionID: "ServerStandardEval", ExpiresAt: at(50 * 365 * 24 * time.Hour)}, true, false},
		{"licensed edition with an end", &api.License{EditionID: "ServerStandard", ExpiresAt: at(time.Hour)}, true, false},
		{"hostile edition", &api.License{EditionID: "<img src=x onerror=1>Eval"}, false, false},
		{"long edition", &api.License{EditionID: strings.Repeat("a", 65)}, false, false},
		{"control byte", &api.License{EditionID: "Server\x00Eval"}, false, false},
		{"empty", &api.License{}, false, false},
	}
	for _, c := range cases {
		got := validLicense(c.in, now)
		if (got != nil) != c.want {
			t.Errorf("%s: kept=%v", c.name, got != nil)
			continue
		}
		if got != nil && (got.ExpiresAt != nil) != c.wantAt {
			t.Errorf("%s: end kept=%v", c.name, got.ExpiresAt != nil)
		}
	}
}

func TestEditionPredicates(t *testing.T) {
	for id, want := range map[string]bool{"ServerStandardEval": true, "serverdatacentereval": true, "EnterpriseEval": true, "ServerStandard": false, "Eval": false, "": false, "Professional": false} {
		if api.IsEvaluationEdition(id) != want {
			t.Errorf("IsEvaluationEdition(%q) != %v", id, want)
		}
	}
	if !api.IsServerEdition("ServerStandardEval") || api.IsServerEdition("EnterpriseEval") || api.IsServerEdition("Server") {
		t.Error("IsServerEdition")
	}
}

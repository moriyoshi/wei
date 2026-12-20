package guest

import (
	"strings"
	"testing"
	"time"
)

func TestLicenseOfEvaluationWithValidity(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 20, 6, 30, 0, 0, time.UTC)
	ft := uint64(end.Unix()+11644473600) * 10_000_000
	l := licenseOf("ServerStandardEval", []slEntry{{Status: 0}, {Status: 1, ValidityUntil: ft}}, now)
	if l == nil || l.EditionID != "ServerStandardEval" || l.ExpiresAt == nil || !l.ExpiresAt.Equal(end) {
		t.Fatalf("got %+v", l)
	}
}

func TestLicenseOfGracePeriod(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	l := licenseOf("ServerDatacenterEval", []slEntry{{Status: 2, GraceMinutes: 60 * 24 * 10}}, now)
	if l == nil || l.ExpiresAt == nil || !l.ExpiresAt.Equal(now.Add(240*time.Hour)) {
		t.Fatalf("got %+v", l)
	}
}

func TestLicenseOfEarliestWinsAndUnlicensedIgnored(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	l := licenseOf("ServerStandardEval", []slEntry{{Status: 0, GraceMinutes: 5}, {Status: 3, GraceMinutes: 600}, {Status: 3, GraceMinutes: 60}}, now)
	if l == nil || l.ExpiresAt == nil || !l.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("got %+v", l)
	}
}

func TestLicenseOfLicensedEditionHasNoEnd(t *testing.T) {
	now := time.Now()
	l := licenseOf("ServerStandard", []slEntry{{Status: 1, ValidityUntil: 1 << 50}}, now)
	if l == nil || l.ExpiresAt != nil || l.EditionID != "ServerStandard" {
		t.Fatalf("got %+v", l)
	}
}

func TestLicenseOfNothingKnown(t *testing.T) {
	if l := licenseOf("ServerStandardEval", nil, time.Now()); l == nil || l.ExpiresAt != nil {
		t.Fatalf("got %+v", l)
	}
	if l := licenseOf("", nil, time.Now()); l != nil {
		t.Fatalf("an empty edition gave %+v", l)
	}
}

func TestLicenseOfHostileEdition(t *testing.T) {
	for _, e := range []string{"Server Standard", "Server\x00Eval", "<script>Eval", strings.Repeat("A", 65) + "Eval", "Ev\nal"} {
		if l := licenseOf(e, nil, time.Now()); l != nil {
			t.Errorf("%q gave %+v", e, l)
		}
	}
}

func TestExpiryOfAbsurdValues(t *testing.T) {
	if got := expiryOf([]slEntry{{Status: 1, ValidityUntil: ^uint64(0)}}, time.Now()); got != nil {
		t.Fatalf("got %v", got)
	}
}

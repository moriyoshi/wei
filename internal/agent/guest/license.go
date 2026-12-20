package guest

import (
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// What a Windows guest says of its licence (Info.License). The edition is the
// registry's EditionID: an evaluation edition ends in "Eval". When it ends is
// asked of the software licensing service (slc.dll, called through the
// syscall package: no cgo, no libc); see licensing_windows.go. The service is
// the source of the "Windows will expire" message of an evaluation, but its
// answer was not checked against a real evaluation here, so the host takes
// the time only when it is plausible, and shows just "evaluation" otherwise.

// slEntry is what the licensing service says of one product SKU.
type slEntry struct {
	Status        uint32 // SL_LICENSING_STATUS.eStatus: 0 unlicensed, 1 licensed, 2 to 4 and 6 grace, 5 notification
	GraceMinutes  uint32 // dwGraceTime: minutes left of the grace period
	ValidityUntil uint64 // qwValidityExpiration as a FILETIME (100 ns since 1601), 0 when it has none
}

// expiryOf is the earliest end among the SKUs that are in use (not
// unlicensed), or nil when none says one. A validity time wins over a grace
// period for the same SKU.
func expiryOf(entries []slEntry, now time.Time) *time.Time {
	var best *time.Time
	for _, e := range entries {
		if e.Status == 0 {
			continue
		}
		var t time.Time
		switch {
		case e.ValidityUntil != 0 && e.ValidityUntil < 1<<60:
			// A Duration holds 292 years and a FILETIME is 425 years from 1601 by now: go by seconds.
			t = time.Unix(int64(e.ValidityUntil/10_000_000)-11644473600, int64(e.ValidityUntil%10_000_000)*100)
		case e.Status != 1 && e.GraceMinutes != 0:
			t = now.Add(time.Duration(e.GraceMinutes) * time.Minute)
		default:
			continue
		}
		t = t.UTC().Truncate(time.Second)
		if best == nil || t.Before(*best) {
			c := t
			best = &c
		}
	}
	return best
}

// licenseOf builds what Info.License says. An edition that is not an
// evaluation gets no end time. No edition: nothing to say.
func licenseOf(edition string, entries []slEntry, now time.Time) *api.License {
	if !api.ValidEditionID(edition) {
		return nil
	}
	l := &api.License{EditionID: edition}
	if api.IsEvaluationEdition(edition) {
		l.ExpiresAt = expiryOf(entries, now)
	}
	return l
}

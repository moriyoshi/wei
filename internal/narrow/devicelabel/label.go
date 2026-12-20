package devicelabel

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MaxLabel is the longest DNS label (RFC 1035, 1123).
const MaxLabel = 63

// A machine's device on the tailnet is named after the machine and its environment. Their names are not DNS labels:
// a machine may be called "Web_1" or "db.2" (Vagrant allows it) and an environment "My_Shop". The tailnet's name server
// takes only letters, digits and hyphens, so the name that is asked for is a label made from the two:
//
//   - lower case; everything outside a-z, 0-9 becomes a hyphen; runs of hyphens become one; none at either end;
//   - machine, hyphen, environment ("web-1-my-shop"): no more than 63 characters;
//   - when that is too long, or another enabled machine has the label already, the label ends with a hyphen and the
//     first 6 hex digits of the SHA-256 of "<machine>\x00<environment>" and the two parts are cut in proportion to
//     their lengths (a part that is short stays whole), so both stay recognisable.
//
// The label depends on nothing but the two names (DeviceLabel, DeviceLabelHashed). Which of two machines that make the
// same label gets the plain one is not worked out here: the daemon keeps the label it chose in its list and never
// changes it while the machine is enabled (internal/tailnet).

// part is s as the text of one part of a label: lower case, hyphens for what a label can't hold, no hyphen at either
// end. It is never empty (a part made only of underscores, which an environment name can be, becomes def).
func part(s, def string) string {
	var b strings.Builder
	hyphen := true // no hyphen at the start
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			hyphen = false
		} else if !hyphen {
			b.WriteByte('-')
			hyphen = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if out == "" {
		return def
	}
	return out
}

// DeviceLabel is the label that is asked for, without a hash when the two names fit.
func DeviceLabel(env, machine string) string {
	m, e := part(machine, "machine"), part(env, "env")
	if l := m + "-" + e; len(l) <= MaxLabel {
		return l
	}
	return DeviceLabelHashed(env, machine)
}

// DeviceLabelHashed is the label with the hash, for a machine whose plain label is taken. n is the number of hex
// digits (6 normally; more only when two hashes meet, which is not expected).
func DeviceLabelHashed(env, machine string, n ...int) string {
	digits := 6
	if len(n) > 0 {
		digits = max(1, min(n[0], 32))
	}
	m, e := part(machine, "machine"), part(env, "env")
	sum := sha256.Sum256([]byte(machine + "\x00" + env))
	h := hex.EncodeToString(sum[:])[:digits]
	maxME := MaxLabel - 1 - len(h) // what "machine-environment" may take before "-hash"
	if len(m)+1+len(e) > maxME {
		// A part that is no longer than half of the room stays whole; the other one takes the rest. When both are
		// longer, each keeps its share in proportion to its length.
		room := maxME - 1
		var mt int
		switch {
		case len(m) <= room/2:
			mt = len(m)
		case len(e) <= room/2:
			mt = room - len(e)
		default:
			mt = max(1, room*len(m)/(len(m)+len(e)))
		}
		et := room - mt
		if et < 1 {
			et, mt = 1, room-1
		}
		m, e = strings.TrimRight(m[:min(len(m), mt)], "-"), strings.TrimRight(e[:min(len(e), et)], "-")
	}
	return m + "-" + e + "-" + h
}

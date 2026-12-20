package api

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The name of a file of a config or secret volume (a "key"). It becomes a file name in a machine: on Linux, and on Windows where the
// folder does not tell `a` from `A`, so one rule has to be safe for both. The rule is here once; web/src/lib/volumes.ts mirrors it for
// the forms, the guest agent (internal/agent/api) refuses again what it does not allow, and everything that takes a key from a person, a
// Vagrantfile or a catalog entry goes through CleanVolumeKey.
//
// A key is any ordinary name: Unicode letters, marks, digits, punctuation, symbols and spaces, stored in NFC, at most 255 bytes of
// UTF-8. What is refused, and why:
//
//   - "/" and "\" (a key is one name, never a path), NUL and every control character (Cc);
//   - format characters (Cf: the right-to-left override U+202E that makes `exe.txt` read `txt.exe`, zero-width characters, the joiner),
//     private-use and unassigned code points, the line and paragraph separators, and U+FFFD (a name that was not valid text);
//   - the characters Windows does not allow in a name: < > : " | ? *;
//   - a leading dot (the projection's `..data` is a dot name, so no key may be one), a leading or trailing space (Windows drops
//     them, and two names would become one), a trailing dot (the same);
//   - the Windows device names CON, PRN, AUX, NUL, COM1 to COM9 and LPT1 to LPT9 (and CONIN$, CONOUT$), with any extension, in any case.
//
// Two keys of one volume that are the same after case folding collide: a Windows machine's folder would hold one file for both.
const MaxVolumeKeyBytes = 255

// maxRawVolumeKeyBytes bounds what is normalised: NFC can shorten a name (a Hangul syllable is three bytes where its jamo are nine), never
// by more than a third, so a longer name can't fit.
const maxRawVolumeKeyBytes = 4 * MaxVolumeKeyBytes

// windowsDeviceNames are the names that Windows opens as a device in any folder (before the first dot).
var windowsDeviceNames = []string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}

// CleanVolumeKey returns the form in which a key is stored (NFC), and what is wrong with it when it can't be a key ("" when nothing
// is). The reason is a phrase that follows the field's name ("contains "/"", "starts with a dot"). A key that differs from its NFC form
// is not wrong: this is how a name typed on a Mac (NFD) is taken.
func CleanVolumeKey(key string) (string, string) {
	if key == "" {
		return "", "is empty"
	}
	if len(key) > maxRawVolumeKeyBytes {
		return "", fmt.Sprintf("is %d bytes; a file name has at most %d bytes of UTF-8", len(key), MaxVolumeKeyBytes)
	}
	if !utf8.ValidString(key) {
		return "", "is not valid UTF-8"
	}
	nfc := norm.NFC.String(key)
	if len(nfc) > MaxVolumeKeyBytes {
		return "", fmt.Sprintf("is %d bytes; a file name has at most %d bytes of UTF-8", len(nfc), MaxVolumeKeyBytes)
	}
	for _, r := range nfc {
		if why := badVolumeKeyRune(r); why != "" {
			return "", why
		}
	}
	first, _ := utf8.DecodeRuneInString(nfc)
	last, _ := utf8.DecodeLastRuneInString(nfc)
	switch {
	case first == '.':
		return "", "starts with a dot (the projection keeps ..data and its versions under dot names)"
	case unicode.IsSpace(first):
		return "", "starts with a space (Windows drops it)"
	case unicode.IsSpace(last):
		return "", "ends with a space (Windows drops it)"
	case last == '.':
		return "", "ends with a dot (Windows drops it)"
	}
	if dev := windowsDeviceName(nfc); dev != "" {
		return "", fmt.Sprintf("is the name of the Windows device %s (with or without an extension)", dev)
	}
	return nfc, ""
}

// badVolumeKeyRune says what is wrong with one character of a key, or "".
func badVolumeKeyRune(r rune) string {
	switch {
	case r == '/' || r == '\\':
		return fmt.Sprintf("contains %q: a file name is one name, not a path", string(r))
	case r == 0:
		return "contains NUL"
	case unicode.Is(unicode.Cc, r):
		return fmt.Sprintf("contains the control character U+%04X", r)
	case r == utf8.RuneError:
		return "contains U+FFFD, the replacement character: the name was not valid text"
	case strings.ContainsRune(`<>:"|?*`, r):
		return fmt.Sprintf("contains %q, which Windows does not allow in a file name", string(r))
	case unicode.Is(unicode.Cf, r):
		return fmt.Sprintf("contains the invisible format character U+%04X", r)
	case unicode.Is(unicode.Co, r):
		return fmt.Sprintf("contains the private-use character U+%04X", r)
	case unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
		return fmt.Sprintf("contains the line or paragraph separator U+%04X", r)
	case !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs):
		return fmt.Sprintf("contains the unassigned code point U+%04X", r)
	}
	return ""
}

// windowsDeviceName returns the device that Windows would open for name ("CON" for "con.txt"), or "".
func windowsDeviceName(name string) string {
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.TrimRight(stem, " ")
	for _, d := range windowsDeviceNames {
		if strings.EqualFold(stem, d) {
			return d
		}
	}
	// COM1 to COM9 and LPT1 to LPT9, and with the superscript digits that Windows treats the same (COM¹).
	if rs := []rune(stem); len(rs) == 4 && strings.ContainsRune("123456789¹²³", rs[3]) {
		for _, p := range []string{"COM", "LPT"} {
			if strings.EqualFold(string(rs[:3]), p) {
				return p + string(rs[3])
			}
		}
	}
	return ""
}

// ValidVolumeKey says whether key can be the name of a file of a config or secret volume (in any normalisation form: it is stored in NFC).
func ValidVolumeKey(key string) bool {
	_, why := CleanVolumeKey(key)
	return why == ""
}

// FoldVolumeKey returns a key in a form in which two keys are the same exactly when a case-insensitive folder would hold one file for
// both. Give it keys that CleanVolumeKey returned.
func FoldVolumeKey(key string) string {
	var b strings.Builder
	for _, r := range key {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < least {
				least = f
			}
		}
		b.WriteRune(least)
	}
	return b.String()
}

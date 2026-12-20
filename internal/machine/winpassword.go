package machine

import (
	"crypto/rand"
	"errors"
	"math/big"
	"strings"
)

// The password that the daemon gives a Windows machine's user for the console's automatic sign-in.
//
// The characters. The daemon can type the password on the console (the Type password button), as keystrokes of
// physical keys, and the same keys give the same characters on the common layouts (US, JIS, German) only for
// some of them. So it has no character that needs a dead key, AltGr or a different key on other layouts: none of
// ` ~ ^ ' " \ | @ # $ % & * ( ) [ ] { } < > / ? ; : = + - _ , and no space, and no Y or Z (they swap on German
// keyboards). It has letters, digits and ".". The letters leave out those that look alike (I l O o and the digits
// 0 and 1), so reading it off a screen is safe. Letters of both cases, a digit and a "." are always in it, so the
// password meets Windows' complexity rule (three of the four classes) with one to spare. Length 28 of 53
// characters is about 160 bits.
const (
	winPasswordLength  = 28
	winPasswordUpper   = "ABCDEFGHJKLMNPQRSTUVWX"
	winPasswordLower   = "abcdefghijkmnpqrstuvwx"
	winPasswordDigits  = "23456789"
	winPasswordSymbols = "."
)

// TypeableWindowsPassword says whether every character of pw is in the set above, the only ones the daemon types
// (a password from before the set was narrowed is not; it is reset to get one that is).
func TypeableWindowsPassword(pw string) bool {
	all := winPasswordUpper + winPasswordLower + winPasswordDigits + winPasswordSymbols
	for _, c := range pw {
		if !strings.ContainsRune(all, c) {
			return false
		}
	}
	return pw != ""
}

// NewWindowsPassword makes a password for the account user with crypto/rand. It never contains three or more
// consecutive characters of the user's name (Windows' complexity rule refuses that), in either case.
func NewWindowsPassword(user string) (string, error) {
	all := winPasswordUpper + winPasswordLower + winPasswordDigits + winPasswordSymbols
	for try := 0; try < 100; try++ {
		b := make([]byte, winPasswordLength)
		for i := range b {
			c, err := randIndex(len(all))
			if err != nil {
				return "", err
			}
			b[i] = all[c]
		}
		// The first and last are letters or digits: a symbol at an end is the character most often lost when a
		// password is copied.
		for _, i := range []int{0, len(b) - 1} {
			c, err := randIndex(len(winPasswordUpper + winPasswordLower + winPasswordDigits))
			if err != nil {
				return "", err
			}
			b[i] = (winPasswordUpper + winPasswordLower + winPasswordDigits)[c]
		}
		pw := string(b)
		if WindowsPasswordOK(pw, user) {
			return pw, nil
		}
	}
	return "", errors.New("could not make a password")
}

// WindowsPasswordOK says whether pw has an upper-case letter, a lower-case letter, a digit and a symbol, and no
// three consecutive characters of user's name.
func WindowsPasswordOK(pw, user string) bool {
	if !strings.ContainsAny(pw, winPasswordUpper) || !strings.ContainsAny(pw, winPasswordLower) ||
		!strings.ContainsAny(pw, winPasswordDigits) || !strings.ContainsAny(pw, winPasswordSymbols) {
		return false
	}
	low, u := strings.ToLower(pw), strings.ToLower(user)
	for i := 0; i+3 <= len(u); i++ {
		if strings.Contains(low, u[i:i+3]) {
			return false
		}
	}
	return true
}

func randIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, err
	}
	return int(v.Int64()), nil
}

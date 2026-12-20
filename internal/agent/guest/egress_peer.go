package guest

import "strings"

// cleanProgramText limits what a program's name is made of, for it is shown to a person: the machine's word.
func cleanProgramText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return '?'
		}
		return r
	}, s)
}

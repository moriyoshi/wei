package logstore

import "strings"

// containsFold is strings.Contains without regard to case.
func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

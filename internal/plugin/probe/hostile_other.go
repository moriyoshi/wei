//go:build !linux

package probe

import (
	"net/url"
	"syscall"
)

func errnoName(e syscall.Errno) string { return "" }

func (h *handler) runAttack(rep *Report, name string, q url.Values) bool { return false }

// Child is the hostile mode's child program: Linux only.
func Child(args []string) int { return 2 }

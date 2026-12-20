//go:build !linux

package guest

// OBI runs on Linux only: there is nothing to record or to sweep elsewhere.
func obiRecord(dir string, pid int) error                 { return nil }
func obiForget(dir string)                                {}
func sweepOBI(dir string, logf func(string, ...any)) bool { return false }

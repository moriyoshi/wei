//go:build !windows

package check

import "os"

// os.Pipe already sets close-on-exec on Unix.
func private(*os.File) error { return nil }

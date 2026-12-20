//go:build !linux

package main

import (
	"fmt"
	"os"
)

// runShim: only Linux has the images that need it.
func runShim([]string) int {
	fmt.Fprintln(os.Stderr, "shim: only on Linux")
	return 2
}

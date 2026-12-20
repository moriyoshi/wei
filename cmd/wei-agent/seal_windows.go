//go:build windows

package main

import (
	"fmt"
	"os"
)

// cmdSeal: a Windows machine is packaged as it is (only its console password is removed, which the daemon does itself).
func cmdSeal([]string) int {
	fmt.Fprintln(os.Stderr, "seal: only for Linux machines")
	return 2
}

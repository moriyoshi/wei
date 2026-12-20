//go:build !linux

// Command wei-obi runs on Linux only.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "wei-obi runs on Linux only")
	os.Exit(1)
}

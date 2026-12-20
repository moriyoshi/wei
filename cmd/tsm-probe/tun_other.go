//go:build !linux

package main

import "fmt"

func tunProbe([]string) error { return fmt.Errorf("only on Linux") }

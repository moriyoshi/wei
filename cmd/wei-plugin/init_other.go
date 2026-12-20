//go:build !linux

package main

import "os"

func runInit() { os.Exit(2) }

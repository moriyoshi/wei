//go:build egress_test

package main

import (
	"context"
	"net"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
	"github.com/moriyoshi/wei/internal/plugin/testsink"
)

// The program of the end-to-end tests' images also is the probe (see internal/plugin/builtin).
func extraPlugin(name string) (func(context.Context, net.Listener, plugin.ServeEnv) error, int, int, bool) {
	if name == probe.Name || name == probe.BoxName {
		return probe.Serve, probe.Port, 9002, true
	}
	if name == testsink.Name {
		return testsink.Serve, testsink.Port, 0, true
	}
	return nil, 0, 0, false
}

// testChild runs the hostile mode's child programs (`--hostile-child MODE`, see internal/plugin/probe): the parts of an attack that would end the plugin itself.
func testChild(args []string) (int, bool) {
	if len(args) > 1 && args[0] == "--hostile-child" {
		return probe.Child(args[1:]), true
	}
	return 0, false
}

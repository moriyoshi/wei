//go:build !egress_test

package main

import (
	"context"
	"net"

	"github.com/moriyoshi/wei/internal/plugin"
)

func extraPlugin(string) (func(context.Context, net.Listener, plugin.ServeEnv) error, int, int, bool) {
	return nil, 0, 0, false
}

func testChild([]string) (int, bool) { return 0, false }

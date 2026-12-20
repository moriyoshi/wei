//go:build !egress_test

package builtin

import "github.com/moriyoshi/wei/internal/plugin"

// A daemon that is shipped has `certs` and no other plugin.
func extraNames() []string { return nil }

func extraPlugin(string, func() ([]byte, string, error)) *plugin.Plugin { return nil }

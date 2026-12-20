//go:build !egress_test

package builtin

import "embed"

// The program of the plugins that ship, built by `make plugins`.
//
//go:embed all:bin
var files embed.FS

const embedDir = "bin"

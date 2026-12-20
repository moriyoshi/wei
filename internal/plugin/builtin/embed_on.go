//go:build egress_test

package builtin

import "embed"

// The program of the end-to-end tests' daemons has the probe in it besides the plugins that ship, built by `make plugins-test`. It is kept apart
// from the program that ships, so that a build that ships can't pick it up.
//
//go:embed all:bin-test
var files embed.FS

const embedDir = "bin-test"

//go:build egress_test

package catalog

import (
	"embed"
	"io/fs"
)

// The entries of the end-to-end tests' daemons: kept apart from the ones that ship, so that a build that ships can't pick them up
// (scripts/check-release.sh looks for them).
//
//go:embed all:entries-test
var testFS embed.FS

func testEntries() fs.FS {
	sub, err := fs.Sub(testFS, "entries-test")
	if err != nil {
		panic(err)
	}
	return sub
}

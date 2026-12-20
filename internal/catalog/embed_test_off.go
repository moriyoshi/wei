//go:build !egress_test

package catalog

import "io/fs"

// testEntries are the entries only the daemons of the end-to-end tests have: none.
func testEntries() fs.FS { return nil }

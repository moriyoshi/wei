package catalog

import (
	"embed"
	"io/fs"
	"sync"
)

//go:embed entries
var builtinFS embed.FS

var (
	builtinOnce sync.Once
	builtin     *Set
)

// BuiltinOrigin is the origin of the entries that ship with the daemon.
const BuiltinOrigin = "built-in"

// Builtin is the catalog that ships in the daemon. A built-in entry that doesn't load is a bug of the program, and a test of
// this package fails on it; at run time its problems are in Problems, and the entry is left out.
func Builtin() *Set {
	builtinOnce.Do(func() {
		sub, err := fs.Sub(builtinFS, "entries")
		if err != nil {
			panic(err)
		}
		es, ps := Load(sub, BuiltinOrigin)
		// The daemons of the end-to-end tests have entries of their own (a plugin's image for the probe plugin); the one that ships has none.
		if extra := testEntries(); extra != nil {
			ees, eps := Load(extra, BuiltinOrigin)
			es, ps = append(es, ees...), append(ps, eps...)
		}
		builtin = NewSet(es...)
		builtin.problem = append(builtin.problem, ps...)
	})
	return builtin
}

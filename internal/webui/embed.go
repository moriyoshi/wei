package webui

import (
	"embed"
	"io/fs"
)

// dist holds the built web UI. `make ui` fills internal/webui/dist; a plain
// `go build` works without it because the directory always contains a
// .gitkeep (hence `all:`, which also embeds dot-files), and the server then
// answers 503 with an explanation instead of failing the build. Release
// builds must not rely on that: the Makefile's release target checks for
// index.html.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the embedded UI, rooted at the directory that holds index.html.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the pattern above guarantees the directory exists
	}
	return sub
}

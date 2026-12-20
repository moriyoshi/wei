//go:build fakeengine

package main

// The developer build (make daemon-fake) carries the in-memory engine for
// --fake-engine. The shipped daemon doesn't: see scripts/check-release.sh.
import _ "github.com/moriyoshi/wei/internal/daemon/fakeengine"

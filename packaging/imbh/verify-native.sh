#!/usr/bin/env bash
# verify-native.sh [out/native]: builds a tiny program against the package for amd64 and arm64 with
# CGO_ENABLED=0 (stock Go), checks that the 16-byte _cgo_init of bao is the one in the program (a runtime/cgo
# or a missing slot gives the 8-byte placeholder), and runs the amd64 one when this is amd64.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
pkg=$(cd "${1:-$here/out/native}" && pwd)
export GOTOOLCHAIN=local GOPATH=$here/gopath GOCACHE=$here/gocache GOFLAGS=-mod=mod CGO_ENABLED=0
tmp=$(mktemp -d "${TMPDIR:-/tmp}/verify-native.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
cat >"$tmp/main.go" <<'EOG'
package main

import (
	"fmt"
	"os"
	"unsafe"

	native "imbhnative"
)

func main() {
	// a call with a handle that does not exist must come back as an error message: it proves the call, the
	// Rust code and the return path
	var p unsafe.Pointer
	var n uintptr
	rc := native.Call(999, 1, 1, nil, 0, unsafe.Pointer(&p), unsafe.Pointer(&n))
	msg := string(unsafe.Slice((*byte)(p), n))
	native.Free(p, n)
	fmt.Printf("call returned %d: %q\n", rc, msg)
	var vp unsafe.Pointer
	var vn uintptr
	native.Version(unsafe.Pointer(&vp), unsafe.Pointer(&vn))
	fmt.Printf("version: %s\n", unsafe.Slice((*byte)(vp), vn))
	native.Free(vp, vn)
	if rc != 1 || msg != "unknown handle" {
		os.Exit(1)
	}
}
EOG
printf 'module verify\n\ngo 1.26.0\n\nrequire imbhnative v0.0.0\n\nreplace imbhnative => %s\n' "$pkg" >"$tmp/go.mod"
fail=0
for arch in amd64 arm64; do
	[ -e "$pkg/native_0_linux_$arch.syso" ] || { echo "verify: $arch not in the package, skipped" >&2; continue; }
	(cd "$tmp" && GOARCH=$arch go build -tags "netgo osusergo" -o "verify-$arch" .)
	size=$(go tool nm -size "$tmp/verify-$arch" | awk '$NF=="_cgo_init"{print $2}')
	if [ "$size" != 16 ]; then echo "verify: $arch: _cgo_init is $size bytes, want 16 (runtime/cgo in the program, or the bootstrap slot missing)" >&2; fail=1; fi
	if go tool nm "$tmp/verify-$arch" | grep -q ' runtime/cgo\.'; then echo "verify: $arch: runtime/cgo is linked in" >&2; fail=1; fi
	echo "verify: $arch: built, _cgo_init $size bytes, $(stat -c %s "$tmp/verify-$arch") bytes" >&2
	if [ "$arch" = "$(go env GOHOSTARCH)" ]; then "$tmp/verify-$arch" || { echo "verify: $arch: does not run" >&2; fail=1; }; fi
done
exit $fail

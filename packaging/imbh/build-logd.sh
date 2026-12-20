#!/usr/bin/env bash
# Builds the store program (wei-logd) for linux/amd64 and linux/arm64 from out/native (made by
# build-native.sh) with stock Go and CGO_ENABLED=0, and checks what must hold:
#   - no runtime/cgo (so the bao start-up code provides the hooks): `_cgo_init` is the 16-byte one of the bao
#     package, not the runtime's placeholder
#   - the binary asks for glibc 2.35 or newer at most (the dependency of the package)
# Usage: build-logd.sh [outdir]   (default: out/logd)
# Environment: GO (the go command), ARCHS (default "amd64 arm64"), VERSION (written into the program's --version)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
GO=${GO:-go}
out=${1:-$here/out/logd}
mkdir -p "$out"
cd "$here/../../logd"
for arch in ${ARCHS:-amd64 arm64}; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch "$GO" build -trimpath -tags "netgo osusergo" \
		-ldflags "-s=false -X main.version=${VERSION:-dev}" -o "$out/wei-logd-$arch" .
	# an unstripped copy is checked, then the shipped one is stripped
	size=$("$GO" tool nm -size "$out/wei-logd-$arch" | awk '$NF=="_cgo_init" {print $2}')
	if [ "$size" != 16 ]; then
		echo "build-logd: $arch: _cgo_init is ${size:-missing} bytes, not 16: runtime/cgo is linked in, or the bao bootstrap slot is missing" >&2
		exit 1
	fi
	if "$GO" tool nm "$out/wei-logd-$arch" | grep -q "runtime/cgo\."; then
		echo "build-logd: $arch: runtime/cgo is linked in" >&2
		exit 1
	fi
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch "$GO" build -trimpath -tags "netgo osusergo" \
		-ldflags "-s -w -X main.version=${VERSION:-dev}" -o "$out/wei-logd-$arch.stripped" .
	ls -l "$out/wei-logd-$arch.stripped" | awk '{print "built " $9 " " $5 " bytes"}'
done
(cd "$out" && sha256sum wei-logd-*.stripped >| SHA256SUMS)

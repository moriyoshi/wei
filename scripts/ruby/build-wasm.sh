#!/bin/sh
# Builds internal/mruby/mruby.wasm: mruby, with the gems of internal/mruby/c, for
# WebAssembly (WASI), by Debian's clang and wasi-libc in a podman container.
#
#   scripts/ruby/build-wasm.sh [OUTPUT.wasm]
#
# Pinned: the mruby release (checksum), the container image (digest) and its
# packages (versions): scripts/ruby/versions.env. Needs network and podman, not
# root. The result is committed; scripts/ruby/gen-go.sh turns it into Go.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck disable=SC1091
. "$root/scripts/ruby/versions.env"
out=${1:-$root/internal/mruby/mruby.wasm}
dl=$root/.tools/dl
mkdir -p "$dl"

tarball=$dl/mruby-$MRUBY_VERSION.tar.gz
if [ ! -f "$tarball" ] || [ "$(sha256sum "$tarball" | cut -d' ' -f1)" != "$MRUBY_SHA256" ]; then
	curl -fsSL -o "$tarball.part" "$MRUBY_URL"
	got=$(sha256sum "$tarball.part" | cut -d' ' -f1)
	if [ "$got" != "$MRUBY_SHA256" ]; then
		rm -f "$tarball.part"
		echo "build-wasm: $MRUBY_URL has SHA-256 $got, expected $MRUBY_SHA256" >&2
		exit 1
	fi
	mv "$tarball.part" "$tarball"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-ruby.XXXXXX")
trap 'rm -rf "$work"' EXIT INT TERM
name=wei-test-ruby-build-$$
podman run --rm --name "$name" -e "APT_PINS=$BUILD_APT" \
	-v "$root/internal/mruby/c:/t:ro,z" -v "$tarball:/dl/mruby.tar.gz:ro,z" -v "$work:/out:z" \
	"$BUILD_IMAGE" /t/container-build.sh
install -m 644 "$work/mruby.wasm" "$out"
echo "build-wasm: $out ($(wc -c <"$out") bytes, sha256 $(sha256sum "$out" | cut -d' ' -f1))"

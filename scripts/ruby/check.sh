#!/bin/sh
# Proves that the committed Go of the built-in Ruby is what the committed
# internal/mruby/mruby.wasm translates to. With --full it also rebuilds the wasm
# in the container and compares that with the committed file (needs podman and
# network; the toolchain is pinned, so the result must be the same).
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/wei-check.XXXXXX")
trap 'rm -rf "$tmp"' EXIT INT TERM
"$root/scripts/ruby/gen-go.sh" "$tmp/wasm" >/dev/null
if ! diff -r "$tmp/wasm" "$root/internal/mruby/wasm" >"$tmp/diff"; then
	head -20 "$tmp/diff"
	echo "check: internal/mruby/wasm differs from what mruby.wasm translates to: run scripts/ruby/gen-go.sh" >&2
	exit 1
fi
echo "check: internal/mruby/wasm matches mruby.wasm"
if [ "${1:-}" = "--full" ]; then
	"$root/scripts/ruby/build-wasm.sh" "$tmp/mruby.wasm" >/dev/null
	if ! cmp -s "$tmp/mruby.wasm" "$root/internal/mruby/mruby.wasm"; then
		echo "check: mruby.wasm differs from a fresh build: run scripts/ruby/build-wasm.sh" >&2
		exit 1
	fi
	echo "check: mruby.wasm matches a fresh build"
fi

#!/bin/sh
# Runs inside the build container (see scripts/ruby/build-wasm.sh): builds
# mruby for WebAssembly. /t is internal/mruby/c (read-only), /dl has the mruby
# tarball, /out receives mruby.wasm.
set -eu
export DEBIAN_FRONTEND=noninteractive LC_ALL=C TZ=UTC
if [ -n "${APT_PINS:-}" ]; then
	# shellcheck disable=SC2086
	apt-get update -qq >/dev/null
	apt-get install -y -qq --no-install-recommends $APT_PINS >/dev/null
else
	apt-get update -qq >/dev/null
	apt-get install -y -qq --no-install-recommends gcc libc6-dev make ruby rake bison clang lld wasi-libc \
		libclang-rt-19-dev-wasm32 llvm ca-certificates >/dev/null
fi
dpkg-query -W -f '${Package}=${Version}\n' gcc libc6-dev make ruby rake bison clang lld wasi-libc \
	libclang-rt-19-dev-wasm32 llvm >/out/apt-versions.txt
mkdir /b
cd /b
tar xzf /dl/mruby.tar.gz --no-same-owner
cd mruby-*
# Two patches to mruby, in /t/patch-mruby.rb: `$!` is the exception that a rescue clause caught, and
# a method call is on the line where Ruby puts it.
ruby /t/patch-mruby.rb
cp -a /t /w
MRUBY_CONFIG=/w/wasi.rb rake -j4 >/out/build.log 2>&1 || { tail -40 /out/build.log; exit 1; }
ls build/wasi/bin
llvm-strip-19 --strip-debug -o /out/mruby.wasm build/wasi/bin/host.wasm
ls -l /out/mruby.wasm

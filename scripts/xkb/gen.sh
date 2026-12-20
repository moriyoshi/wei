#!/bin/sh
# Regenerates the data of the keyboard layouts (internal/screen/compositor/keymaps/data,
# internal/kblayouts) from xkeyboard-config. Run it from the repository root:
#
#   scripts/xkb/gen.sh            dump in a container, then write the files
#   scripts/xkb/gen.sh --dump-only DIR
#
# The container is a debian:trixie-slim at a fixed digest; the versions of
# libxkbcommon-tools and xkb-data are checked against scripts/xkb/versions and
# the checksum of xkb-data's file list (the md5sums of the package) against the
# same file, so the result doesn't depend on what Debian ships tomorrow.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
. scripts/xkb/versions
dump=${2:-}
if [ "${1:-}" != "--dump-only" ]; then dump=$(mktemp -d "${TMPDIR:-/tmp}/xkbdump.XXXXXX"); fi
mkdir -p "$dump"
podman run --rm -v "$root/scripts/xkb:/gen:ro" -v "$dump:/out" "docker.io/library/debian@$DEBIAN_DIGEST" sh -c '
  set -eu
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq >/dev/null
  apt-get install -y -qq --no-install-recommends libxkbcommon-tools='"$LIBXKBCOMMON_TOOLS"' xkb-data='"$XKB_DATA"' python3 >/dev/null
  got=$(sha256sum /var/lib/dpkg/info/xkb-data.md5sums | cut -d" " -f1)
  if [ "$got" != "'"$XKB_DATA_MD5SUMS_SHA256"'" ]; then echo "xkb-data file list has checksum $got, expected '"$XKB_DATA_MD5SUMS_SHA256"'" >&2; exit 1; fi
  cp /usr/share/doc/xkb-data/copyright /out/COPYRIGHT-xkeyboard-config
  cp /usr/share/doc/libxkbcommon-tools/copyright /out/COPYRIGHT-libxkbcommon 2>/dev/null || true
  python3 /gen/dump.py /out
'
[ "${1:-}" = "--dump-only" ] && exit 0
export GOTOOLCHAIN=local PATH="$root/.tools/go/bin:$PATH"
go run ./scripts/xkb/encode -dump "$dump" -data internal/screen/compositor/keymaps/data -table internal/kblayouts
rm -rf "$dump"

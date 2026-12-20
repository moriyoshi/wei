#!/usr/bin/env bash
# Puts the native files of the store program (the Rust library IMBH, turned into Go by bao) into out/native/,
# from the checked tarball that build-native.sh makes. Nothing here builds Rust.
#
#   packaging/imbh/fetch-native.sh [SOURCE]
#
# SOURCE is a file or an http(s) URL of imbh-native.tar.xz; without the argument the variable NATIVE_URL is used.
# (`make native NATIVE_URL=...` passes it.) The tarball is checked against native.sha256 before anything is
# unpacked, and its own SHA256SUMS and glibc floor afterwards; a file that does not match is refused and deleted
# from out/. Nothing is downloaded when the files in out/native are the ones native.sha256 names.
#
# Where the tarball comes from is not decided yet and nothing is published: until then it is a local file,
# the one build-native.sh leaves in its own out/ (a build of the pinned commits in pins.env), for example
#   make native NATIVE_URL=/path/to/out/imbh-native.tar.xz
# A new build of the native files changes native.sha256 (and the pins) in the same commit.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
src=${1:-${NATIVE_URL:-}}
out=$here/out
want=$(awk '{print $1}' "$here/native.sha256")
[ -n "$want" ] || { echo "fetch-native: native.sha256 is empty" >&2; exit 1; }
# shellcheck source=pins.env
. "$here/pins.env"

have_ok() {
	[ -f "$out/native/SHA256SUMS" ] && [ -f "$out/native.stamp" ] && [ "$(cat "$out/native.stamp")" = "$want" ] &&
		(cd "$out/native" && sha256sum --quiet -c SHA256SUMS 2>/dev/null)
}
if have_ok; then
	echo "fetch-native: out/native is the one native.sha256 names ($want)"
	exit 0
fi
[ -n "$src" ] || {
	echo "fetch-native: say where the tarball is: make native NATIVE_URL=<file or URL of imbh-native.tar.xz>" >&2
	echo "              (build-native.sh makes it from the pinned sources: see packaging/imbh/pins.env)" >&2
	exit 1
}
mkdir -p "$out"
part=$out/imbh-native.tar.xz.part
trap 'rm -f -- "$part"' EXIT
case $src in
http://* | https://*) curl --fail --silent --show-error --location --output "$part" -- "$src" ;;
file://*) cp -- "${src#file://}" "$part" ;;
*) [ -f "$src" ] || { echo "fetch-native: $src is not a file" >&2; exit 1; }; cp -- "$src" "$part" ;;
esac
got=$(sha256sum "$part" | awk '{print $1}')
if [ "$got" != "$want" ]; then
	echo "fetch-native: the tarball is not the one native.sha256 names" >&2
	echo "              wanted $want" >&2
	echo "              got    $got" >&2
	exit 1
fi
# unpack into a place of its own and check, then move it into place
tmp=$(mktemp -d "$out/unpack.XXXXXX")
trap 'rm -f -- "$part"; rm -rf -- "$tmp"' EXIT
# the names in the tarball are checked before they are used
if tar -tJf "$part" | grep -Ev '^native/[A-Za-z0-9_.-]*$' | grep -qv '^native/$'; then
	echo "fetch-native: the tarball holds a name that is not a plain file of native/" >&2
	exit 1
fi
tar -xJf "$part" -C "$tmp" --no-same-owner
(cd "$tmp/native" && sha256sum --quiet -c SHA256SUMS) || { echo "fetch-native: SHA256SUMS inside the tarball do not match" >&2; exit 1; }
for f in go.mod GLIBC_MIN-amd64 LICENSE-IMBH.txt THIRD-PARTY-NOTICES-IMBH.txt LICENSE-GO.txt LICENSE-PUREGO.txt NOTICE-BAO-BOOTSTRAP.txt; do
	[ -s "$tmp/native/$f" ] || { echo "fetch-native: $f is missing in the tarball" >&2; exit 1; }
done
[ "$(tr -d '[:space:]' <"$tmp/native/GLIBC_MIN-amd64")" = "$MIN_GLIBC" ] ||
	{ echo "fetch-native: the native files need glibc $(cat "$tmp/native/GLIBC_MIN-amd64"), pins.env says $MIN_GLIBC" >&2; exit 1; }
rm -rf -- "$out/native"
mv -- "$tmp/native" "$out/native"
printf '%s\n' "$want" >| "$out/native.stamp"
echo "fetch-native: out/native is in place ($want)"

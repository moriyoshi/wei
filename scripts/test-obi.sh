#!/bin/sh
# Tests scripts/obi.sh on a stand-in for the release (a tiny static program in the release's tarball layout) and altered pins, in a folder of its own: a
# good tarball is unpacked once and then needs no network; a tarball whose checksum differs, a program that is not the pinned one, a link in the
# tarball, a file that is not expected, an unpinned version and no network are each refused, with nothing left half done. It does not touch
# build/obi/ and fetches nothing from the real release (that is `make obi`). Needs go (PATH or .tools/go/bin), tar and file; amd64 or arm64 computer.
#
#   scripts/test-obi.sh        (make obi-test)
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-obitest.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
failures=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; failures=$((failures + 1)); }

if [ -x "$root/.tools/go/bin/go" ]; then GO=$root/.tools/go/bin/go; else GO=go; fi
command -v "$GO" >/dev/null 2>&1 || { echo "test-obi.sh: go is required (make tools)" >&2; exit 1; }
case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) echo "test-obi.sh: this computer is $(uname -m); skipped"; exit 0 ;;
esac

ver=9.8.7
mirror=$work/mirror/v$ver
mkdir -p "$mirror" "$work/src"
printf 'package main\n\nfunc main() {}\n' >"$work/src/main.go"
(cd "$work/src" && printf 'module standin\n\ngo 1.20\n' >go.mod && CGO_ENABLED=0 GOTOOLCHAIN=local "$GO" build -o "$work/obi" .)

tarball=obi-v$ver-linux-$arch.tar.gz
tree() { # tree DIR: a good release tree
    rm -rf "$1"; mkdir -p "$1/NOTICES/example.org/mod"
    cp "$work/obi" "$1/obi"
    echo "licence" >"$1/LICENSE"; echo "notice" >"$1/NOTICE"; echo "mit" >"$1/NOTICES/example.org/mod/LICENSE"
}
# The tarball lists its members without "./", as the release's does.
pack() { # pack DIR: tar its contents as the tarball
    # shellcheck disable=SC2046  # names without spaces
    (cd "$1" && tar -czf "$mirror/$tarball" --owner=0 --group=0 $(ls -A))
}
sha() { sha256sum "$1" | awk '{ print $1 }'; }

tree "$work/good"
pack "$work/good"
cat >"$work/versions" <<EOF
OBI_VERSION=$ver
OBI_URL_BASE=file://$work/mirror
EOF
sums() { # sums TARBALL_SHA BIN_SHA: the pin file
    printf '%s  %s\n%s  obi-v%s-linux-%s/obi\n' "$1" "$tarball" "$2" "$ver" "$arch" >"$work/sums"
}
sums "$(sha "$mirror/$tarball")" "$(sha "$work/obi")"
run() { # run ROOTNAME [ARCH]: obi.sh against the stand-in, with the pins and the mirror; the output goes to $work/out
    r=$1; shift
    OBI_ROOT=$work/$r OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums sh "$here/obi.sh" "$@" >"$work/out" 2>&1
}
nothing_left() { # nothing_left ROOTNAME: no scratch folder or part file
    ! find "$work/$1" \( -name '.stage-*' -o -name '*.part' \) 2>/dev/null | grep -q .
}

# 1. A good release: unpacked, checked, in place; the second run needs no network.
if run r1 && [ -x "$work/r1/$ver/$arch/obi" ] && [ -f "$work/r1/$ver/NOTICES/example.org/mod/LICENSE" ] && [ -f "$work/r1/$ver/LICENSE" ] && [ -f "$work/r1/$ver/NOTICE" ] && nothing_left r1; then
    ok "a good release is unpacked, checked and put in place"
else bad "a good release is not put in place"; cat "$work/out"; fi
if [ "$(stat -c %a "$work/r1/$ver/$arch/obi")" = 755 ]; then ok "the program is 0755"; else bad "the program is not 0755"; fi
if OBI_URL_BASE=https://127.0.0.1:9 OBI_ROOT=$work/r1 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums sh "$here/obi.sh" >"$work/out" 2>&1 && grep -q 'nothing to do' "$work/out"; then
    ok "a second run does nothing and does not use the network"
else bad "a second run did something"; cat "$work/out"; fi

# 2. The program on disk is not the pinned one: it is made again from the verified tarball.
echo tampered >>"$work/r1/$ver/$arch/obi"
if run r1 && [ "$(sha "$work/r1/$ver/$arch/obi")" = "$(sha "$work/obi")" ]; then ok "a program that is not the pinned one is replaced from the verified tarball"
else bad "a changed program was kept"; cat "$work/out"; fi

# 3. A tarball whose checksum differs: deleted, nothing unpacked.
sums 0000000000000000000000000000000000000000000000000000000000000000 "$(sha "$work/obi")"
if run r2; then bad "a tarball with a wrong checksum was accepted"
elif grep -q 'CHECKSUM MISMATCH' "$work/out" && [ ! -e "$work/r2/$ver/$arch/obi" ] && [ ! -e "$work/r2/$ver/dl/$tarball" ] && nothing_left r2; then
    ok "a tarball with a wrong checksum is refused, deleted and not unpacked"
else bad "a wrong checksum was not handled as it should"; cat "$work/out"; fi

# 4. The tarball is right but the program in it is not the pinned one.
sums "$(sha "$mirror/$tarball")" 1111111111111111111111111111111111111111111111111111111111111111
if run r3; then bad "a program with another checksum was accepted"
elif grep -q 'scripts/obi.sha256 says' "$work/out" && [ ! -e "$work/r3/$ver/$arch/obi" ] && nothing_left r3; then ok "a program that is not the pinned one is refused and not put in place"
else bad "a wrong program checksum was not handled as it should"; cat "$work/out"; fi
sums "$(sha "$mirror/$tarball")" "$(sha "$work/obi")"

# 5. A version that has no checksum (a bump that forgot scripts/obi.sha256).
printf 'OBI_VERSION=9.9.9\nOBI_URL_BASE=file://%s\n' "$work/mirror" >"$work/versions2"
if OBI_ROOT=$work/r4 OBI_VERSIONS=$work/versions2 OBI_SHA256=$work/sums sh "$here/obi.sh" >"$work/out" 2>&1; then bad "an unpinned version was accepted"
elif grep -q 'has no checksum' "$work/out" && [ ! -e "$work/r4" ]; then ok "a version with no checksum is refused before anything is fetched"
else bad "an unpinned version was not refused as it should"; cat "$work/out"; fi

# 6. No network: it stops in seconds with a message (nothing listens on the port).
if OBI_URL_BASE=https://127.0.0.1:9 OBI_ROOT=$work/r5 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums timeout 60 sh "$here/obi.sh" >"$work/out" 2>&1; then bad "a failed download was accepted"
elif grep -q 'could not fetch it' "$work/out" && grep -q 'OBI_TARBALL' "$work/out" && nothing_left r5; then ok "no network: it fails with a message that says what to do, and leaves nothing"
else bad "no network was not handled as it should (or it hung)"; cat "$work/out"; fi

# 7. A tarball from a file on disk is checked like a download.
if OBI_TARBALL=$mirror/$tarball OBI_URL_BASE=https://127.0.0.1:9 OBI_ROOT=$work/r6 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums sh "$here/obi.sh" >"$work/out" 2>&1 &&
    [ -x "$work/r6/$ver/$arch/obi" ]; then ok "OBI_TARBALL names a tarball that is already on disk"
else bad "OBI_TARBALL was not taken"; cat "$work/out"; fi

# 8. Tarballs that hold more than the release does: a link, a stray file, a path out of the folder, a missing notices folder. Each is pinned as if it were
#    the release (the checksum matches), and must still be refused.
bad_tar() { # bad_tar WHAT TEXT: pack the tree in $work/evil; pins match it
    tree "$work/evil"; "$3" "$work/evil"
    pack "$work/evil"; sums "$(sha "$mirror/$tarball")" "$(sha "$work/obi")"
    rm -rf "$work/rx"
    if run rx; then bad "$1: accepted"
    elif grep -q "$2" "$work/out" && [ ! -e "$work/rx/$ver/$arch/obi" ] && nothing_left rx; then ok "$1: refused"
    else bad "$1: not refused as it should"; cat "$work/out"; fi
}
add_link() { ln -s /etc/passwd "$1/NOTICES/link"; }
add_stray() { echo x >"$1/stray"; }
no_notices() { rm -rf "$1/NOTICES"; }
bad_tar "a tarball with a link in it" "not a plain file or folder" add_link
bad_tar "a tarball with a file that is not expected" "does not hold exactly" add_stray
bad_tar "a tarball with no folder of notices" "does not hold exactly" no_notices
# A path with .. cannot be made by tar from a folder; make it by renaming members.
tree "$work/evil"
(cd "$work/evil" && tar -czf "$mirror/$tarball" --owner=0 --group=0 --transform='s|^NOTICE$|NOTICES/../x|' obi LICENSE NOTICE NOTICES)
sums "$(sha "$mirror/$tarball")" "$(sha "$work/obi")"
rm -rf "$work/rx"
if run rx; then bad "a tarball with a path that leaves its folder: accepted"
elif grep -q 'does not hold exactly' "$work/out" && [ ! -e "$work/rx/$ver/$arch/obi" ] && [ ! -e "$work/rx/$ver/x" ]; then ok "a tarball with a path that leaves its folder: refused"
else bad "a tarball with .. in a path: not refused as it should"; cat "$work/out"; fi

# 9. A program that is not a static ELF of the right architecture (a script) is refused (the check is made when `file` is there).
if command -v file >/dev/null 2>&1; then
    tree "$work/evil"; printf '#!/bin/sh\necho hi\n' >"$work/evil/obi"; pack "$work/evil"
    sums "$(sha "$mirror/$tarball")" "$(sha "$work/evil/obi")"
    rm -rf "$work/rx"
    if run rx; then bad "a script as the program: accepted"
    elif grep -q 'not a static' "$work/out" && [ ! -e "$work/rx/$ver/$arch/obi" ]; then ok "a script as the program is refused"
    else bad "a script as the program: not refused as it should"; cat "$work/out"; fi
fi

# 9b. The source tarball (--source): fetched, checked against its pin, kept as it is (not unpacked); a wrong checksum is refused and deleted.
src=obi-v$ver-source-generated.tar.gz
printf 'stand-in source\n' >"$work/src.txt"; (cd "$work" && tar -czf "$mirror/$src" src.txt)
printf '%s  %s\n' "$(sha "$mirror/$src")" "$src" >>"$work/sums"
if OBI_ROOT=$work/r7 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums sh "$here/obi.sh" --source >"$work/out" 2>&1 && cmp -s "$work/r7/$ver/dl/$src" "$mirror/$src" &&
    [ ! -e "$work/r7/$ver/amd64" ] && nothing_left r7; then ok "--source fetches the source tarball, checked, and unpacks nothing"
else bad "--source did not leave the checked source tarball"; cat "$work/out"; fi
if OBI_URL_BASE=https://127.0.0.1:9 OBI_ROOT=$work/r7 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums sh "$here/obi.sh" --source >"$work/out" 2>&1 && grep -q 'nothing to do' "$work/out"; then
    ok "--source again needs no network"
else bad "--source again did something"; cat "$work/out"; fi
printf '%s  %s\n' 0000000000000000000000000000000000000000000000000000000000000000 "$src" >"$work/sums-bad"; sed -n '1,2p' "$work/sums" >>"$work/sums-bad"
if OBI_ROOT=$work/r8 OBI_VERSIONS=$work/versions OBI_SHA256=$work/sums-bad sh "$here/obi.sh" --source >"$work/out" 2>&1; then bad "a source tarball with a wrong checksum was accepted"
elif grep -q 'CHECKSUM MISMATCH' "$work/out" && [ ! -e "$work/r8/$ver/dl/$src" ] && nothing_left r8; then ok "a source tarball with a wrong checksum is refused and deleted"
else bad "a wrong source checksum was not handled as it should"; cat "$work/out"; fi

# 10. The real pins are complete: every version in scripts/obi.versions has the tarballs and programs of both architectures in scripts/obi.sha256.
v=$(sed -n 's/^OBI_VERSION=//p' "$root/scripts/obi.versions")
miss=
for a in amd64 arm64; do
    for f in "obi-v$v-linux-$a.tar.gz" "obi-v$v-linux-$a/obi" "obi-v$v-source-generated.tar.gz"; do
        awk -v f="$f" '$1 !~ /^#/ && $2 == f && length($1) == 64 { found = 1 } END { exit !found }' "$root/scripts/obi.sha256" || miss="$miss $f"
    done
done
if [ -z "$miss" ]; then ok "scripts/obi.sha256 pins the tarballs and the programs of $v for amd64 and arm64"; else bad "scripts/obi.sha256 has no checksum for:$miss"; fi

if [ "$failures" -ne 0 ]; then echo "test-obi.sh: $failures check(s) failed"; exit 1; fi
echo "test-obi.sh: all checks passed"

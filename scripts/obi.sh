#!/bin/sh
# Fetches the pinned release of OBI (OpenTelemetry eBPF Instrumentation) into build/obi/, checks it, and leaves it ready for the package. Run it as
# "make obi" (the host's architecture), or by hand:
#
#   scripts/obi.sh [amd64|arm64]
#   scripts/obi.sh --source          the release's source tarball instead (build/obi/VERSION/dl/obi-vVERSION-source-generated.tar.gz), checked, not unpacked
#
#   build/obi/VERSION/dl/               the verified downloads (the release's tarball for the architecture), kept
#   build/obi/VERSION/ARCH/obi          the program, checked against scripts/obi.sha256, 0755
#   build/obi/VERSION/NOTICES/          the licence notices that come with the release (the same in both architectures)
#   build/obi/VERSION/LICENSE, NOTICE   the release's own
#
# The version and where it comes from: scripts/obi.versions. The checksums of the tarballs and of the program inside each: scripts/obi.sha256. A
# download whose SHA-256 differs is deleted and nothing is unpacked; the program that was unpacked is checked again after that; a rerun does nothing
# (and touches no network) when the right files are already there. Every unpacking happens in a scratch directory inside build/obi/ and is moved into
# place only when complete. The tarball is data from the network: it is listed and refused unless it holds only the files and folders we expect, and
# nothing in it is run.
#
# The network is used only when the files are missing. With none, the script stops within seconds and says what to do: fetch the tarball another way
# and name it with OBI_TARBALL, or point OBI_URL_BASE at a mirror (file:// works; the checksums are still enforced).
#
# Environment (for tests and mirrors): OBI_URL_BASE, OBI_TARBALL (a tarball already on disk: it is checked like a download), OBI_ROOT (default
# build/obi), OBI_VERSIONS and OBI_SHA256 (other files than scripts/obi.versions and scripts/obi.sha256).
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)

die() { echo "obi: $*" >&2; exit 1; }

versions=${OBI_VERSIONS:-$root/scripts/obi.versions}
sums=${OBI_SHA256:-$root/scripts/obi.sha256}
[ -f "$versions" ] || die "$versions is missing"
[ -f "$sums" ] || die "$sums is missing"
env_base=${OBI_URL_BASE:-}
OBI_VERSION='' OBI_URL_BASE=''
# shellcheck source=obi.versions
. "$versions"
[ -n "$OBI_VERSION" ] && [ -n "$OBI_URL_BASE" ] || die "$versions must set OBI_VERSION and OBI_URL_BASE"
case $OBI_VERSION in
    [0-9]*.[0-9]*.[0-9]*) ;;
    *) die "OBI_VERSION '$OBI_VERSION' is not a plain version such as 1.0.1" ;;
esac
case $OBI_VERSION in *[!0-9A-Za-z.+-]*) die "OBI_VERSION '$OBI_VERSION' has characters that a file name should not" ;; esac
# A mirror may be named in the environment; the file's value is the default.
OBI_URL_BASE=${env_base:-$OBI_URL_BASE}

# "--source" fetches and checks the release's source tarball instead (the package wei-obi publishes it next to the package; make obi-source).
source=
if [ "${1:-}" = --source ]; then source=1; shift; fi

arch=${1:-}
[ -n "$source" ] && arch=amd64
if [ -z "$arch" ]; then
    case $(uname -m) in
        x86_64 | amd64) arch=amd64 ;;
        aarch64 | arm64) arch=arm64 ;;
        *) die "this computer is $(uname -m): OBI is built for amd64 and arm64 only" ;;
    esac
fi
case $arch in
    amd64) want_file='x86-64' ;;
    arm64) want_file='ARM aarch64' ;;
    *) die "architecture '$arch' is not amd64 or arm64" ;;
esac

tarball=obi-v$OBI_VERSION-linux-$arch.tar.gz
inner=obi-v$OBI_VERSION-linux-$arch/obi
[ -z "$source" ] || { tarball=obi-v$OBI_VERSION-source-generated.tar.gz; inner=; }
url=$OBI_URL_BASE/v$OBI_VERSION/$tarball

expected() { # expected NAME: its checksum from the sums file
    awk -v f="$1" '$1 !~ /^#/ && $2 == f { print $1; exit }' "$sums"
}
want_tar=$(expected "$tarball")
want_bin=$(expected "$inner")
[ -n "$want_tar" ] || die "$(basename "$sums") has no checksum for $tarball: OBI $OBI_VERSION is not pinned for $arch (see .agents/docs/packaging.md, \"OBI\")"
[ -n "$source" ] || [ -n "$want_bin" ] || die "$(basename "$sums") has no checksum for $inner (the program inside the tarball): add it with the tarball's"

for t in tar awk sha256sum; do
    command -v "$t" >/dev/null 2>&1 || die "$t is required"
done
sha256() { sha256sum "$1" | awk '{ print $1 }'; }

out=${OBI_ROOT:-$root/build/obi}/$OBI_VERSION
prog=$out/$arch/obi

# --- already there? ------------------------------------------------------------
ready() {
    if [ -n "$source" ]; then [ -f "$out/dl/$tarball" ] && [ "$(sha256 "$out/dl/$tarball")" = "$want_tar" ]; return; fi
    [ -f "$prog" ] && [ -x "$prog" ] && [ -f "$out/LICENSE" ] && [ -f "$out/NOTICE" ] && [ -d "$out/NOTICES" ] &&
        [ "$(sha256 "$prog")" = "$want_bin" ]
}
if ready; then
    echo "obi: OBI $OBI_VERSION ($tarball) is in place in ${out#"$root"/}; nothing to do"
    exit 0
fi

mkdir -p "$out/dl"
if command -v flock >/dev/null 2>&1; then
    exec 9>"$out/.lock"
    flock -n 9 || die "another run of this script is working in ${out#"$root"/}"
fi
rm -rf -- "$out"/.stage-* "$out"/dl/*.part
stage=
cleanup() { [ -z "$stage" ] || rm -rf -- "$stage"; rm -f -- "$out"/dl/*.part; }
trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM HUP

# --- download and verify ---------------------------------------------------------
dl=$out/dl/$tarball
if [ -f "$dl" ] && [ "$(sha256 "$dl")" != "$want_tar" ]; then
    echo "obi: $dl does not match its checksum; fetching it again" >&2
    rm -f -- "$dl"
fi
if [ ! -f "$dl" ]; then
    if [ -n "${OBI_TARBALL:-}" ]; then
        [ -f "$OBI_TARBALL" ] || die "OBI_TARBALL=$OBI_TARBALL is not a file"
        cp -- "$OBI_TARBALL" "$dl.part"
    else
        command -v curl >/dev/null 2>&1 || die "curl is required (or name a tarball that is already on disk with OBI_TARBALL=FILE)"
        echo "obi: downloading $url"
        proto=https
        case $url in file://*) proto='file' ;; esac
        prog_opt=-sS
        [ -t 2 ] && prog_opt=--progress-bar
        # The connection is given 20 seconds, so that a computer with no network stops in about that long and not in minutes; the whole
        # download (150 MB) gets half an hour.
        if ! curl --fail --location --proto "=$proto" --proto-redir "=$proto" --retry 2 --connect-timeout 20 --max-time 1800 $prog_opt \
            -o "$dl.part" "$url"; then
            rm -f -- "$dl.part"
            die "the download of $url failed.
     OBI $OBI_VERSION is not in ${out#"$root"/} yet and this computer could not fetch it (no network, or a proxy?). Fetch
     $tarball some other way, check it against scripts/obi.sha256, and run
         OBI_TARBALL=/path/to/$tarball scripts/obi.sh $arch
     or set OBI_URL_BASE to a mirror of the release."
        fi
    fi
    got=$(sha256 "$dl.part")
    if [ "$got" != "$want_tar" ]; then
        rm -f -- "$dl.part"
        die "CHECKSUM MISMATCH for $tarball
     expected $want_tar
     got      $got
     The download was deleted and nothing was unpacked. If $url is a
     genuine new release, check its published SHA256SUMS and update scripts/obi.sha256 (and scripts/obi.versions)."
    fi
    mv -- "$dl.part" "$dl"
else
    echo "obi: $tarball already downloaded, checksum matches"
fi

if [ -n "$source" ]; then
    echo "obi: the source of OBI $OBI_VERSION is ${out#"$root"/}/dl/$tarball (checksum matches)"
    exit 0
fi

# --- look into it, unpack beside the target, check the program, move into place ------------
# Only the program, the licence files and the folder of notices, and only plain files and folders, with no path that leaves the folder.
tar -tvzf "$dl" >"$out/.listing" 2>/dev/null || die "$tarball is not a tar archive that tar can read"
if awk '{ t = substr($1, 1, 1); if (t != "-" && t != "d") bad = 1 } END { exit bad }' "$out/.listing"; then :; else
    rm -f -- "$out/.listing"; die "$tarball holds something that is not a plain file or folder (a link or a device); refusing it"
fi
rm -f -- "$out/.listing"
tar -tzf "$dl" | awk '
    { n = $0; sub(/\/$/, "", n) }
    n ~ /(^|\/)\.\.(\/|$)/ || n ~ /^\// { bad = 1 }
    n != "obi" && n != "LICENSE" && n != "NOTICE" && n != "NOTICES" && n !~ /^NOTICES\// { bad = 1 }
    { seen[n] = 1 }
    END { if (!("obi" in seen) || !("LICENSE" in seen) || !("NOTICE" in seen) || !("NOTICES" in seen)) bad = 1; exit bad }' ||
    die "$tarball does not hold exactly obi, LICENSE, NOTICE and NOTICES/ ; refusing it"

stage=$(mktemp -d "$out/.stage-XXXXXX")
tar -xzf "$dl" -C "$stage" --no-same-owner --no-same-permissions
[ -f "$stage/obi" ] && [ ! -L "$stage/obi" ] || die "the tarball has no program called obi"
got=$(sha256 "$stage/obi")
[ "$got" = "$want_bin" ] || die "the program in $tarball has sha256 $got, scripts/obi.sha256 says $want_bin ($inner); nothing was changed"
chmod 0755 "$stage/obi"
chmod -R u+rwX,go+rX,go-w "$stage/NOTICES" "$stage/LICENSE" "$stage/NOTICE"
if command -v file >/dev/null 2>&1; then
    desc=$(file -b "$stage/obi")
    case $desc in
        ELF\ 64-bit*"$want_file"*statically\ linked*) ;;
        *) die "the program is not a static $arch ELF executable ($desc); nothing was changed" ;;
    esac
fi

# The notices are the same for both architectures; a second architecture must agree with the first.
if [ -d "$out/NOTICES" ]; then
    same=yes
    diff -r -q "$out/NOTICES" "$stage/NOTICES" >/dev/null || same=
    cmp -s "$out/LICENSE" "$stage/LICENSE" || same=
    cmp -s "$out/NOTICE" "$stage/NOTICE" || same=
    [ -n "$same" ] || die "the licence notices of the $arch tarball differ from the ones already in ${out#"$root"/}; nothing was changed"
else
    mv -- "$stage/NOTICES" "$out/NOTICES"
    mv -- "$stage/LICENSE" "$out/LICENSE"
    mv -- "$stage/NOTICE" "$out/NOTICE"
fi
rm -rf -- "${out:?}/$arch"
mkdir -p "$out/$arch"
mv -- "$stage/obi" "$out/$arch/obi"
rm -rf -- "$stage"
stage=
ready || die "the files in ${out#"$root"/} are not what was checked (this should not happen)"
echo "obi: OBI $OBI_VERSION ($arch) is in ${out#"$root"/}: $arch/obi, NOTICES/, LICENSE, NOTICE"

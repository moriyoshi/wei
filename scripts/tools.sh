#!/bin/sh
# Fetches the pinned build toolchain into .tools/ (which Git ignores): the
# official Go release and og (Oganesson, builds the web UI). Run it as
# "make tools".
#
#   .tools/go/                           Go (bin/go)
#   .tools/og/og-vX-linux-amd64/og       og
#   .tools/dl/                           the verified downloads, kept
#
# Versions: scripts/tools.versions. Checksums: scripts/tools.sha256. A download
# whose SHA-256 differs is deleted and nothing is unpacked. Every unpacking
# happens in a scratch directory inside .tools/ and is moved into place only
# when complete, so an interrupted run leaves nothing half done, and a rerun
# does nothing when the right versions are already there.
#
# Linux on x86-64 only (the Makefile's og path is for that). For a mirror, set
# TOOLS_GO_URL or TOOLS_OG_URL to a full URL (file:// works); the checksums are
# still enforced.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
tools=$root/.tools
dl=$tools/dl

die() { echo "tools: $*" >&2; exit 1; }

# --- where we run ------------------------------------------------------------
os=$(uname -s)
arch=$(uname -m)
if [ "$os" != Linux ] || { [ "$arch" != x86_64 ] && [ "$arch" != amd64 ]; }; then
    die "this script fetches linux/amd64 tools only; this is $os/$arch.
     Install the versions in scripts/tools.versions yourself (Go from
     https://go.dev/dl/, og from https://github.com/moriyoshi/oganesson/releases)
     and put them on PATH; the Makefile uses Go from PATH when .tools/go is absent."
fi

# --- versions and checksums --------------------------------------------------
[ -f "$root/scripts/tools.versions" ] || die "scripts/tools.versions is missing"
GO_VERSION='' OG_VERSION=''
# shellcheck source=tools.versions
. "$root/scripts/tools.versions"
if [ -z "$GO_VERSION" ] || [ -z "$OG_VERSION" ]; then
    die "scripts/tools.versions must set GO_VERSION and OG_VERSION"
fi

mod_go=$(awk '$1 == "go" { print $2; exit }' "$root/go.mod")
[ "$mod_go" = "$GO_VERSION" ] ||
    die "go.mod says go $mod_go, scripts/tools.versions pins Go $GO_VERSION; make them agree (and update scripts/tools.sha256)"

go_file=go$GO_VERSION.linux-amd64.tar.gz
og_dir=og-v$OG_VERSION-linux-amd64
og_file=$og_dir.tar.gz
go_url=${TOOLS_GO_URL:-https://go.dev/dl/$go_file}
og_url=${TOOLS_OG_URL:-https://github.com/moriyoshi/oganesson/releases/download/v$OG_VERSION/$og_file}

expected() { # expected FILE: its checksum from scripts/tools.sha256
    awk -v f="$1" '$1 !~ /^#/ && $2 == f { print $1; exit }' "$root/scripts/tools.sha256"
}

# --- tools we need -----------------------------------------------------------
for t in curl tar awk; do
    command -v "$t" >/dev/null 2>&1 || die "$t is required"
done
if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$1" | awk '{ print $1 }'; }
elif command -v shasum >/dev/null 2>&1; then
    sha256() { shasum -a 256 "$1" | awk '{ print $1 }'; }
else
    die "sha256sum (or shasum) is required"
fi

# --- already there? ----------------------------------------------------------
go_ok() { [ -x "$tools/go/bin/go" ] && [ "$(sed -n 1p "$tools/go/VERSION" 2>/dev/null)" = "go$GO_VERSION" ]; }
og_ok() { [ -x "$tools/og/$og_dir/og" ]; }

if go_ok && og_ok; then
    echo "tools: Go $GO_VERSION and og v$OG_VERSION are in place in .tools/; nothing to do"
    exit 0
fi

mkdir -p "$dl" "$tools/og"

# One run at a time, and the scratch of a killed run is cleared by the next.
if command -v flock >/dev/null 2>&1; then
    exec 9>"$tools/.lock"
    flock -n 9 || die "another run of this script is working in .tools/"
fi
rm -rf -- "$tools"/.stage-* "$tools"/.old-* "$dl"/*.part

stage=
cleanup() { [ -z "$stage" ] || rm -rf -- "$stage"; rm -f -- "$dl"/*.part; }
trap cleanup EXIT
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM HUP

# --- download and verify -----------------------------------------------------
# fetch FILE URL: leaves a verified $dl/FILE, or stops. A cached file that does
# not match is discarded and fetched again; a fetched one that does not match
# is deleted and ends the run.
fetch() {
    f=$1 url=$2
    want=$(expected "$f")
    [ -n "$want" ] || die "scripts/tools.sha256 has no checksum for $f"
    if [ -f "$dl/$f" ]; then
        if [ "$(sha256 "$dl/$f")" = "$want" ]; then
            echo "tools: $f already downloaded, checksum matches"
            return 0
        fi
        echo "tools: $dl/$f does not match its checksum; fetching it again" >&2
        rm -f -- "$dl/$f"
    fi
    echo "tools: downloading $url"
    proto=https
    case $url in file://*) proto='file' ;; esac
    prog=-sS
    [ -t 2 ] && prog=--progress-bar
    curl --fail --location --proto "=$proto" --proto-redir "=$proto" --retry 3 $prog \
        -o "$dl/$f.part" "$url" || { rm -f -- "$dl/$f.part"; die "download of $url failed"; }
    got=$(sha256 "$dl/$f.part")
    if [ "$got" != "$want" ]; then
        rm -f -- "$dl/$f.part"
        die "CHECKSUM MISMATCH for $f
     expected $want
     got      $got
     The download was deleted and nothing was unpacked. If $url is a
     genuine new release, check its published checksum and update scripts/tools.sha256."
    fi
    mv -- "$dl/$f.part" "$dl/$f"
}

# Both downloads are checked before either is unpacked.
go_ok || fetch "$go_file" "$go_url"
og_ok || fetch "$og_file" "$og_url"

# --- unpack beside the target, then move into place -------------------------------
if ! go_ok; then
    stage=$(mktemp -d "$tools/.stage-go.XXXXXX")
    tar -xzf "$dl/$go_file" -C "$stage" --no-same-owner
    if [ ! -x "$stage/go/bin/go" ] || [ "$(sed -n 1p "$stage/go/VERSION")" != "go$GO_VERSION" ]; then
        die "$go_file does not contain Go $GO_VERSION where expected; nothing was changed"
    fi
    if [ -e "$tools/go" ]; then
        echo "tools: replacing the Go in .tools/go (not go$GO_VERSION)"
        mv -- "$tools/go" "$tools/.old-go.$$"
    fi
    mv -- "$stage/go" "$tools/go"
    rm -rf -- "$stage" "$tools"/.old-go.*
    stage=
    echo "tools: Go $GO_VERSION is in .tools/go"
fi

if ! og_ok; then
    stage=$(mktemp -d "$tools/.stage-og.XXXXXX")
    tar -xzf "$dl/$og_file" -C "$stage" --no-same-owner
    [ -x "$stage/$og_dir/og" ] ||
        die "$og_file does not contain $og_dir/og; nothing was changed"
    rm -rf -- "$tools/og/$og_dir"
    mv -- "$stage/$og_dir" "$tools/og/$og_dir"
    rm -rf -- "$stage"
    stage=
    echo "tools: og v$OG_VERSION is in .tools/og/$og_dir"
fi

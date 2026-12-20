#!/bin/sh
# Builds build/wei.wsl, the WSL distribution archive, with podman.
#
#   packaging/wsl/build.sh
#
# Needs: podman, python3, and the .deb file of the daemon (it holds the store program of the logs plugin, wei-logd, too: there is no package of the
# log store any more). Build it first with packaging/deb/build.sh (`make wsl` does).
# This script uses the newest build/wei_*.deb unless DEB is set. The image holds the optional package wei-obi too (OBI and the helper that runs it: the image
# is a whole distribution, so it has what a person would otherwise install with apt): the newest build/wei-obi_*.deb, or OBI_DEB, which must be the one
# made with the same wei (its version is wei's).
#
# Output (in OUT_DIR, default build/):
#   wei.wsl            gzip'd tar of the root filesystem
#   wei.wsl.sha256     "HASH  wei.wsl"
#   wei-manifest.json  WSL manifest entry with a placeholder URL
#
# The Windows relay of ssh-agent forwarding, wei-pipe-relay.exe (`make pipe-relay` builds bin/wei-pipe-relay.exe; PIPE_RELAY names
# another), goes into the image as /usr/lib/wei/wei-pipe-relay.exe.
#
# Environment: DEB, OBI_DEB, PIPE_RELAY, OUT_DIR, IMAGE_TAG (default localhost/wei-wsl:build,
# kept after the build; remove it with `podman rmi`), BASE_IMAGE.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
out_dir=${OUT_DIR:-$root/build}
tag=${IMAGE_TAG:-localhost/wei-wsl:build}

die() { echo "build.sh: $*" >&2; exit 1; }
command -v podman >/dev/null 2>&1 || die "podman is required"
command -v python3 >/dev/null 2>&1 || die "python3 is required (it rewrites the exported archive)"

deb=${DEB:-}
if [ -z "$deb" ]; then
    # Newest first; the names contain no spaces.
    # shellcheck disable=SC2012
    deb=$(ls -t "$root"/build/wei_*_amd64.deb 2>/dev/null | head -n 1 || true)
fi
if [ -z "$deb" ] || [ ! -f "$deb" ]; then die "no .deb found; run packaging/deb/build.sh first (or set DEB=)"; fi

# The version of the package, from its file name (checked against the control file when dpkg-deb is there).
debname=$(basename "$deb")
case $debname in wei_*_amd64.deb) ;; *) die "$debname is not named wei_VERSION_amd64.deb" ;; esac
debver=${debname#wei_}; debver=${debver%_amd64.deb}
if command -v dpkg-deb >/dev/null 2>&1; then
    [ "$(dpkg-deb -f "$deb" Version)" = "$debver" ] || die "$deb: its control file does not say version $debver"
fi

obideb=${OBI_DEB:-}
if [ -z "$obideb" ]; then
    # shellcheck disable=SC2012
    obideb=$(ls -t "$(dirname "$deb")"/wei-obi_*_amd64.deb 2>/dev/null | head -n 1 || true)
fi
if [ -z "$obideb" ] || [ ! -f "$obideb" ]; then die "no wei-obi .deb found beside $deb; run packaging/deb/build-obi.sh first (or set OBI_DEB=)"; fi
case $(basename "$obideb") in "wei-obi_${debver}_amd64.deb") ;; *) die "$(basename "$obideb") is not the wei-obi package of wei $debver (wei-obi_${debver}_amd64.deb)" ;; esac

# The relay is a Windows x86-64 program that WSL's interop runs: it has to be a PE file (the image is amd64 only).
relay=${PIPE_RELAY:-$root/bin/wei-pipe-relay.exe}
[ -f "$relay" ] || die "no $relay; run 'make pipe-relay' first (or set PIPE_RELAY=)"
case $(file -b "$relay" 2>/dev/null || echo unknown) in
    *"PE32+ executable"*"x86-64"*) ;;
    unknown) [ "$(head -c 2 "$relay")" = MZ ] || die "$relay is not a Windows program" ;;
    *) die "$relay is not a Windows x86-64 program" ;;
esac

version=$(cat "$here/incus-version.txt")
printf '%s' "$version" | grep -Eq '^[0-9]+:[0-9][A-Za-z0-9.+~-]*$' ||
    die "$here/incus-version.txt must hold one exact version such as 1:7.7-debian13-202612061644"

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-wsl.XXXXXX")
cid=
cleanup() {
    [ -z "$cid" ] || podman rm -f "$cid" >/dev/null 2>&1 || true
    rm -rf -- "$work"
}
trap cleanup EXIT INT TERM

# The build context: only what the Containerfile copies.
ctx=$work/ctx
mkdir -p "$ctx/docs"
cp "$deb" "$ctx/wei.deb"
cp "$obideb" "$ctx/wei-obi.deb"
cp "$here/incus-version.txt" "$ctx/incus-version.txt"
cp -R "$here/rootfs" "$ctx/rootfs"
cp "$relay" "$ctx/rootfs/usr/lib/wei/wei-pipe-relay.exe"
cp "$here/Containerfile" "$ctx/Containerfile"
[ -f "$root/docs/install-wsl.md" ] && cp "$root/docs/install-wsl.md" "$ctx/docs/install-wsl.md"
# COPY applies these modes to the image, so they must be exactly right.
find "$ctx/rootfs" -type d -exec chmod 755 {} +
find "$ctx/rootfs" -type f -exec chmod go-w {} +
chmod 755 "$ctx/rootfs/usr/lib/wei/wei-storage" "$ctx/rootfs/usr/lib/wei/oobe.sh" \
    "$ctx/rootfs/usr/lib/wei/wait-ready" "$ctx/rootfs/usr/lib/wei/open" \
    "$ctx/rootfs/usr/lib/wei/install-opener" "$ctx/rootfs/usr/lib/wei/windows-ssh-agent" "$ctx/rootfs/usr/lib/wei/wei-pipe-relay.exe"
chmod 755 "$ctx/docs"

set -- --pull=missing -t "$tag"
[ -z "${BASE_IMAGE:-}" ] || set -- "$@" --build-arg "BASE_IMAGE=$BASE_IMAGE"
podman build "$@" -f "$ctx/Containerfile" "$ctx"

cid=$(podman create "$tag" /sbin/init)
mkdir -p "$out_dir"
podman export -o "$work/rootfs.tar" "$cid"
python3 -I "$here/fixup-tar.py" "$work/rootfs.tar" "$work/wei.wsl"

mv -f -- "$work/wei.wsl" "$out_dir/wei.wsl"
( cd "$out_dir" && sha256sum wei.wsl >wei.wsl.sha256 )
"$here/manifest.sh" "$out_dir/wei.wsl" >"$out_dir/wei-manifest.json"

echo "$out_dir/wei.wsl"
cat "$out_dir/wei.wsl.sha256"

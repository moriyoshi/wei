#!/bin/sh
# Builds build/wei.wsl, the WSL distribution archive, with podman.
#
#   packaging/wsl/build.sh
#
# Needs: podman, python3, and the two .deb files: the daemon's and the log store's (wei-logs), of
# the same version. Build them first with packaging/deb/build.sh and packaging/logd/build.sh (`make wsl` does).
# This script uses the newest build/wei_*.deb unless DEB is set, and the log store package named
# wei-logs_VERSION_amd64.deb in the same folder unless LOGS_DEB is set; a missing one, or one of
# another version, stops the build: an image without the log store would tell its users to install a package
# that they have no way to fetch.
#
# Output (in OUT_DIR, default build/):
#   wei.wsl            gzip'd tar of the root filesystem
#   wei.wsl.sha256     "HASH  wei.wsl"
#   wei-manifest.json  WSL manifest entry with a placeholder URL
#
# Environment: DEB, LOGS_DEB, OUT_DIR, IMAGE_TAG (default localhost/wei-wsl:build,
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

# The log store package: the same version as the daemon's, from the file names (checked against the control
# files when dpkg-deb is there).
debname=$(basename "$deb")
case $debname in wei_*_amd64.deb) ;; *) die "$debname is not named wei_VERSION_amd64.deb" ;; esac
debver=${debname#wei_}; debver=${debver%_amd64.deb}
logs_deb=${LOGS_DEB:-$(dirname "$deb")/wei-logs_${debver}_amd64.deb}
[ -f "$logs_deb" ] || die "no log store package ($logs_deb): build it with 'make logs-deb' (it needs the native files: 'make native NATIVE_URL=...'), or set LOGS_DEB="
logsname=$(basename "$logs_deb")
case $logsname in wei-logs_*_amd64.deb) ;; *) die "$logsname is not named wei-logs_VERSION_amd64.deb" ;; esac
logsver=${logsname#wei-logs_}; logsver=${logsver%_amd64.deb}
[ "$logsver" = "$debver" ] || die "the log store package is version $logsver and the daemon's is $debver: the image needs both at the same version"
if command -v dpkg-deb >/dev/null 2>&1; then
    [ "$(dpkg-deb -f "$deb" Version)" = "$debver" ] || die "$deb: its control file does not say version $debver"
    [ "$(dpkg-deb -f "$logs_deb" Version)" = "$debver" ] || die "$logs_deb: its control file does not say version $debver"
    [ "$(dpkg-deb -f "$logs_deb" Package)" = wei-logs ] || die "$logs_deb is not the package wei-logs"
fi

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
cp "$logs_deb" "$ctx/wei-logs.deb"
cp "$here/incus-version.txt" "$ctx/incus-version.txt"
cp -R "$here/rootfs" "$ctx/rootfs"
cp "$here/Containerfile" "$ctx/Containerfile"
[ -f "$root/docs/install-wsl.md" ] && cp "$root/docs/install-wsl.md" "$ctx/docs/install-wsl.md"
# COPY applies these modes to the image, so they must be exactly right.
find "$ctx/rootfs" -type d -exec chmod 755 {} +
find "$ctx/rootfs" -type f -exec chmod go-w {} +
chmod 755 "$ctx/rootfs/usr/lib/wei/wei-storage" "$ctx/rootfs/usr/lib/wei/oobe.sh" \
    "$ctx/rootfs/usr/lib/wei/wait-ready" "$ctx/rootfs/usr/lib/wei/open" \
    "$ctx/rootfs/usr/lib/wei/install-opener"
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

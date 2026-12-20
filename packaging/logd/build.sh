#!/bin/sh
# Builds build/wei-logs_VERSION_amd64.deb: the log store program of the daemon, as a package of
# its own, so that the daemon's package stays a static program without the C library and without 82 MB
# that most computers never use.
#
# Usage:  packaging/logd/build.sh
# Run `make logs-deb` (it makes the native files and the program first); this script only packages
# bin/wei-logd, and never builds code. It refuses
#   * a program that is not an amd64 ELF executable for glibc, that links runtime/cgo (the bao start-up code
#     must be the one in it: _cgo_init is 16 bytes), or that asks for a newer glibc than the package's
#     dependency says (the floor is the native files' GLIBC_MIN-amd64);
#   * native files that are not the ones native.sha256 names (make native);
#   * licence notices that are not complete (notices.py verify).
#
# Environment:
#   VERSION      package version; it must be the daemon's (the package depends on that exact version). Default:
#                what bin/weid reports. A leading "v" is dropped; "dev" becomes "0~dev".
#   BIN          the program (default: bin/wei-logd)
#   NATIVE       the native files (default: packaging/imbh/out/native)
#   DAEMON_BIN   the daemon, asked for its version (default: bin/weid)
#   OUT_DIR      where the .deb goes (default: build)
#   MAINTAINER, SOURCE_DATE_EPOCH, GO as in packaging/deb/build.sh
#
# dpkg-deb is used if present, otherwise the final packing step runs in a debian:trixie-slim container.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
bin=${BIN:-$root/bin/wei-logd}
native=${NATIVE:-$root/packaging/imbh/out/native}
daemon=${DAEMON_BIN:-$root/bin/weid}
out_dir=${OUT_DIR:-$root/build}
maintainer=${MAINTAINER:-wei maintainers <wei@localhost.invalid>}

die() { echo "build.sh: $*" >&2; exit 1; }

if [ -z "${GO:-}" ]; then
    if [ -x "$root/.tools/go/bin/go" ]; then GO="$root/.tools/go/bin/go"; else GO=go; fi
fi
export GO
command -v python3 >/dev/null 2>&1 || die "python3 is required (it writes the licence notices)"

[ -f "$bin" ] || die "$bin not found; run 'make logd' first"
case $(file -b "$bin") in
    ELF\ 64-bit*x86-64*dynamically\ linked*) ;;
    *) die "$bin is not a dynamically linked x86-64 ELF executable" ;;
esac
[ -d "$native" ] && [ -f "$native/GLIBC_MIN-amd64" ] || die "$native: no native files; run 'make native' first"
want=$(awk '{print $1}' "$root/packaging/imbh/native.sha256")
[ -f "$root/packaging/imbh/out/native.stamp" ] && [ "$(cat "$root/packaging/imbh/out/native.stamp")" = "$want" ] ||
    die "the native files are not the ones packaging/imbh/native.sha256 names; run 'make native'"
(cd "$native" && sha256sum --quiet -c SHA256SUMS) || die "the native files do not match their SHA256SUMS"

# What the program is: no runtime/cgo, and the C library no newer than the package says.
size=$("$GO" tool nm -size "$bin" 2>/dev/null | awk '$NF=="_cgo_init" {print $2}')
if [ -n "$size" ]; then
    [ "$size" = 16 ] || die "$bin: _cgo_init is $size bytes, not 16: runtime/cgo is linked in, or the bao bootstrap slot is missing"
else
    # a stripped file has no symbols: look for the runtime/cgo package path
    ! grep -aq 'runtime/cgo\.' "$bin" || die "$bin links runtime/cgo"
fi
floor=$(tr -d '[:space:]' <"$native/GLIBC_MIN-amd64")
case $floor in [0-9].[0-9]*) ;; *) die "GLIBC_MIN-amd64 holds '$floor'" ;; esac
maxneeded=$(objdump -T "$bin" 2>/dev/null | grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/GLIBC_//' | sort -V | tail -n 1)
if [ -n "$maxneeded" ] && [ "$(printf '%s\n%s\n' "$maxneeded" "$floor" | sort -V | tail -n 1)" != "$floor" ]; then
    die "$bin asks for glibc $maxneeded, the package says $floor"
fi
"$bin" --version >/dev/null 2>&1 || die "$bin --version does not run"

# The version is the daemon's: the package depends on exactly that one.
if [ -n "${VERSION:-}" ]; then
    version=$VERSION
else
    [ -f "$daemon" ] || die "no VERSION and no $daemon to ask"
    reported=$("$daemon" version) || die "$daemon does not run"
    version=${reported#* }
fi
version=${version#v}
case $version in
    [0-9]*) ;;
    *) version="0~$version" ;;
esac
printf '%s' "$version" | grep -Eq '^[0-9][A-Za-z0-9.+~-]*$' ||
    die "version '$version' contains characters Debian does not allow"
reported_logd=$("$bin" --version) || die "$bin --version failed"
case $reported_logd in
    *" $version "* | *" v$version "*) ;;
    *) case $version in
        0~*) ;; # a development build: the program says dev or the like
        *) die "the program says '$reported_logd': build it with the same VERSION ($version)" ;;
       esac ;;
esac

epoch=${SOURCE_DATE_EPOCH:-$(stat -c %Y "$bin")}
deb="wei-logs_${version}_amd64.deb"

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-logs-deb.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
stage=$work/pkg

install -d -m 755 \
    "$stage/DEBIAN" \
    "$stage/usr/libexec/wei" \
    "$stage/usr/lib/systemd/system" \
    "$stage/usr/lib/sysusers.d" \
    "$stage/etc/wei" \
    "$stage/usr/share/doc/wei-logs" \
    "$stage/usr/share/lintian/overrides"

install -m 755 "$bin" "$stage/usr/libexec/wei/wei-logd"
install -m 644 "$here/wei-logd.service" "$stage/usr/lib/systemd/system/wei-logd.service"
install -m 644 "$here/wei-logd.socket" "$stage/usr/lib/systemd/system/wei-logd.socket"
install -m 644 "$here/wei-logd.sysusers" "$stage/usr/lib/sysusers.d/wei-logd.conf"
install -m 644 "$here/logd.env" "$stage/etc/wei/logd.env"
install -m 644 "$here/lintian-overrides" "$stage/usr/share/lintian/overrides/wei-logs"

doc=$stage/usr/share/doc/wei-logs
install -m 644 "$here/copyright" "$doc/copyright"
[ -f "$root/LICENSE" ] || die "$root/LICENSE not found"
install -m 644 "$root/LICENSE" "$doc/LICENSE"
{
    echo "wei-logs ($version) unstable; urgency=medium"
    echo
    echo "  * Packaged from: $reported_logd"
    echo
    echo " -- $maintainer  $(LC_ALL=C date -u -d "@$epoch" '+%a, %d %b %Y %H:%M:%S +0000')"
} | gzip -9n >"$doc/changelog.gz"
chmod 644 "$doc/changelog.gz"
python3 -I "$here/notices.py" generate "$native" "$doc/THIRD_PARTY_NOTICES.txt" || die "the licence notices could not be made (see above)"
python3 -I "$here/notices.py" verify "$doc/THIRD_PARTY_NOTICES.txt" || die "the licence notices are not complete (see above)"
chmod 644 "$doc/THIRD_PARTY_NOTICES.txt"

install -m 755 "$here/postinst" "$here/prerm" "$here/postrm" "$stage/DEBIAN/"
echo /etc/wei/logd.env >"$stage/DEBIAN/conffiles"
installed_kb=$(du -sk --exclude=DEBIAN "$stage" | cut -f1)
cat >"$stage/DEBIAN/control" <<CONTROL
Package: wei-logs
Version: $version
Architecture: amd64
Maintainer: $maintainer
Section: admin
Priority: optional
Installed-Size: $installed_kb
Depends: libc6 (>= $floor), wei (= $version), init-system-helpers (>= 1.52), systemd | systemd-standalone-sysusers | systemd-sysusers
Homepage: https://github.com/moriyoshi/wei
Vcs-Git: https://github.com/moriyoshi/wei.git
Vcs-Browser: https://github.com/moriyoshi/wei
Replaces: incus-provision-logs
Conflicts: incus-provision-logs
Description: Log store of wei (IMBH), for what machines write to their journal
 wei-logd keeps the logs that the daemon reads from the
 journal of machines (when a person has turned logs on for them), so that
 they can be searched after a machine has stopped. It holds one database
 (IMBH) for each machine, under /var/lib/wei-logd, and answers the
 daemon on a Unix socket that systemd listens on: the program starts when the
 daemon first asks for it.
 .
 It is a package of its own because the program is large (it contains a
 database engine) and uses the C library of the system, while the daemon
 is a static program. Without this package the daemon works as before and says
 that the log store is not installed. Installing this package is
 enough: the daemon finds the store by itself (see logs.md).
 .
 Removing the package keeps the logs; purging it deletes them.
CONTROL

find "$stage" -exec touch -h -d "@$epoch" {} +
( cd "$stage" && find . -path ./DEBIAN -prune -o -type f -print | sed 's|^\./||' | LC_ALL=C sort |
    xargs md5sum ) >"$stage/DEBIAN/md5sums"
chmod 644 "$stage/DEBIAN/md5sums" "$stage/DEBIAN/conffiles" "$stage/DEBIAN/control"
touch -h -d "@$epoch" "$stage/DEBIAN/md5sums"

mkdir -p "$out_dir"
if [ -z "${PACK_IN_CONTAINER:-}" ] && command -v dpkg-deb >/dev/null 2>&1; then
    dpkg-deb --root-owner-group -Zxz --build "$stage" "$out_dir/$deb" >/dev/null
elif command -v podman >/dev/null 2>&1; then
    echo "dpkg-deb not found; packing in a debian:trixie-slim container" >&2
    podman run --rm --network=none -v "$stage:/stage:ro" -v "$out_dir:/out" \
        docker.io/library/debian:trixie-slim \
        dpkg-deb --root-owner-group -Zxz --build /stage "/out/$deb" >/dev/null
else
    die "neither dpkg-deb nor podman is available"
fi

echo "$out_dir/$deb"

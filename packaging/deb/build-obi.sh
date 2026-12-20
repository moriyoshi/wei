#!/bin/sh
# Builds build/wei-obi_VERSION_amd64.deb, the optional package that holds OBI (OpenTelemetry eBPF Instrumentation, the release binary of the pinned version) and
# wei-obi, the helper that runs it for containers; and, when asked, the source of that release beside it. The package wei holds nothing of this.
#
# Usage:  packaging/deb/build-obi.sh
# Run `make deb` (or `make obi obi-helper obi-source` first); this script only packages bin/obi and bin/wei-obi and never builds or fetches anything. It refuses
#   * an `obi` that is not a static x86-64 ELF executable with exactly the sha256 that scripts/obi.sha256 pins for scripts/obi.versions, and licence notices
#     of the release (LICENSE, NOTICE, NOTICES/) that are not there;
#   * a helper that is not a static program that runs, or that says another version than VERSION;
#   * an internal/obi.Version that differs from scripts/obi.versions;
#   * a list of licences that has not been reviewed (packaging/notices).
#
# Environment:
#   VERSION      package version, the one of the package wei that it depends on (exactly: Depends: wei (= VERSION)); made by packaging/debversion.sh
#                from what the daemon reports when it is not set (default: bin/weid)
#   OBI_BIN      OBI, the release binary (default: bin/obi, made by `make obi`): installed unmodified at /usr/libexec/wei/obi
#   OBI_HELPER_BIN  the host helper (default: bin/wei-obi, made by `make obi-helper`)
#   OBI_DIR      where `make obi` put the release's LICENSE, NOTICE and NOTICES (default: build/obi/OBI_VERSION)
#   OBI_WITH_SOURCE  set to 1 to also put the release's source tarball (made by `make obi-source`, checked again here against scripts/obi.sha256) in
#                OUT_DIR/wei-obi_VERSION_source/, to be published beside the packages; without it a missing tarball is not an error
#   OUT_DIR      where the .deb goes (default: build)
#   MAINTAINER   the Maintainer field
#   SOURCE_DATE_EPOCH  file times inside the package (default: the helper's)
#   GO           the go command used to collect licence notices
#
# dpkg-deb is used if present, otherwise the final packing step runs in a debian:trixie-slim container with podman (PACK_IN_CONTAINER=1 forces that).
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
obi=${OBI_BIN:-$root/bin/obi}
obihelper=${OBI_HELPER_BIN:-$root/bin/wei-obi}
out_dir=${OUT_DIR:-$root/build}
maintainer=${MAINTAINER:-wei maintainers <wei@localhost.invalid>}

die() { echo "build-obi.sh: $*" >&2; exit 1; }

if [ -z "${GO:-}" ]; then
    if [ -x "$root/.tools/go/bin/go" ]; then GO="$root/.tools/go/bin/go"; else GO=go; fi
fi
export GO
command -v python3 >/dev/null 2>&1 || die "python3 is required (it writes the licence notices)"

# --- OBI: the program of the pinned release, byte for byte, and the notices that come with it ---------------------------------------------------
# scripts/obi.versions says which release, scripts/obi.sha256 its checksum. The program is static and of the right architecture; it is not run here
# (its checksum is what we know about it); verify.sh starts it for its usage line.
obi_version=$(sed -n 's/^OBI_VERSION=//p' "$root/scripts/obi.versions")
[ -n "$obi_version" ] || die "scripts/obi.versions has no OBI_VERSION"
obidir=${OBI_DIR:-$root/build/obi/$obi_version}
pin() { awk -v f="$1" '$1 !~ /^#/ && $2 == f { print $1; exit }' "$root/scripts/obi.sha256"; }
obi_pin=$(pin "obi-v$obi_version-linux-amd64/obi")
[ -n "$obi_pin" ] || die "scripts/obi.sha256 has no checksum for obi-v$obi_version-linux-amd64/obi"
obi_go=$(sed -n 's/^const Version = "\(.*\)".*/\1/p' "$root/internal/obi/obi.go")
[ "$obi_go" = "$obi_version" ] || die "internal/obi.Version is '$obi_go' and scripts/obi.versions pins '$obi_version': change them together"
[ -f "$obi" ] || die "$obi not found; run 'make obi' first"
case $(file -b "$obi") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$obi is not a statically linked x86-64 ELF executable" ;;
esac
[ "$(sha256sum "$obi" | awk '{print $1}')" = "$obi_pin" ] ||
    die "$obi is not the program of OBI $obi_version that scripts/obi.sha256 pins (sha256 differs); run 'make obi' (it checks the download before it unpacks)"
for f in LICENSE NOTICE; do
    [ -s "$obidir/$f" ] || die "$obidir/$f not found; run 'make obi' first"
done
[ -d "$obidir/NOTICES" ] && [ "$(find "$obidir/NOTICES" -type f | wc -l)" -gt 50 ] || die "$obidir/NOTICES is missing or nearly empty; run 'make obi' first"
! find "$obidir/NOTICES" \( -type l -o -name '* *' \) | grep -q . || die "$obidir/NOTICES holds a link or a name with a space; it is not what the release ships"

# --- the helper: static, and it runs -----------------------------------------------------------------------------------------------------------
[ -f "$obihelper" ] || die "$obihelper not found; run 'make obi-helper' first"
case $(file -b "$obihelper") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$obihelper is not a statically linked x86-64 ELF executable" ;;
esac
if command -v objdump >/dev/null 2>&1 && objdump -T "$obihelper" 2>/dev/null | grep -q 'GLIBC_'; then
    die "$obihelper asks for the C library; it must be built with CGO_ENABLED=0"
fi
obihelper_reported=$("$obihelper" --version) || die "$obihelper --version does not run"
case $obihelper_reported in "wei-obi "*) ;; *) die "$obihelper says '$obihelper_reported': that is not wei-obi" ;; esac

# --- the version: the one of wei, which this package depends on exactly -------------------------------------------------------------------------
debversion=$root/packaging/debversion.sh
if [ -n "${VERSION:-}" ]; then
    wanted=$VERSION
else
    bin=$root/bin/weid
    [ -f "$bin" ] || die "no VERSION set and $bin not found; run 'make build' or set VERSION"
    reported=$("$bin" version) || die "$bin does not run"
    wanted=${reported#* }
fi
version=$("$debversion" "$wanted") || die "no Debian version can be made of '$wanted'"
printf '%s' "$version" | grep -Eq '^[0-9][A-Za-z0-9.+~]*$' || die "version '$version' contains characters Debian does not allow"
# The helper says the version it was built with (git describe's); it must be the package's.
helper_version=$("$debversion" "$(printf '%s\n' "$obihelper_reported" | awk '{print $2}')") || helper_version=
if [ "$helper_version" != "$version" ]; then
    case $version in
        0~*) ;; # a build without a release tag: the program says dev or a hash, and VERSION may be another label
        *) die "the helper says '$obihelper_reported': build it with the same VERSION ($version)" ;;
    esac
fi
python3 -I "$root/packaging/notices/notices.py" check --no-ui || die "the licence inventory is not up to date (see above)"

epoch=${SOURCE_DATE_EPOCH:-$(stat -c %Y "$obihelper")}
deb="wei-obi_${version}_amd64.deb"

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-obi-deb.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
stage=$work/pkg
doc=$stage/usr/share/doc/wei-obi

install -d -m 755 \
    "$stage/DEBIAN" \
    "$stage/usr/libexec/wei" \
    "$stage/usr/lib/systemd/system" \
    "$stage/usr/lib/sysusers.d" \
    "$doc/obi" \
    "$stage/usr/share/lintian/overrides"

install -m 755 "$obi" "$stage/usr/libexec/wei/obi"
install -m 755 "$obihelper" "$stage/usr/libexec/wei/wei-obi"
install -m 644 "$here/wei-obi.service" "$stage/usr/lib/systemd/system/wei-obi.service"
install -m 644 "$here/wei-obi.sysusers" "$stage/usr/lib/sysusers.d/wei-obi.conf"
install -m 644 "$here/wei-obi.lintian-overrides" "$stage/usr/share/lintian/overrides/wei-obi"

install -m 644 "$here/wei-obi.copyright" "$doc/copyright"
# A native package (the version has no revision): its changelog is changelog.gz.
{
    echo "wei-obi ($version) unstable; urgency=medium"
    echo
    echo "  * Packaged with OBI $obi_version, for wei $version"
    echo
    echo " -- $maintainer  $(LC_ALL=C date -u -d "@$epoch" '+%a, %d %b %Y %H:%M:%S +0000')"
} | gzip -9n >"$doc/changelog.gz"
chmod 644 "$doc/changelog.gz"
# What the release of OBI ships as its own notices, as it is: its LICENSE and NOTICE, and the folder of the licence texts of the modules compiled into it.
install -m 644 "$obidir/LICENSE" "$obidir/NOTICE" "$doc/obi/"
cp -R "$obidir/NOTICES" "$doc/obi/NOTICES"
find "$doc/obi" -type d -exec chmod 755 {} + -o -type f -exec chmod 644 {} +
# What is compiled into the helper, and the texts that matter beyond the Apache License for OBI.
python3 -I "$root/packaging/notices/notices.py" generate --package obi "$doc/THIRD_PARTY_NOTICES.txt"
python3 -I "$root/packaging/notices/notices.py" verify --package obi "$doc/THIRD_PARTY_NOTICES.txt" || die "the licence notices of wei-obi are not complete (see above)"
chmod 644 "$doc/THIRD_PARTY_NOTICES.txt"

# Scripts and control data.
install -m 755 "$here/wei-obi.postinst" "$stage/DEBIAN/postinst"
install -m 755 "$here/wei-obi.prerm" "$stage/DEBIAN/prerm"
install -m 755 "$here/wei-obi.postrm" "$stage/DEBIAN/postrm"
installed_kb=$(du -sk --exclude=DEBIAN "$stage" | cut -f1)
cat >"$stage/DEBIAN/control" <<CONTROL
Package: wei-obi
Version: $version
Architecture: amd64
Maintainer: $maintainer
Section: admin
Priority: optional
Installed-Size: $installed_kb
Depends: wei (= $version), util-linux (>= 2.38), init-system-helpers (>= 1.52), systemd | systemd-standalone-sysusers | systemd-sysusers
Homepage: https://github.com/moriyoshi/wei
Description: OpenTelemetry eBPF Instrumentation (OBI) for the containers of wei
 This optional package adds to wei the tracing of the services of a container
 by eBPF, without changing the container: OBI (OpenTelemetry eBPF
 Instrumentation), the release binary of that project, and wei-obi, the small
 program that runs it on the computer for the containers of a person who
 turned on "trace this machine's services (eBPF)". Installing it turns
 nothing on: its unit is started and waits, and nothing is traced until a
 person turns the switch on for a machine. The wei package works without it.
 .
 OBI is installed as the project released it (about 150 MB), as a separate
 program. It needs the privilege to read the processes of the computer, and
 its use is opt-in for each machine; see the documentation of wei. Virtual
 machines need no package: wei sends the same program to the guest.
 .
 The source of the OBI release is published next to this package in the
 release of wei (see /usr/share/doc/wei-obi/copyright). util-linux supplies
 nsenter, unshare and setpriv, which the helper uses.
CONTROL

# Times, then checksums (sorted, relative, without DEBIAN).
find "$stage" -exec touch -h -d "@$epoch" {} +
( cd "$stage" && find . -path ./DEBIAN -prune -o -type f -print | sed 's|^\./||' | LC_ALL=C sort |
    xargs -d '\n' md5sum ) >"$stage/DEBIAN/md5sums"
chmod 644 "$stage/DEBIAN/md5sums" "$stage/DEBIAN/control"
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

# --- the source of the release, to be published beside the packages ------------------------------------------------------------------------------
# The copy of the file that scripts/obi.sh --source fetched and checked, checked again; not fetched here.
if [ -n "${OBI_WITH_SOURCE:-}" ]; then
    srcname=obi-v$obi_version-source-generated.tar.gz
    src=${OBI_SOURCE:-$obidir/dl/$srcname}
    src_pin=$(pin "$srcname")
    [ -n "$src_pin" ] || die "scripts/obi.sha256 has no checksum for $srcname"
    [ -f "$src" ] || die "$src not found; run 'make obi-source' first"
    [ "$(sha256sum "$src" | awk '{print $1}')" = "$src_pin" ] || die "$src is not the source of OBI $obi_version that scripts/obi.sha256 pins (sha256 differs)"
    srcdir=$out_dir/wei-obi_${version}_source
    rm -rf -- "${srcdir:?}"
    mkdir -p "$srcdir"
    install -m 644 "$src" "$srcdir/$srcname"
    ( cd "$srcdir" && sha256sum "$srcname" >SHA256SUMS )
    echo "$srcdir/$srcname" >&2
fi

echo "$out_dir/$deb"

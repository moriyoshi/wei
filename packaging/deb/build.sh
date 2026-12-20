#!/bin/sh
# Builds build/wei_VERSION_amd64.deb from the built daemon, the
# Vagrant-compatible command line and the host program of the Tailscale feature.
#
# Usage:  packaging/deb/build.sh
# Run `make deb` (or `make agent plugins screen ui cli tailscale release` first); this script only
# packages bin/weid, bin/wei and bin/wei-tailscale and never builds Go
# code. It refuses to package
#   * without the command line or the Tailscale program;
#   * a Tailscale program that is not a static program without the C library, that has Tailscale's web client in it (its
#     JavaScript and font are not in the licence notices), or that does not run;
#   * a daemon that links a fake engine (scripts/check-release.sh);
#   * a daemon whose web UI has no screen viewer (its WebAssembly and worker);
#   * a list of licences that has not been reviewed (packaging/notices).
#
# Environment:
#   VERSION      package version (default: what the binary reports), made by
#                packaging/debversion.sh: v0.4.0 is 0.4.0; v0.4.0-3-gabc1234 is
#                0.4.0+3.gabc1234; anything that is not a release, such as
#                "dev" or a commit hash (2412581-dirty), is 0~dev, 0~2412581+dirty.
#   BIN          the daemon binary (default: bin/weid)
#   CLI          the command line (default: bin/wei); it is run
#                at build time to write the shell completion files
#   TAILSCALE_BIN  the host program of the Tailscale feature (default: bin/wei-tailscale)
#   ISOLATE_BIN  the program that keeps the firewall table of isolated networks (default: bin/wei-isolate)
#   LOGD_BIN     the store program of the logs plugin (default: bin/wei-logd, made by `make logd`); a glibc program with IMBH in it,
#                installed at /usr/libexec/wei/wei-logd and pushed by the daemon into the plugin's container (it runs there, on the
#                box image's C library: the computer's own does not matter)
#   NATIVE       the native files that the store program was built with (default: packaging/imbh/out/native)
#   OUT_DIR      where the .deb goes (default: build)
#   MAINTAINER   the Maintainer field
#   SOURCE_DATE_EPOCH  file times inside the package (default: the binary's)
#   GO           the go command used to check the daemon and collect licence notices
#
# dpkg-deb is used if present, otherwise the final packing step runs in a
# debian:trixie-slim container with podman (PACK_IN_CONTAINER=1 forces that).
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
bin=${BIN:-$root/bin/weid}
cli=${CLI:-$root/bin/wei}
ts=${TAILSCALE_BIN:-$root/bin/wei-tailscale}
isolate=${ISOLATE_BIN:-$root/bin/wei-isolate}
logd=${LOGD_BIN:-$root/bin/wei-logd}
native=${NATIVE:-$root/packaging/imbh/out/native}
out_dir=${OUT_DIR:-$root/build}
maintainer=${MAINTAINER:-wei maintainers <wei@localhost.invalid>}

die() { echo "build.sh: $*" >&2; exit 1; }

if [ -z "${GO:-}" ]; then
    if [ -x "$root/.tools/go/bin/go" ]; then GO="$root/.tools/go/bin/go"; else GO=go; fi
fi
export GO
command -v python3 >/dev/null 2>&1 || die "python3 is required (it writes the licence notices)"

[ -f "$bin" ] || die "$bin not found; run 'make build' first"
case $(file -b "$bin") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$bin is not a static x86-64 ELF executable" ;;
esac

[ -f "$cli" ] || die "$cli not found; run 'make cli' first"
case $(file -b "$cli") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$cli is not a static x86-64 ELF executable" ;;
esac
"$cli" version >/dev/null || die "$cli does not run"
"$cli" mcp --help >/dev/null 2>&1 || die "$cli mcp --help does not work"

# The host program of the Tailscale feature: a static program that runs, built without Tailscale's web client.
[ -f "$ts" ] || die "$ts not found; run 'make tailscale' first"
case $(file -b "$ts") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$ts is not a statically linked x86-64 ELF executable" ;;
esac
# The program of the isolated networks: static, and it runs.
[ -f "$isolate" ] || die "$isolate not found; run 'make isolate' first"
case $(file -b "$isolate") in
    ELF\ 64-bit*x86-64*statically\ linked*) ;;
    *) die "$isolate is not a statically linked x86-64 ELF executable" ;;
esac
"$isolate" --version >/dev/null || die "$isolate --version does not run"
# The store program of the logs plugin (IMBH inside): a dynamically linked amd64 program, the one that `make logd` made from the native files that
# packaging/imbh/native.sha256 names, with the bao start-up code (not runtime/cgo), asking for a C library no newer than the box image has.
[ -f "$logd" ] || die "$logd not found; run 'make logd' first"
case $(file -b "$logd") in
    ELF\ 64-bit*x86-64*dynamically\ linked*) ;;
    *) die "$logd is not a dynamically linked x86-64 ELF executable" ;;
esac
[ -d "$native" ] && [ -f "$native/GLIBC_MIN-amd64" ] || die "$native: no native files; run 'make native' first"
want=$(awk '{print $1}' "$root/packaging/imbh/native.sha256")
[ -f "$root/packaging/imbh/out/native.stamp" ] && [ "$(cat "$root/packaging/imbh/out/native.stamp")" = "$want" ] ||
    die "the native files are not the ones packaging/imbh/native.sha256 names; run 'make native'"
(cd "$native" && sha256sum --quiet -c SHA256SUMS) || die "the native files do not match their SHA256SUMS"
size=$("$GO" tool nm -size "$logd" 2>/dev/null | awk '$NF=="_cgo_init" {print $2}')
if [ -n "$size" ]; then
    [ "$size" = 16 ] || die "$logd: _cgo_init is $size bytes, not 16: runtime/cgo is linked in, or the bao bootstrap slot is missing"
else
    # a stripped file has no symbols: look for the runtime/cgo package path
    ! grep -aq 'runtime/cgo\.' "$logd" || die "$logd links runtime/cgo"
fi
floor=$(tr -d '[:space:]' <"$native/GLIBC_MIN-amd64")
case $floor in [0-9].[0-9]*) ;; *) die "GLIBC_MIN-amd64 holds '$floor'" ;; esac
maxneeded=$(objdump -T "$logd" 2>/dev/null | grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/GLIBC_//' | sort -V | tail -n 1)
if [ -n "$maxneeded" ] && [ "$(printf '%s\n%s\n' "$maxneeded" "$floor" | sort -V | tail -n 1)" != "$floor" ]; then
    die "$logd asks for glibc $maxneeded, the native files say $floor"
fi
# The box image of the plugin (Debian 13) has glibc 2.41: a program that wants a newer one would not start there.
[ "$(printf '%s\n%s\n' "$floor" 2.41 | sort -V | tail -n 1)" = 2.41 ] || die "$logd needs glibc $floor, and the plugin's box image (Debian 13) has 2.41"
logd_reported=$("$logd" --version) || die "$logd --version does not run"
ts_reported=$("$ts" --version) || die "$ts --version does not run"
# Without the C library there are no imports from it: a program that asks for any is not the one this package says.
if command -v objdump >/dev/null 2>&1 && objdump -T "$ts" 2>/dev/null | grep -q 'GLIBC_'; then
    die "$ts asks for the C library; it must be built with CGO_ENABLED=0"
fi
# It must be built without Tailscale's web client (its JavaScript and its font are not in the licence notices).
! grep -aq 'web-client-prebuilt' "$ts" || die "$ts contains Tailscale's web client: build it with -tags ts_omit_webclient (make tailscale)"

# What the daemon is: the real engine only, with the web UI and its screen viewer.
"$root/scripts/check-release.sh" "$bin" || die "$bin is not a release build (see above)"
# PACKAGE_WITHOUT_UI=1 is for the package that the end-to-end tests install (make e2e-pkg), on a
# machine that cannot build the web UI: it is honoured only when there is no UI at all.
no_ui=
if [ -n "${PACKAGE_WITHOUT_UI:-}" ] && [ ! -f "$root/internal/webui/dist/index.html" ]; then
    no_ui=--no-ui
    echo "build.sh: WARNING: packaging without the web UI (PACKAGE_WITHOUT_UI): for tests only" >&2
else
    grep -aEq 'assets/screen-[A-Za-z0-9_-]+\.wasm' "$bin" ||
        die "$bin has no screen viewer (WebAssembly) in its web UI; run make screen ui release"
    grep -aEq 'assets/worker-[A-Za-z0-9_-]+\.js' "$bin" ||
        die "$bin has no screen viewer worker in its web UI; run make screen ui release"
fi

reported=$("$bin" version) || die "$bin does not run"
cli_reported=$("$cli" --version) || die "$cli --version does not work"
[ "${cli_reported#* }" = "${reported#* }" ] ||
    die "the daemon is '$reported' and the command line '$cli_reported': build both with the same make"
# One script decides what a version is (packaging/debversion.sh): the same for this package, the log store's and the image.
debversion=$root/packaging/debversion.sh
version=$("$debversion" "${VERSION:-${reported#* }}") || die "no Debian version can be made of '${VERSION:-${reported#* }}'"
# Debian versions allow only these characters (and no hyphen: it would start a revision).
printf '%s' "$version" | grep -Eq '^[0-9][A-Za-z0-9.+~]*$' ||
    die "version '$version' contains characters Debian does not allow"
# The programs say the version they were built with (git describe's); it must be the package's.
ts_version=$("$debversion" "$(printf '%s\n' "$ts_reported" | awk '{print $2}')") || ts_version=
if [ "$ts_version" != "$version" ]; then
    case $version in
        0~*) ;; # a build without a release tag: the program says dev or a hash, and VERSION may be another label
        *) die "the Tailscale program says '$ts_reported': build it with the same VERSION ($version)" ;;
    esac
fi
logd_version=$("$debversion" "$(printf '%s\n' "$logd_reported" | awk '{print $2}')") || logd_version=
if [ "$logd_version" != "$version" ]; then
    case $version in
        0~*) ;; # a build without a release tag: the program says dev or a hash, and VERSION may be another label
        *) die "the store program says '$logd_reported': build it with the same VERSION ($version)" ;;
    esac
fi

epoch=${SOURCE_DATE_EPOCH:-$(stat -c %Y "$bin")}
deb="wei_${version}_amd64.deb"

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-deb.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
stage=$work/pkg

install -d -m 755 \
    "$stage/DEBIAN" \
    "$stage/usr/bin" \
    "$stage/usr/libexec/wei" \
    "$stage/usr/lib/systemd/system" \
    "$stage/usr/lib/sysusers.d" \
    "$stage/usr/share/bash-completion/completions" \
    "$stage/usr/share/zsh/vendor-completions" \
    "$stage/usr/share/man/man1" \
    "$stage/usr/share/man/man8" \
    "$stage/etc/wei" \
    "$stage/usr/share/doc/wei" \
    "$stage/usr/share/lintian/overrides"

install -m 755 "$bin" "$stage/usr/bin/weid"
install -m 755 "$cli" "$stage/usr/bin/wei"
install -m 755 "$ts" "$stage/usr/libexec/wei/wei-tailscale"
install -m 755 "$isolate" "$stage/usr/libexec/wei/wei-isolate"
install -m 755 "$logd" "$stage/usr/libexec/wei/wei-logd"
install -m 644 "$here/wei-isolate.service" "$stage/usr/lib/systemd/system/wei-isolate.service"
install -m 644 "$here/weid.service" "$stage/usr/lib/systemd/system/weid.service"
for u in wei-tailscale.service wei-tailscale.path wei-tailscale-reload.service; do
    install -m 644 "$here/$u" "$stage/usr/lib/systemd/system/$u"
done
install -m 644 "$here/wei.sysusers" "$stage/usr/lib/sysusers.d/wei.conf"
install -m 644 "$here/config.yaml" "$stage/etc/wei/config.yaml"
install -m 644 "$here/tailscale.env" "$stage/etc/wei/tailscale.env"
install -m 644 "$here/lintian-overrides" "$stage/usr/share/lintian/overrides/wei"

# Completion files come from the command itself, so they always match it.
"$cli" completion bash >"$stage/usr/share/bash-completion/completions/wei" ||
    die "$cli completion bash failed"
# The zsh script is written to be sourced (it runs bashcompinit and registers a
# bash-style function). As a file in a completion folder it needs a #compdef
# line, or compinit ignores it, and a last line that answers the first <Tab>,
# which is the one that loads the file. Tested in test-install.sh.
zsh_script=$work/completion.zsh
"$cli" completion zsh >"$zsh_script" || die "$cli completion zsh failed"
grep -q '^complete -F _wei wei$' "$zsh_script" ||
    die "the zsh completion script is not in the shape build.sh expects"
{
    echo '#compdef wei'
    cat "$zsh_script"
    # shellcheck disable=SC2016  # zsh syntax, written as it is
    echo '[[ ${funcstack[1]} = _wei ]] && _bash_complete -F _wei'
} >"$stage/usr/share/zsh/vendor-completions/_wei"
chmod 644 "$stage/usr/share/bash-completion/completions/wei" \
    "$stage/usr/share/zsh/vendor-completions/_wei"
for f in usr/share/bash-completion/completions/wei usr/share/zsh/vendor-completions/_wei; do
    [ -s "$stage/$f" ] || die "the completion file $f is empty"
done

# The manual pages are written by the programs from their own command-line definitions (wei(1) from the kong model,
# weid(8) from the command table and flag sets), so they say what the programs accept. The date is the build's.
SOURCE_DATE_EPOCH=$epoch "$cli" man | gzip -9n >"$stage/usr/share/man/man1/wei.1.gz" || die "$cli man failed"
SOURCE_DATE_EPOCH=$epoch "$bin" man | gzip -9n >"$stage/usr/share/man/man8/weid.8.gz" || die "$bin man failed"
chmod 644 "$stage/usr/share/man/man1/wei.1.gz" "$stage/usr/share/man/man8/weid.8.gz"
for f in man1/wei.1.gz man8/weid.8.gz; do
    [ "$(zcat "$stage/usr/share/man/$f" | wc -l)" -gt 20 ] || die "the manual page $f is empty"
done

doc=$stage/usr/share/doc/wei
install -m 644 "$here/copyright" "$doc/copyright"
# A native package (the version has no revision): its changelog is changelog.gz.
{
    echo "wei ($version) unstable; urgency=medium"
    echo
    echo "  * Packaged from $reported"
    echo
    echo " -- $maintainer  $(LC_ALL=C date -u -d "@$epoch" '+%a, %d %b %Y %H:%M:%S +0000')"
} | gzip -9n >"$doc/changelog.gz"
chmod 644 "$doc/changelog.gz"

python3 -I "$root/packaging/notices/notices.py" check $no_ui || die "the licence inventory is not up to date (see above)"
python3 -I "$root/packaging/notices/notices.py" generate $no_ui "$doc/THIRD_PARTY_NOTICES.txt"
chmod 644 "$doc/THIRD_PARTY_NOTICES.txt"
# What is compiled into the store program: IMBH, its Rust crates, the Go modules of the program and the start-up code (its own inventory).
python3 -I "$root/packaging/imbh/notices.py" generate "$native" "$doc/THIRD_PARTY_NOTICES-wei-logd.txt" || die "the licence notices of wei-logd could not be made (see above)"
python3 -I "$root/packaging/imbh/notices.py" verify "$doc/THIRD_PARTY_NOTICES-wei-logd.txt" || die "the licence notices of wei-logd are not complete (see above)"
chmod 644 "$doc/THIRD_PARTY_NOTICES-wei-logd.txt"
# NOTICE carries the attributions the Apache-2.0 licence asks us to pass on.
[ -f "$root/NOTICE" ] || die "$root/NOTICE not found"
install -m 644 "$root/NOTICE" "$doc/NOTICE"
[ -f "$root/LICENSE" ] || die "$root/LICENSE not found"
install -m 644 "$root/LICENSE" "$doc/LICENSE"
# Every document in docs/ is shipped: they link to each other (verify.sh checks
# that none of the links is dead in the installed folder), and openapi.yaml sits
# beside them.
for f in "$root"/docs/*.md "$root/api/openapi.yaml"; do
    [ -f "$f" ] || die "$f not found"
    # The website's landing page (VitePress front matter, no text of its own): the package's index is README.md.
    [ "$(basename "$f")" = index.md ] && continue
    install -m 644 "$f" "$doc/$(basename "$f")"
done
# The pictures that the documents show (docs/images, made by `make docs-screenshots`), under the same relative path.
if [ -d "$root/docs/images" ]; then
    (cd "$root/docs" && find images -type f -name '*.png' | sort) | while IFS= read -r f; do
        install -D -m 644 "$root/docs/$f" "$doc/$f"
    done
fi

# Scripts and control data.
install -m 755 "$here/postinst" "$here/prerm" "$here/postrm" "$stage/DEBIAN/"
printf '%s\n' /etc/wei/config.yaml /etc/wei/tailscale.env >"$stage/DEBIAN/conffiles"
installed_kb=$(du -sk --exclude=DEBIAN "$stage" | cut -f1)
cat >"$stage/DEBIAN/control" <<CONTROL
Package: wei
Version: $version
Architecture: amd64
Maintainer: $maintainer
Section: admin
Priority: optional
Installed-Size: $installed_kb
Depends: incus, nftables, init-system-helpers (>= 1.52), systemd | systemd-standalone-sysusers | systemd-sysusers
Recommends: openssh-client, ovmf, zstd
Suggests: ansible, ruby (>= 1:2.7)
Homepage: https://github.com/moriyoshi/wei
Description: Development machines for your edit, run and test loop
 weid serves a provisioning API on a local socket and a web UI
 on a loopback port, and uses Incus to run the machines of Vagrant-style
 projects. The wei command is a Vagrant-compatible command line
 for it: it reads a Vagrantfile and has the daemon do the work. The web UI can
 show a machine's screen, and "wei mcp" gives AI clients terminals
 and screens of machines (Model Context Protocol).
 .
 The command reads Vagrantfiles with a Ruby interpreter of its own (mruby,
 built into the program). The Ruby of the computer, if there is one, is used
 only for Vagrantfiles that need more than mruby offers, so ruby is Suggested,
 and so is ansible, for Vagrantfiles that use the ansible provisioner on the
 host. "wei ssh" uses openssh-client, which is Recommended.
 .
 The package also holds the host program of the Tailscale feature
 (wei-tailscale), which lets a person make machines members of
 a Tailscale network. It was a package of its own before; this one replaces
 it. Installing it turns nothing on and starts nothing: the feature is off
 until a person turns it on (wei tailnet on, or the Tailnet page
 of the web UI).
 .
 It works with Incus from any source (the Debian archive, Zabbly, or a
 local build). The Incus package provides the virtual machine software
 (QEMU, virtiofsd); the Recommended OVMF package supplies UEFI firmware
 for Incus packages that do not bundle it.
 .
 The logs and telemetry of machines (what they write to their journal, and
 what their applications send as OpenTelemetry) are kept by the plugin "imbh",
 which ships in this package: a plugin of an environment that a person turns
 on, whose program (wei-logd, with the IMBH database in it) the daemon puts in
 the plugin's container. Nothing runs on the computer itself, and nothing is
 kept until a person turns the plugin on.
 .
 Removing the package never removes machines: they belong to Incus.
CONTROL

# Times, then checksums (sorted, relative, without DEBIAN).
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

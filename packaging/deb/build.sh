#!/bin/sh
# Builds build/wei_VERSION_amd64.deb from the built daemon, the
# Vagrant-compatible command line and the host program of the Tailscale feature.
#
# Usage:  packaging/deb/build.sh
# Run `make deb` (or `make agent screen ui cli tailscale release` first); this script only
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
#   VERSION      package version (default: what the binary reports). A
#                leading "v" is dropped; a version that doesn't start with a
#                digit, such as "dev", becomes "0~dev".
#   BIN          the daemon binary (default: bin/weid)
#   CLI          the command line (default: bin/wei); it is run
#                at build time to write the shell completion files
#   TAILSCALE_BIN  the host program of the Tailscale feature (default: bin/wei-tailscale)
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
version=${VERSION:-${reported#* }}
version=${version#v}
case $version in
    [0-9]*) ;;
    *) version="0~$version" ;;
esac
# Debian versions allow only these characters.
printf '%s' "$version" | grep -Eq '^[0-9][A-Za-z0-9.+~-]*$' ||
    die "version '$version' contains characters Debian does not allow"
case $ts_reported in
    *" $version" | *" v$version") ;;
    *) case $version in
        0~*) ;; # a development build: the program says dev or the like
        *) die "the Tailscale program says '$ts_reported': build it with the same VERSION ($version)" ;;
       esac ;;
esac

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
    "$stage/etc/wei" \
    "$stage/usr/share/doc/wei" \
    "$stage/usr/share/lintian/overrides"

install -m 755 "$bin" "$stage/usr/bin/weid"
install -m 755 "$cli" "$stage/usr/bin/wei"
install -m 755 "$ts" "$stage/usr/libexec/wei/wei-tailscale"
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

doc=$stage/usr/share/doc/wei
install -m 644 "$here/copyright" "$doc/copyright"
# changelog.gz is required by Debian policy.
{
    echo "wei ($version) unstable; urgency=medium"
    echo
    echo "  * Packaged from the daemon version reported as: $reported"
    echo
    echo " -- $maintainer  $(LC_ALL=C date -u -d "@$epoch" '+%a, %d %b %Y %H:%M:%S +0000')"
} | gzip -9n >"$doc/changelog.gz"
chmod 644 "$doc/changelog.gz"

python3 -I "$root/packaging/notices/notices.py" check $no_ui || die "the licence inventory is not up to date (see above)"
python3 -I "$root/packaging/notices/notices.py" generate $no_ui "$doc/THIRD_PARTY_NOTICES.txt"
chmod 644 "$doc/THIRD_PARTY_NOTICES.txt"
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
Depends: incus, init-system-helpers (>= 1.52), systemd | systemd-standalone-sysusers | systemd-sysusers
Recommends: openssh-client, ovmf
Suggests: wei-logs (= $version), ansible, ruby (>= 1:2.7)
Homepage: https://github.com/moriyoshi/wei
Vcs-Git: https://github.com/moriyoshi/wei.git
Vcs-Browser: https://github.com/moriyoshi/wei
Replaces: incus-provision, incus-provision-tailscale
Conflicts: incus-provision, incus-provision-tailscale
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
 The logs of machines (what they write to their journal, kept for search)
 need the Suggested package wei-logs, which holds the program
 that stores them. Without it everything else works.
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

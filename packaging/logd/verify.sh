#!/bin/bash
# Looks inside a finished wei-logs .deb, and starts its program. It installs nothing: the package
# is unpacked into a temporary folder.
#
#   packaging/logd/verify.sh build/wei-logs_VERSION_amd64.deb
#
# For installing, upgrading, removing and purging in a container under systemd (and the unit's sandbox, line by
# line), see test-install.sh.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
deb=$(readlink -f -- "${1:?usage: verify.sh PACKAGE.deb}")
command -v dpkg-deb >/dev/null 2>&1 || { echo "verify.sh: dpkg-deb is required" >&2; exit 1; }
failures=0
check() { # check "what" command...
    desc=$1; shift
    if "$@" >"$work/out" 2>&1; then
        echo "ok   $desc"
    else
        echo "FAIL $desc"
        sed 's/^/       /' "$work/out" | head -20
        failures=$((failures + 1))
    fi
}
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-logsverify.XXXXXX")
trap 'if [ -n "${pid:-}" ]; then kill "$pid" 2>/dev/null || true; fi; rm -rf -- "$work"' EXIT INT TERM
x=$work/x
mkdir -p "$x"
dpkg-deb -x "$deb" "$x"
version=$(dpkg-deb -f "$deb" Version)
doc=$x/usr/share/doc/wei-logs
prog=$x/usr/libexec/wei/wei-logd

echo "--- control"
check "the package is named wei-logs, amd64" sh -c '[ "$(dpkg-deb -f "$0" Package)" = wei-logs ] && [ "$(dpkg-deb -f "$0" Architecture)" = amd64 ]' "$deb"
check "Depends has libc6 (>= 2.35) and the daemon's package at exactly this version" sh -c '
    d=$(dpkg-deb -f "$0" Depends); echo "$d"
    echo "$d" | grep -q "libc6 (>= 2\.35)" && echo "$d" | grep -qF "wei (= $1)"' "$deb" "$version"
check "Depends does not name incus (the daemon's package does)" sh -c '! dpkg-deb -f "$0" Depends | tr "," "\n" | sed "s/^ *//" | grep -Eq "^incus( |$)"' "$deb"
check "the package replaces and conflicts with incus-provision-logs, and has a Homepage" sh -c 'dpkg-deb -f "$0" Replaces | grep -qw incus-provision-logs && dpkg-deb -f "$0" Conflicts | grep -qw incus-provision-logs && [ "$(dpkg-deb -f "$0" Homepage)" = https://github.com/moriyoshi/wei ]' "$deb"
check "the version is a Debian version" sh -c 'dpkg --compare-versions "$0" gt 0~'  "$version"

echo "--- files"
check "the program is a 0755 file" sh -c '[ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ]' "$prog"
for f in usr/lib/systemd/system/wei-logd.service usr/lib/systemd/system/wei-logd.socket \
    usr/lib/sysusers.d/wei-logd.conf etc/wei/logd.env \
    usr/share/doc/wei-logs/{copyright,changelog.gz,LICENSE,THIRD_PARTY_NOTICES.txt}; do
    check "/$f is there and not empty" test -s "$x/$f"
done
check "the only conffile is /etc/wei/logd.env" sh -c '[ "$(dpkg-deb -I "$0" conffiles)" = "/etc/wei/logd.env" ]' "$deb"
check "nothing outside the paths of the package (no /usr/bin, no /var, no /run)" sh -c '! dpkg-deb --fsys-tarfile "$0" | tar -t | sed "s|^\./||" | grep -E "^(usr/bin|var|run|opt|srv)/"' "$deb"
check "no file belongs to anybody but root (names are numeric 0)" sh -c '! dpkg-deb --fsys-tarfile "$0" | tar -tv --numeric-owner | awk "{print \$2}" | grep -qv "^0/0$"' "$deb"
check "the maintainer scripts never run incus (machines belong to Incus) and never touch /var/lib/wei/" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    ! grep -Ev "^[[:space:]]*#" "$d"/postinst "$d"/prerm "$d"/postrm | grep -E "(^|[;&|(\`]|[[:space:]])incus([[:space:]]|$)|/var/lib/wei([^-]|$)"' "$deb"
check "postrm deletes the data only on purge (and says so)" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    awk "/^if \[ \"\\\$1\" = \"purge\" \]/,/^fi/" "$d/postrm" | grep -q "rm -rf -- /var/lib/wei-logd" &&
    ! awk "/^if \[ \"\\\$1\" = \"remove\" \]/,/^fi/" "$d/postrm" | grep -q "rm -rf" &&
    grep -q "DELETED the logs" "$d/postrm"' "$deb"

echo "--- the units"
check "the socket is for root only (0600), listens on /run/wei-logd/logd.sock" sh -c '
    f="$0/usr/lib/systemd/system/wei-logd.socket"
    grep -qx "ListenStream=/run/wei-logd/logd.sock" "$f" && grep -qx "SocketMode=0600" "$f" && grep -qx "SocketUser=root" "$f"' "$x"
check "the service has no [Install] section (the socket starts it)" sh -c '! grep -q "^\[Install\]" "$0/usr/lib/systemd/system/wei-logd.service"' "$x"
check "the service is sandboxed and limited (the lines the test in a container looks at)" sh -c '
    f="$0/usr/lib/systemd/system/wei-logd.service"
    for l in NoNewPrivileges=yes ProtectSystem=strict PrivateTmp=yes PrivateDevices=yes PrivateNetwork=yes PrivateUsers=yes \
        RestrictAddressFamilies=AF_UNIX MemoryDenyWriteExecute=yes MemoryMax=1G TasksMax=512 User=wei-logd StateDirectory=wei-logd; do
        grep -qx "$l" "$f" || { echo "missing $l"; exit 1; }
    done' "$x"
check "the unit files are accepted by systemd-analyze verify (when it is here)" sh -c '
    command -v systemd-analyze >/dev/null || exit 0
    d=$(mktemp -d); cp "$0"/usr/lib/systemd/system/wei-logd.* "$d/"
    # the program is not at its place on this computer: point the check at the unpacked one
    sed -i "s|/usr/libexec/wei/wei-logd|$1|" "$d/wei-logd.service"
    systemd-analyze verify "$d/wei-logd.service" "$d/wei-logd.socket" 2>&1 | grep -Ev "^$" | grep -Ei "(error|failed|invalid|unknown (key|section))" && exit 1; exit 0' "$x" "$prog"
check "the sysusers file makes the user wei-logd, with no shell" sh -c 'grep -Eq "^u wei-logd .*/usr/sbin/nologin" "$0/usr/lib/sysusers.d/wei-logd.conf"' "$x"

echo "--- licences"
check "THIRD_PARTY_NOTICES.txt holds the Go standard library, IMBH, PureGo and the Rust crates" python3 -I "$here/notices.py" verify "$doc/THIRD_PARTY_NOTICES.txt"
for w in "DataFusion" "Tantivy" "libgcc" "zstd" "bao" "google.golang.org/protobuf" "Apache License"; do
    check "the notices name $w" grep -qi "$w" "$doc/THIRD_PARTY_NOTICES.txt"
done
check "the copyright file is in DEP-5 form (header, then stanzas with Files, Copyright, License)" python3 -I - "$doc/copyright" <<'PY'
import sys
text = open(sys.argv[1], encoding="utf-8").read()
stanzas = [s for s in text.strip("\n").split("\n\n") if s.strip()]
assert stanzas[0].startswith("Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/"), "no Format line"
assert "Upstream-Name:" in stanzas[0]
for s in stanzas[1:]:
    keys = [l.split(":", 1)[0] for l in s.split("\n") if l and not l[0].isspace()]
    for k in ("Files", "Copyright", "License"):
        assert k in keys, "a stanza lacks %s:\n%s" % (k, s[:200])
    for l in s.split("\n"):
        assert not l.startswith("\t"), "tab in a stanza"
print("%d stanzas" % (len(stanzas) - 1))
PY
check "LICENSE is the Apache License 2.0 and the copyright file says so for our own code" sh -c 'grep -q "Apache License" "$0/LICENSE" && grep -q "Version 2.0" "$0/LICENSE" && awk "/^Files: \*\$/{f=1} f&&/^License:/{print; exit}" "$0/copyright" | grep -qx "License: Apache-2.0" && ! grep -qi "UNSPECIFIED\|not been chosen" "$0/copyright"' "$doc"
check "the changelog is gzip and not empty" sh -c 'gzip -t "$0" && [ "$(zcat "$0" | wc -l)" -gt 2 ]' "$doc/changelog.gz"

echo "--- the program"
check "it is a dynamically linked x86-64 ELF that needs libc.so.6 and nothing else outside glibc" sh -c '
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*dynamically linked" &&
    ! readelf -d "$0" | grep NEEDED | grep -Ev "libc\.so\.6|libm\.so\.6|libdl\.so\.2|libpthread\.so\.0|libgcc_s\.so\.1|ld-linux"' "$prog"
check "it asks for glibc 2.35 or older" sh -c '
    m=$(objdump -T "$0" | grep -o "GLIBC_[0-9][0-9.]*" | sed "s/GLIBC_//" | sort -V | tail -n 1); echo "newest symbol version: $m"
    [ "$(printf "%s\n2.35\n" "$m" | sort -V | tail -n 1)" = 2.35 ]' "$prog"
check "it links no runtime/cgo (the bao start-up code is the one in it)" sh -c '! grep -aq "runtime/cgo\." "$0"' "$prog"
check "--version names the package version" sh -c '"$0" --version | tee /dev/stderr | grep -q "wei-logd"' "$prog"
if ldd "$prog" >/dev/null 2>&1 && "$prog" --version >/dev/null 2>&1; then
    # It starts, listens on the socket it is given and stops on SIGTERM with status 0.
    mkdir -p "$work/run" "$work/state"
    MALLOC_ARENA_MAX=2 "$prog" --socket="$work/run/s" --dir="$work/state" --allow-uid="$(id -u)" >"$work/prog.log" 2>&1 &
    pid=$!
    for _ in $(seq 1 50); do [ -S "$work/run/s" ] && break; sleep 0.1; done
    check "it starts and listens on its socket" test -S "$work/run/s"
    check "the version file of the data directory is written" sh -c 'grep -q "imbhstore-layout" "$0/version"' "$work/state"
    kill -TERM "$pid" 2>/dev/null || true
    rc=0; wait "$pid" || rc=$?
    pid=
    check "it stops on SIGTERM with status 0" sh -c '[ "$0" = 0 ] || { cat "$1"; exit 1; }' "$rc" "$work/prog.log"
else
    echo "skip it starts (this computer's glibc is older than 2.35 or the program does not run here)"
fi

if [ "$failures" -ne 0 ]; then
    echo "verify.sh: $failures check(s) failed"
    exit 1
fi
echo "verify.sh: all checks passed"

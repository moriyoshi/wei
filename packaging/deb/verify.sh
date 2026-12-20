#!/bin/bash
# Looks inside a finished .deb, and runs its programs (packaging/verify-binaries.sh).
# It installs nothing: the package is unpacked into a temporary folder.
#
#   packaging/deb/verify.sh build/wei_VERSION_amd64.deb
#
# For installing, upgrading, removing and purging in a container, see test-install.sh.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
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
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-debverify.XXXXXX")
trap 'rm -rf -- "$work"' EXIT INT TERM
x=$work/x
mkdir -p "$x"
dpkg-deb -x "$deb" "$x"
dpkg-deb -f "$deb" >"$work/control"
field() { dpkg-deb -f "$deb" "$1"; }
doc=$x/usr/share/doc/wei

echo "--- control"
check "Depends does not name ruby (the command has its own)" sh -c '! dpkg-deb -f "$0" Depends | grep -q ruby' "$deb"
check "Recommends has openssh-client and not ruby" sh -c 'r=$(dpkg-deb -f "$0" Recommends); echo "$r"; echo "$r" | grep -q openssh-client && ! echo "$r" | grep -q ruby' "$deb"
check "Suggests has ruby (>= 1:2.7) and ansible" sh -c 's=$(dpkg-deb -f "$0" Suggests); echo "$s"; echo "$s" | grep -q "ruby (>= 1:2.7)" && echo "$s" | grep -q ansible' "$deb"
check "Suggests has wei-logs at this very version, and Depends has no libc6 (the daemon is static)" sh -c 's=$(dpkg-deb -f "$0" Suggests); echo "$s"; echo "$s" | grep -qF "wei-logs (= $(dpkg-deb -f "$0" Version))" && ! dpkg-deb -f "$0" Depends | grep -q libc6' "$deb"
check "no separate Tailscale package: it is not Suggested, and the package replaces and conflicts with the old ones (incus-provision, incus-provision-tailscale)" sh -c '
    ! dpkg-deb -f "$0" Suggests | grep -q tailscale &&
    for p in incus-provision incus-provision-tailscale; do
        dpkg-deb -f "$0" Replaces | grep -qw "$p" && dpkg-deb -f "$0" Conflicts | grep -qw "$p" || exit 1
    done' "$deb"
check "Homepage is the project's address" sh -c '[ "$(dpkg-deb -f "$0" Homepage)" = https://github.com/moriyoshi/wei ]' "$deb"

echo "--- files"
for f in usr/bin/weid usr/bin/wei; do
    check "/$f is a 0755 file" sh -c '[ -f "$0/$1" ] && [ ! -L "$0/$1" ] && [ "$(stat -c %a "$0/$1")" = 755 ]' "$x" "$f"
done
for f in usr/share/bash-completion/completions/wei usr/share/zsh/vendor-completions/_wei \
    usr/share/doc/wei/{cli,screens,mcp,install,install-wsl,windows,web-terminal,api-compat,vagrant-compat}.md \
    usr/share/doc/wei/{copyright,changelog.gz,LICENSE,NOTICE,THIRD_PARTY_NOTICES.txt,openapi.yaml} \
    usr/share/doc/wei/images/web-ui/machine-overview.png \
    etc/wei/config.yaml etc/wei/tailscale.env usr/lib/systemd/system/weid.service \
    usr/lib/systemd/system/wei-tailscale.service usr/lib/systemd/system/wei-tailscale.path \
    usr/lib/systemd/system/wei-tailscale-reload.service usr/lib/sysusers.d/wei.conf \
    usr/share/doc/wei/{tailscale,tailscale-setup}.md; do
    check "/$f is there and not empty" test -s "$x/$f"
done
check "the documents link only to each other, and every link and anchor works" python3 -I "$here/../../scripts/check-doc-links.py" --shipped "$doc"
check "the conffiles are config.yaml and tailscale.env" sh -c '[ "$(dpkg-deb -I "$0" conffiles | sort | tr "\n" " ")" = "/etc/wei/config.yaml /etc/wei/tailscale.env " ]' "$deb"
check "no vagrant command or link" sh -c '! find "$0" -name vagrant | grep -q .' "$x"
check "no file belongs to anybody but root (names are numeric 0)" sh -c '! dpkg-deb --fsys-tarfile "$0" | tar -tv --numeric-owner | awk "{print \$2}" | grep -qv "^0/0$"' "$deb"

echo "--- the Tailscale host program and its units"
prog=$x/usr/libexec/wei/wei-tailscale
unit=$x/usr/lib/systemd/system/wei-tailscale.service
check "the program is a 0755 file" sh -c '[ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ]' "$prog"
check "nothing of the feature is outside the paths we expect (no /var, no /run, no /opt in the package)" sh -c '! dpkg-deb --fsys-tarfile "$0" | tar -t | sed "s|^\./||" | grep -E "^(var|run|opt|srv)/"' "$deb"
check "the maintainer scripts never run incus (machines belong to Incus) and never touch the daemon's own data or the auth key file" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    ! grep -Ev "^[[:space:]]*(#|echo )" "$d"/postinst "$d"/prerm "$d"/postrm | grep -E "(^|[;&|(\`]|[[:space:]])incus([[:space:]]|$)|/etc/wei/(config|tailscale\.authkey)"' "$deb"
check "postinst neither starts nor enables the Tailscale units (the daemon starts them while the feature is on)" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    ! grep -Ev "^[[:space:]]*(#|echo )" "$d/postinst" | grep -E "tailscale" | grep -E "enable|start|systemctl"' "$deb"
check "postrm deletes the keys of the devices only on purge (and says so)" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    python3 -I - "$d/postrm" <<PY
import re, sys
t = open(sys.argv[1]).read()
blocks = dict(re.findall(r"(?ms)^if \[ \"\\\$1\" = \"(remove|purge)\" \]; then\n(.*?)^fi\n", t))
assert "rm -rf -- /var/lib/wei /var/lib/wei-tailscale" in blocks["purge"], "purge does not delete the keys"
assert "DELETED the keys" in blocks["purge"], "purge does not say so"
assert "rm -rf" not in blocks["remove"], "remove deletes something"
PY' "$deb"
check "the unit is not installable (no [Install]), so nothing can enable it, and it is skipped unless the daemon has made the narrow socket" sh -c '
    ! grep -q "^\[Install\]" "$0" "$1" && ! grep -q "^\[Install\]" "$2" &&
    grep -qx "ConditionPathExists=/run/wei/narrow.sock" "$0" && grep -q "^After=.*weid.service" "$0"' "$unit" "$x/usr/lib/systemd/system/wei-tailscale.path" "$x/usr/lib/systemd/system/wei-tailscale-reload.service"
check "the service runs as its own user, with no capabilities, and is sandboxed and limited" sh -c '
    for l in NoNewPrivileges=yes ProtectSystem=strict PrivateTmp=yes PrivateDevices=yes CapabilityBoundingSet= \
        "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK" MemoryDenyWriteExecute=yes MemoryMax=2G TasksMax=2048 \
        User=wei-tailscale StateDirectory=wei-tailscale StateDirectoryMode=0700; do
        grep -qxF "$l" "$0" || { echo "missing $l"; exit 1; }
    done' "$unit"
check "the host-wide key is optional (no LoadCredential, no condition on its file), is copied by a privileged step into the service's own runtime folder, and is never an argument or a variable" sh -c '
    ! grep -q "^LoadCredential" "$0" && ! grep -q "^ConditionPathExists=.*authkey" "$0" &&
    grep -q "^ExecStartPre=+" "$0" && grep -qx "RuntimeDirectory=wei-tailscale" "$0" && grep -qx "RuntimeDirectoryMode=0700" "$0" &&
    grep "^ExecStartPre=" "$0" | grep -q "install -m 0400" &&
    ! grep -Ei "^(Environment|ExecStart)=.*(authkey|auth-key)" "$0"' "$unit"
check "a new auth key is taken in by a path unit that restarts the service only when it runs (try-restart) and a key is there" sh -c '
    p="$1/usr/lib/systemd/system/wei-tailscale.path"; r="$1/usr/lib/systemd/system/wei-tailscale-reload.service"
    grep -qx "PathChanged=/etc/wei/tailscale.authkey" "$p" && grep -qx "Unit=wei-tailscale-reload.service" "$p" &&
    grep -q "try-restart wei-tailscale.service" "$r" && grep -q "\-e /etc/wei/tailscale.authkey" "$r"' "$unit" "$x"
check "it asks for no address family but unix, inet, inet6 and netlink" sh -c '! grep -E "^RestrictAddressFamilies=" "$0" | grep -Eq "AF_(PACKET|BLUETOOTH|VSOCK|NETLINK_[A-Z]+)"' "$unit"
check "the unit files are accepted by systemd-analyze verify (when it is here)" sh -c '
    command -v systemd-analyze >/dev/null || exit 0
    d=$(mktemp -d); cp "$0" "$d/"
    sed -i "s|/usr/libexec/wei/wei-tailscale|$1|" "$d/wei-tailscale.service"
    systemd-analyze verify "$d/wei-tailscale.service" 2>&1 | grep -Ev "^$" | grep -Ei "(error|failed|invalid|unknown (key|section))" && exit 1; exit 0' "$unit" "$prog"
check "the sysusers file makes the user wei-tailscale (no shell) and the group incus-admin" sh -c 'f="$0/usr/lib/sysusers.d/wei.conf"; grep -Eq "^u wei-tailscale .*/usr/sbin/nologin" "$f" && grep -q "^g incus-admin" "$f"' "$x"
check "the user and the group are the ones the daemon looks for (internal/product)" sh -c '
    g=$(sed -n "s/.*TailscaleGroup *= *\"\(.*\)\".*/\1/p" "$0/internal/product/product.go"); echo "daemon group: $g"
    [ -n "$g" ] && grep -q "^u $g " "$1/usr/lib/sysusers.d/wei.conf"' "$root" "$x"
check "the program is a statically linked x86-64 ELF executable with no imports from the C library, without Tailscale's web client, and without cgo" sh -c '
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*statically linked" &&
    { ! command -v readelf >/dev/null || ! readelf -d "$0" 2>/dev/null | grep -q NEEDED; } &&
    ! grep -aq "web-client-prebuilt" "$0" && ! grep -aq "runtime/cgo\." "$0"' "$prog"
check "--version names the package version" sh -c '"$0" --version | tee /dev/stderr | grep -q "wei-tailscale"' "$prog"
check "--help lists the flags the unit and the settings file use" sh -c 'h=$("$0" --help 2>&1); for f in socket state control-url ephemeral authkey-file poll; do echo "$h" | grep -q -- "^  -$f" || { echo "no -$f"; exit 1; }; done' "$prog"
check "it refuses to start with a socket that is not there, says why, and sends nothing anywhere (it runs in an empty network namespace when unshare is allowed)" sh -c '
    mkdir -p "$1/run" "$1/state"
    if command -v unshare >/dev/null && unshare -rn true 2>/dev/null; then runner="unshare -rn timeout 3"; else runner="timeout 3"; fi
    $runner "$0" --socket="$1/run/none.sock" --state="$1/state" --poll=200ms >"$1/prog.log" 2>&1; rc=$?
    head -5 "$1/prog.log"
    # 124: still running when the timeout ended (it keeps trying), or an exit with a message; both are right. A crash is not.
    [ "$rc" = 124 ] || [ "$rc" = 1 ] || [ "$rc" = 2 ]
    ! grep -qi "panic\|fatal error" "$1/prog.log"
    grep -q "no host-wide auth key" "$1/prog.log"' "$prog" "$work"

echo "--- licences"
check "THIRD_PARTY_NOTICES.txt has every dependency with its text" python3 -I "$here/../notices/notices.py" verify "$doc/THIRD_PARTY_NOTICES.txt"
for w in "tailscale.com" "wireguard-go" "gvisor.dev/gvisor"; do
    check "the notices name $w" grep -qi "$w" "$doc/THIRD_PARTY_NOTICES.txt"
done
for w in "mruby" "Prism" "wasi-libc" "Shinonome" "xkeyboard-config" "Wayland" "wasm2go" "compiler-rt" "npm packages" "Go standard library"; do
    check "the notices name $w" grep -q "$w" "$doc/THIRD_PARTY_NOTICES.txt"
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
check "the changelog is gzip and not empty" sh -c 'gzip -t "$0" && [ "$(zcat "$0" | wc -l)" -gt 2 ]' "$doc/changelog.gz"
check "NOTICE and the notices mention the guest desktop's font, keymaps and protocols" sh -c 'grep -q "Shinonome" "$0" && grep -q "xkeyboard" "$0" && grep -q "wayland" "$0"' "$doc/NOTICE"

echo "--- the programs"
if ! "$here/../verify-binaries.sh" "$x/usr/bin/weid" "$x/usr/bin/wei"; then
    failures=$((failures + 1))
fi

if [ "$failures" -ne 0 ]; then
    echo "verify.sh: $failures check(s) failed"
    exit 1
fi
echo "verify.sh: all checks passed"

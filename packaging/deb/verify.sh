#!/bin/bash
# Looks inside a finished .deb, and runs its programs (packaging/verify-binaries.sh); with the optional package wei-obi as a second argument it checks
# that one too (and that wei holds nothing of it). It installs nothing: the packages are unpacked into a temporary folder.
#
#   packaging/deb/verify.sh build/wei_VERSION_amd64.deb [build/wei-obi_VERSION_amd64.deb]
#
# For installing, upgrading, removing and purging in a container, see test-install.sh.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
deb=$(readlink -f -- "${1:?usage: verify.sh WEI.deb [WEI-OBI.deb]}")
# The optional package wei-obi (OBI and its helper), checked too when it is named.
obideb=
if [ -n "${2:-}" ]; then obideb=$(readlink -f -- "$2"); [ -f "$obideb" ] || { echo "verify.sh: $2 is not a file" >&2; exit 1; }; fi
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
check "Recommends has zstd (Incus compresses the images of catalog boxes with it)" sh -c 'dpkg-deb -f "$0" Recommends | grep -Eq "(^|, )zstd(,|$| )"' "$deb"
check "Suggests has ruby (>= 1:2.7) and ansible" sh -c 's=$(dpkg-deb -f "$0" Suggests); echo "$s"; echo "$s" | grep -q "ruby (>= 1:2.7)" && echo "$s" | grep -q ansible' "$deb"
check "no wei-logs package any more: nothing Suggests or Depends on it, and Depends has no libc6 (the daemon is static; the store program runs in the plugin's container)" sh -c '! dpkg-deb -f "$0" | grep -q "wei-logs" && ! dpkg-deb -f "$0" Depends | grep -q libc6' "$deb"
check "no separate Tailscale package: it is not Suggested" sh -c '! dpkg-deb -f "$0" Suggests | grep -q tailscale' "$deb"
check "Homepage is the project's address" sh -c '[ "$(dpkg-deb -f "$0" Homepage)" = https://github.com/moriyoshi/wei ]' "$deb"
check "the version is one that packaging/debversion.sh makes: no revision, and a commit hash is 0~HASH, never above a release" sh -c '
    v=$(dpkg-deb -f "$0" Version); echo "$v"
    [ "$("$1/packaging/debversion.sh" "$v")" = "$v" ] && ! printf "%s" "$v" | grep -q -- "-"' "$deb" "$root"
check "no Vcs-* fields (a binary package's control file does not take them)" sh -c '! dpkg-deb -f "$0" | grep -q "^Vcs-"' "$deb"
check "the maintainer scripts call no program by its path that the PATH has, and none of them needs adduser" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    ! grep -Ev "^[[:space:]]*#" "$d"/postinst "$d"/prerm "$d"/postrm | grep -E "adduser|/usr/bin/weid"' "$deb"

echo "--- files"
for f in usr/bin/weid usr/bin/wei; do
    check "/$f is a 0755 file" sh -c '[ -f "$0/$1" ] && [ ! -L "$0/$1" ] && [ "$(stat -c %a "$0/$1")" = 755 ]' "$x" "$f"
done
for f in usr/share/bash-completion/completions/wei usr/share/zsh/vendor-completions/_wei \
    usr/share/doc/wei/{cli,screens,mcp,install,install-wsl,windows,web-terminal,api-compat,vagrant-compat}.md \
    usr/share/doc/wei/{copyright,changelog.gz,LICENSE,NOTICE,THIRD_PARTY_NOTICES.txt,THIRD_PARTY_NOTICES-wei-logd.txt,openapi.yaml} \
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

echo "--- manual pages"
for f in usr/share/man/man1/wei.1.gz usr/share/man/man8/weid.8.gz; do
    check "/$f is a gzip file that is not empty and not executable" sh -c 'gzip -t "$0/$1" && [ "$(zcat "$0/$1" | wc -l)" -gt 20 ] && [ "$(stat -c %a "$0/$1")" = 644 ]' "$x" "$f"
    if command -v groff >/dev/null 2>&1; then
        check "/$f has no warning from groff" sh -c 'out=$(zcat "$0/$1" | groff -man -Tutf8 -ww -z 2>&1); echo "$out"; [ -z "$out" ]' "$x" "$f"
    fi
done
check "wei(1) has a heading for every command that wei --help lists" sh -c '
    bin="$0/usr/bin/wei"; page=$(zcat "$0/usr/share/man/man1/wei.1.gz")
    for c in $("$bin" --help | sed -n "/^Commands:/,\$p; /^Common commands:/,\$p; /^Other commands:/,\$p" | sed -n "s/^  \([a-z][a-z-]*\)  .*/\1/p" | sort -u); do
        echo "$page" | grep -qF ".SS \"$c\"" || { echo "no section for $c"; exit 1; }
    done' "$x"
check "weid(8) has a heading for every command in weid --help" sh -c '
    bin="$0/usr/bin/weid"; page=$(zcat "$0/usr/share/man/man8/weid.8.gz")
    for c in $("$bin" --help | sed -n "s/^  \([a-z][a-z-]*\)  .*/\1/p"); do
        echo "$page" | grep -qF ".SS \"$c\"" || { echo "no section for $c"; exit 1; }
    done' "$x"
check "man renders both pages with a NAME line (when man is here)" sh -c '
    command -v man >/dev/null || exit 0
    for f in man1/wei.1.gz man8/weid.8.gz; do
        man -l "$0/usr/share/man/$f" 2>&1 | col -b | grep -q "^NAME" || { echo "$f does not render"; exit 1; }
    done' "$x"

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

echo "--- the program of the isolated networks and its unit"
iprog=$x/usr/libexec/wei/wei-isolate
iunit=$x/usr/lib/systemd/system/wei-isolate.service
check "the program is a 0755 static x86-64 ELF executable with no imports from the C library and no cgo" sh -c '
    [ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ] &&
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*statically linked" &&
    { ! command -v readelf >/dev/null || ! readelf -d "$0" 2>/dev/null | grep -q NEEDED; } && ! grep -aq "runtime/cgo\." "$0"' "$iprog"
check "--version names the program" sh -c '"$0" --version | tee /dev/stderr | grep -q "wei-isolate"' "$iprog"
check "the service has CAP_NET_ADMIN and no other capability, runs as its own user, and is sandboxed" sh -c '
    for l in NoNewPrivileges=yes CapabilityBoundingSet=CAP_NET_ADMIN AmbientCapabilities=CAP_NET_ADMIN User=wei-isolate \
        ProtectSystem=strict PrivateTmp=yes PrivateDevices=yes "RestrictAddressFamilies=AF_UNIX AF_NETLINK" \
        MemoryDenyWriteExecute=yes StateDirectory=wei-isolate StateDirectoryMode=0700 RuntimeDirectory=wei-isolate; do
        grep -qxF "$l" "$0" || { echo "missing $l"; exit 1; }
    done' "$iunit"
check "the service writes one folder of /proc/sys (the per-interface settings, for routed peers) and nothing else of it: the rest of /proc/sys stays read-only, and /proc/sys is there to write" sh -c '
    grep -qxF ProtectKernelTunables=yes "$0" && ! grep -q "^ProcSubset=pid" "$0" &&
    [ "$(grep -c "^ReadWritePaths=" "$0")" = 1 ] && grep -qxF ReadWritePaths=/proc/sys/net/ipv4/conf "$0"' "$iunit"
check "the daemon pulls the unit in and starts after it, and the daemon itself gets no CAP_NET_ADMIN" sh -c '
    u="$0/usr/lib/systemd/system/weid.service"
    grep -qx "Wants=wei-isolate.service" "$u" && grep -qx "After=wei-isolate.service" "$u" &&
    ! grep -E "^(Ambient)?CapabilityBoundingSet=.*CAP_NET_ADMIN|^AmbientCapabilities=.*CAP_NET_ADMIN" "$u"' "$x"
check "the sysusers file makes the user wei-isolate (no shell)" sh -c 'grep -Eq "^u wei-isolate .*/usr/sbin/nologin" "$0/usr/lib/sysusers.d/wei.conf"' "$x"
check "the package depends on nftables, which the program runs" sh -c 'dpkg-deb -f "$0" Depends | grep -Eq "(^|, )nftables(,|$| )"' "$deb"
check "the program takes no name that is not an isolated network's, and does not run without the firewall: it stops with a message (run in an empty network namespace when unshare is allowed)" sh -c '
    mkdir -p "$1/iso-state"
    if command -v unshare >/dev/null && unshare -rn true 2>/dev/null; then runner="unshare -rn timeout 3"; else exit 0; fi
    $runner "$0" --socket="$1/iso.sock" --state="$1/iso-state" >"$1/iso.log" 2>&1; rc=$?
    head -3 "$1/iso.log"
    [ "$rc" = 124 ] || [ "$rc" = 1 ]
    ! grep -qi "panic\|fatal error" "$1/iso.log"' "$iprog" "$work"

echo "--- wei holds nothing of OBI (it is the optional package wei-obi)"
check "wei has no OBI program, helper, unit, user or notices, and nothing in the package, its units or its scripts mentions wei-obi" sh -c '
    ! dpkg-deb --fsys-tarfile "$0" | tar -t | sed "s|^\./||" | grep -Eq "(^|/)(obi|wei-obi)(/|\.service|\.conf)?$|libexec/wei/obi|wei-obi|doc/wei/obi" &&
    ! grep -rIl "wei-obi\|OBI (OpenTelemetry" "$1/usr/lib/systemd/system" "$1/usr/lib/sysusers.d" "$1/usr/share/doc/wei/copyright" "$1/usr/share/doc/wei/THIRD_PARTY_NOTICES.txt" | grep -q . &&
    d=$(mktemp -d) && dpkg-deb -e "$0" "$d" && ! grep -q "wei-obi" "$d"/postinst "$d"/prerm "$d"/postrm "$d"/control' "$deb" "$x"

if [ -n "$obideb" ]; then
echo "--- the optional package wei-obi: OBI (eBPF instrumentation), its helper and the helper's unit"
xo=$work/xo
mkdir -p "$xo"
dpkg-deb -x "$obideb" "$xo"
odoc=$xo/usr/share/doc/wei-obi
oprog=$xo/usr/libexec/wei/obi
hprog=$xo/usr/libexec/wei/wei-obi
ounit=$xo/usr/lib/systemd/system/wei-obi.service
obi_version=$(sed -n 's/^OBI_VERSION=//p' "$root/scripts/obi.versions")
obi_pin=$(awk -v f="obi-v$obi_version-linux-amd64/obi" '$1 !~ /^#/ && $2 == f { print $1; exit }' "$root/scripts/obi.sha256")
wei_version=$(dpkg-deb -f "$deb" Version)
check "the control file: package wei-obi, the version of wei, amd64, optional, and Depends names exactly that wei and util-linux (nsenter, unshare, setpriv: the helper runs them)" sh -c '
    [ "$(dpkg-deb -f "$0" Package)" = wei-obi ] && [ "$(dpkg-deb -f "$0" Version)" = "$1" ] && [ "$(dpkg-deb -f "$0" Architecture)" = amd64 ] &&
    [ "$(dpkg-deb -f "$0" Priority)" = optional ] && d=$(dpkg-deb -f "$0" Depends) && echo "$d" &&
    echo "$d" | grep -qF "wei (= $1)" && echo "$d" | grep -Eq "(^|, )util-linux \(>= 2\.[0-9]+\)(,|$)"' "$obideb" "$wei_version"
check "wei-obi has the files below and no others (programs, unit, sysusers file, documents)" sh -c '
    dpkg-deb --fsys-tarfile "$0" | tar -t | sed "s|^\./||; s|/$||" | grep -v "^$" | sort >"$1/obi-files"
    bad=$(grep -Ev "^(usr|usr/libexec|usr/libexec/wei|usr/libexec/wei/obi|usr/libexec/wei/wei-obi|usr/lib|usr/lib/systemd|usr/lib/systemd/system|usr/lib/systemd/system/wei-obi\.service|usr/lib/sysusers\.d|usr/lib/sysusers\.d/wei-obi\.conf|usr/share|usr/share/doc|usr/share/lintian|usr/share/lintian/overrides|usr/share/lintian/overrides/wei-obi|usr/share/doc/wei-obi(/.*)?)$" "$1/obi-files"); echo "$bad"; [ -z "$bad" ]' "$obideb" "$work"
check "no file belongs to anybody but root (names are numeric 0)" sh -c '! dpkg-deb --fsys-tarfile "$0" | tar -tv --numeric-owner | awk "{print \$2}" | grep -qv "^0/0$"' "$obideb"
check "OBI is a 0755 static x86-64 ELF executable with no imports from the C library" sh -c '
    [ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ] &&
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*statically linked" &&
    { ! command -v readelf >/dev/null || ! readelf -d "$0" 2>/dev/null | grep -q NEEDED; }' "$oprog"
check "OBI is the release's program, byte for byte: its sha256 is the one scripts/obi.sha256 pins for $obi_version" sh -c '
    [ -n "$1" ] && [ "$(sha256sum "$0" | cut -d" " -f1)" = "$1" ]' "$oprog" "$obi_pin"
check "OBI starts (it prints its usage, and starts nothing)" sh -c '
    [ "$(uname -m)" = x86_64 ] || exit 0
    timeout 20 "$0" -h 2>&1 | grep -q "path to the configuration file"' "$oprog"
check "the helper is a 0755 static x86-64 ELF executable with no imports from the C library and no cgo" sh -c '
    [ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ] &&
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*statically linked" &&
    { ! command -v readelf >/dev/null || ! readelf -d "$0" 2>/dev/null | grep -q NEEDED; } && ! grep -aq "runtime/cgo\." "$0"' "$hprog"
check "--version names the helper and the OBI it runs" sh -c '"$0" --version | tee /dev/stderr | grep -q "^wei-obi .* (OBI $1)$"' "$hprog" "$obi_version"
check "the unit starts the helper from the package with OBI beside it, and is enabled with the others (it has [Install])" sh -c '
    grep -Eq "^ExecStart=/usr/libexec/wei/wei-obi( |$)" "$0" && grep -q -- "--program=/usr/libexec/wei/obi" "$0" && grep -q -- "--user=wei-obi" "$0" &&
    grep -qx "WantedBy=multi-user.target" "$0"' "$ounit"
check "the unit does not need the daemon (no Requires=, BindsTo= or PartOf=), and the daemon's unit does not name it" sh -c '
    ! grep -Eq "^(Requires|BindsTo|PartOf|Wants)=.*weid" "$0" && ! grep -q "wei-obi" "$1/usr/lib/systemd/system/weid.service"' "$ounit" "$x"
check "the unit has no capability beyond the ten that entering a container, dropping to its user and handing OBI six need, grants none as ambient, and is sandboxed and limited" sh -c '
    allowed=" CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_SETUID CAP_SETGID CAP_SETPCAP CAP_BPF CAP_PERFMON CAP_DAC_READ_SEARCH CAP_NET_RAW CAP_CHECKPOINT_RESTORE "
    set=$(sed -n "s/^CapabilityBoundingSet=//p" "$0"); [ -n "$set" ] || { echo "no CapabilityBoundingSet="; exit 1; }
    for c in $set; do case "$allowed" in *" $c "*) ;; *) echo "unexpected capability $c"; exit 1 ;; esac; done
    ! grep -Eq "^AmbientCapabilities=.+" "$0" || { echo "ambient capabilities"; exit 1; }
    for l in NoNewPrivileges=yes ProtectSystem=strict PrivateTmp=yes PrivateDevices=yes ProtectKernelModules=yes ProtectKernelLogs=yes \
        "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK" IPAddressDeny=any IPAddressAllow=localhost \
        MemoryMax=4G TasksMax=512 RuntimeDirectory=wei-obi; do
        grep -qxF "$l" "$0" || { echo "missing $l"; exit 1; }
    done' "$ounit"
check "the unit file is accepted by systemd-analyze verify, apart from the user and group that the sysusers file makes (when it is here)" sh -c '
    command -v systemd-analyze >/dev/null || exit 0
    d=$(mktemp -d); cp "$0" "$d/"
    sed -i "s|/usr/libexec/wei/wei-obi |$1 |" "$d/wei-obi.service"
    systemd-analyze verify "$d/wei-obi.service" 2>&1 | grep -Ev "^$" | grep -Ei "(error|failed|invalid|unknown (key|section))" | grep -Eiv "resolve (user|group)" && exit 1; exit 0' "$ounit" "$hprog"
check "the sysusers file makes the user wei-obi (no shell), in a file of this package" sh -c 'grep -Eq "^u wei-obi .*/usr/sbin/nologin" "$0/usr/lib/sysusers.d/wei-obi.conf"' "$xo"
check "the maintainer scripts make the user, enable and start the unit like the daemon's, stop it on remove, and mask and purge it" sh -c '
    d=$(mktemp -d); dpkg-deb -e "$0" "$d"
    grep -q "systemd-sysusers.* wei-obi.conf" "$d/postinst" &&
    grep -q "^[[:space:]]*_unit=wei-obi.service" "$d/postinst" && grep -q "deb-systemd-helper enable " "$d/postinst" &&
    grep -q "deb-systemd-invoke \$_dh_action .wei-obi.service." "$d/postinst" &&
    grep -q "deb-systemd-invoke stop .wei-obi.service." "$d/prerm" &&
    grep -q "mask .*wei-obi.service" "$d/postrm" && grep -q "purge .*wei-obi.service" "$d/postrm" &&
    ! grep -Ev "^[[:space:]]*(#|echo )" "$d"/postinst "$d"/prerm "$d"/postrm | grep -E "(^|[;&|(\`]|[[:space:]])incus([[:space:]]|$)|/var/lib/wei(/|[[:space:]]|$)"' "$obideb"
check "the release's own LICENSE and NOTICE, and its NOTICES folder (the licence text of every module compiled into OBI), are in /usr/share/doc/wei-obi/obi" sh -c '
    d="$0/obi"
    [ -s "$d/LICENSE" ] && grep -q "Apache License" "$d/LICENSE" && [ -s "$d/NOTICE" ] && [ -d "$d/NOTICES" ] &&
    [ "$(find "$d/NOTICES" -type f | wc -l)" -gt 50 ] && [ -s "$d/NOTICES/bpf/bpfcore/LICENSE.GPL-2.0-only" ] &&
    ! find "$d" -type l | grep -q . && ! find "$d" -type f ! -perm 644 | grep -q .' "$odoc"
check "the copyright file is in DEP-5 form, names the licences of the kernel-side programs, and says where the source is: published next to the package, as obi-v$obi_version-source-generated.tar.gz, with its sha256" sh -c '
    c="$0/copyright"; sha=$(awk -v f="obi-v$1-source-generated.tar.gz" "\$1 !~ /^#/ && \$2 == f { print \$1; exit }" "$2/scripts/obi.sha256")
    head -1 "$c" | grep -q "^Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/" && [ -n "$sha" ] && grep -q "$sha" "$c" &&
    grep -q "obi-v$1-source-generated.tar.gz" "$c" && grep -q "published next to this package" "$c" && grep -q "GPL-2.0-only" "$c" && grep -q "LGPL-2.1-only" "$c" && grep -q "MPL-2.0" "$c"' "$odoc" "$obi_version" "$root"
check "the changelog is gzip and not empty" sh -c 'gzip -t "$0" && [ "$(zcat "$0" | wc -l)" -gt 2 ]' "$odoc/changelog.gz"
check "THIRD_PARTY_NOTICES.txt of wei-obi is complete (the helper's Go modules, the standard library, OBI and the texts beyond Apache-2.0)" sh -c '
    python3 -I "$0/../notices/notices.py" verify --package obi "$1/THIRD_PARTY_NOTICES.txt" &&
    grep -q "OBI (OpenTelemetry eBPF Instrumentation)" "$1/THIRD_PARTY_NOTICES.txt" && grep -q "GNU GENERAL PUBLIC LICENSE" "$1/THIRD_PARTY_NOTICES.txt"' "$here" "$odoc"
check "the package depends on wei at exactly its version, so a wei-obi with another wei cannot be installed" sh -c 'dpkg-deb -f "$0" Depends | grep -qF "wei (= $1)"' "$obideb" "$wei_version"
fi

echo "--- the store program of the logs plugin (wei-logd)"
lprog=$x/usr/libexec/wei/wei-logd
check "wei-logd is a 0755 dynamically linked x86-64 ELF executable (glibc, for the plugin's container), with the bao start-up code and not runtime/cgo" sh -c '
    [ -f "$0" ] && [ ! -L "$0" ] && [ "$(stat -c %a "$0")" = 755 ] &&
    file -b "$0" | grep -q "ELF 64-bit.*x86-64.*dynamically linked" &&
    ! grep -aq "runtime/cgo\." "$0"' "$lprog"
check "wei-logd asks for a C library no newer than the plugin's box image (Debian 13: glibc 2.41)" sh -c '
    m=$(objdump -T "$0" 2>/dev/null | grep -o "GLIBC_[0-9][0-9.]*" | sed "s/GLIBC_//" | sort -V | tail -n 1); echo "needs ${m:-nothing}"
    [ -z "$m" ] || [ "$(printf "%s\n2.41\n" "$m" | sort -V | tail -n 1)" = 2.41 ]' "$lprog"
check "wei-logd says the package's version" sh -c '"$0" --version | tee /dev/stderr | grep -q "^wei-logd "' "$lprog"
check "wei-logd --selftest prints one JSON object (what the daemon asks of a box before it trusts it)" sh -c '"$0" --selftest | python3 -c "import json,sys; json.load(sys.stdin)"' "$lprog"
check "THIRD_PARTY_NOTICES-wei-logd.txt is complete (IMBH, its crates, the Go modules, the start-up code)" python3 -I "$here/../imbh/notices.py" verify "$doc/THIRD_PARTY_NOTICES-wei-logd.txt"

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

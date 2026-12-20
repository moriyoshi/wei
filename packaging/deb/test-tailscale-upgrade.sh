#!/bin/bash
# The upgrade from the separate package of the name before wei. A Debian 13 container that runs systemd has the old package
# incus-provision-tailscale (a build of the time when it was a package of its own, under the old names, with a stand-in of the daemon's package at its
# version, the way the unit was enabled and used: tailscale.env edited, a key file, state of devices, the service enabled and running),
# and the new wei (the whole package, with the program in it) is installed over it: it replaces the old one, and its postinst
# moves the settings and the state to the new names (weid migrate). It checks what dpkg does with the
# files, the settings file, the state, the user and the enabled state; that nothing starts the program while the feature is off; that
# the unit works as the daemon uses it (with the narrow socket there, with and without a host-wide key, in its sandbox, line by line);
# and what remove and purge keep and delete.
#
# Nothing reaches the Tailscale network: the container has no network (--network=none after the image is built), and no machine is
# chosen, so the program has no device to make. The daemon is not run (it needs Incus): a stand-in listens on the narrow socket's path.
#
# Usage: packaging/deb/test-tailscale-upgrade.sh OLD-TAILSCALE.deb NEW.deb
#   OLD-TAILSCALE: the separate package (incus-provision-tailscale; it Depends on incus-provision at its own version: a
#   stand-in of that version is made). NEW: the wei package under test (`make deb`). Their versions may be equal: the new
#   package replaces the old by name.
#
# Needs podman (rootless is fine: --privileged --systemd=always, as the end-to-end environment does), and a network
# (apt installs systemd into the image, once). Run it under `flock build/heavy.lock` when others use the environment.
# The container (wei-test-tsupgrade, or $CONTAINER) and the image go away when the script ends; the script
# refuses to start when a container of that name exists, so it never touches one it did not make.
# Environment: CONTAINER, BASE_IMAGE.
set -u

[ $# -eq 2 ] || { echo "usage: $0 OLD.deb NEW.deb" >&2; exit 2; }
old=$(readlink -f -- "$1")
new=$(readlink -f -- "$2")
[ -f "$old" ] && [ -f "$new" ] || { echo "test-tailscale-upgrade.sh: a .deb is missing" >&2; exit 2; }
command -v podman >/dev/null 2>&1 || { echo "test-tailscale-upgrade.sh: podman is required" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-tailscale-test.XXXXXX")
c=${CONTAINER:-wei-test-tsupgrade}
img=localhost/wei-test-tsupgrade:$$
podman container exists "$c" 2>/dev/null && { echo "test-tailscale-upgrade.sh: a container named $c exists; not touching it" >&2; rm -rf -- "$work"; exit 1; }
cleanup() { podman rm -f "$c" >/dev/null 2>&1; podman rmi "$img" >/dev/null 2>&1; rm -rf -- "$work"; }
trap cleanup EXIT INT TERM

cat >"$work/Containerfile" <<CF
FROM ${BASE_IMAGE:-docker.io/library/debian:trixie}
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -q -y --no-install-recommends systemd systemd-sysv dbus procps util-linux passwd >/dev/null && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
CF
podman build -q -t "$img" -f "$work/Containerfile" "$work" >/dev/null || { echo "test-tailscale-upgrade.sh: could not build the image (a network is needed)" >&2; exit 1; }
podman run -d --rm --name "$c" --network=none --privileged --systemd=always --hostname tailscale-test \
    -v "$old:/test/old-ts.deb:ro" -v "$new:/test/new.deb:ro" "$img" /sbin/init >/dev/null ||
    { echo "test-tailscale-upgrade.sh: podman run failed" >&2; exit 1; }
state=
for _ in $(seq 1 120); do
    state=$(podman exec "$c" systemctl is-system-running 2>/dev/null || true)
    case $state in running | degraded) break ;; esac
    sleep 1
done
case $state in running | degraded) ;; *) echo "test-tailscale-upgrade.sh: systemd did not come up in the container ($state)" >&2; exit 1 ;; esac

podman exec -i "$c" bash -s <<'INNER'
failures=0
n=0
check() { # check "what" command...
    desc=$1; shift
    n=$((n + 1))
    if "$@" >/tmp/check.out 2>&1; then
        echo "ok   $desc"
    else
        echo "FAIL $desc"
        sed 's/^/       /' /tmp/check.out | head -25
        failures=$((failures + 1))
    fi
}
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
export DEBIAN_FRONTEND=noninteractive
rm -f /usr/sbin/policy-rc.d
apt() { apt-get -q -y "$@" >/tmp/apt.out 2>&1 || { cat /tmp/apt.out; return 1; }; }
U=wei-tailscale.service
OLDU=incus-provision-tailscale.service
active() { [ "$(systemctl is-active "$U")" = active ]; }

oldver=$(dpkg-deb -f /test/old-ts.deb Version)
newver=$(dpkg-deb -f /test/new.deb Version)
check "the new package replaces and conflicts with the old one, and has the program" sh -c '
    dpkg-deb -f /test/new.deb Replaces | grep -qF "incus-provision-tailscale" &&
    dpkg-deb -f /test/new.deb Conflicts | grep -qF "incus-provision-tailscale" &&
    dpkg-deb --fsys-tarfile /test/new.deb | tar -t | grep -q "usr/libexec/wei/wei-tailscale$"'

mk() { # mk NAME VERSION [DEPENDS]
    d=$(mktemp -d); mkdir -p "$d/DEBIAN"
    printf 'Package: %s\nVersion: %s\nArchitecture: all\nMaintainer: test <test@localhost.invalid>\nDescription: stand-in\n%s' "$1" "$2" "${3:+Depends: $3
}" >"$d/DEBIAN/control"
    dpkg-deb --build "$d" "/tmp/$1_$2.deb" >/dev/null
}
mk incus-provision "$oldver"; mk incus 99:0
printf 'path-include=/usr/share/doc/wei*/*\n' >/etc/dpkg/dpkg.cfg.d/zz-test

echo "--- the old package, used the way it was: settings edited, a key, devices' state, enabled and running"
apt install /tmp/incus-provision_$oldver.deb /test/old-ts.deb
check "the old package is installed" sh -c '[ "$(dpkg-query -W -f "\${Version}" incus-provision-tailscale)" = "'"$oldver"'" ]'
mkdir -p /run/incus-provision
cat >/tmp/sock.pl <<'PL'
use IO::Socket::UNIX; use Socket;
my $p = $ENV{SOCK}; unlink $p;
my $s = IO::Socket::UNIX->new(Local => $p, Listen => 5) or die; chmod 0660, $p;
system("chgrp $ENV{GRP} $p"); sleep 100000;
PL
SOCK=/run/incus-provision/narrow.sock GRP=incus-provision-tailscale perl /tmp/sock.pl &
sleep 1
echo "# edited by the administrator" >>/etc/incus-provision/tailscale.env
umask 077; echo "tskey-auth-not-a-real-key" >/etc/incus-provision/tailscale.authkey; umask 022
check "enable --now, as the old instructions said" sh -c 'systemctl enable --now '$OLDU' && sleep 2 && systemctl is-active '$OLDU
check "the old service is enabled" sh -c 'systemctl is-enabled '$OLDU
mkdir -p /var/lib/incus-provision-tailscale/web-shop.id1 && echo keys >/var/lib/incus-provision-tailscale/web-shop.id1/tailscaled.state
chown -R incus-provision-tailscale: /var/lib/incus-provision-tailscale

echo "--- upgrade: install the new wei over it"
apt install /test/new.deb /tmp/incus_99:0.deb 2>/dev/null || apt install /test/new.deb /tmp/incus_99:0.deb
sleep 2
check "the new package is installed at $newver" sh -c '[ "$(dpkg-query -W -f "\${Version}" wei)" = "'"$newver"'" ]'
uid=$(id -u wei-tailscale)
check "the old package is gone (apt removed what the new one conflicts with)" sh -c '! dpkg-query -W -f "\${Status}" incus-provision-tailscale 2>/dev/null | grep -q "install ok installed"'
echo "       dpkg status of the old package: $(dpkg-query -W -f '${Status}' incus-provision-tailscale 2>&1 | head -1)"
check "the program is there, and belongs to the new package" sh -c '[ "$(dpkg -S /usr/libexec/wei/wei-tailscale | cut -d: -f1)" = wei ]'
check "the units belong to the new package" sh -c 'dpkg -S /usr/lib/systemd/system/wei-tailscale.service /usr/lib/systemd/system/wei-tailscale.path /usr/lib/systemd/system/wei-tailscale-reload.service | cut -d: -f1 | sort -u | grep -qx wei && [ "$(dpkg -S /usr/lib/systemd/system/wei-tailscale.service | cut -d: -f1)" = wei ]'
check "the settings file is the new package's conffile and the administrator's edit is kept" sh -c 'grep -q "^# edited by the administrator" /etc/wei/tailscale.env && dpkg-query -W -f "\${Conffiles}" wei | grep -q "/etc/wei/tailscale.env"'
check "the state of the devices moved to the new folder, with its files" sh -c '[ "$(cat /var/lib/wei-tailscale/web-shop.id1/tailscaled.state)" = keys ] && [ ! -e /var/lib/incus-provision-tailscale ]'
check "the new user and group exist, and the old user is not removed" sh -c 'getent passwd wei-tailscale && getent group wei-tailscale && getent passwd incus-provision-tailscale'
check "the person's key file moved with its content, and tailscale.env is the one that was edited" sh -c 'grep -qx tskey-auth-not-a-real-key /etc/wei/tailscale.authkey && [ ! -e /etc/incus-provision/tailscale.authkey ]'
check "the old enabling is taken away: neither unit is enabled, no link in any target" sh -c '! systemctl is-enabled '$OLDU' 2>/dev/null | grep -qx enabled && ! systemctl is-enabled '$U' 2>/dev/null | grep -qx enabled && ! ls /etc/systemd/system/*.wants/*tailscale.* 2>/dev/null | grep -q .'
echo "       service after the upgrade: $(systemctl is-active $U)"

echo "--- the feature is off (no narrow socket): nothing starts the program"
pkill -f /tmp/sock.pl >/dev/null 2>&1; rm -f /run/wei/narrow.sock /run/incus-provision/narrow.sock
systemctl stop $U wei-tailscale.path >/dev/null 2>&1
check "systemctl start is skipped (the unit's condition) and does not fail" sh -c 'systemctl start '$U'; ! systemctl is-active '$U' && ! systemctl is-failed '$U'; systemctl status '$U' --no-pager 2>&1 | grep -qi "ConditionPathExists"'

echo "--- turned on, as the daemon does it: the socket is there, then the units are started (no host-wide key file)"
rm -f /etc/wei/tailscale.authkey
mkdir -p /run/wei
SOCK=/run/wei/narrow.sock GRP=wei-tailscale perl /tmp/sock.pl &
sleep 1
check "start works without a key file, and the program runs as its own user" sh -c 'systemctl start wei-tailscale.path '$U' && sleep 2 && systemctl is-active '$U' && p=$(systemctl show -p MainPID --value '$U') && [ "$(ps -o uid= -p $p | tr -d " ")" = '$uid' ]'
check "it says that it has no host-wide key, and keeps running" sh -c 'journalctl -u '$U' --no-pager 2>/dev/null | grep -q "no host-wide auth key"; sleep 1; systemctl is-active '$U
check "no key file in its runtime folder" sh -c '! test -e /run/wei-tailscale/authkey'
check "the runtime folder is its own, 0700" sh -c '[ "$(stat -c "%a %U" /run/wei-tailscale)" = "700 wei-tailscale" ]'
umask 077; echo "tskey-auth-SENTINELkey-aaaaaaaa" >/etc/wei/tailscale.authkey; umask 022
check "a new key file restarts the service (the path unit) and is copied for the program, mode 0400, its own" sh -c '
    for _ in $(seq 1 50); do p=$(systemctl show -p MainPID --value '$U'); [ -n "$p" ] && [ "$p" != 0 ] && [ -e /run/wei-tailscale/authkey ] && break; sleep 0.2; done
    [ "$(stat -c "%a %U" /run/wei-tailscale/authkey)" = "400 wei-tailscale" ] && systemctl is-active '$U
check "the key is not an argument or a variable of the program" sh -c 'p=$(systemctl show -p MainPID --value '$U'); ! tr "\0" "\n" </proc/$p/cmdline | grep -q SENTINEL && ! tr "\0" "\n" </proc/$p/environ 2>/dev/null | grep -q SENTINEL'
check "the program has no capability" sh -c 'p=$(systemctl show -p MainPID --value '$U'); grep -E "^Cap(Eff|Prm|Bnd)" /proc/$p/status | awk "{print \$2}" | grep -qvx 0000000000000000 && exit 1; exit 0'
check "it is under its limits (MemoryMax 2G, TasksMax 2048) and not enabled" sh -c '[ "$(systemctl show -p MemoryMax --value '$U')" = 2147483648 ] && [ "$(systemctl show -p TasksMax --value '$U')" = 2048 ] && ! systemctl is-enabled '$U' 2>/dev/null | grep -qx enabled'
check "kill -9: systemd starts it again" sh -c 'systemctl kill -s KILL '$U'; sleep 5; systemctl is-active '$U

echo "--- the sandbox, line by line (each as a transient unit in this container: what fails here is a limit of the container)"
sandbox_lines=$(grep -E '^(NoNewPrivileges|CapabilityBoundingSet|AmbientCapabilities|ProtectSystem|ProtectHome|PrivateTmp|PrivateDevices|PrivateNetwork|PrivateUsers|ProtectKernel[A-Za-z]*|ProtectControlGroups|ProtectClock|ProtectHostname|ProtectProc|ProcSubset|RestrictAddressFamilies|RestrictNamespaces|RestrictRealtime|RestrictSUIDSGID|LockPersonality|MemoryDenyWriteExecute|SystemCallArchitectures|SystemCallFilter|UMask|MemoryMax|MemoryHigh|TasksMax|LimitNOFILE|CPUWeight|IOWeight|Nice)=' /usr/lib/systemd/system/wei-tailscale.service)
echo "$sandbox_lines" | while IFS= read -r line; do
    if systemd-run -q --wait --collect -p "$line" -- /bin/true >/tmp/sr.out 2>&1; then echo "ok   works here: $line"; else echo "NOTE does NOT work in this container: $line ($(tr '\n' ' ' </tmp/sr.out | cut -c1-120))"; fi
done
check "all of them together, with the program's own user and state directory, run the program" sh -c '
    eval systemd-run -q --wait --collect -p User=wei-tailscale -p StateDirectory=wei-tailscale-probe $(echo "$0" | while IFS= read -r l; do printf "%s " "-p \"$l\""; done) -- /usr/libexec/wei/wei-tailscale --version' "$sandbox_lines"

echo "--- turned off, as the daemon does it: the units are stopped, then the socket goes"
systemctl stop $U wei-tailscale.path
check "the service is stopped, and the path unit" sh -c '! systemctl is-active '$U' && ! systemctl is-active wei-tailscale.path'
pkill -f /tmp/sock.pl; rm -f /run/wei/narrow.sock
check "the keys of the devices are still there" test -f /var/lib/wei-tailscale/web-shop.id1/tailscaled.state

echo "--- remove (keeps the keys), then purge (deletes them)"
apt remove wei
check "the program and the units are gone" sh -c '! test -e /usr/libexec/wei/wei-tailscale && ! test -e /usr/lib/systemd/system/wei-tailscale.service'
check "the keys are kept after remove, and so are the settings and the key file" sh -c 'test -f /var/lib/wei-tailscale/web-shop.id1/tailscaled.state && test -f /etc/wei/tailscale.env && test -f /etc/wei/tailscale.authkey'
apt install /test/new.deb
apt purge wei 2>&1 | tee /tmp/purge.out >/dev/null
check "purge says that it deleted the keys" sh -c 'cat /tmp/apt.out /tmp/purge.out | grep -q "DELETED the keys"'
check "the keys and the state of the devices are gone" absent /var/lib/wei-tailscale
check "the settings file is gone, the person's key file is not" sh -c '! test -e /etc/wei/tailscale.env && test -f /etc/wei/tailscale.authkey'
check "the user is not removed" getent passwd wei-tailscale
check "dpkg has forgotten the new package" sh -c '! dpkg -s wei >/dev/null 2>&1'
echo "       (the old package stays in the state rc until it is purged; its postrm deletes only the old folders, which are empty or gone)"

echo
if [ "$failures" -ne 0 ]; then
    echo "test-tailscale-upgrade.sh: $failures of $n checks failed"
    exit 1
fi
echo "test-tailscale-upgrade.sh: all $n checks passed"
INNER

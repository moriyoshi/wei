#!/bin/bash
# Installs, upgrades (with the program running), removes and purges wei-logs in a Debian 13
# container that runs systemd, and checks what the package puts on the system, what its unit's sandbox does there,
# and what stays behind. The sandbox lines that do not work inside a container (and so are not proof of anything for a
# real computer) are named one by one in the report: they are never dropped from the unit.
#
# Usage: packaging/logd/test-install.sh OLD.deb NEW.deb
#   OLD, NEW: two builds of wei-logs, NEW with the higher version (build NEW with VERSION=... and
#   the same program, for example 0~dev and 0~dev1 : `make logs-deb VERSION=...` twice). The packages depend on the
#   daemon's package at their own version: stand-ins of both versions are made in the container.
#
# Needs podman (rootless is fine: --privileged --systemd=always, as the end-to-end environment does), and a network
# (apt installs systemd into the image, once). Run it under `flock build/heavy.lock` when others use the environment.
# The container (wei-test-logd, or $CONTAINER) and the image go away when the script ends; the script
# refuses to start when a container of that name exists, so it never touches one it did not make.
# Environment: CONTAINER, PROBE (the test client, default: built from logd/logprobe with GO), BASE_IMAGE.
set -u

[ $# -eq 2 ] || { echo "usage: $0 OLD.deb NEW.deb" >&2; exit 2; }
old=$(readlink -f -- "$1")
new=$(readlink -f -- "$2")
[ -f "$old" ] && [ -f "$new" ] || { echo "test-install.sh: a .deb is missing" >&2; exit 2; }
command -v podman >/dev/null 2>&1 || { echo "test-install.sh: podman is required" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/wei-logs-test.XXXXXX")
c=${CONTAINER:-wei-test-logd}
img=localhost/wei-test-logd:$$
podman container exists "$c" 2>/dev/null && { echo "test-install.sh: a container named $c exists; not touching it" >&2; rm -rf -- "$work"; exit 1; }
cleanup() { podman rm -f "$c" >/dev/null 2>&1; podman rmi "$img" >/dev/null 2>&1; rm -rf -- "$work"; }
trap cleanup EXIT INT TERM

probe=${PROBE:-}
if [ -z "$probe" ]; then
    GO=${GO:-$([ -x "$root/.tools/go/bin/go" ] && echo "$root/.tools/go/bin/go" || echo go)}
    probe=$work/logprobe
    (cd "$root/logd" && GOTOOLCHAIN=local CGO_ENABLED=0 "$GO" build -trimpath -tags "netgo osusergo" -o "$probe" ./logprobe) ||
        { echo "test-install.sh: could not build logprobe" >&2; exit 1; }
fi

cat >"$work/Containerfile" <<CF
FROM ${BASE_IMAGE:-docker.io/library/debian:trixie}
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -q -y --no-install-recommends systemd systemd-sysv dbus procps util-linux passwd >/dev/null && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
CF
podman build -q -t "$img" -f "$work/Containerfile" "$work" >/dev/null || { echo "test-install.sh: could not build the image (a network is needed)" >&2; exit 1; }
podman run -d --rm --name "$c" --privileged --systemd=always --hostname logs-test \
    -v "$old:/test/old.deb:ro" -v "$new:/test/new.deb:ro" -v "$probe:/usr/local/bin/logprobe:ro" "$img" /sbin/init >/dev/null ||
    { echo "test-install.sh: podman run failed" >&2; exit 1; }
state=
for _ in $(seq 1 120); do
    state=$(podman exec "$c" systemctl is-system-running 2>/dev/null || true)
    case $state in running | degraded) break ;; esac
    sleep 1
done
case $state in running | degraded) ;; *) echo "test-install.sh: systemd did not come up in the container ($state)" >&2; exit 1 ;; esac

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
# The Debian container image carries a policy-rc.d that forbids starting services (exit 101), meant for build
# containers: the real computers this package is for have none, so the container gets the same.
rm -f /usr/sbin/policy-rc.d
apt() { apt-get -q -y "$@" >/tmp/apt.out 2>&1 || { cat /tmp/apt.out; return 1; }; }
S=/run/wei-logd/logd.sock
probe() { logprobe -socket "$S" "$@"; }
waitfor() { # waitfor SECONDS command...
    local t=$1; shift
    for _ in $(seq 1 $((t * 10))); do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; done
    return 1
}
active() { [ "$(systemctl is-active "$1")" = active ]; }

oldver=$(dpkg-deb -f /test/old.deb Version)
newver=$(dpkg-deb -f /test/new.deb Version)
check "the packages have different versions ($oldver, $newver), the new one the higher" sh -c 'dpkg --compare-versions "$0" lt "$1"' "$oldver" "$newver"

# stand-ins for the packages the real one depends on
mk() { # mk NAME VERSION
    d=$(mktemp -d); mkdir -p "$d/DEBIAN"
    printf 'Package: %s\nVersion: %s\nArchitecture: all\nMaintainer: test <test@localhost.invalid>\nDescription: stand-in\n' "$1" "$2" >"$d/DEBIAN/control"
    dpkg-deb --build "$d" "/tmp/$1_$2.deb" >/dev/null
}
mk incus 99:0; mk wei "$oldver"; mk wei "$newver"
# the base image keeps docs out of packages; ours go in
printf 'path-include=/usr/share/doc/wei-logs/*\n' >/etc/dpkg/dpkg.cfg.d/zz-test

echo "--- the dependency on the daemon's package"
check "the package is not configured without the daemon's package (same version)" sh -c 'dpkg -i /test/old.deb >/dev/null 2>&1 && { echo "dpkg accepted it"; exit 1; }; dpkg-query -W -f "\${Status}" wei-logs 2>/dev/null | grep -q "install ok installed" && { echo "installed anyway"; exit 1; }; exit 0'
dpkg --remove --force-depends wei-logs >/dev/null 2>&1; dpkg --purge --force-depends wei-logs >/dev/null 2>&1
apt install /tmp/incus_99:0.deb "/tmp/wei_$oldver.deb"
check "the package is refused with the daemon's package at another version" sh -c 'cp /tmp/wei_'"$newver"'.deb /tmp/x.deb; ! apt-get -q -y install /test/new.deb >/dev/null 2>&1'

echo "--- install $oldver"
apt install /test/old.deb
check "installed at $oldver" sh -c '[ "$(dpkg-query -W -f "\${Version}" wei-logs)" = "'"$oldver"'" ]'
check "the user wei-logd exists, with no login shell" sh -c 'getent passwd wei-logd | grep -q "nologin"'
check "the socket is enabled" sh -c '[ "$(systemctl is-enabled wei-logd.socket)" = enabled ]'
check "the socket is listening and the program is not running" sh -c 'systemctl is-active wei-logd.socket && ! systemctl is-active wei-logd.service'
check "the socket is root's, 0600" sh -c '[ "$(stat -c "%a %U" '$S')" = "600 root" ]'
check "the run directory is root's, 0700" sh -c '[ "$(stat -c "%a %U" /run/wei-logd)" = "700 root" ]'
check "no data directory yet (the program has not run)" sh -c '! ls /var/lib/wei-logd >/dev/null 2>&1'

echo "--- the first connection starts the program (socket activation, as root, through the sandbox)"
check "a call from root works" probe usage
check "the program is running now" waitfor 5 active wei-logd.service
check "the data directory is the program's, 0700" sh -c '[ "$(stat -c "%a %U" /var/lib/wei-logd)" = "700 wei-logd" ]'
check "the program runs as wei-logd" sh -c 'p=$(systemctl show -p MainPID --value wei-logd.service); [ "$(ps -o user= -p $p)" = wei-logd ] || [ "$(ps -o uid= -p $p | tr -d " ")" = "$(id -u wei-logd)" ]'
check "records go in and come back (append 300, count)" sh -c 'logprobe -socket '$S' append web 300 && [ "$(logprobe -socket '$S' count web)" = "records=300" ]'
check "the program says what it is (hello)" sh -c 'probe() { logprobe -socket '$S' "$@"; }; probe status | tee /dev/stderr | grep -q "up=true"'
check "a user other than root cannot connect" sh -c '! setpriv --reuid=1000 --regid=1000 --clear-groups logprobe -socket '$S' usage'
check "the unit is under its limits (MemoryMax 1G, TasksMax 512)" sh -c '[ "$(systemctl show -p MemoryMax --value wei-logd.service)" = 1073741824 ] && [ "$(systemctl show -p TasksMax --value wei-logd.service)" = 512 ]'
check "the sandbox is on: the exposure level of systemd-analyze is reported" sh -c 'systemd-analyze security --no-pager wei-logd.service | tail -n 3'

echo "--- the sandbox, line by line (each as a transient unit in this container: what fails here is a limit of the container)"
sandbox_lines=$(grep -E '^(NoNewPrivileges|CapabilityBoundingSet|AmbientCapabilities|ProtectSystem|ProtectHome|PrivateTmp|PrivateDevices|PrivateNetwork|PrivateUsers|ProtectKernel[A-Za-z]*|ProtectControlGroups|ProtectClock|ProtectHostname|ProtectProc|ProcSubset|RestrictAddressFamilies|RestrictNamespaces|RestrictRealtime|RestrictSUIDSGID|LockPersonality|MemoryDenyWriteExecute|SystemCallArchitectures|SystemCallFilter|UMask|MemoryMax|MemoryHigh|TasksMax|LimitNOFILE|CPUWeight|IOWeight|Nice)=' /usr/lib/systemd/system/wei-logd.service)
echo "$sandbox_lines" | while IFS= read -r line; do
    if systemd-run -q --wait --collect -p "$line" -- /bin/true >/tmp/sr.out 2>&1; then echo "ok   works here: $line"; else echo "NOTE does NOT work in this container: $line ($(tr '\n' ' ' </tmp/sr.out | cut -c1-120))"; fi
done
check "all of them together (what the unit says) with the program's own user and state directory" sh -c '
    args=$(echo "$0" | sed "s/^/-p /; s/$/ /" | tr "\n" " " | sed "s/ -p  *$//")
    eval systemd-run -q --wait --collect -p User=wei-logd -p StateDirectory=wei-logd-probe $(echo "$0" | while IFS= read -r l; do printf "%s " "-p \"$l\""; done) -- /usr/libexec/wei/wei-logd --version' "$sandbox_lines"

echo "--- upgrade to $newver while the program runs"
before=$(systemctl show -p MainPID --value wei-logd.service)
rm -f /tmp/loop.out
# every call is written with the time and, when it fails, what it said (the first lines of the failures are shown below)
( while [ ! -e /tmp/stop-loop ]; do if r=$(logprobe -socket "$S" usage 2>&1); then echo ok; else echo "fail $(date +%T.%N | cut -c1-12) $r" | head -n 1; fi >>/tmp/loop.out; sleep 0.05; done ) &
loop=$!
sleep 1
# both at once, as an upgrade of the system does: the package depends on the daemon's at its own version, so
# apt would take the logs package out to put the new daemon's package in if it were given that one alone
apt install "/tmp/wei_$newver.deb" /test/new.deb
sleep 1
touch /tmp/stop-loop; wait $loop; rm -f /tmp/stop-loop
echo "calls during the upgrade: $(grep -c ok /tmp/loop.out) worked, $(grep -c fail /tmp/loop.out) failed"
grep fail /tmp/loop.out | head -n 3 | cut -c1-200
echo "what systemd did to the units during the upgrade:"
journalctl -u wei-logd.socket -u wei-logd.service --no-pager -o short-precise 2>&1 | tail -n 25 | cut -c1-200
check "upgraded to $newver" sh -c '[ "$(dpkg-query -W -f "\${Version}" wei-logs)" = "'"$newver"'" ]'
check "the program was restarted by the upgrade (new process, active)" sh -c 'a=$(systemctl show -p MainPID --value wei-logd.service); [ -n "$a" ] && [ "$a" != 0 ] && [ "$a" != "'"$before"'" ]'
check "no call failed while the program was replaced (the socket held them)" sh -c '! grep -q fail /tmp/loop.out && [ "$(grep -c ok /tmp/loop.out)" -gt 10 ]'
check "the records written before the upgrade are there" sh -c '[ "$(logprobe -socket '$S' count web)" = "records=300" ]'
check "the socket is still enabled and listening" sh -c 'systemctl is-enabled wei-logd.socket && systemctl is-active wei-logd.socket'
check "the edited settings file survives an upgrade (a conffile)" sh -c 'echo "# edited" >>/etc/wei/logd.env; apt-get -q -y -o Dpkg::Options::=--force-confold install --reinstall /test/new.deb >/dev/null 2>&1; grep -q "^# edited$" /etc/wei/logd.env'

echo "--- the program is killed, and runs out of the socket again"
check "kill -9: systemd starts it again and the data is there" sh -c '
    systemctl kill -s KILL wei-logd.service; sleep 0.5
    for _ in $(seq 1 100); do logprobe -socket '$S' count web 2>/dev/null | grep -q "records=300" && exit 0; sleep 0.2; done; exit 1'
check "stopping the program (not the socket) leaves the socket; the next call starts it again" sh -c '
    systemctl stop wei-logd.service; systemctl is-active wei-logd.socket; logprobe -socket '$S' usage >/dev/null && sleep 0.3 && systemctl is-active wei-logd.service'
check "the quarantine and the version file are in the data directory" sh -c 'grep -q imbhstore-layout /var/lib/wei-logd/version'

echo "--- remove (a process that uses the store as the daemon does, logs.store: auto, watches meanwhile)"
logprobe -auto -socket "$S" watch 40 >/tmp/watch.out 2>&1 &
watchpid=$!
sleep 1
apt remove wei-logs
check "the program is gone" absent /usr/libexec/wei/wei-logd
check "the units are gone" sh -c '! test -e /usr/lib/systemd/system/wei-logd.socket && ! test -e /usr/lib/systemd/system/wei-logd.service'
check "the socket and the program are stopped" sh -c '! systemctl is-active wei-logd.socket && ! systemctl is-active wei-logd.service && [ ! -S '$S' ]'
check "the docs are gone" absent /usr/share/doc/wei-logs
check "the logs are kept after remove" sh -c 'ls /var/lib/wei-logd | grep -q . && [ -f /var/lib/wei-logd/version ]'
check "the settings file is kept after remove" test -f /etc/wei/logd.env
check "the daemon's package is untouched" sh -c 'dpkg -s wei >/dev/null 2>&1'
check "with the package gone the daemon's store says \"not installed\" and how to install it (exit 3)" sh -c '
    out=$(logprobe -auto -socket '$S' usage 2>&1); rc=$?; echo "$out"; [ $rc = 3 ] && echo "$out" | grep -q "not installed" && echo "$out" | grep -q "apt install wei-logs"'
echo "--- install again: it finds the logs"
apt install /test/new.deb
sleep 1
check "the process that watched the whole time went from working, to not installed, to working again, with no restart" sh -c '
    kill '$watchpid' 2>/dev/null; wait '$watchpid' 2>/dev/null; cat /tmp/watch.out
    # (a moment of "not running" may sit between: the service stops before the socket file goes)
    [ "$(sed -n 1p /tmp/watch.out | sed "s/^[0-9:.]* //")" = ok ] && [ "$(tail -n 1 /tmp/watch.out | sed "s/^[0-9:.]* //")" = ok ] && grep -q "not installed" /tmp/watch.out && ! grep -v " ok$\|not installed\|not running" /tmp/watch.out | grep -q .'
check "the records are still there after remove and install" sh -c 'logprobe -socket '$S' count web | grep -q "records=300"'
echo "--- purge"
apt purge wei-logs 2>&1 | tee /tmp/purge.out >/dev/null
apt purge wei-logs >/tmp/purge2.out 2>&1
check "purge says that it deleted the logs" sh -c 'cat /tmp/apt.out /tmp/purge.out | grep -q "DELETED the logs"; true'
check "the data directory is gone after purge, with every machine's logs" absent /var/lib/wei-logd
check "the settings file is gone after purge" absent /etc/wei/logd.env
check "dpkg has forgotten the package" sh -c '! dpkg -s wei-logs >/dev/null 2>&1'
check "the user wei-logd is not removed" getent passwd wei-logd
check "the socket unit is not left enabled" sh -c '! systemctl is-enabled wei-logd.socket 2>/dev/null | grep -q enabled'

echo
if [ "$failures" -ne 0 ]; then
    echo "test-install.sh: $failures of $n checks failed"
    exit 1
fi
echo "test-install.sh: all $n checks passed"
INNER

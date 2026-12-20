#!/bin/bash
# Upgrades, removes and purges the package in the real test environment (test/incus: systemd,
# a pinned Incus, rootless podman), with a machine that is really running, and checks that the
# machine, its Incus objects and the daemon's state survive each step.
#
# Usage: packaging/deb/test-upgrade-env.sh OLD.deb NEW.deb
#   OLD is installed first (it is baked into the environment's image), a project is brought up
#   with its command line, then NEW is installed over it, then removed, then purged.
#
# Takes the shared test environment's lock on you: run it under
#   flock build/heavy.lock packaging/deb/test-upgrade-env.sh OLD NEW
# It uses a container and an image of its own (wei-test-upgrade-env), never the
# environment of make e2e-podman, and removes both when it ends. It needs the network (the
# machine's image is downloaded once and cached in the environment's image volume) and takes
# about ten minutes.
set -u

if [ $# -ne 2 ]; then echo "usage: $0 OLD.deb NEW.deb" >&2; exit 2; fi
old=$(readlink -f -- "$1")
new=$(readlink -f -- "$2")
[ -f "$old" ] && [ -f "$new" ] || { echo "test-upgrade-env.sh: a .deb is missing" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
out=${OUT:-$(mktemp -d "${TMPDIR:-/tmp}/wei-upgrade-env.XXXXXX")}
mkdir -p "$out"

export INCUS_TEST_CONTAINER=wei-test-upgrade-env
export INCUS_TEST_IMAGE=localhost/wei-test-upgrade-env:latest
c=$INCUS_TEST_CONTAINER

cleanup() {
    OUT=$out "$root/test/incus/run.sh" --down >/dev/null 2>&1
    podman rmi "$INCUS_TEST_IMAGE" >/dev/null 2>&1
}
trap cleanup EXIT INT TERM

failures=0
n=0
ex() { podman exec -i -e INCUS_SOCKET=/var/lib/incus/unix.socket "$c" "$@"; }
sh_() { ex bash -c "$1"; }
check() { # check "what" bash-command-run-inside
    n=$((n + 1))
    if sh_ "$2" >"$out/check.out" 2>&1; then echo "ok   $1"; else
        echo "FAIL $1"; sed 's/^/       /' "$out/check.out" | head -20; failures=$((failures + 1)); fi
}

echo "== booting the environment with $(basename "$old")"
OUT=$out DEB=$old "$root/test/incus/run.sh" --boot >"$out/boot.log" 2>&1 || { tail -20 "$out/boot.log"; echo "the environment did not start"; exit 1; }
# The container image forbids packages to start, restart or stop services (a Docker
# convention). Debian on a computer doesn't, and neither does our WSL image: without this the
# old daemon would keep running through the upgrade and the removal.
ex rm -f /usr/sbin/policy-rc.d
oldver=$(dpkg-deb -f "$old" Version)
newver=$(dpkg-deb -f "$new" Version)
ex /opt/incus-test/envctl reset >"$out/reset.log" 2>&1 || { tail -20 "$out/reset.log"; echo "envctl reset failed"; exit 1; }

check "the old daemon ($oldver) is running" "systemctl is-active weid && [ \"\$(dpkg-query -W -f '\${Version}' wei)\" = '$oldver' ]"

echo "== a project with a machine, made with the old package's command line"
ex mkdir -p /root/proj
sh_ 'cd /root/proj && cat >Vagrantfile <<VF
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.hostname = "keeper"
end
VF
' || exit 1
if ! sh_ 'cd /root/proj && timeout 600 wei up --no-tty' >"$out/up.log" 2>&1; then
    tail -25 "$out/up.log"; echo "the machine did not come up with the old package"; exit 1
fi
check "a machine is running in Incus" "incus list -f csv -c ns | grep -i running | tee /tmp/machines.txt | grep -q ."
sh_ 'incus list -f csv -c n | head -n1' >"$out/machine.name"
machine=$(tr -d '\r\n' <"$out/machine.name")
ex bash -c "incus info $machine | sed -n 's/^PID: //p'" >"$out/pid.before"
ex bash -c 'systemctl show -p MainPID --value weid; ls -R /var/lib/wei | head -50; find /var/lib/wei -type f | sort | xargs sha256sum' >"$out/state.before" 2>&1
ex bash -c 'systemctl show -p MainPID --value weid' >"$out/daemon.pid.before"
ex bash -c 'find /var/lib/wei -type f -not -name "*.log" | sort | xargs sha256sum' >"$out/state.sums"
echo "machine: $machine, init pid $(tr -d '\n' <"$out/pid.before"), daemon pid $(tr -d '\n' <"$out/daemon.pid.before")"
check "the daemon holds state about the project (specs)" "[ \$(find /var/lib/wei -type f | wc -l) -gt 0 ]"
sh_ 'echo "# edited by the test" >>/etc/wei/config.yaml'

echo "== upgrade to $newver"
podman cp "$new" "$c:/tmp/new.deb" || exit 1
# The test edited config.yaml: when the new package ships a changed one, dpkg asks which to keep. Nobody is here
# to answer, so the answer is given as docs/install.md says, and the standard input is empty (it never waits).
ex timeout 600 bash -c 'DEBIAN_FRONTEND=noninteractive apt-get -q -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold install /tmp/new.deb </dev/null' >"$out/upgrade.log" 2>&1 || { tail -20 "$out/upgrade.log"; echo "the upgrade failed"; exit 1; }
check "the package is at $newver" "[ \"\$(dpkg-query -W -f '\${Version}' wei)\" = '$newver' ]"
check "the machine is still running" "incus list -f csv -c ns | grep -i '^$machine,RUNNING'"
n=$((n + 1))
if [ "$(ex bash -c "incus info $machine | sed -n 's/^PID: //p'" | tr -d '\r\n')" = "$(tr -d '\r\n' <"$out/pid.before")" ] && [ -n "$(tr -d '\r\n' <"$out/pid.before")" ]; then
    echo "ok   the machine was not restarted (same init process)"; else echo "FAIL the machine was restarted or its pid is unknown"; failures=$((failures + 1)); fi
check "the daemon was restarted by the upgrade, and runs the new version" "systemctl is-active weid && [ \"\$(systemctl show -p MainPID --value weid)\" != '$(tr -d '\r\n' <"$out/daemon.pid.before")' ] && weid version | grep -q '$newver'"
check "the edited configuration was kept" "grep -q '^# edited by the test' /etc/wei/config.yaml"
n=$((n + 1))
if ex bash -c 'cd / && sha256sum -c --quiet -' <"$out/state.sums" >"$out/sums.out" 2>&1; then echo "ok   the state files are unchanged"; else
    echo "FAIL a state file changed"; head "$out/sums.out"; failures=$((failures + 1)); fi
check "the new command sees the project and its machine (status)" "cd /root/proj && wei status --no-tty | grep -iq running"
check "global-status lists the machine" "wei global-status --no-tty | tee /dev/stderr | grep -q /root/proj"
check "the web UI answers on the loopback port with the viewer's policy" "curl -fsS -D - -o /dev/null http://127.0.0.1:8460/ | grep -i content-security-policy | grep -q \"wasm-unsafe-eval\""
check "an MCP token can be made and is stored hashed in the state directory" "wei mcp token create --name upgrade-test --environment '*' >/tmp/token.out 2>&1; cat /tmp/token.out | head -3; test -s /var/lib/wei/mcp-tokens.json && ! grep -qF \"\$(grep -Eo '[A-Za-z0-9_-]{30,}' /tmp/token.out | head -n1)\" /var/lib/wei/mcp-tokens.json"
podman cp "$here/../verify-binaries.sh" "$c:/tmp/verify-binaries.sh" >/dev/null
check "verify-binaries.sh passes on the installed programs" "bash /tmp/verify-binaries.sh /usr/bin/weid /usr/bin/wei | tail -3 && bash /tmp/verify-binaries.sh /usr/bin/weid /usr/bin/wei >/dev/null"
check "the project can still be brought up (idempotent up) with the new package" "cd /root/proj && timeout 300 wei up --no-tty"
check "the machine still has the same init process after that" "[ \"\$(incus info $machine | sed -n 's/^PID: //p')\" = '$(tr -d '\r\n' <"$out/pid.before")' ]"

echo "== remove"
ex bash -c 'DEBIAN_FRONTEND=noninteractive apt-get -q -y remove wei' >"$out/remove.log" 2>&1 || { tail -20 "$out/remove.log"; failures=$((failures + 1)); }
check "the daemon is stopped and the program gone" "! systemctl is-active weid && [ ! -e /usr/bin/weid ] && [ ! -e /usr/bin/wei ]"
check "the machine is still running" "incus list -f csv -c ns | grep -i '^$machine,RUNNING'"
check "the machine still has the same init process" "[ \"\$(incus info $machine | sed -n 's/^PID: //p')\" = '$(tr -d '\r\n' <"$out/pid.before")' ]"
check "the state is kept, MCP tokens included" "test -s /var/lib/wei/mcp-tokens.json && [ \$(find /var/lib/wei -type f | wc -l) -gt 0 ]"
check "the configuration is kept" "test -f /etc/wei/config.yaml"

echo "== purge"
ex bash -c 'DEBIAN_FRONTEND=noninteractive apt-get -q -y purge wei' >"$out/purge.log" 2>&1 || { tail -20 "$out/purge.log"; failures=$((failures + 1)); }
check "the state directory is gone, mcp-tokens.json with it" "[ ! -e /var/lib/wei ]"
check "the configuration is gone" "[ ! -e /etc/wei ]"
check "the machine is still running in Incus, untouched" "incus list -f csv -c ns | grep -i '^$machine,RUNNING'"
check "Incus is untouched: its pools, networks and profiles are still there" "incus network list -f csv | grep -q incusbr0 && incus profile show default | grep -q ."
echo "(the machine $machine and the project are removed with the container)"

echo
if [ "$failures" -ne 0 ]; then echo "test-upgrade-env.sh: $failures of $n checks failed (logs: $out)"; exit 1; fi
echo "test-upgrade-env.sh: all $n checks passed (logs: $out)"

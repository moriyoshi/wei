#!/bin/bash
# The upgrade from the packages of the name before wei (incus-provision) to wei, in the real test environment
# (test/incus: systemd, a pinned Incus, rootless podman), with a machine that is really running: the machine, its Incus
# objects and the daemon's state survive; the state moves to the new names; the instance carries the new labels
# (user.wei.*) and its guest agent moves to wei-agent.
#
# Usage: packaging/deb/test-rename-env.sh OLD.deb OLD-LOGS.deb NEW.deb NEW-LOGS.deb
#   OLD is installed first (baked into the environment's image), a project is brought up with its command line, then
#   NEW and NEW-LOGS are installed over it. The OLD packages are test builds of before the rename, kept by the person who
#   has them (the repository does not hold them).
#
# Takes the shared test environment's lock on you: run it under
#   flock build/heavy.lock packaging/deb/test-rename-env.sh OLD OLD-LOGS NEW NEW-LOGS
# It uses a container and an image of its own (wei-test-rename-env) and removes both when it ends. Needs the network
# (the machine's image is downloaded once and cached in the image volume); about ten minutes.
set -u

if [ $# -ne 4 ]; then echo "usage: $0 OLD.deb OLD-LOGS.deb NEW.deb NEW-LOGS.deb" >&2; exit 2; fi
old=$(readlink -f -- "$1"); oldlogs=$(readlink -f -- "$2"); new=$(readlink -f -- "$3"); newlogs=$(readlink -f -- "$4")
for f in "$old" "$oldlogs" "$new" "$newlogs"; do [ -f "$f" ] || { echo "test-rename-env.sh: $f is missing" >&2; exit 2; }; done
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
out=${OUT:-$(mktemp -d "${TMPDIR:-/tmp}/wei-rename-env.XXXXXX")}
mkdir -p "$out"

export INCUS_TEST_CONTAINER=wei-test-rename-env
export INCUS_TEST_IMAGE=localhost/wei-test-rename-env:latest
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
check() {
    n=$((n + 1))
    if sh_ "$2" >"$out/check.out" 2>&1; then echo "ok   $1"; else
        echo "FAIL $1"; sed 's/^/       /' "$out/check.out" | head -20; failures=$((failures + 1)); fi
}

echo "== booting the environment with $(basename "$old")"
OUT=$out DEB=$old "$root/test/incus/run.sh" --boot >"$out/boot.log" 2>&1 || { tail -20 "$out/boot.log"; echo "the environment did not start"; exit 1; }
ex rm -f /usr/sbin/policy-rc.d
# The old package's own log store too (what the person had).
podman cp "$oldlogs" "$c:/tmp/old-logs.deb" || exit 1
ex bash -c 'DEBIAN_FRONTEND=noninteractive apt-get -q -y install /tmp/old-logs.deb' >"$out/old-logs.log" 2>&1 || { tail -10 "$out/old-logs.log"; echo "the old log store did not install"; exit 1; }
# envctl is written for the new names; the old environment gets the same script with the old ones.
sed -e 's#/etc/wei#/etc/incus-provision#g; s#/var/lib/wei-#/var/lib/incus-provision-#g; s#/var/lib/wei/#/var/lib/incus-provision/#g' \
    -e 's#/run/wei/#/run/incus-provision/#g; s#/wei/1\.0#/provision/1.0#g; s#weid#incus-provisiond#g' \
    "$root/test/incus/guest/envctl" >"$out/envctl.old"
podman cp "$out/envctl.old" "$c:/opt/incus-test/envctl.old" && ex chmod +x /opt/incus-test/envctl.old
ex /opt/incus-test/envctl.old reset >"$out/reset.log" 2>&1 || { tail -20 "$out/reset.log"; echo "envctl reset failed"; exit 1; }

check "the old daemon is running, under its old name" "systemctl is-active incus-provisiond && dpkg -s incus-provision | grep -q '^Status: install ok installed' && dpkg -s incus-provision-logs | grep -q 'ok installed'"

echo "== a project with a machine, made with the old package's command line"
sh_ 'mkdir -p /root/proj && cd /root/proj && cat >Vagrantfile <<VF
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.hostname = "keeper"
  config.vm.provision "shell", name: "say", run: "always", inline: "echo ran-in-the-guest-\$(cat /etc/hostname)"
end
VF
' || exit 1
if ! sh_ 'cd /root/proj && timeout 600 incus-provision up --no-tty' >"$out/up.log" 2>&1; then
    tail -25 "$out/up.log"; echo "the machine did not come up with the old package"; exit 1
fi
machine=$(sh_ 'incus list -f csv -c n | head -n1' | tr -d '\r\n')
echo "machine: $machine"
check "the machine is running in Incus" "incus list -f csv -c ns | grep -i '^$machine,RUNNING'"
check "it carries the old labels" "incus config show $machine | grep -q 'user.provision\\.'"
check "its agent is the old one (incus-provision-agent runs in it)" "incus exec $machine -- systemctl is-active incus-provision-agent"
pid=$(sh_ "incus info $machine | sed -n 's/^PID: //p'" | tr -d '\r\n')
sh_ "printf '# edited by the test\\nforward_address: 127.0.0.1\\n' >>/etc/incus-provision/config.yaml"
sh_ 'echo kept >/var/lib/incus-provision/marker-before-upgrade'

echo "== the new packages over the old"
podman cp "$new" "$c:/tmp/new.deb" || exit 1
podman cp "$newlogs" "$c:/tmp/new-logs.deb" || exit 1
ex timeout 600 bash -c 'DEBIAN_FRONTEND=noninteractive apt-get -q -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold install /tmp/new.deb /tmp/new-logs.deb </dev/null' >"$out/upgrade.log" 2>&1 || { tail -30 "$out/upgrade.log"; echo "the upgrade failed"; exit 1; }
check "wei and wei-logs are installed, the old packages are not" "dpkg -s wei | grep -q 'ok installed' && dpkg -s wei-logs | grep -q 'ok installed' && ! dpkg -s incus-provision 2>/dev/null | grep -q 'ok installed' && ! dpkg -s incus-provision-logs 2>/dev/null | grep -q 'ok installed'"
check "the old daemon is stopped and the new one runs" "! systemctl is-active incus-provisiond && systemctl is-active weid"
check "the state moved (a file of before the upgrade is in /var/lib/wei, the old folder is gone)" "test -f /var/lib/wei/marker-before-upgrade && [ ! -e /var/lib/incus-provision ]"
check "the edited settings moved" "grep -q '^forward_address: 127.0.0.1' /etc/wei/config.yaml && [ ! -e /etc/incus-provision/config.yaml ]"
check "the machine is still running, and was not restarted" "incus list -f csv -c ns | grep -i '^$machine,RUNNING' && [ \"\$(incus info $machine | sed -n 's/^PID: //p')\" = '$pid' ]"
check "the old API path says where the API is now" "curl -s --unix-socket /run/wei/api.socket -w '%{http_code}' http://x/provision/1.0/environments | grep -q '/wei/1.0'"
check "the new command sees the project and its machine" "cd /root/proj && wei status --no-tty | grep -iq running"
check "global-status lists the project" "wei global-status --no-tty | grep -q /root/proj"

echo "== the environment works with the new daemon: exec, terminal, halt and up"
check "a command runs in the machine through the daemon (provision: the old agent still answers)" "cd /root/proj && timeout 300 wei provision --no-tty 2>&1 | tee /dev/stderr | grep -q ran-in-the-guest-keeper"
check "up changes nothing and moves the agent" "cd /root/proj && timeout 300 wei up --no-tty"
agent_moved() { sh_ "incus exec $machine -- systemctl is-active wei-agent && ! incus exec $machine -- systemctl is-enabled incus-provision-agent 2>/dev/null && incus exec $machine -- test -d /var/lib/wei-agent && ! incus exec $machine -- test -e /var/lib/incus-provision-agent"; }
n=$((n + 1))
moved=no
for i in $(seq 1 60); do if agent_moved >/dev/null 2>&1; then moved=yes; break; fi; sleep 5; done
if [ $moved = yes ]; then echo "ok   the guest agent moved to wei-agent (service, state folder), the old one is gone"; else
    echo "FAIL the guest agent did not move"; sh_ "incus exec $machine -- systemctl status wei-agent incus-provision-agent --no-pager" 2>&1 | head -30; failures=$((failures + 1)); fi
check "the instance carries the new labels, and no old ones" "incus config show $machine | grep -q 'user.wei\\.' && ! incus config show $machine | grep -q 'user.provision\\.'"
check "the daemon lists the agent as current" "cd /root/proj && wei agent status --no-tty 2>&1 | tee /dev/stderr | grep -qi 'current'"
check "a command still runs after the move (the new agent answers)" "cd /root/proj && timeout 300 wei provision --no-tty 2>&1 | grep -q ran-in-the-guest-keeper"
check "halt and up work" "cd /root/proj && wei halt --no-tty && sleep 2 && ! incus list -f csv -c ns | grep -i '^$machine,RUNNING' && timeout 300 wei up --no-tty && incus list -f csv -c ns | grep -i '^$machine,RUNNING'"
check "the guest agent answers after the restart, as wei-agent" "incus exec $machine -- systemctl is-active wei-agent"
check "the log store of the new name is the one in use" "systemctl is-enabled wei-logd.socket || systemctl is-active wei-logd.socket"

echo
if [ "$failures" -ne 0 ]; then echo "test-rename-env.sh: $failures of $n checks failed (logs: $out)"; exit 1; fi
echo "test-rename-env.sh: all $n checks passed (logs: $out)"

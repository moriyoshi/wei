#!/bin/sh
# The upgrade from the packages of the name before wei (incus-provision, incus-provision-logs) to wei and wei-logs, in a
# throwaway Debian container: the new packages replace the old ones, the state and the settings move once (weid migrate),
# nothing is lost, and a second run changes nothing. A real Incus, systemd and a machine that keeps running are
# test/incus (make e2e-podman, scenario migration in e2e/).
#
# Usage: packaging/deb/test-rename.sh OLD.deb OLD-LOGS.deb NEW.deb NEW-LOGS.deb
set -eu
[ $# -eq 4 ] || { echo "usage: $0 OLD.deb OLD-LOGS.deb NEW.deb NEW-LOGS.deb" >&2; exit 2; }
for f in "$@"; do [ -f "$f" ] || { echo "test-rename.sh: $f is missing" >&2; exit 2; }; done
command -v podman >/dev/null 2>&1 || { echo "test-rename.sh: podman is required" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
name=wei-test-rename-$$
exec podman run --rm -i --name "$name" \
    -v "$(readlink -f "$1"):/test/old.deb:ro" -v "$(readlink -f "$2"):/test/old-logs.deb:ro" \
    -v "$(readlink -f "$3"):/test/new.deb:ro" -v "$(readlink -f "$4"):/test/new-logs.deb:ro" \
    "${BASE_IMAGE:-docker.io/library/debian:trixie-slim}" bash -s <<'INNER'
failures=0
check() { desc=$1; shift; if "$@" >/tmp/check.out 2>&1; then echo "ok   $desc"; else echo "FAIL $desc"; sed 's/^/       /' /tmp/check.out | head -20; failures=$((failures + 1)); fi; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
export DEBIAN_FRONTEND=noninteractive
apt() { apt-get -q -y "$@" >/tmp/apt.out 2>&1 || { cat /tmp/apt.out; return 1; }; }

mkdir -p /tmp/fake-incus/DEBIAN
printf 'Package: incus\nVersion: 99:0\nArchitecture: all\nMaintainer: t <t@localhost.invalid>\nDescription: stand-in\n' >/tmp/fake-incus/DEBIAN/control
dpkg-deb --build /tmp/fake-incus /tmp/fake-incus.deb >/dev/null
apt update
apt install /tmp/fake-incus.deb

echo "--- the old packages, with state and an edited setting"
apt install --no-install-recommends /test/old.deb /test/old-logs.deb
check "the old packages are installed" sh -c '[ "$(dpkg-query -W -f "\${Package} " incus-provision incus-provision-logs)" = "incus-provision incus-provision-logs " ]'
mkdir -p /var/lib/incus-provision/environments/lab /var/lib/incus-provision-logd/db
echo spec >/var/lib/incus-provision/environments/lab/spec.json
echo '{"tokens":[]}' >/var/lib/incus-provision/mcp-tokens.json
echo logs >/var/lib/incus-provision-logd/db/m1
printf 'web:\n  listen: 127.0.0.1:9999\nstate_dir: /var/lib/incus-provision\n' >/etc/incus-provision/config.yaml
printf 'TS_AUTHKEY_FILE=/etc/incus-provision/tailscale.authkey\n' >/etc/incus-provision/tailscale.env
echo secret >/etc/incus-provision/tailscale.authkey

echo "--- the new packages over them"
apt install --no-install-recommends /test/new.deb /test/new-logs.deb
check "wei and wei-logs are installed" sh -c 'dpkg -s wei | grep -q "ok installed" && dpkg -s wei-logs | grep -q "ok installed"'
check "the old packages are gone (removed, their settings no longer listed)" sh -c '! dpkg -s incus-provision 2>/dev/null | grep -q "ok installed" && ! dpkg -s incus-provision-logs 2>/dev/null | grep -q "ok installed"'
check "the old commands are gone" sh -c '! command -v incus-provision && ! command -v incus-provisiond'
check "the new commands are there" sh -c 'command -v wei && command -v weid'
check "the spec moved to /var/lib/wei" grep -qx spec /var/lib/wei/environments/lab/spec.json
check "the MCP tokens moved" test -f /var/lib/wei/mcp-tokens.json
check "the logs moved to /var/lib/wei-logd" grep -qx logs /var/lib/wei-logd/db/m1
check "the old state folders are gone" sh -c '[ ! -d /var/lib/incus-provision ] && [ ! -d /var/lib/incus-provision-logd ]'
check "the edited settings were carried over, with the old paths rewritten" sh -c 'grep -q 9999 /etc/wei/config.yaml && grep -q "/var/lib/wei" /etc/wei/config.yaml && ! grep -q incus-provision /etc/wei/config.yaml'
check "tailscale.env and the key moved, naming the new folder" sh -c 'grep -q "/etc/wei/tailscale.authkey" /etc/wei/tailscale.env && grep -qx secret /etc/wei/tailscale.authkey'
check "the old settings folder is gone" absent /etc/incus-provision/config.yaml
check "the unit is the new one" sh -c 'test -f /usr/lib/systemd/system/weid.service && ! test -f /usr/lib/systemd/system/incus-provisiond.service'

echo "--- a second run of the migration changes nothing"
before=$(find /var/lib/wei /var/lib/wei-logd /etc/wei -type f | sort | xargs md5sum | md5sum)
check "weid migrate succeeds" weid migrate
after=$(find /var/lib/wei /var/lib/wei-logd /etc/wei -type f | sort | xargs md5sum | md5sum)
check "and nothing changed" [ "$before" = "$after" ]

echo "--- purging the old record deletes nothing of the new state"
apt purge incus-provision incus-provision-logs || true
check "the new state is there" sh -c 'test -f /var/lib/wei/mcp-tokens.json && test -f /var/lib/wei-logd/db/m1 && grep -q 9999 /etc/wei/config.yaml'
check "wei is still installed" sh -c 'dpkg -s wei | grep -q "ok installed"'

echo "--- both state folders hold data: nothing is moved, and the daemon refuses"
apt purge wei wei-logs || true
mkdir -p /var/lib/incus-provision /var/lib/wei && echo a >/var/lib/incus-provision/a && echo b >/var/lib/wei/b
apt install --no-install-recommends /test/new.deb
check "the old data is untouched" test -f /var/lib/incus-provision/a
check "the new data is untouched" test -f /var/lib/wei/b
check "weid refuses to start and says why" sh -c 'out=$(timeout 10 weid serve 2>&1); echo "$out"; echo "$out" | grep -qi "incus-provision"'

echo
[ $failures -eq 0 ] && echo "all passed" || { echo "$failures failed"; exit 1; }
INNER

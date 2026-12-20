#!/bin/sh
# Tests rootfs/usr/lib/wei/windows-ssh-agent (the daemon's ssh_agent.command in the WSL image) with a fake systemd-run and a fake
# relay: what it refuses and says, and the unit it asks for. No systemd, no WSL, no Windows, no root.
#
#   packaging/wsl/test-windows-ssh-agent.sh
#
# What it cannot show: that real interop starts the relay, and that the Windows agent answers. docs/windows.md says how that was checked.
set -u
here=$(cd "$(dirname "$0")" && pwd)
script=$here/rootfs/usr/lib/wei/windows-ssh-agent
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $*"; }
bad() { fail=$((fail + 1)); echo "FAIL $*"; }
check() { n=$1; shift; if "$@"; then ok "$n"; else bad "$n"; fi; }

relay=$work/relay.exe
printf '#!/bin/sh\nexit 0\n' >"$relay"
chmod 755 "$relay"
# A systemd-run that records its arguments, then runs what comes after "--" as systemd would (standard input and output through).
cat >"$work/systemd-run" <<'EOF'
#!/bin/sh
for a in "$@"; do printf '%s\n' "$a"; done >"$FAKE_LOG"
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
exec "$@"
EOF
chmod 755 "$work/systemd-run"
mkdir -p "$work/binfmt"
: >"$work/binfmt/WSLInterop-late"

run() { # run [VAR=value ...]: the script, with the fakes
    env WEI_PIPE_RELAY="$relay" WEI_BINFMT_DIR="$work/binfmt" WEI_SYSTEMD_RUN="$work/systemd-run" FAKE_LOG="$work/log" "$@" sh "$script"
}

# 1. Everything is there: the unit asks for what the relay needs and nothing wider.
run </dev/null >"$work/out" 2>"$work/err"
check "runs the relay and exits 0" test $? -eq 0
check "starts a unit that passes standard input and output and waits" sh -c "grep -qx -e --pipe '$work/log' && grep -qx -e --wait '$work/log'"
check "the unit may use AF_UNIX and AF_VSOCK" sh -c "grep -qx 'RestrictAddressFamilies=AF_UNIX' '$work/log' && grep -qx 'RestrictAddressFamilies=AF_VSOCK' '$work/log'"
check "the unit gets no network address family" sh -c "! grep -q 'AF_INET\|AF_NETLINK' '$work/log'"
check "the unit gets no new privileges" grep -qx 'NoNewPrivileges=yes' "$work/log"
check "the relay is the last argument, after --" sh -c "tail -n 2 '$work/log' | head -n 1 | grep -qx -e -- && tail -n 1 '$work/log' | grep -qx '$relay'"

# 2. The bytes go through (a relay that echoes what it is told, in capitals).
printf '#!/bin/sh\ntr a-z A-Z\n' >"$relay"
check "standard input reaches the relay and its output comes back" sh -c "printf 'hello' | env WEI_PIPE_RELAY='$relay' WEI_BINFMT_DIR='$work/binfmt' WEI_SYSTEMD_RUN='$work/systemd-run' FAKE_LOG='$work/log' sh '$script' | grep -qx HELLO"

# 3. The relay is missing.
run WEI_PIPE_RELAY="$work/nothing.exe" </dev/null >"$work/out" 2>"$work/err"
check "a missing relay exits 1" test $? -eq 1
check "... and says which file" grep -q "$work/nothing.exe is missing" "$work/err"
check "... in the form the daemon shows" grep -q '^the Windows ssh-agent is not available: ' "$work/err"

# 4. Interop is switched off: a readable binfmt directory without a WSLInterop entry.
mkdir -p "$work/nobinfmt"
: >"$work/nobinfmt/python3.12"
run WEI_BINFMT_DIR="$work/nobinfmt" </dev/null >"$work/out" 2>"$work/err"
check "interop switched off exits 1" test $? -eq 1
check "... and says how to turn it on" grep -q 'interop is switched off.*wsl.conf' "$work/err"
: >"$work/log"
run WEI_BINFMT_DIR="$work/does-not-exist" </dev/null >/dev/null 2>&1
check "a binfmt directory that does not exist proves nothing: the relay is started" test -s "$work/log"
: >"$work/nobinfmt/WSLInterop"
run WEI_BINFMT_DIR="$work/nobinfmt" </dev/null >/dev/null 2>&1
check "the entry WSLInterop (older WSL) is accepted too" test $? -eq 0

# 5. The daemon's configuration names this script, and it is executable in the tree.
check "the image's config.yaml names the script" grep -q '^  command: \[/usr/lib/wei/windows-ssh-agent\]' "$here/rootfs/etc/wei/config.yaml"
check "the script is executable" test -x "$script"
if command -v shellcheck >/dev/null 2>&1; then check "shellcheck" shellcheck -s sh "$script"; else echo "skip shellcheck (not installed)"; fi

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]

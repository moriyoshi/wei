#!/bin/bash
# Tests rootfs/usr/lib/wei/oobe.sh in throwaway podman containers.
# It builds a small image (Debian trixie with sudo and openssl), starts one
# container per scenario, and removes everything it made. Containers are named
# wei-test-oobe-*, the image localhost/wei-test-oobe:1.
#
#   packaging/wsl/test-oobe.sh
#
# Needs podman and python3 (to give the script a terminal). It never touches
# WSL. What it cannot show is how WSL itself starts the script.
# shellcheck disable=SC2016 # bash -c bodies and remote commands are single-quoted on purpose
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
oobe=$here/rootfs/usr/lib/wei/oobe.sh
wslconf=$here/rootfs/etc/wsl.conf
image=localhost/wei-test-oobe:1
prefix=wei-test-oobe
base=${BASE_IMAGE:-docker.io/library/debian:trixie}

work=$(mktemp -d)
cleanup() {
    podman ps -a --format '{{.Names}}' | grep "^$prefix" | xargs -r podman rm -f >/dev/null 2>&1
    [[ ${KEEP_IMAGE:-} == 1 ]] || podman rmi "$image" >/dev/null 2>&1
    rm -rf -- "$work"
}
trap cleanup EXIT

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $*"; }
bad() { fail=$((fail + 1)); echo "FAIL $*"; }
check() { local n=$1; shift; if "$@"; then ok "$n"; else bad "$n"; fi; }

cat >"$work/Containerfile" <<EOF
FROM $base
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends sudo openssl util-linux curl python3 >/dev/null 2>&1 \
 && groupadd --system incus-admin && rm -rf /var/lib/apt/lists/* \
 && rm -f /etc/sudoers.d/README
COPY wsl.conf /etc/wsl.conf
EOF
cp "$wslconf" "$work/wsl.conf"
podman build -q -t "$image" "$work" >/dev/null || { echo "image build failed" >&2; exit 2; }

n=0
new() { # new -> sets CT to a fresh container
    n=$((n + 1)); CT=$prefix-$n
    podman run -d --name "$CT" -v "$oobe:/usr/lib/wei/oobe.sh:ro" "$image" sleep 3600 >/dev/null
}
sh_() { podman exec -i "$CT" bash -c "$1"; }                   # run a command in the container
oobe_() { podman exec -i "$CT" /usr/lib/wei/oobe.sh "$@"; }   # stdin is whatever the caller gives
snapshot() {
    sh_ 'cd /; for f in etc/passwd etc/shadow etc/group etc/gshadow etc/subuid etc/subgid etc/wsl.conf; do
           [ -e $f ] && stat -c "%n %Y %s %a %U" $f && sha256sum $f; done
         ls -la --time-style=full-iso /etc/sudoers.d; for f in /etc/sudoers.d/*; do [ -f $f ] && sha256sum $f; done
         find /home -printf "%p %m %u %Y\n" | sort' 2>&1
}

# A pty driver: python3 -I driver "input1" "input2" ... -- command
cat >"$work/drive.py" <<'EOF'
import os, pty, select, sys, time
args = sys.argv[1:]
i = args.index('--'); inputs = args[:i]; cmd = args[i + 1:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(cmd[0], cmd)
out = b''
def pump(t=3.0):
    global out
    end = time.time() + t
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.3)
        if fd in r:
            try:
                d = os.read(fd, 4096)
            except OSError:
                return
            if not d:
                return
            out += d
            end = time.time() + 1.0
        elif out.endswith((b': ', b'password: ')):
            return
for s in inputs:
    pump()
    os.write(fd, s.encode() + b'\n')
pump(4.0)
try:
    while True:
        r, _, _ = select.select([fd], [], [], 2)
        if not r:
            break
        d = os.read(fd, 4096)
        if not d:
            break
        out += d
except OSError:
    pass
_, st = os.waitpid(pid, 0)
sys.stdout.write(out.decode(errors='replace').replace('\r', ''))
print("EXIT", os.waitstatus_to_exitcode(st))
EOF
tty_() { python3 -I "$work/drive.py" "$@"; }   # tty_ inputs... -- podman exec -it ...

# ---------------------------------------------------------------------------
echo "== help"
new
out=$(oobe_ --help); rc=$?
check "--help exits 0" test $rc = 0
check "--help says incus-admin is root-equivalent" grep -q 'incus-admin group are root-equivalent' <<<"$out"
check "--help names both password options" bash -c 'grep -q -e "--no-password" <<<"$0" && grep -q -e "--password-hash-stdin" <<<"$0"' "$out"
out=$(oobe_ -h); check "-h works too" test $? = 0

# ---------------------------------------------------------------------------
echo "== wrong usage: exit 2, nothing changed, nothing read from stdin"
new
before=$(snapshot)
usage_case() { # usage_case "description" args...   (stdin is closed: any read would show as EOF, not hang)
    local d=$1; shift
    local out rc
    out=$(oobe_ "$@" </dev/null 2>&1); rc=$?
    check "$d: exit 2" test $rc = 2
    check "$d: says what is wrong" test -n "$out"
}
usage_case "--user without a password choice" --user alice
usage_case "--no-password without --user" --no-password
usage_case "--password-hash-stdin without --user" --password-hash-stdin
usage_case "both password options" --user alice --no-password --password-hash-stdin
usage_case "unknown option" --frobnicate
usage_case "unknown option with user" --user alice --no-password --yes
usage_case "positional argument" alice
usage_case "--user without a value" --user
usage_case "--user given twice" --user alice --user bob --no-password
for bad_name in Root 1abc root "a b" "-x" 'a;b' 'a:b' 'ALICE' 'a$b' '' aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa '../x'; do
    usage_case "bad name '$bad_name'" --user "$bad_name" --no-password
done
usage_case "--user=NAME form, bad name" --user=Root --no-password
# hash shape, from stdin
hash_case() { # hash_case "description" "stdin text"
    local out rc
    out=$(printf '%b' "$2" | oobe_ --user alice --password-hash-stdin 2>&1); rc=$?
    check "hash form: $1: exit 2" test $rc = 2
    if [[ -n $2 ]]; then check "hash form: $1: value not echoed" bash -c '! grep -qF -e "$1" <<<"$0"' "$out" "${2%%\\n*}"; fi
}
hash_case "plain password" 'hunter2hunter2\n'
hash_case "empty input" ''
hash_case "colon in it" '$6$salt$abc:def0123456789012345\n'
hash_case "space in it" '$6$salt$abc def0123456789012345\n'
hash_case "locked marker" '!$6$saltsalt$0123456789abcdef0123456789\n'
hash_case "two lines" '$6$saltsalt$0123456789abcdef0123456789\nsecond\n'
hash_case "unknown scheme" '$9$saltsalt$0123456789abcdef0123456789\n'
hash_case "too short" '$6$a$b\n'
after=$(snapshot)
check "usage errors changed nothing" test "$before" = "$after"
check "usage errors created no user" bash -c '! podman exec "$0" getent passwd 10000 >/dev/null' "$CT"

# ---------------------------------------------------------------------------
echo "== --no-password"
new
out=$(oobe_ --user alice --no-password </dev/null 2>&1); rc=$?
check "exit 0" test $rc = 0
check "account has UID 10000 (not 1000: shared cgroup tree)" test "$(sh_ 'id -u alice')" = 10000
check "in sudo and incus-admin" bash -c 'g=$(podman exec "$0" id -nG alice); [[ " $g " == *" sudo "* && " $g " == *" incus-admin "* ]]' "$CT"
check "password is locked" test "$(sh_ 'passwd -S alice | cut -d" " -f2')" = L
check "no password hash in shadow" test "$(sh_ 'getent shadow alice | cut -d: -f2')" = '!'
check "sudoers file is root:root 0440" test "$(sh_ 'stat -c "%U:%G %a" /etc/sudoers.d/90-wei-alice')" = 'root:root 440'
check "visudo accepts the whole configuration" sh_ 'visudo -c -q'
check "no leftover temporary sudoers file" test "$(sh_ 'ls -A /etc/sudoers.d | grep -c "^\."')" = 0
check "wsl.conf: default=alice, boot section kept" bash -c 'c=$(podman exec "$0" cat /etc/wsl.conf); grep -qx "systemd=true" <<<"$c" && grep -qx "default=alice" <<<"$c" && grep -qx "\[user\]" <<<"$c"' "$CT"
check "alice can use sudo without a password" test "$(sh_ 'su -s /bin/bash alice -c "sudo -n id -u"')" = 0
check "sudo -n works as root-equivalent (reads /etc/shadow)" sh_ 'su -s /bin/bash alice -c "sudo -n head -c1 /etc/shadow" >/dev/null'
check "output is short and mentions terminate" bash -c '[[ $(wc -l <<<"$0") -le 6 ]] && grep -q "wsl.exe --terminate" <<<"$0"' "$out"
check "another user does not get passwordless sudo" bash -c 'podman exec "$0" useradd -m mallory && ! podman exec "$0" su -s /bin/bash mallory -c "sudo -n true" 2>/dev/null' "$CT"

echo "== re-run with the same options changes nothing"
before=$(snapshot)
out=$(oobe_ --user alice --no-password </dev/null 2>&1); rc=$?
after=$(snapshot)
check "exit 0" test $rc = 0
check "nothing changed (contents, sizes, times, modes)" test "$before" = "$after"
check "no terminate hint when nothing changed" bash -c '! grep -q "wsl.exe --terminate" <<<"$0"' "$out"

echo "== a different name is refused while the account exists"
before=$(snapshot)
out=$(oobe_ --user bob --no-password </dev/null 2>&1); rc=$?
after=$(snapshot)
check "exit 1" test $rc = 1
check "explains: names the existing account" grep -q "'alice'" <<<"$out"
check "nothing changed" test "$before" = "$after"

echo "== later run without options (setup complete)"
before=$(snapshot)
out=$(sh_ 'sh -c /usr/lib/wei/oobe.sh </dev/null' 2>&1); rc=$?
check "no terminal: exit 0" test $rc = 0
check "no terminal: brief (<= 3 lines), asks nothing" test "$(wc -l <<<"$out")" -le 3
check "no terminal: no prompt text" bash -c '! grep -qi -e "enter" -e "password for" <<<"$0"' "$out"
tout=$(tty_ -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "terminal: exit 0" grep -q '^EXIT 0$' <<<"$tout"
check "terminal: brief, asks nothing" bash -c '[[ $(wc -l <<<"$0") -le 5 ]] && ! grep -qi -e "enter new" -e "password for" -e "New password" <<<"$0"' "$tout"
tout=$(tty_ -- podman exec -it -e TERM=xterm "$CT" sh -c /usr/lib/wei/oobe.sh)
check "terminal, started through sh -c as WSL does: exit 0" grep -q '^EXIT 0$' <<<"$tout"
check "later runs changed nothing" test "$before" = "$(snapshot)"

# ---------------------------------------------------------------------------
echo "== --password-hash-stdin"
new
hash=$(podman exec "$CT" openssl passwd -6 'Secret-pass-123')
# A stub that records how chpasswd was called, in front of the real one.
sh_ 'mkdir -p /opt/stub && printf "#!/bin/sh\necho \"chpasswd args: \$*\" >> /tmp/chpasswd.log\nexec /usr/sbin/chpasswd \"\$@\"\n" > /opt/stub/chpasswd && chmod +x /opt/stub/chpasswd'
out=$(printf '%s\r\n' "$hash" | podman exec -i -e PATH=/opt/stub:/usr/sbin:/usr/bin:/sbin:/bin "$CT" /usr/lib/wei/oobe.sh --user bob --password-hash-stdin 2>&1); rc=$?
check "exit 0 (hash with Windows line ending)" test $rc = 0
check "hash never printed" bash -c '! grep -qF -e "$1" <<<"$0"' "$out" "${hash:4:20}"
check "chpasswd got only -e (hash not in arguments)" test "$(sh_ 'cat /tmp/chpasswd.log')" = 'chpasswd args: -e'
check "hash is in /etc/shadow exactly" test "$(sh_ 'getent shadow bob | cut -d: -f2')" = "$hash"
check "password state P" test "$(sh_ 'passwd -S bob | cut -d" " -f2')" = P
check "no sudoers file for bob" test "$(sh_ 'ls /etc/sudoers.d | wc -l')" = 0
check "sudo without a password is refused" bash -c '! podman exec "$0" su -s /bin/bash bob -c "sudo -n true" 2>/dev/null' "$CT"
check "sudo with the password works" test "$(sh_ 'su -s /bin/bash bob -c "echo Secret-pass-123 | sudo -S -k id -u" 2>/dev/null')" = 0
check "sudo with a wrong password is refused" bash -c '! podman exec "$0" su -s /bin/bash bob -c "echo wrong | sudo -S -k true" 2>/dev/null' "$CT"
check "wsl.conf default=bob" sh_ 'grep -qx "default=bob" /etc/wsl.conf'
check "the plain password appears nowhere on disk" bash -c '! podman exec "$0" grep -rIl "Secret-pass-123" /etc /home /tmp 2>/dev/null | grep -q .' "$CT"

echo "== re-run with the same hash changes nothing"
before=$(snapshot)
sh_ 'rm -f /tmp/chpasswd.log'
out=$(printf '%s\n' "$hash" | oobe_ --user bob --password-hash-stdin 2>&1); rc=$?
check "exit 0" test $rc = 0
check "nothing changed" test "$before" = "$(snapshot)"
check "chpasswd was not even called" sh_ '[ ! -e /tmp/chpasswd.log ]'
echo "== later run without options"
out=$(sh_ 'sh -c /usr/lib/wei/oobe.sh </dev/null' 2>&1); rc=$?
check "no terminal: exit 0, brief, nothing changed" bash -c '[[ $1 = 0 && $(wc -l <<<"$0") -le 3 ]]' "$out" "$rc"
tout=$(tty_ -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "terminal: exit 0, no prompt" bash -c 'grep -q "^EXIT 0$" <<<"$0" && ! grep -qi -e "enter new" -e "New password" <<<"$0"' "$tout"
check "still nothing changed" test "$before" = "$(snapshot)"

echo "== switching modes on the same account"
out=$(oobe_ --user bob --no-password </dev/null 2>&1); rc=$?
check "hash -> --no-password: exit 0" test $rc = 0
check "  password is now locked, sudo file present" bash -c '[[ $(podman exec "$0" passwd -S bob | cut -d" " -f2) = L ]] && podman exec "$0" test -f /etc/sudoers.d/90-wei-bob' "$CT"
out=$(printf '%s\n' "$hash" | oobe_ --user bob --password-hash-stdin 2>&1); rc=$?
check "--no-password -> hash: exit 0" test $rc = 0
check "  password set again, sudo file removed" bash -c '[[ $(podman exec "$0" passwd -S bob | cut -d" " -f2) = P ]] && ! podman exec "$0" test -e /etc/sudoers.d/90-wei-bob' "$CT"

# ---------------------------------------------------------------------------
echo "== failures leave nothing half-done"
new
sh_ 'mkdir -p /opt/stub && printf "#!/bin/sh\nexit 1\n" > /opt/stub/visudo && chmod +x /opt/stub/visudo'
before=$(snapshot)
out=$(podman exec -i -e PATH=/opt/stub:/usr/sbin:/usr/bin:/sbin:/bin "$CT" /usr/lib/wei/oobe.sh --user alice --no-password </dev/null 2>&1); rc=$?
check "visudo rejects: exit 1" test $rc = 1
check "visudo rejects: no user created, nothing changed" bash -c '[[ $(podman exec "$0" getent passwd 10000 | wc -l) = 0 ]]' "$CT"
check "visudo rejects: no temporary file left" test "$(sh_ 'ls -A /etc/sudoers.d | wc -l')" = 0
check "visudo rejects: state as before" test "$before" = "$(snapshot)"

new
sh_ 'useradd -u 1001 carol'
out=$(oobe_ --user carol --no-password </dev/null 2>&1); rc=$?
check "name used by another UID: exit 1 with explanation" bash -c '[[ $1 = 1 ]] && grep -q "UID 1001" <<<"$0"' "$out" "$rc"
check "name used by another UID: no UID 10000 account made" test "$(sh_ 'getent passwd 10000 | wc -l')" = 0

new
out=$(podman exec -i -u 1000:1000 "$CT" /usr/lib/wei/oobe.sh --user alice --no-password </dev/null 2>&1); rc=$?
check "not root: exit 1" test $rc = 1

# ---------------------------------------------------------------------------
echo "== interactive path (unchanged behaviour)"
new
tout=$(tty_ "Root" "1abc" "bob" "pw-one" "pw-two" "pw-one" "pw-two" "pw-one" "pw-two" -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "bad names are asked again" bash -c 'grep -c "Use 1 to 32 lower case" <<<"$0" | grep -qx 2' "$tout"
check "three mismatches: exit 1" grep -q '^EXIT 1$' <<<"$tout"
check "account exists, no default user written yet" bash -c 'podman exec "$0" getent passwd 10000 | grep -q "^bob:" && ! podman exec "$0" grep -q "^default=" /etc/wsl.conf' "$CT"
tout=$(tty_ "Test-pass-123" "Test-pass-123" -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "re-run asks only for the password, then succeeds" bash -c 'grep -q "^EXIT 0$" <<<"$0" && ! grep -q "Enter new UNIX" <<<"$0" && grep -q "Next steps" <<<"$0"' "$tout"
check "wsl.conf default=bob" sh_ 'grep -qx "default=bob" /etc/wsl.conf'
tout=$(tty_ -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "run after completion: asks nothing, exit 0" bash -c 'grep -q "^EXIT 0$" <<<"$0" && ! grep -qi "password" <<<"$0"' "$tout"
new
out=$(oobe_ </dev/null 2>&1); rc=$?
check "no options, no input, no account: exit 1, no endless loop" test $rc = 1

# ---------------------------------------------------------------------------
echo "== the unattended account, but a password later removed: the no-option run asks again"
new
oobe_ --user alice --no-password </dev/null >/dev/null 2>&1
sh_ 'rm /etc/sudoers.d/90-wei-alice'
tout=$(tty_ "Pw-1-2-3-4-5" "Pw-1-2-3-4-5" -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
check "incomplete setup is detected and repaired interactively" bash -c 'grep -q "^EXIT 0$" <<<"$0" && grep -q "Set a password for alice" <<<"$0"' "$tout"

# ---------------------------------------------------------------------------
echo "== an account from an older image (UID 1000) still counts as set up"
legacy() { # legacy MODE: make what the first image versions made, with UID 1000
    new
    sh_ 'useradd -u 1000 -m -s /bin/bash alice && usermod -aG sudo,incus-admin alice && printf "\n[user]\ndefault=alice\n" >> /etc/wsl.conf'
    if [[ $1 == password ]]; then
        sh_ "echo 'alice:$(podman exec "$CT" openssl passwd -6 old-pass-1234)' | chpasswd -e"
    else
        sh_ 'passwd -l alice >/dev/null; printf "# Written by oobe.sh: alice may use sudo without a password.\n# Members of incus-admin are root-equivalent through Incus anyway.\nalice ALL=(ALL:ALL) NOPASSWD: ALL\n" > /etc/sudoers.d/90-wei-alice; chmod 440 /etc/sudoers.d/90-wei-alice'
    fi
}
for mode in password sudoers; do
    legacy $mode
    before=$(snapshot)
    out=$(sh_ 'sh -c /usr/lib/wei/oobe.sh </dev/null' 2>&1); rc=$?
    check "legacy ($mode), no terminal: exit 0, brief, nothing asked" bash -c '[[ $1 = 0 && $(wc -l <<<"$0") -le 3 ]] && ! grep -qi "enter\|password for" <<<"$0"' "$out" "$rc"
    tout=$(tty_ -- podman exec -it "$CT" /usr/lib/wei/oobe.sh)
    check "legacy ($mode), terminal: exit 0, no prompt" bash -c 'grep -q "^EXIT 0$" <<<"$0" && ! grep -qi "enter new\|password for\|New password" <<<"$0"' "$tout"
    check "legacy ($mode): nothing changed" test "$before" = "$(snapshot)"
done
legacy sudoers
before=$(snapshot)
out=$(oobe_ --user alice --no-password </dev/null 2>&1); rc=$?
check "legacy: same --user/--no-password again: exit 0, nothing changed" bash -c '[[ $1 = 0 ]]' "$out" "$rc"
check "legacy: nothing changed (still UID 1000, no second account)" bash -c '[[ "$(podman exec "$0" id -u alice)" = 1000 ]] && [[ $(podman exec "$0" getent passwd 10000 | wc -l) = 0 ]]' "$CT"
check "legacy: files unchanged" test "$before" = "$(snapshot)"
out=$(oobe_ --user bob --no-password </dev/null 2>&1); rc=$?
check "legacy: another name refused, names alice and UID 1000" bash -c '[[ $1 = 1 ]] && grep -q "UID 1000 is .alice." <<<"$0"' "$out" "$rc"
check "legacy: still nothing changed" test "$before" = "$(snapshot)"

# ---------------------------------------------------------------------------
echo "== wait-ready (fake daemon answers on a socket; no systemd in the container)"
cat >"$work/fakeapi.py" <<'EOF'
import json, os, socketserver, sys
from http.server import BaseHTTPRequestHandler
sock, state = sys.argv[1], sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def address_string(self): return "x"
    def do_GET(self):
        host = {"incus_ready": state == "ready"}
        if state == "failed":
            host["incus_error"] = 'first-start setup failed: pool path "/var/lib/x" is not on btrfs: <bad> & more \\ done'
        elif state == "cantrun":
            host["incus_error"] = "first-start setup can't run: no storage path"
        elif state == "running":
            host["incus_error"] = "first-start setup of storage and networking is running: pool"
        elif state == "other":
            host["incus_error"] = 'Incus said "not yet"'
        body = json.dumps({"type": "sync", "metadata": {"host": host}}).replace("<", "\\u003c").replace(">", "\\u003e").replace("&", "\\u0026").encode()  # as Go writes it
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
class S(socketserver.UnixStreamServer):
    def get_request(self):
        r, _ = super().get_request(); return r, ("local", 0)
if os.path.exists(sock): os.unlink(sock)
S(sock, H).serve_forever()
EOF
new
podman cp "$work/fakeapi.py" "$CT:/tmp/fakeapi.py" >/dev/null
podman cp "$here/rootfs/usr/lib/wei/wait-ready" "$CT:/usr/local/bin/wait-ready" >/dev/null
sh_ 'chmod +x /usr/local/bin/wait-ready'
stop_api() { sh_ '[ -f /tmp/api.pid ] && kill "$(cat /tmp/api.pid)" 2>/dev/null; rm -f /tmp/api.sock /tmp/api.pid; true'; }
serve() { stop_api; sh_ "python3 /tmp/fakeapi.py /tmp/api.sock $1 >/dev/null 2>&1 & echo \$! > /tmp/api.pid; for i in 1 2 3 4 5 6 7 8 9 10; do [ -S /tmp/api.sock ] && break; sleep 0.3; done"; }
wr() { podman exec -e WEI_SOCKET=/tmp/api.sock "$CT" bash -c 'SECONDS=0; wait-ready "$@"; echo "rc=$? after ${SECONDS}s"' wr "$@" 2>&1; }
serve ready;   out=$(wr 5);  check "ready: exit 0" grep -q "^ready" <<<"$out"
serve running; out=$(wr 3);  check "still starting: waits the whole time, exit 1" bash -c 'grep -q "rc=1 after [3-4]s" <<<"$0" && grep -q "storage and networking is running: pool" <<<"$0"' "$out"
serve other;   out=$(wr 2);  check "other error text with quotes: printed whole, exit 1" bash -c 'grep -qF "Incus said \"not yet\"" <<<"$0" && grep -q "rc=1" <<<"$0"' "$out"
serve failed;  out=$(wr 60)
check "failed first-start setup: stops at once (exit 3, not after 60s)" bash -c 'grep -q "rc=3 after [0-2]s" <<<"$0"' "$out"
check "failed: whole message, with quotes, <, &, backslash" bash -c 'grep -qF "first-start setup failed: pool path \"/var/lib/x\" is not on btrfs: <bad> & more \\ done" <<<"$0"' "$out"
serve cantrun; out=$(wr 60)
check "setup that can't run: stops at once, exit 3" bash -c 'grep -q "rc=3 after [0-2]s" <<<"$0" && grep -q "no storage path" <<<"$0"' "$out"
stop_api
out=$(wr 2); check "no daemon: exit 1 and says the API does not answer" bash -c 'grep -q "rc=1" <<<"$0" && grep -q "does not answer" <<<"$0"' "$out"
out=$(wr x);  check "bad argument: exit 2" grep -q "rc=2" <<<"$out"

echo
echo "passed: $pass, failed: $fail"
[[ $fail == 0 ]]

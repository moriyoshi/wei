#!/bin/bash
# Tests rootfs/usr/lib/wei/wei-firmware in temporary
# folders: no root, no Incus, no VM. systemd-detect-virt is a stand-in, and the
# folders and /proc/cpuinfo are replaced through the script's FIRMWARE_*
# variables. Also checks, with a model of Incus's own lookup that is read from
# Incus's source (internal/server/instance/drivers/edk2/driver_edk2.go, in the
# Go module cache, pinned by go.mod), which firmware each kind of VM would get.
# That part is skipped when the source is not there.
#
#   packaging/wsl/test-firmware.sh
#
# What it cannot show: that a VM boots with the firmware, or that KVM fails
# without it. That needs the affected machine.
# shellcheck disable=SC2016 # bash -c bodies are single-quoted on purpose
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
script=$here/rootfs/usr/lib/wei/wei-firmware

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

pass=0 fail=0 skipped=0
ok() { pass=$((pass + 1)); echo "ok   $*"; }
bad() { fail=$((fail + 1)); echo "FAIL $*"; }
check() { local n=$1; shift; if "$@"; then ok "$n"; else bad "$n"; fi; }

# A stand-in for systemd-detect-virt: prints $FAKE_VIRT, and fails when it is "none".
mkdir -p "$work/bin"
cat >"$work/bin/systemd-detect-virt" <<'STUB'
#!/bin/sh
[ "${FAKE_VIRT:-none}" = none ] && { echo none; exit 1; }
echo "$FAKE_VIRT"
STUB
chmod +x "$work/bin/systemd-detect-virt"

# new_env: a fresh Incus folder (Zabbly's files), a Debian folder (the ovmf package's), a VM folder.
new_env() {
    e=$work/env$((++n))
    mkdir -p "$e/incus" "$e/debian" "$e/vms"
    local f
    for f in OVMF.amdsev.fd OVMF_CODE.4MB.fd OVMF_VARS.4MB.fd OVMF_VARS.4MB.ms.fd; do echo "zabbly $f" >"$e/incus/$f"; done
    ln -s OVMF_CODE.4MB.fd "$e/incus/OVMF_CODE.fd"
    for f in OVMF_CODE_4M.fd OVMF_CODE_4M.secboot.fd OVMF_VARS_4M.fd OVMF_VARS_4M.ms.fd; do echo "debian $f" >"$e/debian/$f"; done
    printf 'processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD Ryzen\n' >"$e/cpuinfo.amd"
    printf 'processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel\n' >"$e/cpuinfo.intel"
    printf 'smm=auto\n' >"$e/conf"
    cat >"$e/env" <<ENV
export FIRMWARE_CONF=$e/conf FIRMWARE_INCUS_DIR=$e/incus FIRMWARE_DEBIAN_DIR=$e/debian
export FIRMWARE_STATE=$e/run/state FIRMWARE_VM_DIRS=$e/vms FIRMWARE_INCUS_VERSION=$e/incus-version
ENV
    echo "1:7.7-debian13-202612061644" >"$e/incus-version"
}
# run_fw VIRT CPU [args]: runs the script in the environment of $e; output in $e/out, status in $e/rc.
run_fw() {
    local virt=$1 cpu=$2
    shift 2
    # shellcheck disable=SC1091
    (
        . "$e/env"
        export FIRMWARE_CPUINFO=$e/cpuinfo.$cpu FAKE_VIRT=$virt PATH="$work/bin:$PATH"
        bash "$script" "$@" >"$e/out" 2>&1
        echo $? >"$e/rc"
    )
}
rc() { cat "$e/rc"; }
linked() { [[ $(readlink "$e/incus/OVMF_CODE_4M.secboot.fd") == "$e/debian/OVMF_CODE_4M.fd" && $(readlink "$e/incus/OVMF_VARS_4M.fd") == "$e/debian/OVMF_VARS_4M.fd" ]]; }
unlinked() { [[ ! -e $e/incus/OVMF_CODE_4M.secboot.fd && ! -L $e/incus/OVMF_CODE_4M.secboot.fd && ! -e $e/incus/OVMF_VARS_4M.fd && ! -L $e/incus/OVMF_VARS_4M.fd ]]; }
decision() { sed -n 's/^decision=//p' "$e/run/state"; }
zabbly_sums() { (cd "$e/incus" && for f in OVMF.amdsev.fd OVMF_CODE.4MB.fd OVMF_VARS.4MB.fd OVMF_VARS.4MB.ms.fd; do sha256sum "$f"; done; readlink OVMF_CODE.fd); }
n=0

new_env; zabbly_sums >"$e/before"
run_fw microsoft amd
check "AMD under the Microsoft hypervisor: the two links are made" linked
check "  decision linked, exit status 0" bash -c '[ "$(sed -n s/^decision=//p "$0/run/state")" = linked ] && [ "$(cat "$0/rc")" = 0 ]' "$e"
if zabbly_sums | cmp -s - "$e/before"; then ok "  the files of the Incus package are the same as before"; else bad "  the files of the Incus package changed"; fi
check "  no secure boot name is added (OVMF_VARS_4M.secboot.fd, OVMF_VARS_4M.ms.fd, OVMF_CODE.4MB.fd stays Zabbly's)" bash -c '
    cd "$0/incus"; [ ! -e OVMF_VARS_4M.secboot.fd ] && [ ! -e OVMF_VARS_4M.ms.fd ] && [ ! -L OVMF_CODE.4MB.fd ] && grep -q zabbly OVMF_CODE.4MB.fd' "$e"
check "  no temporary file is left" bash -c '[ -z "$(ls -A "$0"/incus | grep "^\.")" ] && [ -z "$(ls -a "$0"/incus | grep "\.new$")" ]' "$e"
run_fw microsoft amd
check "a second run changes nothing and says linked again" bash -c '[ "$(sed -n s/^decision=//p "$0/run/state")" = linked ]' "$e"
check "  and the links are still right" linked
run_fw microsoft intel
check "Intel under the Microsoft hypervisor: the links are removed" unlinked
check "  decision removed" bash -c '[ "$(sed -n s/^decision=//p "$0/run/state")" = removed ]' "$e"
if zabbly_sums | cmp -s - "$e/before"; then ok "  the Incus package's files are the same"; else bad "  the Incus package's files changed"; fi

new_env
run_fw kvm amd
check "AMD under another hypervisor: no links" unlinked
run_fw none amd
check "AMD with no hypervisor: no links" unlinked
run_fw microsoft amd
run_fw kvm amd
check "links from an earlier boot are removed when the machine is no longer affected" unlinked

new_env; echo 'smm=off' >"$e/conf"
run_fw none intel
check "smm=off on Intel, no hypervisor: the links are made" linked
echo 'smm=keep' >"$e/conf"
run_fw microsoft amd
check "smm=keep on AMD under the Microsoft hypervisor: no links, and they are removed" unlinked
check "  decision removed, reason names smm=keep" bash -c 'grep -q "^reason=smm=keep" "$0/run/state"' "$e"
printf '# a comment\n  smm = off   # always\nsmm=bogus\n' >"$e/conf"
run_fw none intel
check "an unknown value is refused (named in the log) and auto is used" bash -c 'grep -q "smm=bogus is not auto, keep or off" "$0/out" && [ ! -L "$0/incus/OVMF_VARS_4M.fd" ]' "$e"
printf '# a comment\n  smm = off   # always\n' >"$e/conf"
run_fw none intel
check "spaces and comments in the settings file are accepted" linked
rm "$e/conf"
run_fw microsoft amd
check "no settings file means auto" linked
printf 'smm=auto\nsmm=keep\n' >"$e/conf"
run_fw microsoft amd
check "the last smm= line wins" unlinked
printf 'smm=$(touch %s/pwned)\n' "$e" >"$e/conf"
run_fw microsoft amd
check "the settings file is not run as a script" bash -c '[ ! -e "$0/pwned" ]' "$e"

new_env
echo "someone else's" >"$e/incus/OVMF_VARS_4M.fd"
run_fw microsoft amd
check "a regular file already named OVMF_VARS_4M.fd: no links are made, the file is kept" bash -c '
    [ ! -e "$0/incus/OVMF_CODE_4M.secboot.fd" ] && [ "$(cat "$0/incus/OVMF_VARS_4M.fd")" = "someone else'"'"'s" ]' "$e"
check "  the decision says so, with a warning, exit status 0" bash -c '[ "$(sed -n s/^decision=//p "$0/run/state")" = not-linked ] && grep -q "^warning=.*OVMF_VARS_4M.fd" "$0/run/state" && [ "$(cat "$0/rc")" = 0 ]' "$e"
new_env
run_fw microsoft amd
rm "$e/incus/OVMF_VARS_4M.fd"; echo "from a new Incus package" >"$e/incus/OVMF_VARS_4M.fd"
run_fw microsoft amd
check "a later package ships one of the names (replacing our link): the other link of ours is removed too" bash -c '
    [ ! -L "$0/incus/OVMF_CODE_4M.secboot.fd" ] && [ ! -e "$0/incus/OVMF_CODE_4M.secboot.fd" ] && [ "$(cat "$0/incus/OVMF_VARS_4M.fd")" = "from a new Incus package" ]' "$e"
new_env
ln -s /elsewhere "$e/incus/OVMF_CODE_4M.secboot.fd"
run_fw microsoft amd
check "a link to somewhere else is not ours: it is kept and nothing is added" bash -c '
    [ "$(readlink "$0/incus/OVMF_CODE_4M.secboot.fd")" = /elsewhere ] && [ ! -e "$0/incus/OVMF_VARS_4M.fd" ] && [ ! -L "$0/incus/OVMF_VARS_4M.fd" ]' "$e"
run_fw microsoft intel
check "  and it is kept when the links are not wanted" bash -c '[ "$(readlink "$0/incus/OVMF_CODE_4M.secboot.fd")" = /elsewhere ]' "$e"

new_env
rm "$e/debian/OVMF_CODE_4M.fd"
run_fw microsoft amd
check "the ovmf package is missing: no links, exit status 0, the decision says why" bash -c '
    [ ! -L "$0/incus/OVMF_VARS_4M.fd" ] && [ "$(cat "$0/rc")" = 0 ] && grep -q "ovmf package is not installed" "$0/run/state"' "$e"
new_env
run_fw microsoft amd
rm "$e/debian/OVMF_VARS_4M.fd"
run_fw kvm amd
check "links that dangle (ovmf removed) are removed when not wanted" unlinked
new_env
rm -r "$e/incus"
run_fw microsoft amd
check "no Incus folder: nothing is created, exit status 0" bash -c '[ ! -e "$0/incus" ] && [ "$(cat "$0/rc")" = 0 ]' "$e"
new_env
chmod 555 "$e/incus"
if [[ $(id -u) != 0 ]]; then
    run_fw microsoft amd
    check "the Incus folder cannot be written: nothing made, exit status 0" bash -c '[ "$(cat "$0/rc")" = 0 ] && grep -q "could not be made" "$0/run/state"' "$e"
else
    echo "skip the unwritable folder test (running as root)"; skipped=$((skipped + 1))
fi
chmod 755 "$e/incus"

new_env
mkdir -p "$e/vms/vm-a" "$e/vms/vm-b" "$e/vms/vm-c"
touch "$e/vms/vm-a/OVMF_VARS_4M.fd" "$e/vms/vm-b/OVMF_VARS.4MB.fd"
run_fw kvm intel
check "links not wanted, a VM has OVMF_VARS_4M.fd: the log names it and the other VMs are not named" bash -c '
    grep -q "^warning=.*: vm-a" "$0/run/state" && ! grep "^warning=" "$0/run/state" | grep -q "vm-b\|vm-c"' "$e"
run_fw microsoft amd
check "links wanted: no warning" bash -c '! grep -q "^warning=" "$0/run/state"' "$e"

echo "1:7.8-debian13-202701010000" >"$e/incus-version"
run_fw microsoft amd
check "another Incus version than the one reviewed: still acts, and warns" bash -c 'grep -q "^warning=.*checked for Incus 7.7 and this is 7.8" "$0/run/state" && [ "$(sed -n s/^decision=//p "$0/run/state")" = linked ]' "$e"
echo "1:7.7-debian13-202612061644" >"$e/incus-version"
run_fw microsoft amd
check "the reviewed version gives no warning" bash -c '! grep -q "^warning=" "$0/run/state"' "$e"
run_fw microsoft amd status
check "status prints the state" bash -c 'grep -q "^decision=linked" "$0/out"' "$e"
new_env
run_fw microsoft amd status
check "status before any decision says so" bash -c 'grep -q "no decision yet" "$0/out"' "$e"
run_fw microsoft amd bogus
check "an unknown command is refused with exit status 2" bash -c '[ "$(cat "$0/rc")" = 2 ]' "$e"

# --- the model of Incus's lookup ----------------------------------------------------------
gomod=
if [[ -x $root/.tools/go/bin/go ]]; then
    gomod=$("$root/.tools/go/bin/go" env GOMODCACHE 2>/dev/null)
fi
incus_version=$(sed -n 's/^\tgithub.com\/lxc\/incus\/v7 v//p' "$root/go.mod")
src=${FIRMWARE_EDK2_SRC:-$gomod/github.com/lxc/incus/v7@v$incus_version/internal/server/instance/drivers/edk2/driver_edk2.go}
if [[ -r $src ]]; then
    new_env
    run_fw microsoft amd
    # Debian's package, as trixie ships it, and Zabbly's folder.
    for f in OVMF_CODE_4M.secboot.strictnx.fd OVMF_VARS_4M.snakeoil.fd; do echo "debian $f" >"$e/debian/$f"; done
    ln -s OVMF_CODE_4M.secboot.fd "$e/debian/OVMF_CODE_4M.ms.fd"
    ln -s OVMF_CODE_4M.secboot.fd "$e/debian/OVMF_CODE_4M.snakeoil.fd"
    out=$(python3 -I - "$src" "$e" <<'PY'
import os, re, sys
src, e = sys.argv[1:3]
text = open(src).read()
# The Installation for /usr/share/OVMF in the x86 list.
m = re.search(r'Path: "/usr/share/OVMF",\s*Usage: map\[FirmwareUsage\]\[\]FirmwarePair\{(.*?)\n\t\t\},\n\t\}', text, re.S)
lists = {}
for usage in ("GENERIC", "SECUREBOOT"):
    u = re.search(usage + r': \{(.*?)\n\t\t\t\},', m.group(1), re.S)
    lists[usage] = re.findall(r'Code: "([^"]+)", Vars: "([^"]+)"', u.group(1))
override, install = e + "/incus", e + "/debian"

def candidates(usage):
    out = []
    for sp in (override, install):
        for code, vars_ in lists[usage]:
            if os.path.exists(os.path.join(sp, code)) and os.path.exists(os.path.join(sp, vars_)):
                out.append((os.path.join(sp, code), os.path.join(sp, vars_)))
    return out

def select(usage, vmdir):
    for code, vars_ in candidates(usage):
        if os.path.exists(os.path.join(vmdir, os.path.basename(vars_))):
            return code, vars_
    return None

def first(usage):
    c = candidates(usage)
    return c[0] if c else None

real = os.path.realpath
nonsmm = real(install + "/OVMF_CODE_4M.fd")
zab = override + "/OVMF_CODE.4MB.fd"
def show(label, got):
    print("%s = %s" % (label, "none" if not got else real(got[0]).replace(e, "").lstrip("/") + " + " + os.path.basename(got[1])))

show("generic-new", first("GENERIC"))
show("secureboot-new", first("SECUREBOOT"))
print("secureboot-any-link", any(real(c) == nonsmm for c, _ in candidates("SECUREBOOT")))
vm = e + "/vm-old-generic"; os.makedirs(vm, exist_ok=True); open(vm + "/OVMF_VARS.4MB.fd", "w").close()
show("generic-existing-nvram-4MB", select("GENERIC", vm))
vm2 = e + "/vm-old-sb"; os.makedirs(vm2, exist_ok=True); open(vm2 + "/OVMF_VARS.4MB.ms.fd", "w").close()
show("secureboot-existing-nvram-ms", select("SECUREBOOT", vm2))
vm3 = e + "/vm-linked"; os.makedirs(vm3, exist_ok=True); open(vm3 + "/OVMF_VARS_4M.fd", "w").close()
show("generic-nvram-4M-links-present", select("GENERIC", vm3))
os.remove(override + "/OVMF_CODE_4M.secboot.fd"); os.remove(override + "/OVMF_VARS_4M.fd")
show("generic-new-no-links", first("GENERIC"))
show("generic-nvram-4M-no-links", select("GENERIC", vm3))
PY
)
    # shellcheck disable=SC2001
    echo "$out" | sed 's/^/     model: /'
    get() { echo "$out" | sed -n "s/^$1 = //p"; }
    check "model: a new VM with secureboot=false gets Debian's code without SMM" bash -c '[ "$1" = "debian/OVMF_CODE_4M.fd + OVMF_VARS_4M.fd" ]' _ "$(get generic-new)"
    check "model: a new VM with secure boot gets Zabbly's firmware (not changed)" bash -c '[ "$1" = "incus/OVMF_CODE.4MB.fd + OVMF_VARS.4MB.ms.fd" ]' _ "$(get secureboot-new)"
    check "model: no secure boot candidate resolves to the build without secure boot" bash -c '[ "$(echo "$1" | sed -n "s/^secureboot-any-link //p")" = False ]' _ "$out"
    check "model: an existing secureboot=false VM keeps Zabbly's firmware (NVRAM OVMF_VARS.4MB.fd)" bash -c '[ "$1" = "incus/OVMF_CODE.4MB.fd + OVMF_VARS.4MB.fd" ]' _ "$(get generic-existing-nvram-4MB)"
    check "model: an existing secure boot VM keeps Zabbly's firmware" bash -c '[ "$1" = "incus/OVMF_CODE.4MB.fd + OVMF_VARS.4MB.ms.fd" ]' _ "$(get secureboot-existing-nvram-ms)"
    check "model: a VM with OVMF_VARS_4M.fd keeps the firmware without SMM while the links are there" bash -c '[ "$1" = "debian/OVMF_CODE_4M.fd + OVMF_VARS_4M.fd" ]' _ "$(get generic-nvram-4M-links-present)"
    check "model: without the links a new VM gets Zabbly's firmware again" bash -c '[ "$1" = "incus/OVMF_CODE.4MB.fd + OVMF_VARS.4MB.fd" ]' _ "$(get generic-new-no-links)"
    check "model: without the links a VM with OVMF_VARS_4M.fd gets Debian's secure boot build (SMM), as documented" bash -c '[ "$1" = "debian/OVMF_CODE_4M.secboot.fd + OVMF_VARS_4M.fd" ]' _ "$(get generic-nvram-4M-no-links)"
else
    echo "skip the model of Incus's lookup -- $src is not there (run go mod download, or set FIRMWARE_EDK2_SRC)"
    skipped=$((skipped + 1))
fi

# systemd deletes a service's RuntimeDirectory when the service stops: the status must survive a restart of the daemon.
unit=$here/../deb/weid.service
check "the status is not in a folder that systemd deletes with the daemon" bash -c '
    dir=$(sed -n "s/^RuntimeDirectory=//p" "$1"); f=$(sed -n "s/^state=\${FIRMWARE_STATE:-\(.*\)}$/\1/p" "$2")
    [ -n "$dir" ] && [ -n "$f" ] && case $f in "/run/$dir/"*) exit 1 ;; esac' _ "$unit" "$script"

echo
echo "passed: $pass, failed: $fail, skipped: $skipped"
[[ $fail -eq 0 ]]

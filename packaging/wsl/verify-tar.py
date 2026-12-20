#!/usr/bin/env python3
"""Check a finished wei.wsl against the packaging rules, without
installing or running it.

    python3 -I verify-tar.py wei.wsl [PINNED_VERSION_FILE]

Prints one line per check and exits non-zero if any check failed.
"""
import gzip
import hashlib
import os
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile

WSL = sys.argv[1] if len(sys.argv) > 1 else "build/wei.wsl"
HERE = os.path.dirname(os.path.abspath(__file__))
VERSION_FILE = sys.argv[2] if len(sys.argv) > 2 else os.path.join(HERE, "incus-version.txt")
ZABBLY_FPR = "4EFC590696CB15B87C73A3AD82CC8797C838DCFD"
XATTR = "SCHILY.xattr.security.capability"
MASKED = """console-getty.service systemd-resolved.service systemd-networkd.service
NetworkManager.service systemd-tmpfiles-setup.service systemd-tmpfiles-clean.service
systemd-tmpfiles-clean.timer systemd-tmpfiles-setup-dev-early.service
systemd-tmpfiles-setup-dev.service tmp.mount""".split()

failures = 0
skipped = 0


def check(ok, what, detail=""):
    global failures
    print("%s %s%s" % ("ok  " if ok else "FAIL", what, (" -- " + detail) if detail and not ok else ""))
    if not ok:
        failures += 1


def skip(what, why):
    global skipped
    skipped += 1
    print("skip %s -- %s" % (what, why))


# --- read the archive once -------------------------------------------------
with open(WSL, "rb") as f:
    check(f.read(2) == b"\x1f\x8b", "archive is gzip")
members = {}
data = {}  # small text files, by name
SMALL = {
    "etc/default/locale", "etc/wsl.conf", "etc/wsl-distribution.conf", "etc/passwd", "etc/shadow", "etc/group", "etc/subuid",
    "etc/subgid", "etc/machine-id", "etc/wei/config.yaml", "etc/wei/storage.conf",
    "etc/apt/preferences.d/incus-pin", "etc/apt/sources.list.d/zabbly-incus-stable.sources",
    "etc/apt/keyrings/zabbly.asc", "usr/lib/wei/incus-version", "etc/sudoers", "etc/sudoers.d/README",
    "usr/lib/wei/file-capabilities", "var/lib/dpkg/status",
    "usr/lib/wei/wei-storage", "usr/lib/wei/oobe.sh",
    "usr/lib/wei/open", "etc/profile.d/wei-browser.sh", "usr/lib/wei/windows-ssh-agent",
    "etc/environment.d/90-wei-browser.conf", "etc/bash.bashrc",
    "usr/lib/systemd/system/wei-storage.service",
    "usr/lib/systemd/system/weid.service",
    "usr/lib/systemd/system/incus.service.d/wei.conf",
    "usr/lib/systemd/system/weid.service.d/wei-storage.conf",
    "usr/lib/wei/wei-firmware", "etc/wei/firmware.conf",
    "usr/lib/systemd/system/wei-firmware.service",
    "usr/lib/systemd/system/wei-tailscale.service",
    "usr/lib/systemd/system/wei-obi.service",
}
# Members whose sha256 is taken while the archive is read, without writing them out (OBI's program is about 150 MB).
HASHED = {"usr/libexec/wei/obi"}
REPO = os.path.dirname(os.path.dirname(HERE))
hashes = {}
# What is taken out of the archive to be run or read: the programs (run by
# packaging/verify-binaries.sh) and the licence notices.
EXTRACT = {"usr/bin/weid", "usr/bin/wei", "usr/share/doc/wei/THIRD_PARTY_NOTICES.txt",
           "usr/libexec/wei/wei-logd", "usr/share/doc/wei/THIRD_PARTY_NOTICES-wei-logd.txt"}
scratch = tempfile.mkdtemp(prefix="wei-wslverify.")
extracted = {}
icons = {}
relay_exe = None  # wei-pipe-relay.exe, whole (about 2 MB)
with tarfile.open(WSL, "r:gz") as tar:
    for m in tar:
        members[m.name] = m
        if m.name in EXTRACT and m.isreg():
            # One folder for each, with the file's own name (two packages have a THIRD_PARTY_NOTICES.txt, and
            # the command shows the name it was started as).
            os.makedirs(os.path.join(scratch, m.name.replace("/", "_")))
            dest = os.path.join(scratch, m.name.replace("/", "_"), os.path.basename(m.name))
            with open(dest, "wb") as out:
                shutil.copyfileobj(tar.extractfile(m), out)
            os.chmod(dest, 0o755)
            extracted[m.name] = dest
        if m.name in HASHED and m.isreg():
            h = hashlib.sha256()
            src = tar.extractfile(m)
            for chunk in iter(lambda: src.read(1 << 20), b""):
                h.update(chunk)
            hashes[m.name] = h.hexdigest()
        if m.name == "usr/lib/wei/wei-pipe-relay.exe" and m.isreg():
            relay_exe = tar.extractfile(m).read()
        if m.name == "usr/lib/wei/wei.ico" and m.isreg():
            icons[m.name] = tar.extractfile(m).read()
        if (m.name in SMALL or m.name.startswith("etc/sudoers.d/")) and m.isreg():
            data[m.name] = tar.extractfile(m).read().decode("utf-8", "replace")
text = lambda n: data.get(n, "")


def has(n):
    return n in members


def mode(n):
    return members[n].mode & 0o7777 if n in members else None


# --- layout and ownership ----------------------------------------------------
check(has("etc") and has("usr") and not any(n.startswith(("./", "/")) for n in members),
      "archive root is the root of the filesystem (no ./ or / prefix)")
check(all(m.uname == "" and m.gname == "" for m in members.values()), "owners are numeric only")
odd = [n for n, m in members.items() if (m.uid >= 1000 and m.uid != 65534) or (m.gid >= 1000 and m.gid != 65534)]
check(not odd, "no file owned by a UID/GID of 1000 or more (no build-user leaks)", ", ".join(odd[:5]))

# --- WSL configuration ---------------------------------------------------------
wsl = text("etc/wsl.conf")
check(re.findall(r"(?m)^LANG=(.*)$", text("etc/default/locale")) == ["C.UTF-8"] and has("usr/lib/locale/C.utf8/LC_CTYPE"),
      "/etc/default/locale: LANG=C.UTF-8, which the image has (else WSL hands on the language of Windows, and bash warns)")
check(re.search(r"(?ms)^\[boot\][^\[]*^systemd\s*=\s*true\s*$", wsl) is not None, "/etc/wsl.conf: [boot] systemd=true")
for n in ("etc/wsl.conf", "etc/wsl-distribution.conf"):
    m = members.get(n)
    check(m is not None and m.mode & 0o7777 == 0o644 and m.uid == 0 and m.gid == 0, "/%s is root:root 0644" % n)
dist = text("etc/wsl-distribution.conf")
oobe = re.search(r"(?m)^command\s*=\s*(\S+)\s*$", dist)
check(oobe is not None and oobe.group(1).lstrip("/") in members and mode(oobe.group(1).lstrip("/")) & 0o111 != 0,
      "wsl-distribution.conf: oobe command exists and is executable", oobe.group(1) if oobe else "none")
# 10000 and not the usual 1000: WSL 2 distributions share one cgroup tree, so another distribution's UID 1000 user
# would share user@1000.service with ours (see oobe.sh). The number must agree with oobe.sh (checked below).
m_uid = re.search(r"(?m)^defaultUid\s*=\s*(\d+)\s*$", dist)
check(m_uid is not None and m_uid.group(1) == "10000", "wsl-distribution.conf: defaultUid = 10000 (not 1000)")
# The MSIX launcher checks this exact registration after Windows opens the bundled image.
check(re.findall(r"(?m)^defaultName[ \t]*=[ \t]*(\S+)", dist) == ["wei"],
      "wsl-distribution.conf: defaultName = wei")
icon = re.search(r"(?m)^icon[ \t]*=[ \t]*(\S+)\s*$", dist)
check(icon is not None and icon.group(1).lstrip("/") in members, "wsl-distribution.conf: the icon is in the image", icon.group(1) if icon else "none")
if icon is not None and icon.group(1).lstrip("/") in icons:
    ico = icons[icon.group(1).lstrip("/")]
    count = int.from_bytes(ico[4:6], "little") if ico[:4] == b"\0\0\1\0" else 0
    sizes = sorted((ico[6 + 16 * i] or 256) for i in range(count))
    check(sizes == [24, 32, 48, 64, 256], "the icon is an .ico with 24, 32, 48, 64 and 256 px (no 16)", str(sizes))

# --- things that must not be there --------------------------------------------------
check(not has("etc/resolv.conf"), "no /etc/resolv.conf")
check(not any(re.match(r"(boot/(vmlinu|initr|System)|usr/lib/modules/[^/]+/vmlinuz|vmlinuz|initrd)", n) for n in members),
      "no kernel or initramfs")
check(not has("etc/hostname") and not has("etc/hosts"), "no /etc/hostname or /etc/hosts")
check(text("etc/machine-id").strip() == "", "/etc/machine-id is empty")
check(not [n for n in members if n.startswith("etc/ssh/ssh_host_")], "no SSH host keys")

# --- accounts -----------------------------------------------------------------------
passwd = [l.split(":") for l in text("etc/passwd").splitlines() if l]
check(any(p[0] == "root" and p[2] == "0" for p in passwd), "root user with UID 0 in /etc/passwd")
check(not any(p[2] in ("1000", "10000") for p in passwd), "no UID 1000 or 10000 account (the first-run script creates it)")
shadow = [l.split(":") for l in text("etc/shadow").splitlines() if l]
check(shadow and not any("$" in s[1] for s in shadow), "/etc/shadow has no password hashes")
root = [s for s in shadow if s[0] == "root"]
check(root and root[0][1][:1] in ("!", "*"), "root account is locked", root[0][1] if root else "no root")
for n in ("etc/subuid", "etc/subgid"):
    rows = [l.split(":") for l in text(n).splitlines() if l.startswith("root:")]
    check(any(int(r[2]) >= 65536 for r in rows), "/%s: root has a default unprivileged range" % n)

# --- nothing that only suits a container build ---------------------------------------
for n in ("usr/sbin/policy-rc.d", "etc/dpkg/dpkg.cfg.d/docker-apt-speedup"):
    check(n not in members, "/%s is not in the image" % n)

# --- systemd -------------------------------------------------------------------------
for d in ("etc/systemd/system", "etc/systemd/user"):
    bad = [u for u in MASKED if not (u_m := members.get("%s/%s" % (d, u))) or not u_m.issym() or u_m.linkname != "/dev/null"]
    check(not bad, "/%s masks all %d listed units" % (d, len(MASKED)), ", ".join(bad))
for u in ("weid.service", "wei-storage.service"):
    m = members.get("etc/systemd/system/multi-user.target.wants/" + u)
    check(m is not None and m.issym(), "%s is enabled at boot" % u)
check(has("etc/systemd/system/sockets.target.wants/incus.socket"), "incus.socket is enabled")
dropin = text("usr/lib/systemd/system/incus.service.d/wei.conf")
dp_all = {}
for k, v in re.findall(r"(?m)^(After|Wants|Requires|Before|BindsTo|PartOf)=(.*)$", dropin):
    dp_all.setdefault(k, set()).update(v.split())
need = {"wei-storage.service", "weid.service"}
check(need <= dp_all.get("After", set()) and need <= dp_all.get("Wants", set()),
      "incus.service drop-in: After= and Wants= storage unit and weid")
check(not any("incus.socket" in v for v in dp_all.values()), "incus.service drop-in does not mention incus.socket")
d2 = text("usr/lib/systemd/system/weid.service.d/wei-storage.conf")
check("After=wei-storage.service" in d2, "weid orders itself after the storage unit")
daemon_unit = text("usr/lib/systemd/system/weid.service")
check(re.search(r"(?m)^Type=notify", daemon_unit) is not None and not re.search(r"(?m)^(PartOf|BindsTo)=", daemon_unit),
      "weid.service: Type=notify, no PartOf/BindsTo")
st = text("usr/lib/systemd/system/wei-storage.service")
check(re.search(r"(?m)^Type=oneshot", st) is not None and "wei-storage start" in st,
      "storage unit is a oneshot running the storage script")

# --- provisioning config ----------------------------------------------------------------
cfg = text("etc/wei/config.yaml")
check(re.search(r"(?m)^incusos_api:\s*true\s*$", cfg) is not None, "config.yaml: incusos_api true")
check(re.search(r"(?m)^bootstrap:\s*true\s*$", cfg) is not None, "config.yaml: bootstrap true")
check(re.search(r"(?ms)^storage:\s*\n\s+pool:\s*local\s*$", cfg) is not None, "config.yaml: storage pool local")
check(re.search(r"(?ms)^storage:\s*\n(\s+#[^\n]*\n)*\s+pool:\s*local\s*\n(\s+#[^\n]*\n)*\s+path:\s*/var/lib/wei-storage/pool\s*$", cfg) is not None,
      "config.yaml: storage.path is /var/lib/wei-storage/pool")
check(not has("var/lib/incus-os"), "/var/lib/incus-os is absent (the daemon creates it with its marker)")
check(not has("var/lib/wei-storage") or not [n for n in members if n.startswith("var/lib/wei-storage/")],
      "the pool mount point holds nothing")
check(not [n for n in members if n.startswith("var/lib/wei-images/")], "no storage image in the archive")
check(re.search(r"(?m)^STORAGE_SIZE=\d+[MGT]\s*$", text("etc/wei/storage.conf")) is not None,
      "storage.conf has a STORAGE_SIZE")
sscript = text("usr/lib/wei/wei-storage")
check("STORAGE_MOUNT=${STORAGE_MOUNT:-/var/lib/wei-storage}" in sscript
      and "STORAGE_DIR=${STORAGE_DIR:-/var/lib/wei-images}" in sscript,
      "storage script: image in /var/lib/wei-images, mount at /var/lib/wei-storage")

# --- scripts ------------------------------------------------------------------------------
for n in ("usr/lib/wei/wei-storage", "usr/lib/wei/oobe.sh", "usr/lib/wei/wait-ready",
          "usr/lib/wei/open", "usr/lib/wei/install-opener"):
    check(has(n) and mode(n) == 0o755 and members[n].uid == 0, "/%s is root-owned 0755" % n)
s = text("usr/lib/wei/wei-storage")
check("mkfs.btrfs -q -L" in s and not re.search(r"mkfs\.btrfs[^\n]* -f\b", s), "storage script never forces mkfs")
check("blkid -p" in s and ".partial" in s, "storage script probes signatures and uses a temporary file")
o = text("usr/lib/wei/oobe.sh")
check("wei init" in o and "wei up" in o and "weid ui" in o,
      "oobe.sh's next steps name wei init and up, and weid ui")
check("useradd --uid" in o and "incus-admin" in o and "sudo" in o and "NAME_RE" in o, "oobe.sh creates a validated user in sudo and incus-admin")
m_oobe = re.search(r"(?m)^readonly UID_WANTED=(\d+)\s*$", o)
check(m_oobe is not None and m_uid is not None and m_oobe.group(1) == m_uid.group(1),
      "oobe.sh UID_WANTED equals defaultUid in wsl-distribution.conf", m_oobe.group(1) if m_oobe else "none")
check("LEGACY_UID=1000" in o, "oobe.sh still accepts an account with UID 1000 from older images")
check("--user" in o and "--no-password" in o and "--password-hash-stdin" in o and "--help" in o,
      "oobe.sh has the unattended options")
check("visudo -c" in o and "chpasswd -e" in o and "0440" in o,
      "oobe.sh checks sudoers with visudo, sets hashes with chpasswd -e, mode 0440")
check(re.search(r'"\$HASH"\s*\|\s*chpasswd -e', o) is not None and "--password " not in o,
      "oobe.sh gives chpasswd the hash on standard input, and takes no plain password")
sudoers = [n for n in members if n.startswith("etc/sudoers.d/") and members[n].isreg()]
check(not any("NOPASSWD" in tar_text for tar_text in [text(n) for n in sudoers]),
      "no passwordless sudo is built into the image")

# --- the Windows ssh-agent for forwarding (docs/ssh-agent.md, docs/windows.md) ----------------------------------------
# The daemon's ssh_agent.command is a script that starts the Windows relay as a unit of its own. The relay is a Windows
# program (WSL's interop runs it): a PE file for x86-64.
check(re.search(r"(?ms)^ssh_agent:\s*\n(\s+#[^\n]*\n)*\s+command:\s*\[\s*/usr/lib/wei/windows-ssh-agent\s*\]\s*$", cfg) is not None,
      "config.yaml: ssh_agent.command is /usr/lib/wei/windows-ssh-agent")
wa = text("usr/lib/wei/windows-ssh-agent")
check(has("usr/lib/wei/windows-ssh-agent") and mode("usr/lib/wei/windows-ssh-agent") == 0o755 and members["usr/lib/wei/windows-ssh-agent"].uid == 0,
      "/usr/lib/wei/windows-ssh-agent is root-owned 0755")
check('"$systemd_run" --pipe' in wa and "AF_VSOCK" in wa and "NoNewPrivileges=yes" in wa
      and "/usr/lib/wei/wei-pipe-relay.exe" in wa,
      "windows-ssh-agent runs the relay as a unit of its own that may use AF_VSOCK (interop needs it; the daemon's unit does not allow it)")
check(not re.search(r"(?m)^RestrictAddressFamilies=.*VSOCK", daemon_unit) and "AF_VSOCK" not in text("usr/lib/systemd/system/weid.service.d/wei-storage.conf"),
      "the daemon's unit stays without AF_VSOCK")
pe_ok = False
if relay_exe is not None and len(relay_exe) > 4096 and relay_exe[:2] == b"MZ":
    off = struct.unpack("<I", relay_exe[0x3c:0x40])[0]
    pe_ok = relay_exe[off:off + 4] == b"PE\0\0" and struct.unpack("<H", relay_exe[off + 4:off + 6])[0] == 0x8664
check(pe_ok, "/usr/lib/wei/wei-pipe-relay.exe is a Windows x86-64 program")
check(has("usr/lib/wei/wei-pipe-relay.exe") and mode("usr/lib/wei/wei-pipe-relay.exe") == 0o755 and members["usr/lib/wei/wei-pipe-relay.exe"].uid == 0,
      "/usr/lib/wei/wei-pipe-relay.exe is root-owned 0755 (interop runs a file that is executable)")

# --- opening Windows programs: $BROWSER, xdg-open, explorer.exe -------------------------------
def link_to(n, target):
    m = members.get(n)
    if m is None or not m.issym():
        return False
    resolved = os.path.normpath(os.path.join("/" + os.path.dirname(n), m.linkname)) if not m.linkname.startswith("/") else m.linkname
    return resolved == target


for n in ("usr/lib/wei/browser", "usr/local/bin/xdg-open", "usr/local/bin/explorer.exe"):
    check(link_to(n, "/usr/lib/wei/open"), "/%s is a link to the opener script" % n)
check(link_to("etc/alternatives/x-www-browser", "/usr/lib/wei/browser")
      and link_to("etc/alternatives/www-browser", "/usr/lib/wei/browser"),
      "x-www-browser and www-browser alternatives point to the browser entry")
op = text("usr/lib/wei/open")
check("url.dll,FileProtocolHandler" in op and "rundll32.exe" in op, "opener starts web addresses with rundll32 url.dll,FileProtocolHandler")
check(not re.search(r"(?m)^[^#]*\b(eval|cmd\.exe|powershell|pwsh)", op),
      "opener has no eval, cmd.exe or PowerShell")
check(re.search(r"http \| https \| mailto", op) is not None and "refusing to open" in op, "opener allows only http, https and mailto addresses")
check("/mnt/c" not in re.sub(r"(?m)^\s*#.*$", "", op), "opener does not assume /mnt/c")
check("BROWSER=/usr/lib/wei/browser" in text("etc/profile.d/wei-browser.sh")
      and '[ -z "${BROWSER:-}" ]' in text("etc/profile.d/wei-browser.sh"),
      "login shells set BROWSER, unless it is set already")
check("BROWSER=/usr/lib/wei/browser" in text("etc/environment.d/90-wei-browser.conf"),
      "systemd user sessions get BROWSER from environment.d")
check("wei-browser.sh" in text("etc/bash.bashrc"), "interactive non-login bash also sets BROWSER (/etc/bash.bashrc)")

# --- Incus and packages -----------------------------------------------------------------------
pinned = open(VERSION_FILE).read().strip()
check(text("usr/lib/wei/incus-version").strip() == pinned, "recorded Incus version equals %s" % pinned)
check(("Pin: version %s" % pinned) in text("etc/apt/preferences.d/incus-pin"), "apt pin holds Incus at the recorded version")
pkgs = {}
pkgdepends = {}
for block in text("var/lib/dpkg/status").split("\n\n"):
    f = dict(re.findall(r"(?m)^([A-Za-z-]+): (.*)$", block))
    if f.get("Status", "").endswith("installed") and "Package" in f:
        pkgs[f["Package"]] = f.get("Version", "")
        pkgdepends[f["Package"]] = f.get("Depends", "")
for p in ("incus", "incus-base", "incus-client", "incus-ui-canonical"):
    check(pkgs.get(p) == pinned, "package %s is exactly %s" % (p, pinned), pkgs.get(p, "not installed"))
check("wei" in pkgs, "wei package installed (%s)" % pkgs.get("wei", "-"))
check("vagrant" not in pkgs, "no vagrant package installed")

# --- the log store: a plugin, whose program is part of the package wei -----------------------------
# There is no package wei-logs, no unit and no user of it: the store program (wei-logd) sits in /usr/libexec/wei and the daemon pushes it into the
# container of the plugin imbh, once a person has turned the plugin on. Nothing of it runs or listens on this computer.
check("wei-logs" not in pkgs, "there is no package wei-logs (the store program is part of wei)")
lp = "usr/libexec/wei/wei-logd"
check(has(lp) and members[lp].isreg() and mode(lp) == 0o755 and members[lp].uid == 0 and members[lp].gid == 0,
      "/%s is a root-owned 0755 file" % lp)
n = "usr/share/doc/wei/THIRD_PARTY_NOTICES-wei-logd.txt"
check(has(n) and members[n].isreg() and members[n].size > 0 and members[n].uid == 0, "/%s present, root-owned" % n)
leftovers = [n for n in members if "wei-logd" in n and n not in (lp, "usr/share/doc/wei/THIRD_PARTY_NOTICES-wei-logd.txt")]
check(not leftovers, "no unit, user, socket or data folder of the old log store package is in the image", ", ".join(leftovers[:4]))
check(not [p for p in passwd if p[0] == "wei-logd"], "no user wei-logd")
# --- OBI (eBPF instrumentation) and its helper: part of the wei package, started at boot, doing nothing until the daemon asks --------------
# The program is the release's, byte for byte (its sha256 is pinned in scripts/obi.sha256); the helper runs it, for containers, as the user wei-obi.
pins = {}
with open(os.path.join(REPO, "scripts", "obi.sha256"), encoding="utf-8") as f:
    for line in f:
        if line.strip() and not line.startswith("#"):
            a = line.split()
            pins[a[1]] = a[0]
obi_version = re.search(r"(?m)^OBI_VERSION=(\S+)$", open(os.path.join(REPO, "scripts", "obi.versions"), encoding="utf-8").read()).group(1)
for n in ("usr/libexec/wei/obi", "usr/libexec/wei/wei-obi"):
    check(has(n) and members[n].isreg() and mode(n) == 0o755 and members[n].uid == 0 and members[n].gid == 0, "/%s is a root-owned 0755 file" % n)
check(hashes.get("usr/libexec/wei/obi") == pins.get("obi-v%s-linux-amd64/obi" % obi_version),
      "/usr/libexec/wei/obi is the program of OBI %s that scripts/obi.sha256 pins" % obi_version, hashes.get("usr/libexec/wei/obi", "not read"))
n = "usr/lib/systemd/system/wei-obi.service"
check(has(n) and members[n].isreg() and members[n].size > 0 and members[n].uid == 0, "/%s present, root-owned" % n)
ounit = text(n)
check(re.search(r"(?m)^ExecStart=/usr/libexec/wei/wei-obi ", ounit) is not None and "--program=/usr/libexec/wei/obi" in ounit
      and re.search(r"(?m)^NoNewPrivileges=yes\s*$", ounit) is not None and re.search(r"(?m)^AmbientCapabilities=\s*$", ounit) is not None,
      "OBI's unit starts the helper with OBI beside it, with NoNewPrivileges and no ambient capability")
m = members.get("etc/systemd/system/multi-user.target.wants/wei-obi.service")
check(m is not None and m.issym(), "wei-obi.service is enabled at boot (the helper runs nothing until the daemon asks)")
check("wei-obi" not in text("usr/lib/systemd/system/weid.service"), "weid.service does not name wei-obi.service (the daemon does not need the optional package)")
obi_users = [p for p in passwd if p[0] == "wei-obi"]
check(len(obi_users) == 1 and obi_users[0][6].endswith("nologin") and 0 < int(obi_users[0][2]) < 1000,
      "user wei-obi exists: a system user, no login shell")
check("util-linux" in pkgs, "util-linux is installed (nsenter, unshare and setpriv, which the helper runs)")
obi_docs = [n for n in members if n.startswith("usr/share/doc/wei-obi/obi/NOTICES/") and members[n].isreg()]
check(all(has("usr/share/doc/wei-obi/obi/" + f) and members["usr/share/doc/wei-obi/obi/" + f].size > 0 for f in ("LICENSE", "NOTICE"))
      and len(obi_docs) > 50 and has("usr/share/doc/wei-obi/obi/NOTICES/bpf/bpfcore/LICENSE.GPL-2.0-only"),
      "the release's LICENSE, NOTICE and NOTICES folder are in /usr/share/doc/wei-obi/obi (%d texts)" % len(obi_docs))
for n in ("usr/share/doc/wei-obi/copyright", "usr/share/doc/wei-obi/THIRD_PARTY_NOTICES.txt", "usr/lib/sysusers.d/wei-obi.conf"):
    check(has(n) and members[n].isreg() and members[n].size > 0 and members[n].uid == 0, "/%s present, root-owned" % n)
check(pkgs.get("wei-obi") == pkgs.get("wei") and "wei-obi" in pkgs, "the package wei-obi is installed, at the version of wei (%s)" % pkgs.get("wei-obi", "not installed"))
check(not [n for n in members if n.startswith("usr/share/doc/wei/obi")], "wei's own documents hold no OBI folder (it is wei-obi's)")
check(not [n for n in members if n.startswith(("run/wei-obi", "var/lib/wei-obi"))], "no socket and no state of the helper in the archive")
# --- the Tailscale host program: part of the wei package, off until a person turns it on ------------
# There is no package of its own: the image has the program and its units with the daemon's, and nothing of it runs or
# listens until `wei tailnet on` (no [Install] section, so nothing is enabled).
check("wei-tailscale" not in pkgs, "there is no package wei-tailscale (the program is part of wei)")
tp = "usr/libexec/wei/wei-tailscale"
check(has(tp) and members[tp].isreg() and mode(tp) == 0o755 and members[tp].uid == 0 and members[tp].gid == 0,
      "/%s is a root-owned 0755 file" % tp)
for n in ("usr/lib/systemd/system/wei-tailscale.service", "usr/lib/systemd/system/wei-tailscale.path",
          "usr/lib/systemd/system/wei-tailscale-reload.service", "etc/wei/tailscale.env"):
    check(has(n) and members[n].isreg() and members[n].size > 0 and members[n].uid == 0, "/%s present, root-owned" % n)
tsvc = text("usr/lib/systemd/system/wei-tailscale.service")
check(re.search(r"(?m)^\[Install\]", tsvc) is None and re.search(r"(?m)^User=wei-tailscale\s*$", tsvc) is not None,
      "Tailscale service: runs as wei-tailscale, no [Install] section")
started = [n for n, mm in members.items() if mm.issym() and n.startswith("etc/systemd/system/")
           and os.path.basename(n).startswith("wei-tailscale")]
check(not started, "no Tailscale unit is enabled or started at boot (the daemon starts them when the feature is turned on)", ", ".join(started))
ts_users = [p for p in passwd if p[0] == "wei-tailscale"]
check(len(ts_users) == 1 and ts_users[0][6].endswith("nologin") and 0 < int(ts_users[0][2]) < 1000,
      "user wei-tailscale exists: a system user, no login shell")
check(not [n for n in members if n.startswith("run/wei/narrow.sock") or n.startswith("var/lib/wei-tailscale/")],
      "no narrow socket and no device state in the archive")
cfgt = text("etc/wei/config.yaml")
check(re.search(r"(?m)^\s*enabled:\s*true", cfgt.split("tailscale:", 1)[1]) is None if "tailscale:" in cfgt else True,
      "config.yaml does not turn the Tailscale feature on")
cfg0 = text("etc/wei/config.yaml")
check(re.search(r"(?m)^logs:", cfg0) is None or re.search(r"(?m)^logs:\s*\n\s+store:\s*(auto|remote)\s*$", cfg0) is not None,
      "config.yaml does not turn the log store off (logs.store is auto by default)")
for p in ("systemd", "systemd-sysv", "btrfs-progs", "openssh-client", "sudo", "ca-certificates", "iproute2", "nftables", "kmod", "dbus"):
    check(p in pkgs, "package %s installed" % p)
check(not any(p.startswith(("linux-image", "linux-base")) for p in pkgs), "no kernel package installed")
# The Vagrant-compatible command line, and what it needs: "ssh" opens ssh. It reads Vagrantfiles
# with a Ruby of its own, so the image has no Ruby (about 32 MB), and the checks below run it
# without one.
cli = members.get("usr/bin/wei")
check(cli is not None and cli.isreg() and cli.mode & 0o7777 == 0o755 and cli.uid == 0 and cli.gid == 0,
      "/usr/bin/wei is a root-owned 0755 file (not a link)")
check(has("usr/bin/ssh"), "/usr/bin/ssh is present (wei ssh runs it)")
# The firmware without SMM for VMs without secure boot on AMD under Hyper-V (wei-firmware).
check("ovmf" in pkgs, "package ovmf installed (the firmware without SMM that wei-firmware links)")
check(has("usr/share/OVMF/OVMF_CODE_4M.fd") and has("usr/share/OVMF/OVMF_VARS_4M.fd"),
      "/usr/share/OVMF/OVMF_CODE_4M.fd and OVMF_VARS_4M.fd are in the image")
check(has("usr/share/doc/ovmf/copyright"), "ovmf's copyright file is in the image (its licences are not repeated in the notices)")
fw = text("usr/lib/wei/wei-firmware")
check(has("usr/lib/wei/wei-firmware") and mode("usr/lib/wei/wei-firmware") == 0o755
      and members["usr/lib/wei/wei-firmware"].uid == 0,
      "wei-firmware is a root-owned 0755 file")
rev = re.search(r"(?m)^REVIEWED_INCUS=(\S+)$", fw)
upstream = re.sub(r"^[0-9]+:", "", pinned)
check(rev is not None and (upstream == rev.group(1) or upstream.startswith(rev.group(1) + "-") or upstream.startswith(rev.group(1) + ".")),
      "wei-firmware was written for the pinned Incus (REVIEWED_INCUS=%s, pinned %s)" % (rev.group(1) if rev else "?", pinned),
      "read the firmware lists of the new Incus (edk2/driver_edk2.go), run test-firmware.sh, then change REVIEWED_INCUS")
# The names the links use must be free in Zabbly's folder, and what secure boot needs must be there: a
# Zabbly package that starts shipping them would change which VMs get which firmware.
zq = "opt/incus/share/qemu/"
check(has(zq + "OVMF_CODE.4MB.fd") and has(zq + "OVMF_VARS.4MB.fd") and has(zq + "OVMF_VARS.4MB.ms.fd"),
      "Incus's own firmware (OVMF_CODE.4MB.fd, OVMF_VARS.4MB.fd, OVMF_VARS.4MB.ms.fd) is in /opt/incus/share/qemu")
taken = [n for n in ("OVMF_CODE_4M.secboot.fd", "OVMF_VARS_4M.fd", "OVMF_VARS_4M.secboot.fd") if has(zq + n)]
check(not taken, "the names wei-firmware links are free in /opt/incus/share/qemu (links are made at boot)", ", ".join(taken))
check("wei-firmware.service" in dp_all.get("Wants", set()) and "wei-firmware.service" in dp_all.get("After", set()),
      "incus.service drop-in: Wants= and After= the firmware unit")
m = members.get("etc/systemd/system/multi-user.target.wants/wei-firmware.service")
check(m is not None and m.issym(), "wei-firmware.service is enabled at boot")
fu = text("usr/lib/systemd/system/wei-firmware.service")
check(re.search(r"(?m)^Type=oneshot", fu) is not None and "wei-firmware apply" in fu,
      "firmware unit is a oneshot running the firmware script")
check(re.search(r"(?m)^smm=auto\s*$", text("etc/wei/firmware.conf")) is not None, "firmware.conf: smm=auto")
check("ruby" not in pkgs and not any(re.match(r"usr/bin/ruby[0-9.]*$", n) for n in members),
      "the image has no Ruby (the command has its own)")
for n in ("usr/share/bash-completion/completions/wei", "usr/share/zsh/vendor-completions/_wei",
          "usr/share/doc/wei/cli.md", "usr/share/doc/wei/screens.md", "usr/share/doc/wei/mcp.md"):
    check(has(n) and members[n].isreg() and members[n].size > 0, "/%s present" % n)
# The command shows the name it was started as, so a link called vagrant would be a choice for the user, not for us.
vag = [n for n in members if os.path.basename(n) == "vagrant" and (n.startswith(("usr/bin/", "usr/local/", "bin/", "usr/sbin/", "sbin/")))]
check(not vag, "no vagrant command or link in the image", ", ".join(vag))
for n in ("usr/bin/weid", "usr/bin/incus", "opt/incus/bin/incusd", "opt/incus/bin/qemu-system-x86_64",
          "opt/incus/bin/virtiofsd", "opt/incus/share/qemu/OVMF_CODE.4MB.fd", "usr/sbin/mkfs.btrfs", "usr/bin/ssh",
          "usr/bin/sudo", "usr/sbin/blkid", "usr/bin/mountpoint"):
    check(has(n) or has(n.replace("usr/sbin", "sbin")) or has(n.replace("usr/bin", "bin")), "/%s present" % n)
sudo = members.get("usr/bin/sudo")
check(sudo is not None and sudo.mode & 0o4000, "sudo keeps its setuid bit")

for n in ("copyright", "LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt", "changelog.gz", "install.md", "install-wsl.md", "api-compat.md",
          "vagrant-compat.md", "windows.md", "web-terminal.md", "README.md", "getting-started.md", "web-ui.md",
          "configuration.md", "features.md", "usage.md", "logs.md", "mcp-screens.md", "mcp-scripts.md", "openapi.yaml"):
    check(has("usr/share/doc/wei/" + n), "/usr/share/doc/wei/%s present" % n)
for n in ("usr/share/man/man1/wei.1.gz", "usr/share/man/man8/weid.8.gz"):
    check(has(n), "/%s present (the base image's dpkg configuration skips man pages unless the build lets them through)" % n)

# --- the programs run, and the notices are complete ----------------------------------------------------
root = os.path.dirname(HERE)
if "usr/bin/weid" in extracted and "usr/bin/wei" in extracted:
    # The same checks as for the .deb: no fake engine, the web UI with the screen viewer and a policy that
    # lets it run, the command's version and `mcp --help`, and a Vagrantfile read with no Ruby on the computer.
    p = subprocess.run(["bash", os.path.join(root, "verify-binaries.sh"), extracted["usr/bin/weid"],
                        extracted["usr/bin/wei"]], capture_output=True, text=True)
    for line in p.stdout.splitlines():
        if line.startswith("FAIL"):
            print(line)
    check(p.returncode == 0, "the daemon and the command line in the image run and pass verify-binaries.sh",
          "\n".join(p.stdout.splitlines()[-12:] + p.stderr.splitlines()[-5:]))
else:
    check(False, "the daemon and the command line can be taken out of the archive")
lprog = extracted.get("usr/libexec/wei/wei-logd")
if lprog:
    # The store program of the logs plugin: a dynamically linked glibc program that links no runtime/cgo and wants glibc 2.35 or
    # older (it runs in the plugin's container, on the box image's C library); run here only when this computer's glibc is new
    # enough (the checks of the package ran it already).
    fo = subprocess.run(["file", "-b", lprog], capture_output=True, text=True).stdout
    check("ELF 64-bit" in fo and "x86-64" in fo and "dynamically linked" in fo, "the log store program is a dynamically linked x86-64 ELF", fo)
    sym = subprocess.run(["objdump", "-T", lprog], capture_output=True, text=True).stdout
    vers = sorted(set(re.findall(r"GLIBC_([0-9][0-9.]*)", sym)), key=lambda v: [int(x) for x in v.split(".")])
    check(bool(vers) and [int(x) for x in vers[-1].split(".")] <= [2, 35], "the log store program asks for glibc 2.35 or older", ", ".join(vers[-3:]))
    check(b"runtime/cgo." not in open(lprog, "rb").read(), "the log store program links no runtime/cgo")
    r = subprocess.run([lprog, "--version"], capture_output=True, text=True)
    if r.returncode == 0:
        check("wei-logd" in r.stdout, "the log store program runs and names itself (%s)" % r.stdout.strip()[:60])
    else:
        skip("the log store program runs", "it does not run on this computer (glibc older than 2.35?): %s" % (r.stderr or r.stdout)[:80].strip())
else:
    check(False, "the log store program can be taken out of the archive")
ln = extracted.get("usr/share/doc/wei/THIRD_PARTY_NOTICES-wei-logd.txt")
if ln:
    p = subprocess.run([sys.executable, "-I", os.path.join(root, "imbh", "notices.py"), "verify", ln], capture_output=True, text=True)
    check(p.returncode == 0, "THIRD_PARTY_NOTICES-wei-logd.txt holds the Go modules, IMBH, bao and the Rust crates, with texts", (p.stderr or p.stdout)[-600:])
else:
    check(False, "THIRD_PARTY_NOTICES-wei-logd.txt can be taken out of the archive")
if "usr/share/doc/wei/THIRD_PARTY_NOTICES.txt" in extracted:
    p = subprocess.run([sys.executable, "-I", os.path.join(root, "notices", "notices.py"), "verify",
                        extracted["usr/share/doc/wei/THIRD_PARTY_NOTICES.txt"]], capture_output=True, text=True)
    check(p.returncode == 0, "THIRD_PARTY_NOTICES.txt has every dependency, with its licence text", (p.stderr or p.stdout)[-600:])
shutil.rmtree(scratch, ignore_errors=True)

# --- repository key ------------------------------------------------------------------------------
src = text("etc/apt/sources.list.d/zabbly-incus-stable.sources")
check("Signed-By: /etc/apt/keyrings/zabbly.asc" in src and "pkgs.zabbly.com/incus/stable" in src, "Zabbly stable source uses the pinned key file")
if shutil.which("gpg") and has("etc/apt/keyrings/zabbly.asc"):
    out = subprocess.run(["gpg", "--batch", "--show-keys", "--with-colons"], input=text("etc/apt/keyrings/zabbly.asc"),
                         capture_output=True, text=True).stdout
    fpr = [l.split(":")[9] for l in out.splitlines() if l.startswith("fpr:")][:1]
    check(fpr == [ZABBLY_FPR] and out.count("\npub:") + out.startswith("pub:") == 1, "repository key fingerprint is %s" % ZABBLY_FPR)
else:
    skip("repository key fingerprint", "gpg not found")

# --- capabilities and set-id bits --------------------------------------------------------------------
recorded = [l.split(" ", 1) for l in text("usr/lib/wei/file-capabilities").splitlines() if l.strip()]
for path, spec in recorded:
    m = members.get(path.lstrip("/"))
    raw = m.pax_headers.get(XATTR) if m else None
    b = raw.encode("utf-8", "surrogateescape") if raw is not None else b""
    # Version 2 (20 bytes) has no owner. Version 3 (24 bytes) names the user
    # namespace's root: only 0 is right outside a user namespace, and a
    # rootless build would record its own user's ID there.
    ok = len(b) == 20 and b[:4] == bytes.fromhex("01000002") or \
        len(b) == 24 and b[:4] == bytes.fromhex("01000003") and struct.unpack("<I", b[20:24])[0] == 0
    check(ok, "file capability kept on %s (%s)" % (path, spec.strip()))
if not recorded:
    print("note no file capabilities exist in this image (checked at build time)")
for n in ("usr/bin/newuidmap", "usr/bin/newgidmap"):
    if has(n):
        check(members[n].mode & 0o4000 or members[n].pax_headers.get(XATTR), "%s keeps its setuid bit or capability" % n)

# --- checksum file next to the archive -------------------------------------------------------------------
sumfile = WSL + ".sha256"
if os.path.exists(sumfile):
    h = hashlib.sha256()
    with open(WSL, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    check(open(sumfile).read().split()[0] == h.hexdigest(), "SHA-256 file matches the archive")
else:
    skip("SHA-256 file", "%s not found" % sumfile)

print()
print("%d check(s) failed, %d skipped" % (failures, skipped))
sys.exit(1 if failures else 0)

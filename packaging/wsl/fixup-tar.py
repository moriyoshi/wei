#!/usr/bin/env python3
"""Turn `podman export` output into the archive WSL wants.

    python3 -I fixup-tar.py IN.tar OUT.tar.gz

* Leaves out files the container engine invents (they are bind mounts at run
  time, not part of the image): etc/resolv.conf, etc/hostname, etc/hosts,
  run/.containerenv, .dockerenv.
* Keeps numeric owners only (user and group names are cleared).
* Checks every file capability recorded at build time in
  usr/lib/wei/file-capabilities against the archive, and writes
  any that an export lost (rootless engines can drop them).
* Writes a gzip archive (WSL recommends gzip) with a fixed timestamp so the
  header does not change from run to run.

Prints one line per repaired capability and exits non-zero on anything it
cannot make right.
"""
import gzip
import struct
import sys
import tarfile

CAPS_FILE = "usr/lib/wei/file-capabilities"
DROP = {"etc/resolv.conf", "etc/hostname", "etc/hosts", "run/.containerenv", ".dockerenv"}
XATTR = "SCHILY.xattr.security.capability"

NAMES = """chown dac_override dac_read_search fowner fsetid kill setgid setuid setpcap
linux_immutable net_bind_service net_broadcast net_admin net_raw ipc_lock ipc_owner
sys_module sys_rawio sys_chroot sys_ptrace sys_pacct sys_admin sys_boot sys_nice
sys_resource sys_time sys_tty_config mknod lease audit_write audit_control setfcap
mac_override mac_admin syslog wake_alarm block_suspend audit_read perfmon bpf
checkpoint_restore""".split()
CAP_NUMBER = {"cap_" + n: i for i, n in enumerate(NAMES)}


def encode(spec):
    """'cap_net_raw,cap_chown=ep' -> the 20-byte version 2 security.capability value."""
    names, _, flags = spec.partition("=")
    if not flags or set(flags) - set("eip"):
        raise ValueError("unsupported capability text %r" % spec)
    permitted = inheritable = 0
    for n in names.split(","):
        bit = 1 << CAP_NUMBER[n.strip()]
        if "p" in flags:
            permitted |= bit
        if "i" in flags:
            inheritable |= bit
    magic = 0x02000000 | (1 if "e" in flags else 0)
    raw = struct.pack("<IIIII", magic, permitted & 0xFFFFFFFF, inheritable & 0xFFFFFFFF,
                      permitted >> 32, inheritable >> 32)
    # tarfile keeps PAX values as text; this is the same byte-exact mapping it
    # uses when it reads and writes them.
    return raw.decode("utf-8", "surrogateescape")


def main(src, dst):
    tin = tarfile.open(src, "r:")
    wanted = {}
    try:
        text = tin.extractfile(CAPS_FILE).read().decode()
    except KeyError:
        sys.exit("fixup-tar: %s is missing from the archive" % CAPS_FILE)
    for line in text.splitlines():
        path, _, spec = line.partition(" ")
        if path:
            wanted[path.lstrip("/")] = spec.strip()

    repaired = 0
    seen = set()
    with gzip.GzipFile(filename="", mode="wb", compresslevel=9, mtime=0, fileobj=open(dst, "wb")) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.PAX_FORMAT) as tout:
            for m in tin:
                if m.name in DROP:
                    continue
                m.uname = m.gname = ""
                if m.name in wanted:
                    seen.add(m.name)
                    want = encode(wanted[m.name])
                    if m.pax_headers.get(XATTR) != want:
                        m.pax_headers[XATTR] = want
                        repaired += 1
                        print("repaired file capability on /%s (%s)" % (m.name, wanted[m.name]))
                if m.isreg():
                    tout.addfile(m, tin.extractfile(m))
                else:
                    tout.addfile(m)
    missing = set(wanted) - seen
    if missing:
        sys.exit("fixup-tar: capability files not in the archive: %s" % ", ".join(sorted(missing)))
    print("file capabilities: %d recorded, %d repaired" % (len(wanted), repaired))


if len(sys.argv) != 3:
    sys.exit(__doc__)
main(sys.argv[1], sys.argv[2])

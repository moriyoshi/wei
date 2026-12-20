describe("The script worker, confined as it is under the shipped service unit's restrictions (a copy of them, run as root with systemd-run), can do none of what an escaped worker would want: read the host's secret files (/etc/shadow and a file in the daemon's state directory, standing in for its token file), create, remove, rename or change files, make a socket, start or ptrace a program, use io_uring or the x32 call table, signal or limit the daemon, or fork. The same attempts without the filter are made too, to show that they can succeed.")
targets("podman", "host")
requires("daemon-control")

pid = daemon_pid()

# A file of ours in the daemon's state directory (mode 0600, as its token file
# is): the daemon's own files are not touched.
tokens = "/var/lib/wei/e2e-confinement-secret"
sh("echo secret > %s && chmod 600 %s" % (tokens, tokens))
on_cleanup("rm -f %s" % tokens)

# The restrictions of packaging/deb/weid.service (not the
# capability list's bounding set alone: all of them), as systemd-run properties.
unit = " ".join([
    "-p NoNewPrivileges=yes", "-p ProtectSystem=full", "-p PrivateDevices=yes", "-p ProtectKernelTunables=yes",
    "-p ProtectKernelModules=yes", "-p ProtectKernelLogs=yes", "-p ProtectControlGroups=yes", "-p ProtectClock=yes",
    "-p ProtectHostname=yes", "-p LockPersonality=yes", "-p RestrictRealtime=yes", "-p RestrictSUIDSGID=yes",
    "-p RestrictNamespaces=yes", "-p 'RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK'",
    "-p SystemCallArchitectures=native", "-p SystemCallFilter=@system-service", "-p SystemCallErrorNumber=EPERM",
    "-p 'CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH CAP_FOWNER CAP_NET_BIND_SERVICE'",
])

work = sh("mktemp -d")["output"].strip()
on_cleanup("rm -rf %s" % work)

def probe(extra):
    sh("rm -rf %s/dir && mkdir %s/dir && echo x > %s/victim && rm -f %s/victim.moved" % (work, work, work, work))
    # The output goes through a file: a probe that hangs still shows how far it came.
    out = sh("timeout 60 systemd-run --pipe --wait --collect --quiet -p RuntimeMaxSec=45 %s /usr/bin/weid script-worker-probe --skip-x32 %s --read /etc/shadow --read %s --dir %s/dir --victim %s/victim --pid %d >%s/probe.out 2>&1; echo exit=$? >>%s/probe.out; cat %s/probe.out" %
             (unit, extra, tokens, work, work, pid, work, work, work))["output"]
    res = {}
    for line in out.split("\n"):
        if "=" in line:
            k, v = line.split("=", 1)
            res[k.strip()] = v.strip()
    assert_true("works" in res, "the probe ran to the end:\n" + out)
    return res

conf = probe("")
ctl = probe("--no-filter")
log("confined as: " + conf.get("confined", "?"))

for k in ["open_read_0", "open_read_1", "create", "mkdir", "symlink", "truncate", "chmod", "rename", "unlink", "io_uring_setup", "socket", "execve",
          "ptrace", "fork", "kill_daemon", "tkill_daemon", "tgkill_daemon", "sigqueue_daemon", "pidfd_open_daemon", "prlimit_daemon"]:
    assert_eq(conf[k], "EPERM", "%s in the confined worker" % k)
assert_eq(conf["clone3"], "ENOSYS")
assert_eq(conf["works"], "ok")

# Where root can do it, the same attempt without the filter does: the
# failures above are the filter's.
for k in ["open_read_0", "open_read_1", "create", "mkdir", "symlink", "truncate", "chmod", "rename", "unlink", "socket", "fork", "kill_daemon", "tgkill_daemon", "prlimit_daemon"]:
    assert_eq(ctl[k], "ok", "%s without the filter (the control run)" % k)
for k in ["io_uring_setup", "ptrace", "execve", "pidfd_open_daemon", "tkill_daemon"]:
    if ctl[k] == "EPERM":
        log("%s: refused without the filter too (by the system), so not shown to work" % k)

# The x32 call table, apart: the unit's own SystemCallArchitectures=native
# ends such a call its own way (the process is killed with SIGSYS rather than
# getting EPERM), so it is tried under the unit, under the unit without our
# filter, and with our filter alone.
def x32(extra, props):
    return sh("timeout 25 systemd-run --pipe --wait --collect --quiet -p RuntimeMaxSec=10 -p TimeoutStopSec=3 %s /usr/bin/weid script-worker-probe --x32-only %s >%s/x32.out 2>&1; echo exit=$? >>%s/x32.out; cat %s/x32.out" %
              (props, extra, work, work, work))["output"]

xa = x32("", unit)
xb = x32("--no-filter", unit)
xc = x32("", unit.replace("-p SystemCallArchitectures=native", ""))
for name, out in [("A, unit and our filter", xa), ("B, the unit only", xb), ("C, our filter only", xc)]:
    log("x32 %s: %s" % (name, out.replace("\n", " ")))
    assert_true("exit=124" not in out, "the x32 probe %s ended:\n%s" % (name, out))
    assert_true("x32=ok" not in out, "an x32 call went through (%s):\n%s" % (name, out))
# Under the unit the call ends the process (SystemCallArchitectures=native
# kills it), which is more than our EPERM; with our filter alone it is EPERM.
assert_true("x32=EPERM" in xa or "exit=0" not in xa, "the confined worker survived an x32 call without EPERM:\n" + xa)
assert_true("exit=0" not in xb, "the x32 call did not end the process under the unit alone:\n" + xb)
assert_true("x32=EPERM" in xc, "our filter alone answers EPERM to an x32 call:\n" + xc)

# The daemon is the same process.
assert_eq(daemon_pid(), pid)

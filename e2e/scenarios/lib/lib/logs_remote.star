# The real store (the store program of the packages) in the podman environment. A scenario that loads this must say
# requires("incus", "daemon-config") (and "daemon-control" for what restarts the daemon). The package of the store
# (wei-logs, which Depends on wei of the same version) is put in /opt/incus-test/logd/ by the driver
# of the environment; without it the scenario is skipped.

DIR = "/opt/incus-test/logd"
DEB = DIR + "/wei-logs.deb"

def logd_install(args = ""):
    """Installs the package of the store (wei-logs: the program, its units, the user, /etc/wei/logd.env)
    as a person would, and points the daemon at it. `args` go in LOGD_ARGS. Undone by logd_remove()."""
    if sh("test -f %s" % DEB, check = False)["code"] != 0:
        skip("the package of the store is not in the environment (%s)" % DEB)
    sh("""set -e
systemctl stop wei-logd.socket wei-logd.service 2>/dev/null || true
umount /var/lib/wei-logd 2>/dev/null || true  # a small disk left by a scenario that failed half way
rm -f /usr/sbin/policy-rc.d
dpkg -i %s
rm -rf /var/lib/wei-logd/*
""" % DEB, timeout = 120)
    if args != "":
        sh("""set -e
sed -i 's|^LOGD_ARGS=.*|LOGD_ARGS=%s|' /etc/wei/logd.env
systemctl stop wei-logd.socket wei-logd.service
systemctl start wei-logd.socket
""" % args, timeout = 60)
    retry(lambda: assert_eq(sh("systemctl is-active wei-logd.socket", check = False)["output"].strip(), "active"), timeout = 30, every = 0.5)
    daemon_config("logs:\n  store: remote\n")
    wait_ready()

def logd_remove():
    sh("""systemctl stop wei-logd.socket wei-logd.service 2>/dev/null || true
umount /var/lib/wei-logd 2>/dev/null || true
dpkg -P wei-logs
rm -rf /var/lib/wei-logd""", check = False, timeout = 120)

def logd_stop():
    """Stops the program and its socket: nothing answers any more (the socket would start the program again)."""
    sh("systemctl stop wei-logd.socket wei-logd.service", timeout = 90)

def logd_start():
    """Listens again, and starts the program (the first connection would, too)."""
    sh("systemctl start wei-logd.socket wei-logd.service", timeout = 90)
    logd_up()

def logd_pid():
    return int(sh("systemctl show -p MainPID --value wei-logd.service")["output"].strip())

def logd_up():
    retry(lambda: assert_eq(sh("systemctl is-active wei-logd.service", check = False)["output"].strip(), "active"), timeout = 90, every = 0.5)

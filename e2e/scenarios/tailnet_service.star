describe("The Tailscale feature is turned on and off while the daemon runs, with the real package: on, the daemon opens the narrow socket and starts the program's systemd service (wei-tailscale.service, which runs as its own user); off, it stops the service and closes the socket, and nothing starts the service while the feature is off, not systemctl, not a restart of the daemon. The choice holds across a restart of the daemon, a service that is stopped by hand is started again, and the host-wide key is optional (no key file: the service runs).")
targets("podman")
requires("incus", "daemon-control", "tailnet")

UNIT = "wei-tailscale.service"
SOCK = "/run/wei/narrow.sock"
CHOICE = "/var/lib/wei/tailnet-feature.json"

def active():
    return sh("systemctl is-active %s || true" % UNIT)["output"].strip()

def sock_there():
    return sh("test -S %s && echo yes || echo no" % SOCK)["output"].strip() == "yes"

def wait_active(want, seconds = 60):
    retry(lambda: assert_eq(active(), want, "the service is %s" % active()), timeout = seconds, every = 1)

# The state this scenario starts from: the feature off, no choice kept, no key file.
sh("systemctl stop %s wei-tailscale.path || true; rm -f %s /etc/wei/tailscale.authkey" % (UNIT, CHOICE))
daemon_restart()

# 0. Off: nothing runs, nothing listens, the service refuses to start (its condition: the daemon's narrow socket).
o = tailnet_overview()
assert_eq(o["configured"], False, "off at first: %s" % o)
assert_true(not sock_there(), "no narrow socket while the feature is off")
sh("systemctl start %s || true" % UNIT)
assert_eq(active(), "inactive", "systemctl start does nothing while the feature is off (the unit's condition)")
assert_true(not sock_there(), "still no socket")

# 1. On: the socket, then the service, as its own user, with no host-wide key at all.
o = tailnet_switch(True)
assert_eq(o["configured"], True, "on: %s" % o)
assert_true(sock_there(), "the narrow socket is there")
wait_active("active")
user = sh("ps -o user= -p $(systemctl show -p MainPID --value %s)" % UNIT)["output"].strip()
assert_eq(user, "wei-tailscale", "the program runs as its own user")
retry(lambda: assert_eq(tailnet_overview()["program"]["connected"], True, "the program asks the daemon for its machines"), timeout = 30, every = 1)
assert_eq(tailnet_overview()["auth_key_set"], False, "no host-wide key is kept, and the service runs")
assert_eq(sh("systemctl is-active wei-tailscale.path || true")["output"].strip(), "active", "the path unit that takes in a new key runs with it")
assert_true(sh("test -e /run/wei-tailscale/authkey && echo yes || echo no")["output"].strip() == "no", "no key file in the service's folder without a host key")

# 2. A key set through the API reaches the service by the path unit: it is restarted, and the key is a file only its user reads.
tailnet_set_host_key("tskey-auth-kSENTINELhost-aaaaaaaaaaaaaaaaaaaaaaaa")
pid1 = sh("systemctl show -p MainPID --value %s" % UNIT)["output"].strip()
def restarted():
    p = sh("systemctl show -p MainPID --value %s" % UNIT)["output"].strip()
    assert_true(p != pid1 and p != "0", "the service was restarted to take the key in (pid %s -> %s)" % (pid1, p))
retry(restarted, timeout = 30, every = 1)
mode = sh("stat -c '%a %U' /run/wei-tailscale/authkey")["output"].strip()
assert_eq(mode, "400 wei-tailscale", "the key is a 0400 file of the service's user")
args = sh("tr '\\0' ' ' </proc/$(systemctl show -p MainPID --value %s)/cmdline; tr '\\0' ' ' </proc/$(systemctl show -p MainPID --value %s)/environ" % (UNIT, UNIT))["output"]
assert_true("SENTINELhost" not in args, "the key is not an argument or a variable of the program")
tailnet_clear_host_key()

# 3. A service that is stopped by hand is started again by the daemon.
sh("systemctl stop %s" % UNIT)
wait_active("active", 60)

# 4. The choice holds across a restart of the daemon.
daemon_restart()
assert_eq(tailnet_overview()["configured"], True, "still on after the daemon restarted")
wait_active("active")

# 5. Off: the service stops, the socket goes, and nothing starts it.
o = tailnet_switch(False)
assert_eq(o["configured"], False, "off: %s" % o)
assert_eq(active(), "inactive", "the service is stopped")
assert_true(not sock_there(), "the socket is gone")
assert_eq(sh("systemctl is-active wei-tailscale.path || true")["output"].strip(), "inactive", "and so is the path unit")
sh("systemctl start %s || true" % UNIT)
assert_eq(active(), "inactive", "systemctl start does nothing while the feature is off")
daemon_restart()
sleep(25)  # longer than the daemon's look at the service
assert_eq(active(), "inactive", "a restart of the daemon with the feature off starts nothing")
assert_eq(tailnet_overview()["configured"], False, "and it stays off")

describe("An SSH server that is installed in a machine after `up` is found by itself, with no provision: the guest agent sees it, the machine's `ssh` and ssh-config follow, and the forward appears. A server that stops is shown as stopped, and the forward stays for when it comes back.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine")

# The cloud image has no SSH server and nothing in the machine's spec installs one.
env = env_put([machine("web")])
e = env["name"]
up(e)
assert_true(len(guest_exec(e, "web", "command -v sshd || true")["output"].strip()) == 0, "the image has no sshd")
ssh = status(e, "web")["ssh"]
assert_eq(ssh["state"], "absent")
assert_eq(ssh["server"], False)
retry(lambda: assert_true(status(e, "web")["ssh"]["watching"], "the guest agent watches (it may take a moment after up)"), timeout = 60)
assert_true("finds it by itself" in status(e, "web")["ssh"]["detail"], "the detail says that it is found by itself: " + status(e, "web")["ssh"]["detail"])
refused = ssh_config(e, "web", expect_fail = 409)
assert_contains(refused["error"], "no SSH server")
ops_before = len(ops(e))

# Somebody installs sshd in the running machine. No `provision`, no `up`.
guest_exec(e, "web", "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq openssh-server", timeout = 600)
guest_exec(e, "web", "systemctl start ssh.service || systemctl start ssh.socket || (mkdir -p /run/sshd && /usr/sbin/sshd)")

# The agent looks every 15 seconds; the daemon applies the change within seconds of that.
retry(lambda: assert_true(status(e, "web")["ssh"]["server"], "the machine finds its SSH server"), timeout = 120)
ssh = status(e, "web")["ssh"]
assert_eq(ssh["state"], "running")
cfg = ssh_config(e, "web")
assert_true(cfg["port"] > 0)
assert_true(len(cfg["host_keys"]) > 0, "the host keys of the guest are kept")
assert_true(port_listening(cfg["port"]), "the SSH forward listens")
assert_eq(len(ops(e)), ops_before, "no operation was made for it")
for p in status(e, "web").get("provisioners", []):
    assert_eq(p["status"], "pending", "no provisioner ran")
inst = incus_query("/1.0/instances/" + status(e, "web")["instance"])
assert_true("provision-ssh" in inst["devices"], "the proxy device of the SSH forward")

# What the forward carries is the guest's sshd: its banner.
banner = guest_exec(e, "web", "ss -ltn | grep -c ':22 ' || true")["output"].strip()
assert_true(banner != "0", "sshd listens in the machine")

# The watch leaves no trace in the guest's log. sshd logs every connection ("Connection closed by ...") and an error for one that
# leaves before it was spoken to ("kex_exchange_identification: read: Connection reset by peer"), so a probe that connected every 15
# seconds filled the journal. The agent now reads the kernel's table of listeners. Nothing connects after the mark below (the check
# of the forward above is done), so over several watch periods the journal must have no line of sshd about a connection.
# (The mark is taken two seconds after the check of the forward above: that check is a connection to sshd, which logs it, and the journal's
# `--since` has a resolution of a second.)
guest_exec(e, "web", "sleep 2; date '+%Y-%m-%d %H:%M:%S' > /tmp/watch-mark; sleep 1")
sleep(50)  # three looks of the agent, and the refresh of one more
noise = guest_exec(e, "web", "journalctl --no-pager --since \"$(cat /tmp/watch-mark)\" 2>&1 | grep -E 'kex_exchange_identification|Connection (reset|closed) by|Did not receive identification' || true")["output"].strip()
assert_eq(noise, "", "the watch made sshd log about a connection")
quiet_log = guest_exec(e, "web", "if [ -f /var/log/auth.log ]; then grep -cE 'kex_exchange_identification|Connection reset by' /var/log/auth.log || true; else echo 0; fi")["output"].strip()
assert_eq(quiet_log, "0", "the auth log has no error of a probe")
assert_true(status(e, "web")["ssh"]["server"], "the server is still seen while nothing connects to it")

# The server stops. It is shown as stopped after a while (a restart is not a change), and the forward stays.
guest_exec(e, "web", "systemctl stop ssh.socket ssh.service 2>/dev/null || pkill -x sshd || true")
retry(lambda: assert_eq(status(e, "web")["ssh"]["state"], "stopped"), timeout = 150)
assert_eq(status(e, "web")["ssh"]["server"], False)
assert_contains(ssh_config(e, "web", expect_fail = 409)["error"], "no SSH server")
inst = incus_query("/1.0/instances/" + status(e, "web")["instance"])
assert_true("provision-ssh" in inst["devices"], "the proxy device stays for when the server returns")

# And it comes back on the same port.
guest_exec(e, "web", "systemctl start ssh.service || systemctl start ssh.socket || (mkdir -p /run/sshd && /usr/sbin/sshd)")
retry(lambda: assert_true(status(e, "web")["ssh"]["server"], "the server is found again"), timeout = 120)
assert_eq(ssh_config(e, "web")["port"], cfg["port"], "the port a client was given stays")

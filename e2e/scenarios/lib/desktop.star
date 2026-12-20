# Helpers for scenarios about the desktop and the programs started from the
# machine's terminals. A scenario that loads this file says requires("incus").

USER = "vagrant"
RUNDIR = "/run/wei-desktop/"
PROFILE = "/etc/profile.d/wei-desktop.sh"

def _q(s):
    return "'" + s.replace("'", "'\\''") + "'"

def parse_env(out):
    """The variables a probe line printed: {display, runtime, bus, systemd}.
    The probe is probe_line()'s `ENV[a|b|c]`; the last one in `out` counts, so
    that the typed command's own echo is not taken for it."""
    i = out.rfind("ENV[")
    j = out.find("]", i)
    if i < 0 or j < 0:
        fail("no ENV[...] in: " + out)
    parts = out[i + 4:j].split("|")
    return {"display": parts[0], "runtime": parts[1], "bus": parts[2]}

PROBE = 'echo "ENV[$WAYLAND_DISPLAY|$XDG_RUNTIME_DIR|$DBUS_SESSION_BUS_ADDRESS]"'

def web_env(e):
    """The desktop variables in a web terminal's shell."""
    t = terminal(e, "m", [("send", PROBE + "\n"), ("expect", "]\r\n"), ("send", "exit\n"), ("eof",)])
    return parse_env(t["output"])

def ssh_setup(e):
    """Installs a key for USER and lets root ssh to localhost as USER: a real
    sshd, with its PAM session, as `ssh machine` is."""
    guest_exec(e, "m", """set -e
mkdir -p /root/.ssh /home/{u}/.ssh
test -f /root/.ssh/id_e2e || ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/id_e2e
cat /root/.ssh/id_e2e.pub >> /home/{u}/.ssh/authorized_keys
chown -R {u}: /home/{u}/.ssh
chmod 700 /home/{u}/.ssh && chmod 600 /home/{u}/.ssh/authorized_keys
systemctl enable --now ssh >/dev/null 2>&1 || systemctl enable --now sshd >/dev/null 2>&1 || true
""".format(u = USER))

def ssh_run(e, script, check = True):
    """Runs a script in the login shell of an ssh session as USER (what a
    person's `ssh machine` gives them, which reads /etc/profile)."""
    remote = "exec $SHELL -l -c " + _q(script)
    cmd = "ssh -i /root/.ssh/id_e2e -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR %s@localhost %s" % (USER, _q(remote))
    return guest_exec(e, "m", cmd, check = check)

def ssh_env(e):
    """The desktop variables in an ssh session's login shell."""
    return parse_env(ssh_run(e, PROBE)["output"])

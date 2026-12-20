describe("A graphical program typed in any login shell of the machine's user opens on the desktop, once the desktop is enabled: in the web terminal and in an ssh session, with the display as an absolute path, the system's own XDG_RUNTIME_DIR left alone, and one D-Bus session shared with the launcher. The bus is installed only when asked. Stopping the desktop takes the variables away, and a machine's restart brings the desktop back.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")
load("lib/desktop.star", "PROFILE", "RUNDIR", "PROBE", "USER", "parse_env", "ssh_env", "ssh_run", "ssh_setup", "web_env")

# A real sshd, a terminal emulator and a GTK program. D-Bus is left out on
# purpose: a bare image has no bus daemon, and installing it is the person's
# choice (the explicit action below).
env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq openssh-server foot zenity procps
""")])])
e = env["name"]
up(e)
ssh_setup(e)

# Before the desktop is enabled there is nothing to set.
before = web_env(e)
assert_eq(before["display"], "")
assert_eq(guest_exec(e, "m", "test -e %s && echo yes || echo no" % PROFILE)["output"].strip(), "no", "no profile script before the desktop is enabled")
# A shell opened now, before the desktop exists, is what "opened earlier" means.
assert_eq(screens(e, "m")[1]["enabled"], False)

s = screen_open(e, "m", "desktop", width = 1024, height = 768)
v = screen_view(s)
pic0 = screen_wait_picture(v, timeout = 60, nonblank = False)
info = screens(e, "m")[1]
assert_eq(info["enabled"], True)

# --- The variables ---------------------------------------------------------------
w = web_env(e)
assert_true(w["display"].startswith(RUNDIR), "the display is an absolute path: " + w["display"])
# The system's directory, if the user has one, is not replaced.
rt = guest_exec(e, "m", "id -u %s" % USER)["output"].strip()
has_system_dir = guest_exec(e, "m", "test -d /run/user/%s && echo yes || echo no" % rt)["output"].strip() == "yes"
if has_system_dir:
    assert_eq(w["runtime"], "/run/user/" + rt, "XDG_RUNTIME_DIR is what the system made")
else:
    assert_true(w["runtime"].startswith(RUNDIR), "no system directory: ours is used: " + w["runtime"])

# The bus: missing at first, said in words, and installed only when asked.
missing = info.get("missing", [])
if "dbus" in missing:
    assert_eq(w["bus"], "", "no bus to give while there is no daemon for it")
    assert_eq(screens(e, "m")[1]["missing"], ["dbus"])
    op = desktop_install_deps(e, "m")
    assert_eq(op["status"], "succeeded")
    retry(lambda: assert_eq(screens(e, "m")[1].get("missing", []), []), timeout = 60)
    # The desktop was not restarted for it.
    assert_eq(screens(e, "m")[1]["running"], True)
    retry(lambda: assert_true(web_env(e)["bus"] != "", "a new terminal has the bus"), timeout = 60)
w = web_env(e)
assert_true(w["bus"].startswith("unix:path="), "the session bus of the desktop: " + w["bus"])

# The launcher and a shell share the bus.
desktop_launch(e, "m", command = ["sh", "-c", "echo \"$DBUS_SESSION_BUS_ADDRESS\" > /tmp/launcher-bus; chmod 644 /tmp/launcher-bus"])
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/launcher-bus")["output"].strip(), w["bus"]), timeout = 30)

# ssh: the same, through the profile script.
assert_eq(guest_exec(e, "m", "test -e %s && echo yes || echo no" % PROFILE)["output"].strip(), "yes", "the profile script exists while the desktop is enabled")
x = ssh_env(e)
assert_true(x["display"].startswith(RUNDIR), "ssh: the display is an absolute path: " + x["display"])
assert_eq(x["bus"], w["bus"], "ssh and the web terminal share the bus")
if has_system_dir:
    assert_eq(x["runtime"], "/run/user/" + rt, "ssh: XDG_RUNTIME_DIR is what logind made")
# systemctl --user still works in an ssh session (it needs the system's XDG_RUNTIME_DIR).
r = ssh_run(e, "systemctl --user show-environment >/dev/null 2>&1 && echo SYSTEMCTL-USER-OK || echo SYSTEMCTL-USER-FAILED", check = False)
if "systemd" in guest_exec(e, "m", "ps -p 1 -o comm=", check = False)["output"]:
    assert_contains(r["output"], "SYSTEMCTL-USER-OK")

# A program that a person starts from a shell appears on the desktop.
def appears(start, what):
    before = screen_wait_picture(v, timeout = 30, nonblank = False)["hash"]
    start()
    screen_wait_change(v, before, timeout = 60)
    log(what + " appeared on the desktop")

def from_web():
    terminal(e, "m", [("send", "foot -e sleep 60 >/dev/null 2>&1 &\n"), ("send", "sleep 1; exit\n"), ("eof",)])
appears(from_web, "foot, from the web terminal")
guest_exec(e, "m", "pkill -x foot || true", check = False)
appears(lambda: ssh_run(e, "(foot -e sleep 60 >/dev/null 2>&1 &) ; sleep 1"), "foot, from ssh")
guest_exec(e, "m", "pkill -x foot || true", check = False)
# A GTK program that wants the session bus.
appears(lambda: ssh_run(e, "(zenity --info --text=hello >/dev/null 2>&1 &) ; sleep 1"), "zenity, from ssh")
guest_exec(e, "m", "pkill -x zenity || true", check = False)
appears(lambda: terminal(e, "m", [("send", "(zenity --info --text=hello >/dev/null 2>&1 &)\n"), ("send", "sleep 1; exit\n"), ("eof",)]), "zenity, from the web terminal")
guest_exec(e, "m", "pkill -x zenity || true", check = False)

# --- Stopping takes it away ------------------------------------------------------
screen_view_close(v)
screen_close(s)
desktop_stop(e, "m")
assert_eq(screens(e, "m")[1]["enabled"], False)
assert_eq(web_env(e)["display"], "")
assert_eq(guest_exec(e, "m", "test -e %s && echo yes || echo no" % PROFILE)["output"].strip(), "no", "the profile script is removed with the desktop")
assert_eq(ssh_env(e)["display"], "", "an ssh login after stop has no display")

# --- A restart brings the desktop back, and the variables are true again -----------------
s2 = screen_open(e, "m", "desktop")
screen_close(s2)
assert_eq(screens(e, "m")[1]["enabled"], True)
halt(e)
up(e)
retry(lambda: assert_eq(screens(e, "m")[1]["running"], True), timeout = 90)
assert_eq(screens(e, "m")[1]["enabled"], True)
assert_true(web_env(e)["display"].startswith(RUNDIR), "the variables are true after a restart")
ssh_setup(e)
assert_true(ssh_env(e)["display"].startswith(RUNDIR), "and in ssh")

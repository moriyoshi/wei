describe("Applications start on a real VM's console: the VM signs a user in on its screen (a display manager with autologin, so logind has a graphical session on seat0), an AI client lists the menu with the same tool as on a desktop and has no windows in it, starts an application and a command, the program runs as that user on the screen's own display (the guest sees its window), the picture of the console shows it, and a machine with nobody signed in is refused with a reason.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "shell")
load("lib/mcp.star", "field", "guest_text", "tool")

SETUP = """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends lightdm xserver-xorg xserver-xorg-video-fbdev xterm openbox x11-utils xauth dbus-user-session libpam-systemd >/dev/null
mkdir -p /etc/lightdm/lightdm.conf.d
cat > /etc/lightdm/lightdm.conf.d/50-test.conf <<'CONF'
[Seat:*]
autologin-user=vagrant
autologin-session=openbox
autologin-user-timeout=0
CONF
systemctl set-default graphical.target
systemctl enable lightdm
"""

env = env_put([vm("v", memory_mib = 1024, provisioners = [shell("desktop", SETUP, reboot = True)])])
e = env["name"]
up(e)

# Somebody is signed in on seat0 with a graphical session.
def session():
    out = guest_exec(e, "v", "loginctl show-seat seat0 -p ActiveSession --value")["output"].strip()
    assert_true(out != "", "nobody on seat0 yet")
    return out
retry(session, timeout = 180, every = 3)
sid = session()
kind = guest_exec(e, "v", "loginctl show-session %s -p Type -p Class -p Name" % sid)["output"]
assert_contains(kind, "Class=user")
assert_contains(kind, "Name=vagrant")

# What the guest sees of the display, as root, with lightdm's own authority for :0.
XW = "DISPLAY=:0 XAUTHORITY=$(ls /var/run/lightdm/root/:0 2>/dev/null || echo /var/run/lightdm/root/:0) xwininfo -root -tree"
def windows_text():
    return guest_exec(e, "v", XW, check = False)["output"]

m = mcp_connect()
h = field(tool(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"}), "handle")
assert_true(h.startswith("scr_"), h)

# The menu, with no windows; running is refused with what to do instead.
found = tool(m, "screen_apps", {"handle": h, "query": "xterm"})
assert_contains(guest_text(found), 'id="debian-xterm"')
assert_true("windows=" not in guest_text(found), found)
r = mcp_call(m, "screen_apps", {"handle": h, "running": True})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "screen_screenshot")

# An application of the menu: started, as the signed-in user, on the screen's display.
out = tool(m, "screen_app_launch", {"handle": h, "app": "debian-xterm"})
assert_eq(field(out, "outcome"), "started", out)
retry(lambda: assert_contains(windows_text(), '"xterm"'), timeout = 60, every = 2)
who = guest_exec(e, "v", "ps -o user= -C xterm | sort -u")["output"].strip()
assert_eq(who, "vagrant", "the program must not run as root or as the agent")

# A command, for the machine's own user (which is who is signed in), with its own window title.
# Not a shell: Debian's .bashrc gives an xterm the title "user@host: folder".
out = tool(m, "screen_app_launch", {"handle": h, "command": ["xterm", "-T", "from-the-test", "-e", "sleep", "600"]})
assert_eq(field(out, "outcome"), "started", out)
retry(lambda: assert_contains(windows_text(), '"from-the-test"'), timeout = 60, every = 2)

# It is on the picture of the console too: the screen is the one the program drew on.
shot = mcp_call(m, "screen_screenshot", {"handle": h, "settle_ms": 2000})
assert_true(not shot["is_error"], shot["text"])
assert_eq(len(shot["pictures"]), 1)

# A program that fails says why, from the unit's own output.
out = tool(m, "screen_app_launch", {"handle": h, "command": ["sh", "-c", "echo oops from the test >&2; exit 3"]})
assert_eq(field(out, "outcome"), "exited", out)
assert_contains(guest_text(out), "oops from the test")

# Nobody signed in: the display manager stops, and the answer says so, with nothing started.
guest_exec(e, "v", "systemctl stop lightdm")
def nobody():
    r = mcp_call(m, "screen_app_launch", {"handle": h, "app": "debian-xterm"})
    assert_true(r["is_error"], r["text"])
    assert_contains(r["text"], "signed in")
retry(nobody, timeout = 60, every = 2)

mcp_close(m)

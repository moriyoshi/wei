describe("A container's desktop is a headless Wayland session run by the guest agent as the machine's user: it starts when a screen is opened, shows a picture through the daemon's SPICE link, takes typing, launches applications, gives the terminal its environment, keeps running when the viewer leaves and ends when it is stopped.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)

info = screens(e, "m")
assert_eq(info[1]["kind"], "desktop")
assert_eq(info[1]["available"], True)
assert_eq(info[1]["running"], False)

s = screen_open(e, "m", "desktop", width = 1024, height = 768, keymap = "us")
v = screen_view(s)
pic = screen_wait_picture(v, timeout = 60, nonblank = False)
assert_eq([pic["width"], pic["height"]], [1024, 768])
info = screens(e, "m")[1]
assert_eq(info["running"], True)
assert_eq(info["size"], {"width": 1024, "height": 768})

# A bare image has no desktop entries, so the list may be empty; what is there
# is well formed.
apps = desktop_apps(e, "m")
for a in apps:
    assert_true(a["id"] != "" and a["name"] != "", "an application has an id and a name: %s" % a)

# A command is launched on the desktop, as the machine's user.
desktop_launch(e, "m", command = ["sh", "-c", "id -un > /tmp/launched-by"])
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/launched-by")["output"].strip() != "root", True, "the desktop runs as the machine's user"), timeout = 30)

# The terminal of a machine with a desktop knows where to draw.
t = terminal(e, "m", [
    ("send", "echo DISPLAY-$WAYLAND_DISPLAY-END\n"),
    ("expect", "DISPLAY-/run/"),
    ("send", "echo RUNDIR-$XDG_RUNTIME_DIR-END\n"),
    ("expect", "RUNDIR-/run/"),
    ("send", "exit\n"),
    ("eof",),
])

# The desktop outlives its viewer.
screen_view_close(v)
screen_close(s)
assert_eq(screens(e, "m")[1]["running"], True)
s2 = screen_open(e, "m", "desktop")
v2 = screen_view(s2)
screen_wait_picture(v2, timeout = 60, nonblank = False)

# Stopping the desktop ends the sessions that show it.
desktop_stop(e, "m")
screen_wait_end(v2, timeout = 30)
assert_eq(screens(e, "m")[1]["running"], False)

describe("A desktop screen starts the machine's desktop if need be, shows it over SPICE at the size asked for, lists and launches applications, keeps running when its viewer leaves, and ends its sessions when it is stopped or the machine is. Runs on the fake engine, whose desktop is a real SPICE display; desktop_screen.star runs the real one.")
targets("fake")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)

info = screens(e, "m")[1]
assert_eq(info["available"], True)
assert_eq(info["running"], False)

s = screen_open(e, "m", "desktop", width = 800, height = 600, keymap = "jp")
v = screen_view(s)
pic = screen_wait_picture(v, nonblank = False)
assert_eq([pic["width"], pic["height"]], [800, 600])
screen_type(v, "ls -l\n")
info = screens(e, "m")[1]
assert_eq(info["running"], True)
assert_eq(info["size"], {"width": 800, "height": 600})
assert_eq(info["keymap"], "jp")

apps = desktop_apps(e, "m")
assert_true(len(apps) > 0 and apps[0]["id"] != "" and apps[0]["name"] != "")
desktop_launch(e, "m", app = apps[0]["id"])
desktop_launch(e, "m", command = ["xterm", "-e", "top"])
desktop_launch(e, "m", app = "no.such.app", expect_fail = 404)

# Several sessions may show one desktop at once; a console's single-session rule does not apply.
s2 = screen_open(e, "m", "desktop")
v2 = screen_view(s2)
screen_wait_picture(v2, nonblank = False)
screen_view_close(v2)
screen_close(s2)

# The desktop outlives its viewer.
screen_view_close(v)
screen_close(s)
assert_eq(screens(e, "m")[1]["running"], True)

# Stopping it ends the sessions that show it.
s3 = screen_open(e, "m", "desktop")
v3 = screen_view(s3)
screen_wait_picture(v3, nonblank = False)
desktop_stop(e, "m")
assert_contains(screen_wait_end(v3)["error"], "stopped")
assert_eq(screens(e, "m")[1]["running"], False)

# The machine stopping ends them too.
s4 = screen_open(e, "m", "desktop")
v4 = screen_view(s4)
screen_wait_picture(v4, nonblank = False)
halt(e)
screen_wait_end(v4)
assert_eq(screens(e, "m")[1]["available"], False)

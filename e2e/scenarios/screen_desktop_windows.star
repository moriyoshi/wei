describe("The REST endpoints under .../desktop that the web UI's window switcher uses: the application list can be searched, :launch returns the window (or says none appeared, or that the program ended), the windows list carries their application and the order of use, :switch gives the keyboard to a window and :close asks it to close. Runs on the fake engine; mcp_screen_apps.star runs the real desktop.")
targets("fake")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)

# The menu is listed before the desktop runs, and searched by words.
assert_eq(len(desktop_apps(e, "m")), 2)
assert_eq([a["id"] for a in desktop_apps(e, "m", query = "browser")], ["org.mozilla.firefox"])
assert_eq(desktop_apps(e, "m", query = "browser shell"), [])
assert_eq(desktop_apps(e, "m", running = True), [])

# Launching needs the desktop.
desktop_launch(e, "m", app = "foot", expect_fail = 409)
s = screen_open(e, "m", "desktop", width = 800, height = 600)

res = desktop_launch(e, "m", app = "org.mozilla.firefox")
assert_eq(res["outcome"], "window")
assert_eq(res["window"]["app"], "org.mozilla.firefox")
ff = res["window"]["id"]
assert_eq(desktop_launch(e, "m", app = "org.mozilla.firefox")["outcome"], "existing")
assert_eq(desktop_launch(e, "m", command = ["xterm"])["outcome"], "window")
assert_eq(desktop_launch(e, "m", command = ["sleep", "100"])["outcome"], "nothing")
failed = desktop_launch(e, "m", command = ["false"])
assert_eq([failed["outcome"], failed["exit_code"]], ["exited", 1])
desktop_launch(e, "m", app = "no.such.app", expect_fail = 404)
desktop_launch(e, "m", app = "foot", wait_ms = 99999, expect_fail = 400)

running = desktop_apps(e, "m", running = True)
assert_eq(running[0]["id"], "org.mozilla.firefox")
assert_eq(running[0]["windows"], [ff])
assert_true(running[1]["unlisted"], str(running))

# The windows say their application, and using one puts it first in the order.
xterm = [w for w in desktop_windows(e, "m")["windows"] if w["process"] == "xterm"][0]
sw = desktop_switch(e, "m", xterm["id"])
assert_eq(sw["focus"]["id"], xterm["id"])
ws = desktop_windows(e, "m")["windows"]
latest = sorted(ws, key = lambda w: -w.get("last_use", 0))[0]
assert_eq(latest["id"], xterm["id"])
assert_eq([w for w in ws if w["id"] == ff][0]["app"], "org.mozilla.firefox")

desktop_switch(e, "m", 99999, expect_fail = 404)
desktop_switch(e, "m", 0, expect_fail = 400)
assert_eq(desktop_close(e, "m", xterm["id"])["outcome"], "closed")
desktop_close(e, "m", xterm["id"], expect_fail = 404)
desktop_close(e, "m", ff, wait_ms = 20000, expect_fail = 400)

screen_close(s)
desktop_stop(e, "m")
desktop_switch(e, "m", ff, expect_fail = 409)

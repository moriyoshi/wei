describe("An AI client finds the applications of a machine's desktop by words, starts one by its id and gets its window, starts a program that is not in the menu (which needs the terminal permission as well), goes to a window by id or by application, asks a window to close, and reads the order of last use; the web UI's REST endpoints do the same: windows, search, :launch returning the window, :switch and :close.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")
load("lib/mcp.star", "field", "guest_text", "tool")
load("lib/screen.star", "ids", "open_desktop", "windows")

env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot zenity procps fonts-dejavu-core dbus-daemon dbus-bin adwaita-icon-theme
""")])])
e = env["name"]
up(e)

m = mcp_connect()
h = open_desktop(m, e, "m", width = 1280, height = 800)

def app_lines(text):
    return [l for l in guest_text(text).split("\n") if l.startswith("id=") or l.startswith("process=")]

# Finding: words in names, descriptions, categories and keywords. foot is a
# terminal emulator, and says so in more than its name.
found = tool(m, "screen_apps", {"handle": h, "query": "terminal"})
lines = [l for l in app_lines(found) if 'id="foot"' in l]
assert_eq(len(lines), 1, found)
assert_true("running" not in lines[0], "nothing runs yet: " + lines[0])
assert_contains(tool(m, "screen_apps", {"handle": h, "query": "emulator terminal"}), 'id="foot"')
nothing = tool(m, "screen_apps", {"handle": h, "query": "terminal zzzzqqq"})
assert_contains(nothing, "Nothing matches")
assert_contains(tool(m, "screen_apps", {"handle": h, "running": True}), "No application has a window")

# Starting by id waits for the window and says which it is.
out = tool(m, "screen_app_launch", {"handle": h, "app": "foot"})
assert_eq(field(out, "outcome"), "window", out)
assert_contains(out, "A window appeared:")
ws = [w for w in windows(m, h) if w.get("menu") == "foot"]
assert_eq(len(ws), 1, str(windows(m, h)))
foot = ws[0]
assert_eq(foot["app"], "foot")
running = [l for l in app_lines(tool(m, "screen_apps", {"handle": h, "running": True})) if 'id="foot"' in l]
assert_eq(len(running), 1)
assert_contains(running[0], "running windows=%d" % foot["id"])

# An unknown id is refused by name; a command needs more than an id does.
bad = mcp_call(m, "screen_app_launch", {"handle": h, "app": "no.such.app"})
assert_true(bad["is_error"], bad["text"])
assert_contains(bad["text"], "no.such.app")

# A program that is not in the menu: found by its process while it has a window.
out = tool(m, "screen_app_launch", {"handle": h, "command": ["zenity", "--info", "--text", "Hello from the test"]})
assert_eq(field(out, "outcome"), "window", out)
zen = [w for w in windows(m, h) if w.get("process") == "zenity"]
assert_eq(len(zen), 1, str(windows(m, h)))
assert_true(zen[0].get("menu", "") == "", "a link to the menu is never made up: " + str(zen[0]))
unlisted = [l for l in app_lines(tool(m, "screen_apps", {"handle": h, "running": True})) if l.startswith("process=")]
assert_true(any(['"zenity"' in l for l in unlisted]), str(unlisted))

# A command that ends at once says how, with what it printed.
out = tool(m, "screen_app_launch", {"handle": h, "command": ["sh", "-c", "echo oops >&2; exit 3"]})
assert_eq(field(out, "outcome"), "exited", out)
assert_contains(out, "exit status 3")
assert_contains(guest_text(out), "oops")

# Switching by window, and by application (foot has one window).
sw = tool(m, "screen_window_switch", {"handle": h, "window": zen[0]["id"]})
assert_contains(sw, "keyboard: window %d has it" % zen[0]["id"])
sw = tool(m, "screen_window_switch", {"handle": h, "app": "foot"})
assert_contains(sw, "switched to window: %d" % foot["id"])
by_use = sorted([w for w in windows(m, h) if w.get("used", 0) > 0], key = lambda w: w["used"])
assert_eq(by_use[0]["id"], foot["id"], "the window used last is first in the order of use")
listing = tool(m, "screen_windows", {"handle": h})
assert_contains(listing, "previous window: %d" % zen[0]["id"])

# Asking a window to close, as its close button does.
out = tool(m, "screen_window_switch", {"handle": h, "window": zen[0]["id"], "close": True})
assert_eq(field(out, "outcome"), "closed", out)
retry(lambda: assert_eq(len([w for w in windows(m, h) if w.get("process") == "zenity"]), 0), timeout = 10)
gone = mcp_call(m, "screen_window_switch", {"handle": h, "window": zen[0]["id"]})
assert_true(gone["is_error"], gone["text"])
assert_contains(gone["text"], "no such window")

# The same through the REST API, as the web UI's window switcher does: no
# 60-second rule here, a person at the web UI is who it protects.
apps = desktop_apps(e, "m", query = "terminal")
assert_true(any([a["id"] == "foot" for a in apps]), str(apps))
res = desktop_launch(e, "m", command = ["zenity", "--info", "--text", "REST"])
assert_eq(res["outcome"], "window", str(res))
assert_eq(res["window"]["process"], "zenity")
z2 = res["window"]["id"]
wl = desktop_windows(e, "m")
assert_true(wl["revision"] > 0, str(wl))
assert_true(z2 in [w["id"] for w in wl["windows"]], str(wl))
swr = desktop_switch(e, "m", foot["id"])
assert_eq(swr["focus"]["id"], foot["id"])
cl = desktop_close(e, "m", z2)
assert_eq(cl["outcome"], "closed", str(cl))
again = desktop_launch(e, "m", app = "foot")
assert_true(again["outcome"] in ["window", "existing"], str(again))
nf = desktop_switch(e, "m", 99999, expect_fail = 404)
assert_true(nf["failed"], str(nf))

tool(m, "screen_close", {"handle": h})
desktop_stop(e, "m")
mcp_close(m)

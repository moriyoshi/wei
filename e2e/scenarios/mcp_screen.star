describe("An AI client works with a real graphical program through the MCP screen tools: it opens the machine's desktop, starts a terminal emulator (foot) from an MCP terminal, finds its window, takes a screenshot (scaled, with the scale said), clicks into it by the coordinates of the screenshot and types, which reaches the program; it resizes the window and is told the size the program really took; a person who opens the desktop is refused until the client lets go, and taking it over tells the client why.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")
load("lib/mcp.star", "field", "open_terminal", "ready", "tool", "run")
load("lib/screen.star", "ids", "launch", "new_window", "open_desktop", "shot", "windows")

env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot zenity procps fonts-dejavu-core dbus-daemon dbus-bin adwaita-icon-theme
""")])])
e = env["name"]
up(e)

m = mcp_connect()
h = open_desktop(m, e, "m", width = 1280, height = 800)
t = open_terminal(m, e, "m", cols = 120, rows = 30)
ready(m, t)

# An empty desktop has no windows.
assert_eq(windows(m, h), [])
before = ids(windows(m, h))

# A program started from the AI's terminal appears on the AI's desktop. It
# reads one line, writes it to a file and stays.
launch(m, t, "foot sh -c 'read l; echo \"$l\" > /tmp/typed-by-ai; sleep 600'")
w = new_window(m, h, before, app = "foot")
assert_true(w["width"] > 100 and w["height"] > 50, "the window has a size: " + str(w))

# A screenshot says how it was scaled and is a PNG.
r = shot(m, h, max_size = 640)
assert_eq(r["pictures"][0]["mime"], "image/png")
assert_eq(max(r["pictures"][0]["width"], r["pictures"][0]["height"]), 640)
assert_contains(r["text"], "scaled by 0.5")
assert_contains(r["text"], "untrusted")
sid = field(r["text"], "screenshot")
assert_true(r["pictures"][0]["colors"] > 3, "the picture is not blank")

# A picture of the window alone.
rw = shot(m, h, window = w["id"])
assert_eq([rw["pictures"][0]["width"], rw["pictures"][0]["height"]], [w["width"], w["height"]])

# Click into the window (in the pixels of the 640 px screenshot: half the
# screen's) and type a line: it reaches the program.
cx, cy = (w["x"] + w["width"] // 2) // 2, (w["y"] + w["height"] // 2) // 2
out = tool(m, "screen_input", {"handle": h, "screenshot": sid, "actions": [
    {"action": "click", "x": cx, "y": cy},
    {"action": "type", "text": "typed by the AI\n"},
], "take_screenshot": True})
assert_contains(out, "done: 2 of 2 actions")
assert_contains(out, "frame:")
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/typed-by-ai")["output"].strip(), "typed by the AI"), timeout = 30)

# Resizing: foot snaps to whole cells, so the size the tool reports is the
# window's real one, and screen_windows agrees.
out = tool(m, "screen_window_arrange", {"handle": h, "window": w["id"], "width": 801, "height": 501})
assert_contains(out, "now: ")
real = [x for x in windows(m, h) if x["id"] == w["id"]][0]
assert_true(abs(real["width"] - 801) < 60 and abs(real["height"] - 501) < 60, "close to what was asked: " + str(real))
assert_contains(out, "width=%d height=%d" % (real["width"], real["height"]))
if real["width"] != 801 or real["height"] != 501:
    assert_contains(out, "as asked: NO")
    assert_contains(out, "asked 801x501, the window has %dx%d" % (real["width"], real["height"]))
out = tool(m, "screen_window_arrange", {"handle": h, "window": w["id"], "x": 20, "y": 30})
assert_contains(out, "x=20 y=30")
out = tool(m, "screen_window_arrange", {"handle": h, "window": w["id"], "maximize": True})
assert_contains(out, "maximized")
tool(m, "screen_window_arrange", {"handle": h, "window": w["id"], "restore": True})
bad = mcp_call(m, "screen_window_arrange", {"handle": h, "window": 99999, "width": 300})
assert_true(bad["is_error"])
assert_contains(bad["text"], "no window 99999")

# A dialog of a real toolkit (GTK) has a fixed size: the tool refuses it by
# name and the dialog keeps its size; it can still be moved.
before = ids(windows(m, h))
launch(m, t, "zenity --info --text='fixed' --no-wrap")
d = new_window(m, h, before, app = "")
fixed = mcp_call(m, "screen_window_arrange", {"handle": h, "window": d["id"], "width": d["width"] + 200, "height": d["height"] + 100})
assert_true(fixed["is_error"], "a GTK message dialog is refused: " + fixed["text"])
assert_contains(fixed["text"], "fixed size")
now = [x for x in windows(m, h) if x["id"] == d["id"]][0]
assert_eq([now["width"], now["height"]], [d["width"], d["height"]])
moved = tool(m, "screen_window_arrange", {"handle": h, "window": d["id"], "x": 100, "y": 100})
assert_contains(moved, "x=100 y=100")
tool(m, "screen_input", {"handle": h, "actions": [{"action": "keys", "keys": ["escape"]}]})

# Maximize with a size is refused by name, restore with a size is allowed.
bad = mcp_call(m, "screen_window_arrange", {"handle": h, "window": w["id"], "maximize": True, "width": 300})
assert_true(bad["is_error"])
assert_contains(bad["text"], "maximize cannot be combined with width or height")

# People see it, and are refused until the client lets go.
ms = mcp_screens()
assert_eq([x["id"] for x in ms if x["state"] == "open"], [h])
refused = screen_open(e, "m", "desktop", expect_fail = 409)
assert_contains(refused["error"], "AI client")

fw = [x for x in windows(m, h) if x["id"] == w["id"]][0]

# Taking it over ends the client's screen and tells it why. The desktop and
# its program keep running.
s = screen_open(e, "m", "desktop", take_over = True)
gone = mcp_call(m, "screen_screenshot", {"handle": h})
assert_true(gone["is_error"], gone["text"])
assert_contains(gone["text"], "ended")
assert_true([x for x in mcp_screens() if x["id"] == h][0]["state"] == "ended")
assert_eq(screens(e, "m")[1]["running"], True)
screen_close(s)

# A person who drags a window and goes away mid-drag does not leave the window
# stuck: when the client comes back the window can be resized (a person who
# is still dragging gets the "busy" refusal, which cannot be reached through
# the daemon, since only one viewer has a desktop at a time).
s = screen_open(e, "m", "desktop", take_over = True)
v = screen_view(s)
screen_wait_picture(v, timeout = 60)
screen_pointer(v, fw["x"] + 30, fw["y"] + 8)
screen_pointer(v, fw["x"] + 30, fw["y"] + 8, button = "left", down = True)
screen_pointer(v, fw["x"] + 80, fw["y"] + 40)

# While that person is working (the mouse moved a moment ago) the client can't
# take the desktop, however it asks; the person is not disconnected.
r = mcp_call(m, "screen_open", {"environment": e, "machine": "m", "kind": "desktop", "take_over": True})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "right now")
assert_eq(screen_view_state(v)["ended"], False)
screen_view_close(v)
screen_close(s)

# A new screen opens again, and the program is still there, and its window
# can be arranged (the dragging person's grab ended with their viewer).
h2 = open_desktop(m, e, "m")
back = tool(m, "screen_window_arrange", {"handle": h2, "window": w["id"], "width": 700, "height": 400})
assert_contains(back, "now: ")
assert_true(len([x for x in windows(m, h2) if "foot" in x["app"]]) >= 1, "the program survived the take-over")
tool(m, "screen_close", {"handle": h2})
desktop_stop(e, "m")
mcp_close(m)

describe("An AI client runs screen_script against a real desktop with a real graphical program (foot): one script finds the program's window, takes a picture of it, looks for colours in it, clicks into it by the pixels of the picture and types, which reaches the program; it resizes the window and reads the size the program really took, waits for the picture to settle, and attaches a picture to the reply. The per-script limits on pictures hold, a script that prints a window title gets it back fenced, and a script that waits is stopped by the end of the screen's session.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")
load("lib/mcp.star", "field", "open_terminal", "ready", "tool")
load("lib/screen.star", "ids", "launch", "new_window", "open_desktop", "windows")

env = env_put([machine("m", provisioners = [shell("tools", """set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends foot procps fonts-dejavu-core dbus-daemon dbus-bin adwaita-icon-theme
""")])])
e = env["name"]
up(e)

m = mcp_connect()
h = open_desktop(m, e, "m", width = 1280, height = 800)
t = open_terminal(m, e, "m", cols = 120, rows = 30)
ready(m, t)

before = ids(windows(m, h))
launch(m, t, "foot sh -c 'read l; echo \"$l\" > /tmp/typed-by-script; sleep 600'")
w = new_window(m, h, before, app = "foot")

def sscript(src, timeout_s = 0, **args):
    a = {"handle": h, "script": src}
    if timeout_s:
        a["timeout_s"] = timeout_s
    a.update(args)
    r = mcp_call(m, "screen_script", a)
    assert_true(not r["is_error"], "screen_script failed: " + r["text"])
    return r

# One call does what took six: find the window, look into its picture, click
# by the picture's pixels, type, resize, wait, and attach a picture.
r = sscript("""
win = screen.windows.find { |x| x.id == %d }
s = win.shot
colors = {}
x = 0
while x < s.width
  y = 0
  while y < s.height
    colors[s.pixel(x, y).join(",")] = true
    y += 40
  end
  x += 40
end
puts "window #{win.width}x#{win.height}, picture #{s.width}x#{s.height}, #{colors.size} sampled colour(s)"
screen.click(s.width / 2, s.height / 2, shot: s)
screen.type("typed by a script\\n")
win.resize(801, 501)
puts "resized to #{win.width}x#{win.height}"
screen.wait_still(0.5, timeout: 10)
screen.shot(window: win).attach
result win.width
""" % w["id"])
assert_contains(r["text"], "script: finished")
assert_contains(r["text"], "window %dx%d" % (w["width"], w["height"]))
assert_contains(r["text"], "resized to ")
assert_contains(r["text"], "untrusted")
assert_eq(len(r["pictures"]), 1, r["text"])
assert_eq(r["pictures"][0]["mime"], "image/png")
assert_true(r["pictures"][0]["colors"] > 3, "the picture is not blank")
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/typed-by-script")["output"].strip(), "typed by a script"), timeout = 30)

# The size it printed is the size screen_windows reports.
real = [x for x in windows(m, h) if x["id"] == w["id"]][0]
assert_contains(r["text"], "resized to %dx%d" % (real["width"], real["height"]))

# The limits on pictures.
r = sscript("s = screen.shot(max_size: 320)\n5.times { s.attach }")
assert_contains(r["text"], "script: failed")
assert_contains(r["text"], "may attach 4")
r = sscript("100.times { screen.shot(max_size: 160) }")
assert_contains(r["text"], "script: failed")
assert_contains(r["text"], "may take 60")

# What the desktop calls a window is data: back in a fence.
r = sscript("puts screen.windows.map { |x| x.title }.join('|')")
assert_contains(r["text"], "script: finished")
assert_contains(r["text"], "untrusted text from the machine")

# The terminal's tool has no screen to look at, and this one no terminal.
r = sscript("term.send('x')")
assert_contains(r["text"], "script: failed")
bad = mcp_call(m, "terminal_script", {"handle": h, "script": "puts 1"})
assert_true(bad["is_error"], "a screen handle is not a terminal: " + bad["text"])

# A person who takes the desktop over ends a script that is waiting.
s = screen_open(e, "m", "desktop", take_over = True)
r = sscript("screen.wait_change(timeout: 5)\nputs 'still running'")
assert_true("script: terminal_gone" in r["text"] or "script: failed" in r["text"], r["text"])
assert_true("still running" not in r["text"], r["text"])
screen_close(s)

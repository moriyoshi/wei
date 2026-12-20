describe("A person watches a real desktop while an AI client works on it with a real graphical program (foot). The watcher's picture is the client's: its colours hash the same as the client's screenshot at full size, before and after a script of the client types into the program and the window changes, and it changes with it. What the watcher sends (typing, clicks) does not reach the program: only the client's lines are in the file. The client's own session goes on (it is listed with its watcher and still works), the windows list reads while the client holds the screen, and the watch ends with its reason: 4010 when the client closes the screen, 4011 when a person takes the desktop over, and the desktop and the program keep running.")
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

# A program that writes every line it is typed to a file.
before = ids(windows(m, h))
launch(m, t, "foot sh -c 'while read l; do echo \"$l\" >> /tmp/typed-lines; done'")
w = new_window(m, h, before, app = "foot")

# The watch.
nope = screen_open(e, "m", "desktop", watch = True, take_over = True, expect_fail = 400)
assert_contains(nope["error"], "take_over")
ws = screen_open(e, "m", "desktop", watch = True)
assert_eq(ws["read_only"], True)
v = screen_view(ws)
pic = screen_wait_picture(v, timeout = 60)
assert_eq([pic["width"], pic["height"]], [1280, 800])

def same_picture():
    r = mcp_call(m, "screen_screenshot", {"handle": h, "max_size": 4000})
    assert_true(not r["is_error"], r["text"])
    p = r["pictures"][0]
    mine = screen_picture(v)
    assert_eq([p["width"], p["height"]], [mine["width"], mine["height"]])
    assert_eq(p["rgb_hash"], mine["rgb_hash"])
retry(same_picture, timeout = 60, every = 1)
start = screen_picture(v)["hash"]

# The client works: a script clicks into the program and types lines.
r = mcp_call(m, "screen_script", {"handle": h, "script": """
win = screen.windows.find { |x| x.app.include?('foot') }
s = win.shot
screen.click(win.x + win.width / 2, win.y + win.height / 2)
screen.type("first line from the client\\n")
screen.type("second line from the client\\n")
screen.wait_still(0.5, timeout: 10)
puts 'typed'
"""})
assert_true(not r["is_error"], r["text"])
assert_contains(r["text"], "script: finished")
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/typed-lines")["output"].strip(), "first line from the client\nsecond line from the client"), timeout = 30)

# The watcher saw it: its picture changed, and is the client's again.
screen_wait_change(v, start, timeout = 30)
retry(same_picture, timeout = 60, every = 1)

# The watcher sends everything it can. The program gets none of it.
screen_pointer(v, w["x"] + w["width"] // 2, w["y"] + w["height"] // 2, button = "left")
screen_pointer(v, w["x"] + w["width"] // 2, w["y"] + w["height"] // 2, button = "left", down = False)
screen_type(v, "typed by the watcher\n")
screen_key(v, "Enter")
sleep(2)
tool(m, "screen_input", {"handle": h, "actions": [{"action": "type", "text": "third line from the client\n"}]})
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/typed-lines")["output"].strip(), "first line from the client\nsecond line from the client\nthird line from the client"), timeout = 30)
assert_eq(guest_exec(e, "m", "grep -c watcher /tmp/typed-lines || true")["output"].strip(), "0")
retry(same_picture, timeout = 60, every = 1)

# Nothing of the client's was disturbed, and it is listed with its watcher. The windows list reads on.
ms = [x for x in mcp_screens() if x["id"] == h]
assert_eq(ms[0]["state"], "open")
assert_eq(ms[0]["watchers"], 1)
ws_list = desktop_windows(e, "m")
assert_true(len([x for x in ws_list["windows"] if "foot" in x["app"]]) > 0, "the windows list: " + str(ws_list))

# The client closes its screen: the watch says the client has finished (not a failure).
tool(m, "screen_close", {"handle": h})
end = screen_wait_end(v)
assert_contains(end["error"], "close 4010")
assert_eq(screens(e, "m")[1]["running"], True)

# It opens the desktop again, and a new watch is possible at once. A person who takes the desktop over
# ends it with 4011, and the desktop and the program stay.
h = open_desktop(m, e, "m")
v = screen_view(screen_open(e, "m", "desktop", watch = True))
screen_wait_picture(v, timeout = 60)
p = screen_open(e, "m", "desktop", take_over = True)
assert_contains(screen_wait_end(v)["error"], "close 4011")
assert_eq(screens(e, "m")[1]["running"], True)
assert_true(len([x for x in desktop_windows(e, "m")["windows"] if "foot" in x["app"]]) > 0)
screen_close(p)

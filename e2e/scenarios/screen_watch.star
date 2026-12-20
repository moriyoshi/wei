describe("A person watches a screen an AI client holds, read-only and without disturbing the client: a watch is refused by name while nobody holds the screen, shows the client's picture exactly (its colours hash the same as the client's screenshot), follows what changes, keeps the client's screen as it was whatever the watcher sends (keys, the pointer), is limited to 8 a screen without costing a person a screen of their own, and ends with the reason: the client closed the screen (4010), a person took it over (4011), the machine stopped. A new watch is possible at once when the client opens the screen again. A person's own idle console taken by a client ends with 4001 and the page's watch then finds the client's screen. Runs on the fake engine, whose desktop and console are real SPICE displays.")
targets("fake")

load("lib/spec.star", "machine", "vm")
load("lib/mcp.star", "field", "tool")
load("lib/screen.star", "open_desktop")

env = env_put([machine("m"), vm("v")])
e = env["name"]
up(e)

# Nobody holds the screen: nothing to watch, and the answer says so.
r = screen_open(e, "m", "desktop", watch = True, expect_fail = 409)
assert_eq(r["code"], "screen_not_held")
# What a watch is not: a way to open a screen.
r = screen_open(e, "m", "desktop", watch = True, take_over = True, expect_fail = 400)
assert_contains(r["error"], "take_over")

m = mcp_connect()
h = open_desktop(m, e, "m")

w = screen_open(e, "m", "desktop", watch = True)
assert_eq(w["read_only"], True)
assert_true(w["client"] != "", "the client's own name is given: " + str(w))
v = screen_view(w)
pic = screen_wait_picture(v, nonblank = False)

# The picture is the client's: the same pixels, as its screenshot at full size shows.
def same_picture():
    shot = mcp_call(m, "screen_screenshot", {"handle": h, "max_size": 4000})
    assert_true(not shot["is_error"], shot["text"])
    p = shot["pictures"][0]
    mine = screen_picture(v)
    assert_eq([p["width"], p["height"]], [mine["width"], mine["height"]])
    assert_eq(p["rgb_hash"], mine["rgb_hash"])
retry(same_picture, timeout = 30, every = 1)

# What changes on the machine reaches the watcher.
since = screen_picture(v)["hash"]
desktop_launch(e, "m", command = ["xterm", "-e", "top"])
screen_wait_change(v, since, timeout = 30)
retry(same_picture, timeout = 30, every = 1)

# A watcher that sends everything it can changes nothing: the client's screen
# is as it was, and still the client's.
before = screen_picture(v)["hash"]
screen_type(v, "echo not for the machine\n")
screen_key(v, "Enter")
screen_pointer(v, 100, 100, button = "left")
screen_pointer(v, 100, 100, button = "left", down = False)
sleep(1)
assert_eq(screen_picture(v)["hash"], before)
assert_eq(screen_view_state(v)["ended"], False)
retry(same_picture, timeout = 30, every = 1)
def mine():
    return [x for x in mcp_screens() if x["id"] == h][0]
assert_eq(mine()["state"], "open")
assert_eq(mine()["watchers"], 1)

# 8 watchers a screen; the 9th is refused by name. A person's own screens are not counted against them.
views = []
for i in range(7):
    views.append(screen_view(screen_open(e, "m", "desktop", watch = True)))
assert_eq(mine()["watchers"], 8)
r = screen_open(e, "m", "desktop", watch = True, expect_fail = 409)
assert_eq(r["code"], "screen_watchers_full")
own = screen_open(e, "v", "console")
screen_close(own)
for x in views:
    screen_view_close(x)

# The client closes its screen: every watcher is told it has finished, which is not a failure.
tool(m, "screen_close", {"handle": h})
end = screen_wait_end(v)
assert_contains(end["error"], "close 4010")
assert_contains(end["error"], "finished")
r = screen_open(e, "m", "desktop", watch = True, expect_fail = 409)
assert_eq(r["code"], "screen_not_held")

# It opens the screen again: a new watch at once.
h = open_desktop(m, e, "m")
w = screen_open(e, "m", "desktop", watch = True)
v = screen_view(w)
screen_wait_picture(v, nonblank = False)

# A person takes the screen over: the watcher is told so, with a code of its own.
p = screen_open(e, "m", "desktop", take_over = True)
end = screen_wait_end(v)
assert_contains(end["error"], "close 4011")
assert_contains(end["error"], "person")
screen_close(p)

# A VM's console is watched the same way, and the machine stopping ends the watch with its words.
hc = tool(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"})
hc = field(hc, "handle")
w = screen_open(e, "v", "console", watch = True)
v = screen_view(w)
screen_wait_picture(v, nonblank = False)
shot = mcp_call(m, "screen_screenshot", {"handle": hc, "max_size": 4000})
retry(lambda: assert_eq(shot["pictures"][0]["rgb_hash"], screen_picture(v)["rgb_hash"]), timeout = 30, every = 1)
tool(m, "screen_close", {"handle": hc})
assert_contains(screen_wait_end(v)["error"], "close 4010")

# A client takes the console from a person who only looks: the person's end has its own code, and the page's
# watch finds the client's screen at once. The daemon lets a client have it only after a minute (60 s rule).
s = screen_open(e, "v", "console")
vp = screen_view(s)
screen_wait_picture(vp, timeout = 30, nonblank = False)
def taken_from_a_looker():
    r = mcp_call(m, "screen_open", {"environment": e, "machine": "v", "kind": "console", "take_over": True})
    assert_true(not r["is_error"], "a viewer that sent no key for a minute is not a person at work: " + r["text"])
    return field(r["text"], "handle")
hc = retry(taken_from_a_looker, timeout = 90, every = 5)
assert_contains(screen_wait_end(vp)["error"], "close 4001")
w = screen_open(e, "v", "console", watch = True)
v = screen_view(w)
screen_wait_picture(v, nonblank = False)

# The machine stops: the watch says so in words, not as the client's end.
halt(e)
end = screen_wait_end(v)
assert_true("close 4010" not in end["error"], end["error"])
assert_true("stopped" in end["error"] or "stopping" in end["error"], "the watch should say the machine stopped or is stopping: " + end["error"])

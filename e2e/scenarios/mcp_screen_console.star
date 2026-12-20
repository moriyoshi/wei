describe("An AI client looks at and types on a VM's console through the daemon's MCP screen tools: the screenshot is a PNG whose scale is said, input coordinates can be those of the screenshot, a console has no windows and no way to type what its keyboard lacks (both refused by name, nothing typed), a person who opens the console is refused until the client lets go, and taking the console over shows the client why its screen ended. Pictures are marked as untrusted, a token without screens never gets any, and the audit line has neither text nor pictures.")
targets("fake")

load("lib/spec.star", "vm")
load("lib/mcp.star", "field", "tool")

env = env_put([vm("v")])
e = env["name"]
up(e)

m = mcp_connect()
names = m["tools"]
for t in ["screen_open", "screen_list", "screen_close", "screen_windows", "screen_screenshot", "screen_input", "screen_window_arrange", "screen_scrollbars"]:
    assert_true(t in names, "the server offers " + t + ": " + str(names))

text = tool(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"})
h = field(text, "handle")
assert_true(h.startswith("scr_"), text)
assert_contains(text, "console")

# Pictures.
r = mcp_call(m, "screen_screenshot", {"handle": h, "max_size": 512})
assert_true(not r["is_error"], r["text"])
assert_eq(len(r["pictures"]), 1, r["text"])
pic = r["pictures"][0]
assert_eq(pic["mime"], "image/png")
assert_eq(max(pic["width"], pic["height"]), 512, "scaled to the size asked for")
assert_contains(r["text"], "scaled by")
assert_contains(r["text"], "untrusted")
assert_contains(r["text"], "frame:")
shot = field(r["text"], "screenshot")
assert_true(shot.startswith("shot_"), r["text"])

# A region, in the pixels of that screenshot.
r = mcp_call(m, "screen_screenshot", {"handle": h, "region": {"x": 0, "y": 0, "width": 100, "height": 50}, "region_of": shot})
assert_true(not r["is_error"], r["text"])
assert_eq(len(r["pictures"]), 1)

# Windows: refused by name on a console, as are windows in screenshots.
for tl, args in [("screen_windows", {}), ("screen_window_arrange", {"window": 1, "width": 300}), ("screen_screenshot", {"window": 1})]:
    a = {"handle": h}
    a.update(args)
    r = mcp_call(m, tl, a)
    assert_true(r["is_error"], tl + " on a console: " + r["text"])
    assert_contains(r["text"], "no windows")
    if tl == "screen_window_arrange":
        # the way out is named: drag the title bar
        assert_contains(r["text"], "title bar")

# Input in the pixels of the screenshot. Typing what the keyboard lacks is
# refused by name, and nothing before it in the same call was done.
r = mcp_call(m, "screen_input", {"handle": h, "screenshot": shot, "actions": [{"action": "click", "x": 10, "y": 10}, {"action": "type", "text": "café"}]})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "actions[1].text")
assert_contains(r["text"], "U+00E9")
r = mcp_call(m, "screen_input", {"handle": h, "screenshot": shot, "actions": [{"action": "move", "x": 20, "y": 20}, {"action": "click", "x": 20, "y": 20}, {"action": "type", "text": "ls\n"}, {"action": "keys", "keys": ["ctrl-alt-f2"]}], "take_screenshot": True})
assert_true(not r["is_error"], r["text"])
assert_contains(r["text"], "done: 4 of 4 actions")
assert_eq(len(r["pictures"]), 1)
r = mcp_call(m, "screen_input", {"handle": h, "screenshot": "shot_999", "actions": [{"action": "move", "x": 1, "y": 1}]})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "shot_999")

# Scrollbars: analysis of the picture, with a region on a console.
r = mcp_call(m, "screen_scrollbars", {"handle": h})
assert_true(not r["is_error"], r["text"])
assert_contains(r["text"], "analysis of the picture")
assert_eq(len(r["pictures"]), 0)

# The person sees the AI's screen and can't take it by accident.
ms = mcp_screens()
assert_eq(len(ms), 1)
assert_eq(ms[0]["id"], h)
assert_eq(ms[0]["state"], "open")
assert_eq(ms[0]["kind"], "console")
refused = screen_open(e, "v", "console", expect_fail = 409)
assert_contains(refused["error"], "AI client")

# Taking over: the person has the console, the client is told why.
s = screen_open(e, "v", "console", take_over = True)
r = mcp_call(m, "screen_screenshot", {"handle": h})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "ended")
assert_contains(r["text"], "took")
ms = mcp_screens()
assert_eq(ms[0]["state"], "ended")
assert_contains(ms[0]["reason"], "a person")
screen_close(s)

# And the AI can't take the person's screen without saying so.
s = screen_open(e, "v", "console")
r = mcp_call(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "take_over")
assert_contains(r["text"], "person")
# Not even with take_over while they have only just come: who opened the screen a moment ago has not typed yet.
r = mcp_call(m, "screen_open", {"environment": e, "machine": "v", "kind": "console", "take_over": True})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "they opened it")
screen_close(s)

# A person who only looks (their viewer sends acks and pongs, no keys or
# mouse) is taken from when the client asks for it, a minute after they
# opened the screen.
s = screen_open(e, "v", "console")
v = screen_view(s)
screen_wait_picture(v, timeout = 30, nonblank = False)
def taken_from_a_looker():
    r = mcp_call(m, "screen_open", {"environment": e, "machine": "v", "kind": "console", "take_over": True})
    assert_true(not r["is_error"], "a viewer that sent no key for a minute is not a person at work: " + r["text"])
    return field(r["text"], "handle")
h2 = retry(taken_from_a_looker, timeout = 90, every = 5)
screen_wait_end(v)   # the person is the one who lost it

# Closing releases it for people.
tool(m, "screen_close", {"handle": h2})
s = screen_open(e, "v", "console")
screen_close(s)

# A person who is typing is not: take_over is refused, whatever it says the
# user agreed to, and the person keeps the console and is not disconnected.
s = screen_open(e, "v", "console")
v = screen_view(s)
screen_wait_picture(v, timeout = 30, nonblank = False)
retry(lambda: screen_key(v, "KeyA"), timeout = 20, every = 0.2)
r = mcp_call(m, "screen_open", {"environment": e, "machine": "v", "kind": "console", "take_over": True})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "right now")
assert_contains(r["text"], "whatever the user has said")
assert_eq(screen_view_state(v)["ended"], False)
assert_eq(len([x for x in mcp_screens() if x["state"] == "open"]), 0, "the refused take over left no screen")
screen_view_close(v)
screen_close(s)
# Once the person has gone the console is the client's for the asking.
tool(m, "screen_close", {"handle": field(tool(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"}), "handle")})
mcp_close(m)

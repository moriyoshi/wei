describe("An AI client lists and starts the applications of a VM's console with the same two tools and the same arguments as on a desktop: the menu has no windows (and running is refused with the way to look instead), a menu application starts for whoever is signed in and the answer is started (a window is not known from there), an unknown application is refused by name.")
targets("fake")

load("lib/spec.star", "vm")
load("lib/mcp.star", "field", "guest_text", "tool")

env = env_put([vm("v")])
e = env["name"]
up(e)

m = mcp_connect()
h = field(tool(m, "screen_open", {"environment": e, "machine": "v", "kind": "console"}), "handle")
assert_true(h.startswith("scr_"), h)

found = tool(m, "screen_apps", {"handle": h, "query": "terminal"})
lines = [l for l in guest_text(found).split("\n") if l.startswith("id=")]
assert_true(len(lines) >= 1, found)
assert_true("running" not in lines[0] and "windows=" not in lines[0], "a console shows no windows: " + lines[0])
app = lines[0].split(" ")[0][len("id="):].strip('"')

# Looking for what is running needs windows; the answer says what to do instead.
r = mcp_call(m, "screen_apps", {"handle": h, "running": True})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "screen_screenshot")

out = tool(m, "screen_app_launch", {"handle": h, "app": app})
assert_eq(field(out, "outcome"), "started", out)
assert_contains(out, "screen_screenshot")

bad = mcp_call(m, "screen_app_launch", {"handle": h, "app": "no.such.app"})
assert_true(bad["is_error"], bad["text"])
assert_contains(bad["text"], "no.such.app")

# Windows are not known from the console.
r = mcp_call(m, "screen_window_switch", {"handle": h, "app": app})
assert_true(r["is_error"], r["text"])
assert_contains(r["text"], "no windows")

mcp_close(m)

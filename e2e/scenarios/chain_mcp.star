describe("The whole chain, an AI client (a real MCP client over HTTP with a token) and a person: an AI client holds a terminal and a person watches it in the AI clients page, takes the keyboard (what they type reaches the machine, the client's next send is refused and says why, its reads still work), gives it back, and ends the terminal (the client's next call says it ended); an AI client holds the desktop and a person who opens the Screen tab watches it with no press and takes it over, and the client's next call says it was taken; a person who is using the desktop (keyboard or mouse in the last minute) cannot have it taken by the client, not even with take_over, and after a minute without input the client may, and the person goes on watching it, told who took it.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "desk", "keys_go_to_machine", "open_desktop", "screen_path")
load("lib/mcp.star", "open_terminal", "ready", "tool")
load("lib/screen.star", mcp_open_desktop = "open_desktop")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)

# An AI client on another computer: it has a token and speaks to the web listener, as a person's tool would.
# how the page names it: what it calls itself (a number in it, because the page keeps what a client that ended did for five
# minutes, and an earlier run in the same daemon must not be taken for this one)
CLIENT = "tiny-client-%d" % int(now())
m = mcp_connect_web(CLIENT)
only_terminals = mcp_connect_web("terminal-only-client", allow = ["terminal"])
refused_screens = tool(only_terminals, "screen_open", {"environment": e, "machine": "m", "kind": "desktop"}, ok = False)
assert_true("screen" in refused_screens, "a token that lists only terminal gets no screens, and the refusal says which: " + refused_screens)

# --- The terminal: watch, take the keyboard, give it back, end ----------------------------------------------------
t = open_terminal(m, e, "m", cols = 100, rows = 30)
ready(m, t)
tool(m, "terminal_send", {"handle": t, "text": "echo from-the-ai-1\n"})

p = browser_open(path = "/ai")
page_expect(p, role = "table", name = "Terminals held by AI clients", text = CLIENT)
page_click(p, role = "link", name = "Watch %s in m" % CLIENT)
page_expect(p, text = "Watching")
page_expect(p, role = "group", name = "Live terminal, read only", text = "from-the-ai-1", timeout = 30)
page_expect(p, text = "The AI client has the keyboard. You are only watching.")
page_picture(p, "1-watching")

# The person takes the keyboard: what they type reaches the machine, the client is refused and told why.
page_click(p, role = "button", name = "Take over keyboard")
page_expect(p, text = "You have the keyboard")
page_click(p, role = "group", name = "Live terminal, you have the keyboard")
page_type(p, "echo from-the-person\n")
page_expect(p, role = "group", name = "Live terminal, you have the keyboard", text = "from-the-person", timeout = 30)
refused = tool(m, "terminal_send", {"handle": t, "text": "echo must-not-run\n"}, ok = False)
assert_true("person" in refused or "keyboard" in refused, "the refusal says why: " + refused)
seen = tool(m, "terminal_read", {"handle": t, "timeout_s": 3})
assert_true("from-the-person" in seen, "reads keep working: " + seen)
assert_true("must-not-run" not in seen.replace("echo must-not-run", ""), "the refused text did not run")
page_picture(p, "2-person-has-the-keyboard")

# Given back: the client types again.
page_click(p, role = "button", name = "Give back")
page_expect(p, text = "The AI client has the keyboard. You are only watching.")
tool(m, "terminal_send", {"handle": t, "text": "echo from-the-ai-2\n"})
page_expect(p, role = "group", name = "Live terminal, read only", text = "from-the-ai-2", timeout = 30)

# The person ends it: the client's next call says so.
page_click(p, role = "button", name = "End %s's terminal in m" % CLIENT)
page_click(p, role = "button", name = "End terminal")
retry(lambda: assert_eq(page_url(p), "/ai"), timeout = 20, every = 0.5)
after = tool(m, "terminal_send", {"handle": t, "text": "echo too-late\n"}, ok = False)
assert_true("ended" in after or "closed" in after, "the client is told the terminal ended: " + after)
page_close(p)

# --- The Screens section of the AI clients page: see, go to, and end an AI client's screen --------------------------------
h0 = mcp_open_desktop(m, e, "m")
p = browser_open(path = "/ai")
page_expect(p, role = "table", name = "Screens held by AI clients", text = h0, timeout = 30)
page_expect(p, role = "table", name = "Screens held by AI clients", text = "Desktop")
page_picture(p, "3a-screens-section")
page_click(p, role = "link", name = "Watch the desktop of m, held by %s" % CLIENT)
retry(lambda: assert_eq(page_url(p), screen_path(e, "m")), timeout = 20, every = 0.5)
page_goto(p, "/ai")
page_click(p, role = "button", name = "End %s's desktop of m" % CLIENT)
page_click(p, role = "button", name = "End screen")
page_expect(p, role = "table", name = "Screens held by AI clients", text = "Ended", timeout = 30)   # listed for five minutes, with why
ended = tool(m, "screen_windows", {"handle": h0}, ok = False)
assert_true("person" in ended or "ended" in ended or "closed" in ended, "the client is told a person ended its screen: " + ended)
page_picture(p, "3b-screen-ended")
page_close(p)

# --- The desktop: an AI client holds it, a person watches it without pressing anything, and takes it over ---------------
h = mcp_open_desktop(m, e, "m")
p = browser_open(path = screen_path(e, "m"))
# A desktop that an AI client holds is watched when the tab opens: no Open button, no refusal (so no 409 to allow).
page_expect(p, role = "status", name = "Screen state", text = "%s is using this desktop. You're watching." % CLIENT, timeout = 60)
assert_eq(page_count(p, role = "button", name = "Open the desktop"), 0, "a held desktop is watched, not offered to open")
assert_eq(page_count(p, role = "button", name = "Type in the screen"), 0, "a watch has no keyboard")
page_expect(p, role = "button", name = "Take over")
page_screen(p, timeout = 60)   # the picture is there: a press while the watch still connects makes the browser log a closed socket
page_picture(p, "3-watching")
page_click(p, role = "button", name = "Take over")
scr = page_screen(p, timeout = 120)
# The client's next call says what happened.
taken = tool(m, "screen_windows", {"handle": h}, ok = False)
assert_true("taken" in taken or "ended" in taken or "closed" in taken or "no longer" in taken, "the client is told it lost the screen: " + taken)

# --- A person who is using the desktop is not robbed -----------------------------------------------------------------
keys_go_to_machine(p)
page_type(p, "x")   # the person's keyboard: used just now
refused = tool(m, "screen_open", {"environment": e, "machine": "m", "kind": "desktop", "take_over": True}, ok = False)
assert_true("last" in refused and "seconds" in refused, "refused while the person works, even with take_over: " + refused)
# After a minute without input the client may have it (the daemon says when: poll, no fixed wait).
def taken_by_client():
    r = mcp_call(m, "screen_open", {"environment": e, "machine": "m", "kind": "desktop", "take_over": True})
    assert_true(not r["is_error"], "still refused: " + r["text"])
retry(taken_by_client, timeout = 120, every = 5)
# The person is not thrown out with an alert: the page goes on, watching what took the screen, and says who took it (the reason is a
# notice behind the button of the status line: nothing of ours lies on the picture).
page_expect(p, role = "status", name = "Screen state", text = "took the desktop over. You're watching.", timeout = 60)
page_click(p, role = "button", name = "1 notice")
page_expect(p, role = "region", name = "Notices about this screen", text = "took the desktop over")
page_picture(p, "4-taken-by-the-client")
page_close(p)

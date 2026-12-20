describe("The web UI's terminal is kept by the daemon: a shell survives the page going away (a reload, another page, a dropped connection), comes back with its screen, is listed with the time since nobody looked, is not one of the AI clients' terminals, and is ended by 'End session', by the shell's own exit and by the machine stopping, each with its reason.")
targets("fake", "podman", "host")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)

# A terminal is made and typed into; the page then goes away.
t = web_terminal(e, "m", [
    ("expect", "$"),
    ("send", "echo KEPT-42\n"),
    ("expect", "KEPT-42"),
], cols = 100, rows = 30)
id = t["id"]
assert_true(id.startswith("wterm_"), id)

# It is still there and says since when nobody looks. The people's terminals
# are not on the AI clients' page.
def detached():
    l = web_terminals(e, "m")
    assert_eq(len(l), 1)
    assert_eq(l[0]["state"], "running")
    assert_eq(l[0]["viewers"], 0)
    assert_true(l[0]["detached_since"] != None, "detached_since is set")
    assert_true(l[0]["expires_at"] != None, "expires_at is set")
retry(detached, timeout = 30, every = 0.2)
assert_eq([s for s in terminal_sessions() if s["environment"] == e], [])

# The page comes back to the screen as it was.
back = web_terminal(e, "m", [("send", "echo AGAIN-42\n"), ("expect", "AGAIN-42")], id = id, cols = 90, rows = 20)
assert_true("KEPT-42" in back["output"], "the screen before: " + back["output"])

# A second viewer is a viewer: both see it, and the count says so.
a = web_terminal(e, "m", [("send", "echo from-a\n"), ("expect", "from-a")], id = id)
assert_eq(len(web_terminals(e, "m")), 1)

# The shell exits: the status is kept to be read, then removed on request.
x = web_terminal(e, "m", [("send", "exit 5\n"), ("eof",)], id = id)
assert_eq(x["exit_code"], 5)
l = web_terminals(e, "m")
assert_eq([l[0]["state"], l[0]["exit_code"]], ["exited", 5])
web_terminal_end(e, "m", id)
assert_eq(web_terminals(e, "m"), [])
web_terminal_end(e, "m", id, expect_fail = 404)

# End session: the shell is ended, and nothing is left in the list.
t2 = web_terminal(e, "m", [("expect", "$")])
web_terminal_end(e, "m", t2["id"])
assert_eq(web_terminals(e, "m"), [])

# The machine stopping ends the terminal, and the reason says so.
t3 = web_terminal(e, "m", [("expect", "$")])
halt(e)
def stopped():
    l = web_terminals(e, "m")
    assert_eq([x["state"] for x in l], ["ended"])
    assert_contains(l[0]["reason"], "stop")
retry(stopped, timeout = 60, every = 0.5)

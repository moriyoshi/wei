describe("An AI client reaches a machine's terminal through the daemon's MCP endpoint: it lists the machines, opens a terminal, types and reads with waits, sees the screen, and closes it; a person can see the session, and what the machine prints is marked as untrusted.")
targets("fake", "podman", "host")

load("lib/spec.star", "machine")
load("lib/mcp.star", "field", "open_terminal", "screen", "tool", "wait")

env = env_put([machine("m"), machine("off")])
e = env["name"]
up(e, machines = ["m"])

# Older protocol versions work as well as the newest.
for version in ["", "2025-11-25"]:
    m = mcp_connect(protocol = version)
    for t in ["machines_list", "terminal_open", "terminal_list", "terminal_close", "terminal_send", "terminal_read"]:
        assert_true(t in m["tools"], "the server offers " + t)

    listing = tool(m, "machines_list")
    assert_true(e in listing and "m: running" in listing, listing)

    # A machine that is off is refused with what to do about it.
    off = tool(m, "terminal_open", {"environment": e, "machine": "off"}, ok = False)
    assert_true("start" in off, off)

    h = open_terminal(m, e, "m", cols = 100, rows = 30)
    first = tool(m, "terminal_read", {"handle": h, "view": "screen"})
    assert_true("untrusted" in first, "guest text is marked as untrusted: " + first)

    # Typed text is echoed by the terminal itself, whatever runs in it.
    tool(m, "terminal_send", {"handle": h, "text": "hello-from-the-model"})
    wait(m, h, "hello-from-the-model", timeout_s = 20)
    assert_true("hello-from-the-model" in screen(m, h))

    # Somebody who can see the daemon's socket sees the session too.
    sessions = terminal_sessions()
    assert_true(h in [s["id"] for s in sessions], "the person sees the session: %s" % sessions)

    # A handle that isn't ours, or isn't one at all, gets the same answer.
    a = tool(m, "terminal_read", {"handle": "term_0000000000000000"}, ok = False)
    b = tool(m, "terminal_read", {"handle": "nonsense"}, ok = False)
    assert_eq(a, b)

    # Keys are named; Enter finishes the line, and a wait for silence returns
    # when the output stops.
    tool(m, "terminal_send", {"handle": h, "keys": ["enter"]})
    done = tool(m, "terminal_read", {"handle": h, "silence_ms": 500, "timeout_s": 20})
    assert_eq(field(done, "wait"), "silence")

    closed = tool(m, "terminal_close", {"handle": h})
    assert_true("closed" in closed.lower(), closed)
    gone = tool(m, "terminal_read", {"handle": h})
    assert_true("ended" in field(gone, "state"), gone)
    mcp_close(m)

# Helpers for scenarios that act as an AI client of the daemon's MCP endpoint
# (mcp_connect and friends). The tools reply in text: a few "name: value" lines,
# then the machine's output between fences. These helpers read that text.

# A shell prompt at the end of the output, after a line break: `$ ` or `# `
# (the server gives plain text). The line break is what tells a prompt from
# the end of a command that is still being echoed ("echo $").
PROMPT = r"\n[^\n]*[$#] *$"

def field(text, key):
    """The value of a "key: value" line of a reply, or "" when there is none."""
    for line in text.split("\n"):
        if line.startswith(key + ": "):
            return line[len(key) + 2:]
    return ""

def guest_text(text):
    """What the machine printed, from between the reply's fences."""
    start = text.find("\n", text.find("[guest "))
    end = text.rfind("\n[guest ")
    if start < 0 or end < 0:
        fail("no fenced guest text in the reply:\n" + text)
    return text[start + 1:end]

def tool(m, name, args = None, ok = True):
    """Calls a tool; unless ok=False, the reply must not be an error."""
    r = mcp_call(m, name, args)
    if r["is_error"] == ok:
        fail("%s %s: %s" % (name, "failed" if ok else "should have failed", r["text"]))
    return r["text"]

def open_terminal(m, env, machine, **args):
    """Opens a terminal and returns its handle."""
    a = {"environment": env, "machine": machine}
    a.update(args)
    text = tool(m, "terminal_open", a)
    h = field(text, "handle")
    assert_true(h.startswith("term_"), "terminal_open gives a handle: " + text)
    return h

def ready(m, h):
    """Waits until a new terminal has shown its first prompt and gone quiet.
    terminal_open already returned what was there; a wait for a pattern only
    sees what comes after."""
    text = tool(m, "terminal_read", {"handle": h, "silence_ms": 700, "timeout_s": 30})
    assert_eq(field(text, "wait"), "silence", text)
    scr = screen(m, h)
    assert_true("$" in scr or "#" in scr, "a prompt is on the screen: " + scr)

def run(m, h, command, until = PROMPT, timeout_s = 30, **args):
    """Types a command and waits for the pattern in what follows; returns the
    machine's output, which ends with the next prompt (and fails if the wait
    ended another way). One read gets everything up to the end of the output,
    so a later wait for the prompt would find nothing new: don't."""
    tool(m, "terminal_send", {"handle": h, "text": command + "\n"})
    return wait(m, h, until, timeout_s = timeout_s, **args)

def wait(m, h, pattern, timeout_s = 30, **args):
    a = {"handle": h, "pattern": pattern, "timeout_s": timeout_s}
    a.update(args)
    text = tool(m, "terminal_read", a)
    assert_eq(field(text, "wait"), "match", "waiting for %s: %s" % (pattern, text))
    return guest_text(text) if "[guest output" in text else text

def screen(m, h):
    """What the terminal's screen shows now."""
    return tool(m, "terminal_read", {"handle": h, "view": "screen"})

def script(m, h, source, timeout_s = 0, ok = True):
    """Runs a terminal_script and returns the reply text. A script that ends
    badly is still a reply, not an error: the reply's `script:` line says how
    it ended."""
    args = {"handle": h, "script": source}
    if timeout_s:
        args["timeout_s"] = timeout_s
    return tool(m, "terminal_script", args, ok = ok)

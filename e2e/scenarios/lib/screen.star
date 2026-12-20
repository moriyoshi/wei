# Helpers for scenarios that act as an AI client of the screen tools
# (screen_open, screen_screenshot, screen_input ...). They read the text of the
# replies. Load lib/mcp.star too, for tool() and field().

load("lib/mcp.star", "field", "guest_text", "open_terminal", "ready", "tool")

def open_desktop(m, env, machine, **args):
    """Opens the machine's desktop and returns its handle."""
    a = {"environment": env, "machine": machine, "kind": "desktop"}
    a.update(args)
    text = tool(m, "screen_open", a)
    h = field(text, "handle")
    assert_true(h.startswith("scr_"), "screen_open gives a handle: " + text)
    return h

def windows(m, h):
    """The desktop's windows, the lowest first: dicts of id, x, y, width,
    height, focused, title and app."""
    text = tool(m, "screen_windows", {"handle": h})
    out = []
    if "[guest " not in text:
        return out
    for line in guest_text(text).split("\n"):
        if not line.startswith("id="):
            continue
        i = line.find(" title=")
        head = line[:i].split(" ")
        rest = line[i + len(" title="):]
        j = rest.rfind(' app="')
        k = rest.find('"', j + len(' app="'))
        tail = rest[k + 1:]
        w = {"title": rest[:j].strip('"'), "app": rest[j + len(' app="'):k], "focused": "focused" in head, "modal": "modal" in head}
        if ' menu="' in tail:
            w["menu"] = tail[tail.find(' menu="') + len(' menu="'):].split('"')[0]
        if ' process="' in tail:
            w["process"] = tail[tail.find(' process="') + len(' process="'):].split('"')[0]
        for kv in head:
            if "=" in kv:
                k, v = kv.split("=")
                w[k] = int(v)
        out.append(w)
    return out

def new_window(m, h, known, app = "", timeout = 90):
    """Waits for a window whose id is not in `known` (and whose application id
    contains `app`), and returns it."""
    found = []
    def check():
        ws = [w for w in windows(m, h) if w["id"] not in known and app in w["app"]]
        assert_true(len(ws) > 0, "no new window with application id %r yet" % app)
        found.append(ws[-1])
    retry(check, timeout = timeout, every = 1)
    return found[-1]

def ids(ws):
    return [w["id"] for w in ws]

def launch(m, t, command):
    """Starts a graphical program from a terminal, in the background."""
    tool(m, "terminal_send", {"handle": t, "text": command + " >/dev/null 2>&1 &\n"})

def shot(m, h, save = "", **args):
    """A screenshot; returns the reply with its picture's facts. `save` is a
    path prefix: the picture is also written there (to collect pictures)."""
    a = {"handle": h}
    a.update(args)
    r = mcp_call(m, "screen_screenshot", a, save_pictures = save)
    assert_true(not r["is_error"], "screen_screenshot failed: " + r["text"])
    assert_eq(len(r["pictures"]), 1, r["text"])
    return r

describe("A person shares the clipboard of their own computer with a machine in the Screen tab and pastes a password into a program of the machine. When an AI client then opens the screen, that text is gone from the machine's clipboard before the client can read anything (whether it took the screen over or the person had left), a ctrl-v of the client pastes nothing, and a program's own copy is not touched. When the client's screen has ended, the person's sharing works again.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/mcp.star", "field", "guest_text", "tool")
load("lib/screen.star", __windows = "windows")
load("lib/chain.star", "calm_cursor", "desk", "entry", "guest_file", "open_desktop", "screen_path", "up_ready")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
calm_cursor(e, "m")

m = mcp_connect()

def person_pastes(p, scr, text, file, title):
    """The person's computer copies `text`, and the person pastes it into a program of the machine."""
    page_check(p, role = "switch", name = "Clipboard")
    page_expect(p, text = "On for this session")   # the switch has the focus now, so its explanation is on show
    page_clipboard_set(p, text)
    entry(p, scr, e, "m", file, title)
    shown = page_screen_hash(scr)
    page_press(p, "Control+V")
    page_screen_wait_change(scr, since = shown, timeout = 30)
    page_press(p, "Enter")
    retry(lambda: assert_eq(guest_file(e, "m", file), text, "the person's paste"), timeout = 20, every = 0.5)

def client_opens(take_over):
    """The client opens the screen. The daemon does not take a screen from a person who has used it in the last minute,
    whatever the client says, so a take-over is asked again until the minute has passed."""
    args = {"environment": e, "machine": "m", "kind": "desktop"}
    if take_over:
        args["take_over"] = True
    got = []
    def attempt():
        r = mcp_call(m, "screen_open", args)
        assert_true(not r["is_error"], "screen_open: " + r["text"])
        got.append(field(r["text"], "handle"))
    retry(attempt, timeout = 150, every = 5)
    return got[-1]

def client_reads(h, selection = "clipboard"):
    return tool(m, "screen_clipboard", {"handle": h, "action": "read", "selection": selection})

def client_pastes(h, file):
    """The client starts a text field and pastes with ctrl-v: what the field gets is what the machine's clipboard held."""
    guest_exec(e, "m", "rm -f %s" % file)
    tool(m, "screen_app_launch", {"handle": h, "command": ["sh", "-c", "zenity --entry --title clientfield > %s" % file]})
    ws = [w for w in __windows(m, h) if w["title"] == "clientfield"]
    tool(m, "screen_window_switch", {"handle": h, "window": ws[0]["id"]})
    r = mcp_call(m, "screen_script", {"handle": h, "script": 'screen.keys("ctrl-v"); screen.wait_still(0.4, timeout: 3); sleep 1; screen.keys("enter")'})
    assert_true(not r["is_error"], r["text"])
    # The file exists as soon as the field is started (the shell makes it), so the field is accepted when its program has ended.
    retry(lambda: assert_eq(guest_exec(e, "m", "pgrep -u vagrant -x zenity | head -1; true")["output"].strip(), "", "the field is still open"), timeout = 30, every = 0.5)
    return guest_file(e, "m", file)

# --- 1. The person's viewer is open, and the client takes the screen over.
p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
person_pastes(p, scr, "bank-password-1", "/tmp/person-1", "person1")
h = client_opens(True)
# The person's page goes on, watching what took the screen (it is not closed on them).
page_expect(p, role = "status", name = "Screen state", text = "took the desktop over. You're watching.", timeout = 60)
out = client_reads(h)
assert_true("bank-password-1" not in out, "the client read the person's password: " + out)
assert_contains(out, "is empty")
assert_contains(client_reads(h, "primary"), "is empty")
assert_eq(client_pastes(h, "/tmp/client-1"), "", "the client's ctrl-v pasted the person's password")
tool(m, "screen_close", {"handle": h})
page_close(p)

# --- 2. The person copied, and left before the client came: no take-over is needed.
p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
person_pastes(p, scr, "bank-password-2", "/tmp/person-2", "person2")
page_close(p)
h = client_opens(False)
assert_true("bank-password-2" not in client_reads(h), "the person's password was readable after the person left")
assert_eq(client_pastes(h, "/tmp/client-2"), "", "the client's ctrl-v pasted the person's password")

# A program's own copy is the program's: the client reads it, and a text it sets is read back.
tool(m, "screen_clipboard", {"handle": h, "action": "set", "text": "the client's text"})
assert_eq(guest_text(client_reads(h)), "the client's text")
assert_eq(client_pastes(h, "/tmp/client-3"), "the client's text")

# --- 3. The client's screen has ended: the person's sharing works again.
tool(m, "screen_close", {"handle": h})
p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
person_pastes(p, scr, "bank-password-3", "/tmp/person-3", "person3")
page_close(p)

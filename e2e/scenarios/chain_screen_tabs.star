describe("The whole chain, the Screen and Terminal tabs back and forth: an open screen stays in the page while another tab of the machine is shown. Ten times a program is started from the terminal, the screen shows it on return, and typing goes on in the same session (one session, no new connection, the canvas never taken out of the page), also with a modifier held at the switch. The desktop starts at the size of the place it has on the page and keeps it across the switches; a window that changes size while the screen is hidden changes it once, on return; with Scale to fit the machine's size never changes.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "desk", "open_desktop", "guest_file", "calm_cursor", "keys_go_to_machine", "screen_path")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
calm_cursor(e, "m")

def desktop_size():
    d = [x for x in screens(e, "m") if x["kind"] == "desktop"][0]
    return [d["size"]["width"], d["size"]["height"]]

def follows_the_page(scr, what):
    """The machine's screen takes the size of the place the viewer has on the page (CSS pixels equal guest pixels)."""
    def same():
        info = page_screen_info(scr)
        assert_true(abs(info["width"] - info["box"]["width"]) <= 8, "%s: the guest is %d px wide and the canvas %d px" % (what, info["width"], int(info["box"]["width"])))
        assert_eq([info["width"], info["height"]], desktop_size(), "%s: the page and the daemon agree on the size" % what)
    retry(same, timeout = 60, every = 0.5)

def at_terminal(p):
    page_click(p, role = "tab", name = "Terminal")
    retry(lambda: assert_true(page_url(p).endswith("/terminal"), "the Terminal tab is shown: " + page_url(p)), timeout = 10, every = 0.5)
    page_expect(p, text = "Connected", timeout = 60)

def at_screen(p):
    page_click(p, role = "tab", name = "Screen")
    retry(lambda: assert_true(page_url(p).endswith("/screen"), "the Screen tab is shown: " + page_url(p)), timeout = 10, every = 0.5)

p = browser_open(path = screen_path(e, "m"), size = [1280, 900])
scr = open_desktop(p)   # the desktop's own default: Resize the machine's screen
follows_the_page(scr, "at the start, with the default fit")
size0 = desktop_size()
info0 = page_screen_info(scr)
session0 = info0["session"]
assert_true(session0 != "", "the page has a session")
def screen_sockets():
    """The page's connections to its screen session (the terminal tab opens its own, which is not what is asked)."""
    return [x for x in page_sockets(p) if x["session"]]

sockets0 = len(screen_sockets())
assert_true(sockets0 > 0, "the page has a connection to its session")
page_picture(p, "1-opened")

def same_session(what):
    info = page_screen_info(scr)
    assert_eq(info["session"], session0, "%s: the same session" % what)
    assert_eq(len(screen_sockets()), sockets0, "%s: no new connection to the screen" % what)
    assert_true(all([x["open"] for x in screen_sockets()]), "%s: the screen's connections are still open" % what)
    assert_eq(info["replaced"], 0, "%s: the canvas was never taken out of the page" % what)

def round(i, expected_size, hold_shift):
    """Leave the screen, start a program from the terminal, come back, see it, and type into it."""
    h0 = page_screen_wait_still(scr, still_ms = 500, timeout = 60)
    if hold_shift:
        page_key_down(p, "Shift")   # held while the tab is changed: the machine must not be left with it down
    at_terminal(p)
    if hold_shift:
        page_key_up(p, "Shift")
    title = "r%d" % i
    out = "/tmp/typed-%d" % i
    page_type(p, "zenity --entry --title=%s > %s 2> /dev/null &\n" % (title, out))
    retry(lambda: assert_true(guest_exec(e, "m", "pgrep -u vagrant -f 'title=%s' | head -1" % title)["output"].strip() != "", "%s has not started" % title), timeout = 60, every = 0.5)
    at_screen(p)
    retry(lambda: assert_true(page_screen_hash(scr) != h0, "round %d: the picture on return is the one from before the switch" % i), timeout = 60, every = 0.5)
    same_session("round %d" % i)
    assert_eq(desktop_size(), expected_size, "round %d: the machine's screen kept its size" % i)
    keys_go_to_machine(p)
    word = "x%dx" % i   # lower case after a held Shift: the machine saw it let go
    page_type(p, word + "\n")
    retry(lambda: assert_eq(guest_file(e, "m", out), word, "round %d: what was typed in the new window" % i), timeout = 60, every = 0.5)

# Resize on (the default): five rounds, a modifier held at the switch in two of them.
for i in range(5):
    round(i, size0, i % 2 == 1)
page_picture(p, "2-after-five-rounds")

# A window that changes while the screen is hidden: nothing happens to the machine then, and on return it is fitted once.
at_terminal(p)
page_resize(p, 1100, 800)
sleep(3)
assert_eq(desktop_size(), size0, "the machine's screen was not resized while the screen was hidden")
at_screen(p)
follows_the_page(scr, "after the return at 1100")
size1 = desktop_size()
assert_true(size1 != size0, "the machine took the new size on return")
same_session("after the resize on return")

# Scale to fit: the machine's size never changes, whatever the window does.
page_select(p, role = "combobox", name = "Fit", option = "Scale to fit")
sleep(2)
for i in range(5, 10):
    round(i, size1, i % 2 == 1)
    if i == 7:
        at_terminal(p)
        page_resize(p, 1280, 900)
        at_screen(p)
        sleep(2)
        assert_eq(desktop_size(), size1, "Scale to fit: a changed window left the machine's size alone")
page_picture(p, "3-after-ten-rounds")
same_session("at the end")
page_close(p)

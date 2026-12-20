describe("The whole chain, a VM's console: a real browser opens the console of a real VM through the web UI and the daemon, sees its login prompt (a picture that is not one colour), types at it and the picture changes; a second browser is told the console is open elsewhere (the page's 409, expected and named) and takes it over, and the first says it was taken; the machine stopping ends the session in the page.")
targets("host")
requires("browser", "incus", "vm", "internet")

load("lib/spec.star", "vm")
load("lib/chain.star", "screen_path")

env = env_put([vm("m")])
e = env["name"]
up(e)
assert_eq(screens(e, "m")[0]["available"], True)

p1 = browser_open(path = screen_path(e, "m"))
page_click(p1, role = "button", name = "Open the console")
scr = page_screen(p1, timeout = 180)
page_expect(p1, role = "status", name = "Screen state", text = "Connected", timeout = 60)
# A booted cloud image shows its login prompt on the virtual console: not one colour.
def not_blank():
    cols = page_screen_colors(scr, top = 3)
    assert_true(len(cols) > 1 and cols[0]["percent"] < 99.5, "the console shows only %s" % cols)
retry(not_blank, timeout = 120, every = 1)
assert_true(scr["width"] >= 640 and scr["height"] >= 480, "a real size: %s" % scr)
page_picture(p1, "1-login-prompt")

# Typing at the prompt changes the picture.
page_click(p1, role = "button", name = "Type in the screen")
page_expect(p1, role = "status", name = "Screen state", text = "Keys go to the machine now", timeout = 30)
shown = page_screen_wait_still(scr, still_ms = 1000, timeout = 60)
page_type(p1, "hello-from-the-test")
page_screen_wait_change(scr, since = shown, timeout = 30)

# The console stays in the page while another tab of the machine is shown: the same session, nothing to open again, and
# the picture is there on return.
session = page_screen_info(scr)["session"]
page_click(p1, role = "tab", name = "Overview")
page_click(p1, role = "tab", name = "Screen")
page_screen_wait_still(scr, still_ms = 500, timeout = 60)
assert_eq(page_screen_info(scr)["session"], session, "the console is the same session after a visit to another tab")
assert_eq(page_screen_info(scr)["replaced"], 0, "the canvas was not taken out of the page")

# A second browser: the console has one viewer at a time. The refusal is the page's own 409.
p2 = browser_open(path = screen_path(e, "m"))
page_allow(p2, "http", status = 409, method = "POST", path = "/screens", why = "the console is open in the first browser")
page_click(p2, role = "button", name = "Open the console")
page_expect(p2, role = "alert", name = "Screen in use", text = "The console is open somewhere else.", timeout = 30)
page_picture(p2, "2-in-use")
page_click(p2, role = "button", name = "Take over the console")
scr2 = page_screen(p2, timeout = 120)
page_expect(p1, role = "alert", name = "Screen closed", text = "took over", timeout = 60)
def second_shows():
    cols = page_screen_colors(scr2, top = 3)
    assert_true(len(cols) > 1, "the second browser shows only %s" % cols)
retry(second_shows, timeout = 60, every = 1)
page_picture(p2, "3-took-over")
page_close(p1)

# The machine stopping ends the session.
halt(e)
page_expect(p2, role = "alert", name = "Screen closed", text = "machine stopped", timeout = 90)
page_close(p2)

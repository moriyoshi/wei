describe("The whole chain, one desktop session after another: the viewer asks the machine for the size of the place it has on the page and follows the window when it changes; a reload starts the page over and opening the desktop again finds the programs still there; a second browser that opens the desktop takes the first one's place and the first says what happened; a machine that stops is said to have stopped, with the reason the daemon gave.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "USER", "desk", "open_desktop", "run_command", "screen_path")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)

def desktop_size():
    d = [x for x in screens(e, "m") if x["kind"] == "desktop"][0]
    return d["size"]["width"], d["size"]["height"]

def follows_the_page(scr, what):
    """The machine's screen takes the size of the place the viewer has on the page (CSS pixels equal guest pixels)."""
    def same():
        info = page_screen_info(scr)
        assert_true(abs(info["width"] - info["box"]["width"]) <= 8, "%s: the guest is %d px wide and the canvas %d px" % (what, info["width"], int(info["box"]["width"])))
        assert_eq([info["width"], info["height"]], list(desktop_size()), "%s: the page and the daemon agree on the size" % what)
    retry(same, timeout = 60, every = 0.5)

# 1. Resize: the machine follows the page.
p1 = browser_open(path = screen_path(e, "m"), size = [1280, 900])
scr = open_desktop(p1)
page_select(p1, role = "combobox", name = "Fit", option = "Resize the machine's screen")
follows_the_page(scr, "at 1280")
w1 = page_screen_info(scr)["width"]
assert_true(w1 != 1920, "the machine's screen is not at its default size any more")
page_picture(p1, "1-resize-1280")
page_resize(p1, 900, 700)
retry(lambda: assert_true(page_screen_info(scr)["width"] != w1, "the machine still has the width %d" % w1), timeout = 60, every = 0.5)
follows_the_page(scr, "at 900")
page_picture(p1, "2-resize-900")

# 2. A reload: the page starts over; the desktop and its programs stay.
run_command(p1, "zenity --info --title=before-reload --text=still-here")
retry(lambda: assert_true(guest_exec(e, "m", "pgrep -u %s -x zenity | head -1" % USER)["output"].strip() != "", "zenity is not running yet"), timeout = 60, every = 0.5)
page_reload(p1)
page_expect(p1, role = "button", name = "Open the desktop", timeout = 60)
scr = open_desktop(p1)
retry(lambda: assert_true(guest_exec(e, "m", "pgrep -u %s -x zenity | head -1" % USER)["output"].strip() != "", "the program did not survive the reload"), timeout = 30, every = 0.5)
page_picture(p1, "3-after-reload")

# 3. A second browser opens the desktop: it takes the first one's place.
p2 = browser_open(path = screen_path(e, "m"))
scr2 = open_desktop(p2)
page_expect(p1, role = "alert", name = "Screen closed", text = "Another viewer took over this desktop", timeout = 60)   # the first page says what happened
page_picture(p1, "4-first-after-takeover")
page_picture(p2, "5-second-took-over")
assert_true(page_screen_find(scr2, "#ffffff", tolerance = 8, min_pixels = 200) != None or len(page_screen_colors(scr2, top = 4)) > 1, "the second page shows a picture, not a blank")
page_close(p1)

# 4. A machine that stops is said to have stopped.
# The window list of the page is asked for again by itself while the machine halts; the daemon answers 409
# (screen_unavailable: the machine is stopping or its agent can't be reached) and the page says so and stops
# asking when the screen ends. With the machine's traffic over one session the loss of it shows up at once, so the
# poll that lands in those seconds is certain; over one exec per call it was a matter of timing.
# So the 409 is allowed but not required (decided by the test lead, 2026-12-17): with the mux it comes, without it the
# scenario passes with or without it; what must hold either way is what the page says (below).
page_allow(p2, "http", status = 409, method = "GET", path = "/desktop/windows", required = False, why = "the page asks for the windows again while the machine halts, if a poll lands in those seconds")
halt(e)
page_expect(p2, role = "alert", name = "Screen closed", text = "The desktop was closed", timeout = 90)
# The page names the machine's state and says why the session ended.
page_expect(p2, role = "alert", name = "Screen closed", text = "machine stopped", timeout = 30)
page_picture(p2, "6-machine-stopped")
page_close(p2)

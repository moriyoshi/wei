describe("The whole chain, desktop: a real browser signed in by a login link opens a machine's desktop through the web UI and the daemon, starts foot from the Apps dialog, types into it with real key presses (with Shift), and the command ran in the machine as the normal user; a program with known colours at known places is seen by the page at the right places, and a click in the page lands on the right cell of the program, also when the page scales the picture.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "BLOCK_COLUMNS", "BLOCK_ROWS", "USER", "blocks_program", "clicks", "desk", "keys_go_to_machine", "open_desktop", "run_command", "screen_path", "start_app")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
page_picture(p, "1-opened")
assert_true(scr["width"] > 100 and scr["height"] > 100, "the screen has a size: %s" % scr)
desktop = [x for x in screens(e, "m") if x["kind"] == "desktop"][0]
assert_true(desktop.get("running") == True, "the daemon says the desktop runs: %s" % desktop)
# The desktop takes the size of the page's area when a person opens it (Resize the machine's screen is the default), a moment
# after the first picture: the page and the daemon agree on it once that has happened. This scenario is about a picture the
# page scales, so from here the viewer scales to fit and the machine keeps the size it has.
def agree():
    d = [x for x in screens(e, "m") if x["kind"] == "desktop"][0]
    i = page_screen_info(scr)
    assert_eq([d["size"]["width"], d["size"]["height"]], [i["width"], i["height"]], "the page and the daemon agree on the size")
retry(agree, timeout = 60, every = 0.5)
# It has just changed its size, so the page must not say that it cannot: there is no notice at all (the button of the status
# line that opens them is not there, and the notices are not on the page until it is), and the words are nowhere in the page.
assert_eq(page_count(p, role = "button", name = "notice", exact = False), 0, "a notice about the screen (the button that opens them is there)")
assert_true("can't change its screen size" not in page_text(p), "a false notice about the screen size")
page_select(p, role = "combobox", name = "Fit", option = "Scale to fit")

# An empty desktop is one colour; starting an application changes the picture.
still = page_screen_wait_still(scr)
empty = page_screen_colors(scr, top = 3)
assert_true(empty[0]["percent"] > 80, "an empty desktop is mostly one colour: %s" % empty)
page_screen_save(scr, "2-empty")

start_app(p, e, "m", "foot")
page_screen_wait_change(scr, since = still, timeout = 60)
keys_go_to_machine(p)

# Typing, with real key presses. Capitals, $ and > need Shift on the guest's keyboard.
page_screen_wait_still(scr, still_ms = 1000, timeout = 60)
page_type(p, "echo Typed-$((6*7)) > /tmp/typed; id -un >> /tmp/typed\n")
retry(lambda: assert_eq(guest_exec(e, "m", "cat /tmp/typed 2>/dev/null; true")["output"].split("\n")[:2], ["Typed-42", USER], "the keys typed in the page did not reach the machine (or did not run as its normal user)"), timeout = 30, every = 0.5)
page_screen_save(scr, "3-typed")

# A program with known colours at known places.
blocks_program(e, "m")
page_type(p, "exec bash /tmp/blocks.sh\n")
retry(lambda: assert_true(page_screen_find(scr, "#ff0000") != None, "the red block is not on the screen yet"), timeout = 30, every = 0.5)
page_screen_wait_still(scr, still_ms = 700, timeout = 30)
page_screen_save(scr, "4-blocks")

def blocks():
    found = {}
    for name, rgb in [("red", "#ff0000"), ("green", "#00ff00"), ("blue", "#0000ff")]:
        b = page_screen_find(scr, rgb, tolerance = 4, min_pixels = 200)
        assert_true(b != None, "the %s block is not there" % name)
        found[name] = b
    return found

def check_layout(b, cell_w, cell_h):
    # Side by side, in that order, on the same rows, each 20 cells wide and 4 high.
    assert_true(b["red"]["x"] < b["green"]["x"] and b["green"]["x"] < b["blue"]["x"], "red, green, blue from left to right: %s" % b)
    assert_true(abs(b["red"]["y"] - b["green"]["y"]) <= 2 and abs(b["red"]["y"] - b["blue"]["y"]) <= 2, "on the same rows: %s" % b)
    for name in b:
        assert_true(abs(b[name]["w"] - 20 * cell_w) <= 2 * cell_w * 0.1 + 3, "%s is 20 cells wide (%d px): %s" % (name, 20 * cell_w, b[name]))
        assert_true(abs(b[name]["h"] - 4 * cell_h) <= 2 * cell_h * 0.1 + 3, "%s is 4 cells high (%d px): %s" % (name, 4 * cell_h, b[name]))

b = blocks()
# The cell size follows from the blocks themselves: 20 and 4 cells.
cw, ch = b["red"]["w"] / 20.0, b["red"]["h"] / 4.0
check_layout(b, cw, ch)
# The gap between blocks is 3 cells.
gap = b["green"]["x"] - (b["red"]["x"] + b["red"]["w"])
assert_true(abs(gap - 3 * cw) <= cw, "3 cells between the blocks, %d px: %s" % (3 * cw, gap))

def click_center(name):
    box = page_screen_find(scr, {"red": "#ff0000", "green": "#00ff00", "blue": "#0000ff"}[name], tolerance = 4, min_pixels = 200)
    page_screen_click(scr, box["x"] + box["w"] // 2, box["y"] + box["h"] // 2)

def cell_of(n):
    # the n-th report, as [button, column, row]
    retry(lambda: assert_true(len(clicks(e, "m")) >= n, "no click report %d yet" % n), timeout = 20, every = 0.3)
    return clicks(e, "m")[n - 1]

def in_block(rep, name):
    lo, hi = BLOCK_COLUMNS[name]
    return rep[0] == 0 and (lo <= rep[1] and rep[1] <= hi) and (BLOCK_ROWS[0] <= rep[2] and rep[2] <= BLOCK_ROWS[1])

click_center("red")
r1 = cell_of(1)
assert_true(in_block(r1, "red"), "a click in the middle of the red block landed on cell %s" % r1)
click_center("blue")
r2 = cell_of(2)
assert_true(in_block(r2, "blue"), "a click in the middle of the blue block landed on cell %s" % r2)

# Whatever the scaling: the window of the browser gets smaller, the page scales the picture, and the same guest
# pixels still hold the same things.
info0 = page_screen_info(scr)   # the picture, as the blocks above were measured
page_resize(p, 760, 600)
size_before = [info0["width"], info0["height"]]
info = page_screen_info(scr)
assert_eq([info["width"], info["height"]], size_before, "the guest's size does not follow the window while the viewer scales to fit")
assert_true(info["box"]["width"] < info["width"], "the page shows the picture smaller than the guest drew it: %s" % info)
b2 = blocks()
# What can differ is the measuring. A block is found in the browser's picture, whose pixels are `s` guest pixels wide
# (guest width / the canvas's width in the page) and whose edges fall on that grid: an edge is placed within one browser
# pixel, so within `s` guest pixels. The browser blends the pixels at an edge when it scales the picture down, and a pixel
# that is blended is not the block's colour, so the block is found up to one more browser pixel inside: that is another `s`
# for the scaled picture (the unscaled one has no blended pixel). A position (one edge) can differ by s0 + 2 * s1, a width
# or a height (two edges) by twice that. More than that is a scale or an offset that is wrong.
s0, s1 = info0["width"] / info0["box"]["width"], info["width"] / info["box"]["width"]
sv0, sv1 = info0["height"] / info0["box"]["height"], info["height"] / info["box"]["height"]
def tenth(x):
    return int(x * 10 + 0.5) / 10.0

for name in b:
    assert_true(abs(b2[name]["x"] - b[name]["x"]) <= s0 + 2 * s1 and abs(b2[name]["y"] - b[name]["y"]) <= sv0 + 2 * sv1, "%s is where it was, in guest pixels (at most %s and %s apart by the picture's grain): %s then, %s now" % (name, s0 + 2 * s1, sv0 + 2 * sv1, b[name], b2[name]))
    assert_true(abs(b2[name]["w"] - b[name]["w"]) <= 2 * (s0 + 2 * s1) and abs(b2[name]["h"] - b[name]["h"]) <= 2 * (sv0 + 2 * sv1), "%s has its size, in guest pixels (at most %s and %s apart by the picture's grain): %s then, %s now" % (name, 2 * (s0 + 2 * s1), 2 * (sv0 + 2 * sv1), b[name], b2[name]))
click_center("green")
r3 = cell_of(3)
assert_true(in_block(r3, "green"), "a click in the middle of the green block, on a smaller picture, landed on cell %s" % r3)
page_screen_save(scr, "5-scaled")
page_close(p)

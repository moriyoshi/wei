describe("The whole chain, Japanese: text composed in the browser's input method reaches a GTK text field in the machine. The text field is opened while the viewer does not have the keyboard, and the viewer must give its input method the keyboard when the person takes the screen (it once lost it); composing shows, committing reaches the field, the input method's position follows the guest's text cursor to the right, and the committed text is what the program received.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "calm_cursor", "desk", "entry", "guest_file", "keys_go_to_machine", "open_desktop", "run_command", "screen_path")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
calm_cursor(e, "m")

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)

# The keyboard is somewhere else on the page (on the Fit list) when the guest's text cursor appears.
page_select(p, role = "combobox", name = "Fit", option = "Scale to fit")
guest_exec(e, "m", "rm -f /tmp/ime-out; pkill -x zenity; true")
run_command(p, 'sh -c "zenity --entry --title=ime > /tmp/ime-out"')
retry(lambda: assert_true(guest_exec(e, "m", "pgrep -u vagrant -x zenity | head -1")["output"].strip() != "", "the entry is not running yet"), timeout = 60, every = 0.5)
# The person takes the screen. Now the guest's text cursor has the viewer's input method.
keys_go_to_machine(p)
def has_cursor():
    assert_true(page_screen_info(scr)["cursor"] != None, "the input method did not get the keyboard when the person took the screen")
retry(has_cursor, timeout = 30, every = 0.5)
before = page_screen_info(scr)["cursor"]
assert_true(before["h"] > 4, "the input method has the height of a text line: %s" % before)
page_picture(p, "1-entry")

# Composing: each step is shown underlined while the person chooses; commit puts the text in.
page_compose(p, ["に", "にほ", "にほん"], commit = "日本", timeout = 30)
page_compose(p, ["ご"], commit = "語", timeout = 30)

# The text went right by what was typed, and so did the place the input method (and its candidate window) is at.
def moved():
    now = page_screen_info(scr)["cursor"]
    assert_true(now != None and now["x"] - before["x"] > 8, "the input method's place follows the guest's cursor: was %s, is %s" % (before, now))
retry(moved, timeout = 20, every = 0.5)
page_picture(p, "2-committed")

page_press(p, "Enter")   # an ordinary key: the entry's OK
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/ime-out"), "日本語", "what the program received"), timeout = 30, every = 0.5)

# Composing that is cancelled leaves nothing behind.
entry(p, scr, e, "m", "/tmp/ime-out-2", "ime2")
page_compose(p, ["か", "かん"], commit = "", timeout = 30)
page_type(p, "x")
page_press(p, "Enter")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/ime-out-2"), "x", "a cancelled composition adds nothing"), timeout = 30, every = 0.5)
page_close(p)

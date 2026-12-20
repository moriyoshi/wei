describe("The whole chain, clipboard: sharing is off in every new session, and then nothing passes in either direction (a paste in the machine gets nothing, a copy in the machine does not reach the browser); after the person turns it on for the session, text goes from the browser into a program in the machine and from the program into the browser's clipboard. It needs both capabilities of the guest agent, which a real machine has and a scripted one may not.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "calm_cursor", "desk", "entry", "guest_file", "keys_go_to_machine", "open_desktop", "screen_path")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
calm_cursor(e, "m")

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
page_clipboard_set(p, "browser-secret-1")

# --- Off. The Clipboard switch in the toolbar says so ("Clipboard off"), and its explanation (on show while the switch has
# the focus or the pointer, and read with it) says that nothing is sent.
assert_eq(page_count(p, role = "switch", name = "Clipboard"), 1)
page_expect(p, role = "switch", name = "Clipboard", state = "unchecked", text = "off")
page_press(p, "Shift", role = "switch", name = "Clipboard")   # the focus goes to the switch; Shift acts on nothing
page_expect(p, text = "Nothing you copy is sent to the machine")
keys_go_to_machine(p)   # and back to the screen, which is where the rest of this takes place

# A paste in the machine gets nothing: what is typed after it is all that is in the field.
entry(p, scr, e, "m", "/tmp/clip-1", "clip1")
page_press(p, "Control+V")
page_type(p, "x\n")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/clip-1"), "x", "a paste with sharing off gets nothing"), timeout = 20, every = 0.5)

# A copy in the machine does not reach the browser. The copy did happen: the machine pastes it into a second field
# (the first window stays: a copied text lives only as long as the program that has it).
entry(p, scr, e, "m", "/tmp/clip-2", "clip2")
page_type(p, "guest-secret-1")
page_press(p, "Control+A")
page_press(p, "Control+C")
entry(p, scr, e, "m", "/tmp/clip-2b", "clip2b", keep = True)
shown = page_screen_hash(scr)
page_press(p, "Control+V")
page_screen_wait_change(scr, since = shown, timeout = 30)   # the pasted text is drawn in the field
page_press(p, "Enter")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/clip-2b"), "guest-secret-1", "the machine's own copy and paste work"), timeout = 20, every = 0.5)
assert_eq(page_clipboard(p), "browser-secret-1", "the guest's copy did not reach the browser while sharing was off")
page_picture(p, "1-clipboard-off")

# --- On, for this session.
page_check(p, role = "switch", name = "Clipboard")
page_expect(p, text = "On for this session")

# Browser to machine.
page_clipboard_set(p, "browser-secret-2")
entry(p, scr, e, "m", "/tmp/clip-3", "clip3")
shown = page_screen_hash(scr)
page_press(p, "Control+V")
page_screen_wait_change(scr, since = shown, timeout = 30)   # the pasted text is drawn in the field
# One Enter, once the pasted text is drawn in the field (the cursor does not blink in this machine, so a change of the
# picture is the paste). It must accept the field: what is waited for is the file, which the program writes a moment
# after it gets the key. (An Enter that is pressed again would hit no window, and hide a lost first one.)
page_press(p, "Enter")
retry(lambda: assert_eq(guest_file(e, "m", "/tmp/clip-3"), "browser-secret-2", "browser to machine"), timeout = 20, every = 0.5)


# Machine to browser.
entry(p, scr, e, "m", "/tmp/clip-4", "clip4")
page_type(p, "guest-secret-2")
page_press(p, "Control+A")
page_press(p, "Control+C")
retry(lambda: assert_eq(page_clipboard(p), "guest-secret-2", "machine to browser"), timeout = 20, every = 0.5)
page_picture(p, "2-clipboard-on")
page_press(p, "Escape")

# A new session starts with sharing off again.
page_reload(p)
scr = open_desktop(p)
page_expect(p, role = "switch", name = "Clipboard", state = "unchecked")

page_close(p)

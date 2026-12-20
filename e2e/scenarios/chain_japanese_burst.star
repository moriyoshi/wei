describe("The whole chain, Japanese in bursts: texts committed by the browser's input method one right after the other (within a few milliseconds, as a fast conversion does) all reach a GTK 4 text field in the machine, in order. A text that is committed alone always arrives (chain_japanese); the first of two that come together is sometimes lost in the guest. Ten bursts are sent to ten fields, so that one lost text is seen.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "calm_cursor", "desk", "entry", "guest_file", "keys_go_to_machine", "open_desktop", "screen_path")

env = env_put([desk("m")])
e = env["name"]
up_ready(e)
calm_cursor(e, "m")

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
keys_go_to_machine(p)

lost = []
for i in range(10):
    f = "/tmp/burst-%d" % i
    entry(p, scr, e, "m", f, "burst%d" % i)
    page_commit_burst(p, ["日本", "語"])
    page_screen_wait_still(scr, still_ms = 800, timeout = 30)   # the texts are drawn in the field
    # The keyboard must still be the machine's: a viewer that lets go of the focus now sends the Enter to the page.
    assert_true("Keys go to the machine now" in page_text(p, role = "status", name = "Screen state"), "after the burst %d the viewer no longer has the keyboard (the page says: %r)" % (i, page_text(p, role = "status", name = "Screen state")))
    page_picture(p, "burst-%d" % i)
    # Accept the field.
    def accepted():
        page_press(p, "Enter")
        assert_eq(guest_exec(e, "m", "pgrep -u vagrant -x zenity | head -1; true")["output"].strip(), "", "the field is still open")
    retry(accepted, timeout = 30, every = 1)
    got = [guest_file(e, "m", f)]
    if got[-1] != "日本語":
        lost.append("%d: %r" % (i, got[-1]))
page_picture(p, "1-last")
assert_eq(lost, [], "texts committed within milliseconds must all arrive, in order (field number: what arrived instead of 日本語)")
page_close(p)

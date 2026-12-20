describe("The console of a real VM shows its screen through the daemon: a SPICE link over WebSockets to Incus's vga console, a first picture that is not blank, typing that the guest reacts to, one session at a time (the second is refused with a code until it takes over), and the end of the session when the VM stops.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm")

env = env_put([vm("m")])
e = env["name"]
up(e)
assert_eq(screens(e, "m")[0]["available"], True)

s = screen_open(e, "m", "console")
v = screen_view(s)
# A booted cloud image shows its login prompt on the virtual console.
first = screen_wait_picture(v, timeout = 120)
assert_true(first["width"] >= 640 and first["height"] >= 480, "a real size: %s" % first)

# Typing reaches the guest: the console echoes what is typed at the login
# prompt, which changes the picture.
screen_type(v, "hello-from-the-test")
changed = screen_wait_change(v, first["hash"], timeout = 30)
assert_ne(changed["hash"], first["hash"])

# Incus allows one console session at a time.
r = screen_open(e, "m", "console", expect_fail = 409)
assert_eq(r["code"], "screen_in_use")
s2 = screen_open(e, "m", "console", take_over = True)
screen_wait_end(v, timeout = 30)
v2 = screen_view(s2)
screen_wait_picture(v2, timeout = 60)

# A channel type other than the four is refused before Incus sees it.
p = screen_probe(s2, channel_type = 5)[0]
assert_eq(p["close_reason"], "channel type not allowed")

# The machine stopping ends the session.
halt(e)
screen_wait_end(v2, timeout = 60)
r = screen_open(e, "m", "console", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")

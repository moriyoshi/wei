describe("A VM's console is one screen session with a ticket for all its channels: SPICE links through the daemon, a picture comes, typing is accepted, a second session is refused with a distinct code until it takes over, other channel types and a ninth channel are refused, and the session ends on DELETE and when the machine stops. Runs on the fake engine, whose console is a real SPICE display.")
targets("fake")

load("lib/spec.star", "vm")

env = env_put([vm("m")])
e = env["name"]
up(e)

info = screens(e, "m")
assert_eq(info[0]["available"], True)

# A VM has no desktop: it is listed as unavailable, with the reason, and opening one is refused.
assert_eq(info[1]["kind"], "desktop")
assert_eq(info[1]["available"], False)
assert_contains(info[1]["reason"], "console")
r = screen_open(e, "m", "desktop", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")
assert_contains(r["message"], "A desktop is for containers")

# One session, all four channels of a SPICE client, through one ticket.
s = screen_open(e, "m", "console")
assert_eq(s["kind"], "console")
assert_true(len(s["id"]) == 32, "the id is 128 bits of hex")
assert_true("ticket" not in s and "password" not in s, "the secrets stay with the harness")
v = screen_view(s)
pic = screen_wait_picture(v, nonblank = False)
assert_true(pic["width"] > 0 and pic["height"] > 0, "the display channel made a surface")
screen_type(v, "echo hello\n")
screen_key(v, "KeyC", modifiers = ["ControlLeft"])
assert_eq(screen_view_state(v)["ended"], False)

# The console is one session at a time.
r = screen_open(e, "m", "console", expect_fail = 409)
assert_eq(r["code"], "screen_in_use", "a distinct code, so that a viewer can offer to take it over")
assert_contains(r["message"], "Take it over")

# Taking over ends the first session, saying why, and opens the second.
s2 = screen_open(e, "m", "console", take_over = True)
gone = screen_wait_end(v)
assert_contains(gone["error"], "took the machine's screen over", "the close reason reaches the viewer")
v2 = screen_view(s2)
screen_wait_picture(v2, nonblank = False)
screen_close(s, expect_fail = 404)    # the taken-over session is gone
screen_view_close(v2)

# Only main, display, inputs, cursor and playback (the machine's sound, towards the viewer; this machine has no sound device, so
# its own answer is an error reply) pass; the daemon reads the link message and refuses the rest, record (6: a microphone)
# among them, with the reason, before the machine sees a byte.
for t in [1, 2, 3, 4, 5]:
    p = screen_probe(s2, channel_type = t)[0]
    assert_true(p["linked"], "channel type %d links" % t)
for t in [6, 7, 9, 100, 255]:
    p = screen_probe(s2, channel_type = t)[0]
    assert_eq(p["linked"], False, "channel type %d must not link" % t)
    assert_eq(p["close_code"], 1008)
    assert_eq(p["close_reason"], "channel type not allowed")

# At most 8 channels at a time; the ninth is refused before the upgrade.
# A channel's place is given back when the daemon has finished with it, which
# is a moment after the viewer's side has closed (and longer on a loaded
# machine): the places of the viewer and of the probes above may still be
# counted. So the eight are tried again until they all fit, within seconds; a
# place that is never given back fails here all the same.
def hold_eight():
    screen_release(s2)
    held = screen_probe(s2, count = 8, hold = True)
    assert_eq([p["linked"] for p in held], [True] * 8, "eight channels fit once the earlier ones are gone: %s" % [(p["status"], p["close_code"], p["close_reason"]) for p in held])
    return held
held = retry(hold_eight, timeout = 20, every = 0.2)
ninth = screen_probe(s2)[0]
assert_eq(ninth["status"] != 101, True, "the ninth channel is refused as plain HTTP")
screen_release(s2)

# DELETE ends the session and its channels. The eight held channels give their
# places back a moment after they were closed (see above): a viewer that comes
# at once may still be told that the session has all the channels it allows.
v3 = retry(lambda: screen_view(s2), timeout = 20, every = 0.2)
screen_wait_picture(v3, nonblank = False)
screen_close(s2)
assert_contains(screen_wait_end(v3)["error"], "session closed")
screen_close(s2, expect_fail = 404)
s3 = screen_open(e, "m", "console")    # the console is free again

# The machine stopping ends the session, and a stopped machine says why not.
v4 = screen_view(s3)
screen_wait_picture(v4, nonblank = False)
halt(e)
assert_contains(screen_wait_end(v4)["error"], "stopped")
r = screen_open(e, "m", "console", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")
assert_contains(screens(e, "m")[0]["reason"], "stopped")

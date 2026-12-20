describe("The whole chain, D-Bus: a machine without a bus daemon says so on its desktop page, in words and with a button; a program that needs the session bus finds none; the person presses Install D-Bus, the notice goes, the package is in the machine, the desktop was not restarted, and the same program now reaches the session bus.")
targets("podman", "host")
requires("browser", "incus", "internet")

load("lib/chain.star", "up_ready", "desk_without_dbus", "guest_file", "open_desktop", "run_command", "screen_path")

env = env_put([desk_without_dbus("m")])
e = env["name"]
up_ready(e)
assert_eq(guest_exec(e, "m", "test -x /usr/bin/dbus-daemon && echo yes || echo no")["output"].strip(), "no", "the machine starts without a bus daemon")

p = browser_open(path = screen_path(e, "m"))
scr = open_desktop(p)
notice = {"role": "group", "name": "D-Bus is missing"}
# What needs reading waits behind a button in the status line: nothing of the page lies on the machine's picture.
page_click(p, role = "button", name = "1 notice")
page_expect(p, role = "group", name = "D-Bus is missing")
page_expect(p, role = "group", name = "D-Bus is missing", text = "This machine has no D-Bus.")
page_picture(p, "1-no-dbus")

# A program that talks to the session bus finds none.
guest_exec(e, "m", "rm -f /tmp/bus-before /tmp/bus-after")
run_command(p, 'sh -c "busctl --user list > /tmp/bus-before 2>&1; sleep 5"')
retry(lambda: assert_true(guest_file(e, "m", "/tmp/bus-before") != "", "the program has not run yet"), timeout = 30, every = 0.5)
assert_true("org.freedesktop.DBus" not in guest_file(e, "m", "/tmp/bus-before"), "no bus yet: " + guest_file(e, "m", "/tmp/bus-before"))
started = [x for x in screens(e, "m") if x["kind"] == "desktop"][0]
assert_eq(started["running"], True)

# The person installs it.
page_click(p, role = "button", name = "Install D-Bus", within = notice)
page_expect(p, role = "group", name = "D-Bus is missing", state = "gone", timeout = 180)
assert_eq(guest_exec(e, "m", "test -x /usr/bin/dbus-daemon && echo yes || echo no")["output"].strip(), "yes", "the package is in the machine")
assert_eq([x for x in screens(e, "m") if x["kind"] == "desktop"][0]["running"], True, "the desktop was not restarted for it")
page_picture(p, "2-dbus-installed")

run_command(p, 'sh -c "busctl --user list > /tmp/bus-after 2>&1; sleep 5"')
retry(lambda: assert_contains(guest_file(e, "m", "/tmp/bus-after"), "org.freedesktop.DBus"), timeout = 60, every = 1)
page_close(p)

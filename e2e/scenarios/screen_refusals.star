describe("A screen the machine cannot show is refused with a reason a person understands and a code a program can test: a container has no console, a machine that does not run has neither console nor desktop. Bad screen requests name the field. Nothing is left open.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "VM")

env = env_put([machine("web"), machine("vm", **VM)])
e = env["name"]

# Listing says why, for each kind, without opening anything.
web = screens(e, "web")
assert_eq([s["kind"] for s in web], ["console", "desktop"])
assert_eq(web[0]["available"], False)
assert_contains(web[0]["reason"], "container", "a container has no console of its own")
assert_eq(web[1]["available"], False)
assert_contains(web[1]["reason"], "not running")
vm = screens(e, "vm")
assert_eq(vm[0]["available"], False)
assert_contains(vm[0]["reason"], "created", "a machine that was never created has no screen")

# Opening says the same, as a 409 with the code.
r = screen_open(e, "web", "console", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")
assert_contains(r["message"], "container")
r = screen_open(e, "vm", "console", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")
r = screen_open(e, "web", "desktop", expect_fail = 409)
assert_eq(r["code"], "screen_unavailable")
assert_contains(r["message"], "not running")

# A bad request names the field.
def pointers(r):
    return [f["pointer"] for f in r["fields"]]

assert_contains(pointers(screen_open(e, "web", "serial", expect_fail = 400)), "/kind")
assert_contains(pointers(screen_open(e, "vm", "console", keymap = "us", expect_fail = 400)), "/keymap", "a console has no keymap of ours")
# take_over is valid for a desktop too (it takes the screen from an AI client): here the machine is stopped.
assert_eq(screen_open(e, "web", "desktop", take_over = True, expect_fail = 409)["code"], "screen_unavailable")
assert_contains(pointers(screen_open(e, "web", "desktop", width = 800, expect_fail = 400)), "/height", "a size has two sides")
assert_contains(pointers(screen_open(e, "web", "desktop", keymap = "de(nodeadkey)", expect_fail = 400)), "/keymap")

# Unknown machines and sessions.
screens(e, "nosuch", expect_fail = 404)
screen_open(e, "nosuch", "console", expect_fail = 404)
screen_open("nosuch-env", "web", "console", expect_fail = 404)
r = api_request("DELETE", "/environments/" + e + "/machines/web/screens/" + "0" * 32)
assert_eq(r["status"], 404)
r = api_request("DELETE", "/environments/" + e + "/machines/web/screens/not-an-id")
assert_eq(r["status"], 404)
r = api_request("GET", "/environments/" + e + "/machines/web/screens/" + "0" * 32 + "/channel")
assert_eq(r["status"], 404)

# The desktop's applications and launcher need a desktop.
desktop_apps(e, "web", expect_fail = 409)
desktop_launch(e, "web", app = "foot", expect_fail = 409)
assert_contains(pointers(desktop_launch(e, "web", app = "foot", command = ["x"], expect_fail = 400)), "/command")
assert_contains(pointers(desktop_launch(e, "web", expect_fail = 400)), "/app")
desktop_stop(e, "web")    # nothing runs, so there is nothing to stop
desktop_stop(e, "nosuch", expect_fail = 404)

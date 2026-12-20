describe("A box is made from a machine that is running (.agents/docs/design/box-from-environment.md): without live or stop_first the request is refused with the way out, live and stop_first together are refused naming /stop_first, a machine copied while it runs keeps running and leaves no snapshot behind, stop_first halts it and leaves it halted, the suggested plugins are stored with the box (a plugin nobody ships is refused naming /suggested_plugins/N and makes nothing), and a halted machine is packaged as before.")
targets("fake", "podman")

load("lib/spec.star", "machine")

env = env_put([machine("src")])
e = env["name"]
up(e)
shipped = [x["name"] for x in api_request("GET", "/plugins/shipped")["json"]["metadata"]]
assert_true(len(shipped) > 0, "the daemon ships no plugin")
one = shipped[0]

def listed(name):
    return [b for b in boxes() if b["name"] == name]

# ---- refusals, each of which makes nothing ----
live = "e2e/live-" + RUN_ID
r = package(e, "src", live, expect_fail = 409)
assert_contains(str(r), "live", "the refusal says how to go on")
assert_contains(str(r), "stop", "the refusal says how to go on")
r = package(e, "src", live, live = True, stop_first = True, expect_fail = 400)
assert_contains(str(r), "/stop_first", "the refusal names the field")
r = package(e, "src", live, live = True, suggested_plugins = ["nothing-like-this"], expect_fail = 400)
assert_contains(str(r), "/suggested_plugins/0", "the refusal names the field")
r = package(e, "src", live, live = True, suggested_plugins = [one, one], expect_fail = 400)
assert_contains(str(r), "/suggested_plugins/1", "the refusal names the field")
assert_eq(listed(live), [], "a refused request made a box")
assert_eq(status(e, "src")["state"], "running")

# ---- copied while it runs ----
r = package(e, "src", live, live = True, suggested_plugins = [one])
assert_eq(r["status"], "succeeded", str(r))
b = listed(live)
assert_eq(len(b), 1, "the box is listed")
assert_eq(b[0].get("suggested_plugins", []), [one], "the box suggests what was asked")
assert_eq(status(e, "src")["state"], "running", "copying a machine while it runs stopped it")
if TARGET != "fake":
    inst = instance(e, "src")
    assert_eq(sh("incus snapshot list '%s' --format csv" % inst, check = False)["output"].strip(), "", "the temporary snapshot was left")
    assert_eq(sh("incus list --format csv -c n | grep -c '^wei-box-' || true")["output"].strip(), "0", "the temporary copy was left")

# ---- stopped first ----
clean = "e2e/clean-" + RUN_ID
r = package(e, "src", clean, stop_first = True)
assert_eq(r["status"], "succeeded", str(r))
assert_eq(len(listed(clean)), 1, "the box is listed")
assert_eq(listed(clean)[0].get("suggested_plugins", []), [], "no plugin was asked for")
assert_eq(status(e, "src")["state"], "poweroff", "stop_first leaves the machine halted")

# ---- halted, as before; live or stop_first are no-ops for a halted machine ----
halted = "e2e/halted-" + RUN_ID
r = package(e, "src", halted, live = True)
assert_eq(r["status"], "succeeded", str(r))
assert_eq(len(listed(halted)), 1)
assert_eq(status(e, "src")["state"], "poweroff")

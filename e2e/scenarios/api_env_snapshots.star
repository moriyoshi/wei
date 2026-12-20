describe("The environment snapshot endpoints: list, save, restore and delete across machines, and the rules about names, existing snapshots, incomplete sets and machines that do not exist.")
targets("fake", "podman", "host")

load("lib/spec.star", "machine")

env = env_put([machine("web"), machine("db")])
e = env["name"]

# No machine exists: nothing to list or save.
assert_eq(env_snapshots(e), [])
env_snapshot_save(e, "s0", expect_fail = 409)

up(e, machines = ["web"])
env_snapshot_save(e, "a")
assert_eq([(s["name"], s["complete"], [m["name"] for m in s["machines"]]) for s in env_snapshots(e)], [("a", True, ["web"])])
env_snapshot_save(e, "a", expect_fail = 409)                       # exists, no force
env_snapshot_save(e, "a", force = True)
env_snapshot_save(e, "x", machines = ["db"], expect_fail = 409)    # named, not created
env_snapshot_save(e, "x", machines = ["nosuch"], expect_fail = 409)

up(e)
assert_eq(env_snapshots(e)[0]["complete"], False, "db exists now and has no snapshot a")
err = env_snapshot_restore(e, "a", expect_fail = 409)
assert_contains(err["error"], "db")
env_snapshot_restore(e, "a", machines = ["web"])
assert_eq(status(e, "web")["state"], "running")
env_snapshot_restore(e, "a", machines = ["web"], start = False)
assert_eq(status(e, "web")["state"], "poweroff", "start=false leaves the machine stopped")
up(e)

env_snapshot_save(e, "b")
assert_eq([(s["name"], s["complete"]) for s in env_snapshots(e)], [("a", False), ("b", True)], "oldest first")
env_snapshot_save(e, "b", machines = ["web"], expect_fail = 409)
for name in ["db", "web"]:
    assert_eq([s["name"] for s in snapshots(e, name)], ["b"] if name == "db" else ["a", "b"], "machine " + name)

env_snapshot_restore(e, "nosuch", expect_fail = 409)
env_snapshot_delete(e, "nosuch", expect_fail = 404)
for name in ["provision-tmp-abc"]:
    env_snapshot_save(e, name, expect_fail = 400)
    env_snapshot_restore(e, name, expect_fail = 400)
    env_snapshot_delete(e, name, expect_fail = 400)

env_snapshot_delete(e, "a")
env_snapshot_delete(e, "b")
assert_eq(env_snapshots(e), [])
env_snapshot_delete(e, "b", expect_fail = 404)

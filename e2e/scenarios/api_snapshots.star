describe("Snapshots are saved, listed, restored and deleted through the API; saving an existing name needs force.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
up(env["name"])
e = env["name"]

assert_eq(snapshots(e, "m"), [])
snapshot_save(e, "m", "s1")
assert_eq([s["name"] for s in snapshots(e, "m")], ["s1"])

snapshot_save(e, "m", "s1", expect_fail = True)
snapshot_save(e, "m", "s1", force = True)
assert_eq(len(snapshots(e, "m")), 1)

snapshot_restore(e, "m", "s1")
assert_eq(status(e, "m")["state"], "running")

snapshot_delete(e, "m", "s1")
assert_eq(snapshots(e, "m"), [])
snapshot_restore(e, "m", "s1", expect_fail = True)

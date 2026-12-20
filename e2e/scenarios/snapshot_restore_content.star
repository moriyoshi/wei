describe("Restoring a snapshot brings the machine's files back, and Incus holds exactly the snapshots the API lists.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
up(e)
inst = status(e, "m")["instance"]

guest_exec(e, "m", "echo before > /root/snapfile")
snapshot_save(e, "m", "s1")
assert_eq([s["name"] for s in snapshots(e, "m")], ["s1"])
assert_contains(incus("snapshot", "list", inst, "-f", "csv")["output"], "s1")

guest_exec(e, "m", "echo after > /root/snapfile; echo extra > /root/extra")
snapshot_restore(e, "m", "s1")
assert_eq(status(e, "m")["state"], "running")
out = guest_exec(e, "m", "cat /root/snapfile; ls /root/extra 2>&1 || true")["output"]
assert_true(out.startswith("before\n"), "the old content is back: " + out)
assert_contains(out, "No such", "a file made after the snapshot is gone")

snapshot_save(e, "m", "s1", expect_fail = True)
snapshot_delete(e, "m", "s1")
assert_eq(snapshots(e, "m"), [])
assert_eq(incus("snapshot", "list", inst, "-f", "csv")["output"].strip(), "", "Incus has none left")

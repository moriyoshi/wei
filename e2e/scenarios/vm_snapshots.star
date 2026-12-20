describe("A VM's own snapshot and a container's both bring their files back, and Incus holds exactly the snapshots the API lists.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "machine", "vm")

env = env_put([vm("vm"), machine("ct")])
e = env["name"]
up(e)

for name in ["vm", "ct"]:
    inst = status(e, name)["instance"]
    guest_exec(e, name, "echo before > /root/snapfile && sync")
    snapshot_save(e, name, "s1")
    assert_eq([s["name"] for s in snapshots(e, name)], ["s1"], name)
    assert_contains(incus("snapshot", "list", inst, "-f", "csv")["output"], "s1")
    assert_eq(status(e, name)["state"], "running", name + " runs after being snapshotted")

    guest_exec(e, name, "echo after > /root/snapfile; echo extra > /root/extra; sync")
    snapshot_restore(e, name, "s1")
    assert_eq(status(e, name)["state"], "running", name + " runs after the restore")
    out = guest_exec(e, name, "cat /root/snapfile; ls /root/extra 2>&1 || true")["output"]
    assert_true(out.startswith("before\n"), name + ": the old content is back: " + out)
    assert_contains(out, "No such", name + ": a file made after the snapshot is gone")
    assert_true(status(e, name)["agent"]["current"], name + " has its agent")

    snapshot_save(e, name, "s1", expect_fail = True)
    snapshot_delete(e, name, "s1")
    assert_eq(snapshots(e, name), [])
    assert_eq(incus("snapshot", "list", inst, "-f", "csv")["output"].strip(), "", "Incus has none left for " + name)
assert_eq(leftovers(), [])

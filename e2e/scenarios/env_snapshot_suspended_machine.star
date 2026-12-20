describe("A machine the user suspended is snapshotted with the others and stays suspended; the running one is paused and runs again.")
targets("podman", "host")
requires("incus")

load("lib/envsnap.star", "pair", "instances", "incus_snapshots")

env = env_put(pair())
e = env["name"]
up(e)
inst = instances(e)
suspend(e, machines = ["web"])
assert_eq(status(e, "web")["state"], "saved")
incus_before = incus_query("/1.0/instances/" + inst["web"])["status"]

r = env_snapshot_save(e, "s")
assert_contains("\n".join(r["steps"]), "Pausing 1 running machine(s)", "only the running machine was paused")
assert_eq([(s["name"], s["complete"], sorted([m["name"] for m in s["machines"]])) for s in env_snapshots(e)], [("s", True, ["db", "web"])], "the suspended machine is in the snapshot too")
assert_eq(status(e, "web")["state"], "saved", "web stays suspended")
assert_eq(incus_query("/1.0/instances/" + inst["web"])["status"], incus_before, "and Incus says what it said before")
assert_eq(status(e, "db")["state"], "running", "db runs again")
assert_eq(leftovers(), [])
for m in ["web", "db"]:
    assert_eq(incus_snapshots(inst[m]), ["s"])

resume(e, machines = ["web"])
assert_eq(status(e, "web")["state"], "running", "the suspended machine can still be resumed")
guest_exec(e, "web", "true")

describe("When one machine's snapshot fails, no machine gets a new snapshot, the machines run again, nothing temporary is left, and force keeps the snapshots it would have replaced.")
targets("podman")
requires("incus", "reset")   # reset: only the throwaway environment may have its storage broken on purpose

load("lib/envsnap.star", "pair", "instances", "incus_snapshots")

# The failure is made in Incus, not in the product: the directory where Incus puts db's snapshots (a
# directory pool keeps them under <pool>/containers-snapshots/<instance>) is mounted read-only, so that
# Incus itself cannot create a snapshot of db and says so (read-only file system). web's snapshot is
# made and must then be taken back.

pool = incus_query("/1.0/profiles/default")["devices"]["root"]["pool"]
info = incus_query("/1.0/storage-pools/" + pool)
if info["driver"] != "dir":
    skip("the failure is made by mounting over a directory pool's snapshot folder; this pool is " + info["driver"])
root = info["config"]["source"]

env = env_put(pair())
e = env["name"]
up(e)
inst = instances(e)
db_dir = "%s/containers-snapshots/%s" % (root, inst["db"])

def put(value):
    for m in ["web", "db"]:
        guest_exec(e, m, "echo %s > /root/v" % value)

put("v1")
env_snapshot_save(e, "keep")
kept = env_snapshots(e)
assert_eq([(s["name"], s["complete"]) for s in kept], [("keep", True)])
put("v2")

def break_db():
    sh("mkdir -p '%s' && mount --bind '%s' '%s' && mount -o remount,bind,ro '%s'" % (db_dir, db_dir, db_dir, db_dir))
def mend_db():
    sh("umount '%s' 2>/dev/null; true" % db_dir)
on_cleanup(mend_db, early = True)
break_db()

def unchanged(what):
    assert_eq(env_snapshots(e), kept, what + ": the snapshots listed are the ones from before")
    assert_eq(incus_snapshots(inst["web"]), ["keep"], what + ": web has only the old snapshot (its new one was taken back)")
    assert_eq(incus_snapshots(inst["db"]), ["keep"], what + ": db has only the old snapshot")
    for m in ["web", "db"]:
        assert_eq(status(e, m)["state"], "running", what + ": " + m + " runs")
        assert_eq(incus_query("/1.0/instances/" + inst[m])["status"], "Running", what + ": Incus says " + m + " is running, not frozen")
    assert_eq(leftovers(), [], what + ": no temporary snapshot or pause mark")

# A new name, with and without pausing the machines.
for pause in [False, True]:
    what = "new name, pause=%s" % pause
    err = env_snapshot_save(e, "new", pause = pause, expect_fail = True)
    assert_contains(err["error"], "db", what + ": the error names the machine that failed")
    assert_contains(err["error"].lower(), "read-only", what + ": and says why")
    assert_eq([s["name"] for s in env_snapshots(e)], ["keep"], what + ": no new snapshot on any machine")
    unchanged(what)

# A name that exists, replaced with force: the old snapshots stay, on both machines.
err = env_snapshot_save(e, "keep", force = True, expect_fail = True)
assert_contains(err["error"], "db")
unchanged("force")

# With db mended the same request goes through, and the old snapshots really were intact.
mend_db()
env_snapshot_restore(e, "keep")
for m in ["web", "db"]:
    assert_eq(guest_exec(e, m, "cat /root/v")["output"], "v1\n", "the snapshot kept by the failed forced save still holds the old disk of " + m)
env_snapshot_save(e, "keep", force = True)
env_snapshot_save(e, "new")
assert_eq([(s["name"], s["complete"]) for s in env_snapshots(e)], [("keep", True), ("new", True)])
assert_eq(leftovers(), [])

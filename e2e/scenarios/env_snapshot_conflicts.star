describe("Environment snapshot requests that cannot be honoured are refused before anything changes: no machine, a machine not created, an existing name without force, an incomplete set, a reserved name.")
targets("podman", "host")
requires("incus")

load("lib/envsnap.star", "pair", "instances", "incus_snapshots")

env = env_put(pair())
e = env["name"]

# No machine exists yet.
env_snapshot_save(e, "x", expect_fail = 409)
assert_eq(env_snapshots(e), [])

# Only web is created: the save covers it and says that db was left out.
up(e, machines = ["web"])
r = env_snapshot_save(e, "only-web")
assert_contains("\n".join(r["steps"]), "Leaving out machines that don't exist: db")
snaps = env_snapshots(e)
assert_eq([(s["name"], s["complete"], [m["name"] for m in s["machines"]]) for s in snaps], [("only-web", True, ["web"])], "complete means: every machine that exists")
env_snapshot_save(e, "x", machines = ["db"], expect_fail = 409)          # named, and not created
env_snapshot_save(e, "x", machines = ["web", "db"], expect_fail = "don't exist")
env_snapshot_save(e, "x", machines = ["nosuch"], expect_fail = 409)

up(e)
inst = instances(e)
assert_eq(env_snapshots(e)[0]["complete"], False, "db now exists and has no only-web")

# An existing name without force: refused, naming the machine, nothing changed.
before = env_snapshots(e)
err = env_snapshot_save(e, "only-web", expect_fail = 409)
assert_contains(err["error"], "web")
assert_contains(err["error"], "force")
assert_eq(env_snapshots(e), before, "nothing changed")
assert_eq(incus_snapshots(inst["db"]), [], "db was not given a snapshot")
assert_eq(leftovers(), [])

# With force it replaces web's and adds db's.
env_snapshot_save(e, "only-web", force = True)
after = env_snapshots(e)
assert_eq([(s["name"], s["complete"]) for s in after], [("only-web", True)])
web_before = [m["created_at"] for m in before[0]["machines"] if m["name"] == "web"][0]
web_after = [m["created_at"] for m in after[0]["machines"] if m["name"] == "web"][0]
assert_true(web_after > web_before, "the snapshot on web was replaced, not kept")

# An incomplete set: a snapshot saved on one machine only.
snapshot_save(e, "web", "partial")
guest_exec(e, "web", "echo changed > /root/m")
t0 = guest_exec(e, "web", "awk '{print $22}' /proc/1/stat")["output"]
err = env_snapshot_restore(e, "partial", expect_fail = 409)
assert_contains(err["error"], "db")
assert_contains(err["error"], "nothing was changed")
assert_eq(status(e, "web")["state"], "running", "web was not stopped")
assert_eq(guest_exec(e, "web", "cat /root/m; awk '{print $22}' /proc/1/stat")["output"], "changed\n" + t0, "web was not touched")
env_snapshot_restore(e, "partial", machines = ["web"])      # naming the machines that have it works
assert_eq(guest_exec(e, "web", "ls /root/m 2>&1 || true")["output"].find("No such") >= 0, True, "web is back at the snapshot")
env_snapshot_restore(e, "no-such-snapshot", expect_fail = 409)
env_snapshot_delete(e, "no-such-snapshot", expect_fail = 404)
env_snapshot_delete(e, "partial")
assert_eq([s["name"] for s in env_snapshots(e)], ["only-web"])

# Reserved names, which no user can give and nothing lists.
for name in ["provision-tmp-abc", "provision-tmp-"]:
    env_snapshot_save(e, name, expect_fail = 400)
    env_snapshot_restore(e, name, expect_fail = 400)
    env_snapshot_delete(e, name, expect_fail = 400)
assert_eq(leftovers(), [])

describe("A machine launched from a box gets an environment of its own, without a project folder, and runs; the box matches the machine by name and type; a name in use, an unknown box and a bad request are refused and leave nothing behind.")
targets("fake", "host", "podman")

load("lib/spec.star", "a_box", "DEBIAN")

box = a_box()
names_before = sorted([x["name"] for x in envs()])

r = box_launch(box["id"], label = "scratch")
e = r["environment"]
assert_eq(r["action"], "up", "the launch is that environment's up")
assert_eq(r["machines"], [e], "its one machine is named like the environment")

env = env_get(e)
assert_eq(env["launched_from"], box["name"])
assert_true("project_path" not in env, "an environment without a project folder reports none")
assert_eq(len(env["machines"]), 1)
m = env["machines"][0]
assert_eq(m["name"], e)
assert_eq(m["state"], "running", "the launch brought it up")
assert_eq(m["type"], "container")
assert_eq(m["spec_pending"], False)

# What the web UI does to tell which box a machine came from: name and type.
same = [b for b in boxes() if b["name"] == m["box"] and b["type"] == m["type"]]
assert_eq([b["id"] for b in same], [box["id"]], "exactly one box has the machine's name and type")

spec = env_spec(e)
assert_true("project_path" not in spec, "the stored spec has no project folder either")
assert_true(spec["owner"]["uid"] != 0, "an owner nobody chose is not root")
assert_eq(len(spec["machines"]), 1)
assert_eq(spec["machines"][0]["box"], box["name"])

# The list shows it like any other environment.
mine = [x for x in envs() if x["name"] == e]
assert_eq(len(mine), 1)
assert_eq(mine[0]["launched_from"], box["name"])

# Refusals change nothing.
dup = box_launch(box["id"], env = e, expect_fail = 409)
assert_eq(dup["http_status"], 409, "a name in use is a conflict")
box_launch("0123456789ab", label = "ghost", expect_fail = 404)
bad = box_launch(box["id"], label = "bad", cpus = -1, expect_fail = 400)
assert_eq(bad["http_status"], 400)
box_launch("not-a-box-id", label = "bad", expect_fail = 400)
assert_eq(sorted([x["name"] for x in envs()]), sorted(names_before + [e]), "only the launched environment exists")
assert_eq(status(e, e)["state"], "running", "the refused launches did not touch the running machine")

# Destroying the machine forgets the environment. The state stream says so,
# and the log of the operation stays readable.
d = destroy(e, wait = False)
seen = events(until = "environment_removed", timeout = 120)
last = seen[-1]
if last["kind"] == "environment_removed":
    assert_eq(last["name"], e)
else:
    assert_eq(last["kind"], "snapshot", "the stream began after the environment was already gone")
    assert_true(e not in [x["name"] for x in last["environments"]])
d = op_wait(d["id"])
assert_eq(d["status"], "succeeded")
env_get(e, expect_fail = 404)
assert_true(e not in [x["name"] for x in envs()])
assert_eq(op_get(d["id"])["status"], "succeeded", "the operation outlives the environment")
assert_true(len(op_events(d["id"])["events"]) > 1, "and so does its log")

# The name is free again.
r2 = box_launch(box["id"], env = e)
assert_eq(env_get(e)["machines"][0]["state"], "running")

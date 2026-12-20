describe("An operation reports steps and attributed output while it runs, ends with a done event, and can be read again afterwards, identical.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "shell")

env = env_put([
    machine("web", provisioners = [shell("one", "echo from-one"), shell("two", "echo from-two")]),
    machine("db", provisioners = [shell("three", "echo from-three")]),
])
live = up(env["name"])

# Output is attributed to a machine and a provisioner.
assert_contains(op_output(live, machine = "web", provisioner = "one"), "from-one")
assert_contains(op_output(live, machine = "web", provisioner = "two"), "from-two")
assert_contains(op_output(live, machine = "db", provisioner = "three"), "from-three")
assert_eq(op_output(live, machine = "db", provisioner = "one"), "", "db has no provisioner one")

# The stream starts with steps, ends with exactly one done event.
kinds = [e["kind"] for e in live["events"]]
assert_eq(kinds[-1], "done")
assert_eq(len([k for k in kinds if k == "done"]), 1)
assert_true(len(live["steps"]) > 0, "there are step events")
assert_eq(live["status"], "succeeded")

# Read again, the operation says the same.
again = op_wait(live["id"])
assert_eq(again["output"], live["output"], "replayed output is identical")
assert_eq(len(again["events"]), len(live["events"]))
assert_eq(op_get(live["id"])["status"], "succeeded")

# It is listed, for the environment and overall.
assert_true(live["id"] in [o["id"] for o in ops(env["name"])])
assert_true(live["id"] in [o["id"] for o in ops()])

# The live state stream starts with a snapshot that includes this environment.
first = events(count = 1)[0]
assert_eq(first["kind"], "snapshot")
assert_true(env["name"] in [e["name"] for e in first["environments"]])

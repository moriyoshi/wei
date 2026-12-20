describe("Suspend saves a machine, resume starts it again, and each says what state the machine is in.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine")

env = env_put([machine("m")])
e = env["name"]
resume(e, expect_fail = True)             # nothing to resume yet
up(e)
suspend(e, machines = ["m"])
assert_eq(status(e, "m")["state"], "saved")
resume(e, machines = ["m"])
assert_eq(status(e, "m")["state"], "running")
halt(e)
assert_eq(status(e, "m")["state"], "poweroff")
suspend(e, expect_fail = True)             # a halted machine cannot be suspended
up(e)
assert_eq(status(e, "m")["state"], "running")

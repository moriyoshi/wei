describe("An environment goes from stored to running, halted and destroyed, and the API says so at each step.")
targets("fake", "host")

load("lib/spec.star", "machine", "shell")

env = env_put([machine("web", provisioners = [shell("hello", "echo hello from provisioner")])])
assert_eq(status(env["name"], "web")["state"], "not_created", "a stored machine does not exist yet")

r = up(env["name"])
assert_true(r["ok"], "up succeeds")
assert_contains(op_output(r, machine = "web", provisioner = "hello"), "hello from provisioner")

m = wait_state(env["name"], "web", "running")
assert_eq(m["provisioners"][0]["status"], "succeeded")

halt(env["name"])
assert_eq(status(env["name"], "web")["state"], "poweroff")

destroy(env["name"])
assert_eq(status(env["name"], "web")["state"], "not_created")

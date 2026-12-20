describe("A second request for a machine that is busy is refused with 409 naming the operation that holds it.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "shell")

# Several provisioners, so that the first operation is still running when the second request arrives.
env = env_put([machine("m", provisioners = [shell("p%d" % i, "sleep 3") for i in range(4)])])
first = up(env["name"], wait = False)

second = up(env["name"], expect_fail = 409)
assert_eq(second["busy_operation"], first["id"], "the 409 names the operation that holds the machine")
assert_eq(status(env["name"], "m")["operation"], first["id"], "and so does the machine")

done = op_wait(first)
assert_true(done["ok"])
assert_eq(status(env["name"], "m").get("operation", ""), "", "the machine is free again")
up(env["name"])

describe("Cancelling a running operation ends it as cancelled, frees the machine, and the machine can be used again.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "shell", "prov")

# The first provisioner announces itself and then waits for a long time. The
# provisioners after it are many, so that on the fake engine (where nothing
# really sleeps) the operation is still running when the cancel arrives.
env = env_put([machine("m", provisioners = [shell("long", "echo started\nsleep 120")] +
                                            [shell("after%d" % i, "echo no") for i in range(30)])])
op = up(env["name"], wait = False)
w = op_follow(op)
retry(lambda: assert_contains(follow_events(w)["output"], "started"), timeout = 120, every = 0.05)

cancel(op)
ended = follow_wait(w, want = "cancelled", timeout = 60)
assert_eq(ended["status"], "cancelled")
last = prov(env["name"], "m", "after29")
assert_true(last == None or last["status"] != "succeeded", "the last provisioner did not run: the operation stopped early")
assert_eq(status(env["name"], "m").get("operation", ""), "", "the machine is not held any more")

# Cancelling something that is over is an error the API explains.
cancel(op, expect_fail = True)
halt(env["name"], force = True)

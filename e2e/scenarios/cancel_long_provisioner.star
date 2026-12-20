describe("Cancelling an operation stops the provisioner inside the guest, ends the operation as cancelled within seconds, and frees the machine.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "prov")

env = env_put([machine("m", provisioners = [shell("long", "#!/bin/sh\necho started\nexec sleep 678\n")])])
e = env["name"]
op = up(e, wait = False)
w = op_follow(op)
retry(lambda: assert_contains(follow_events(w)["output"], "started"), timeout = 600, every = 0.2)

t0 = now()
cancel(op)
ended = follow_wait(w, want = "cancelled", timeout = 120)
assert_true(now() - t0 < 30, "cancelling took %d seconds" % (now() - t0))

retry(lambda: assert_eq(guest_exec(e, "m", "ps -eo args | grep -c '[s]leep 678' || true")["output"].strip(), "0", "the cancelled script is gone from the guest"), timeout = 30)
assert_eq(prov(e, "m", "long")["status"], "cancelled")
assert_eq(status(e, "m").get("operation", ""), "", "the machine reports no operation")
halt(e)

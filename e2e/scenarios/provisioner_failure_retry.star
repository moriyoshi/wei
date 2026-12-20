describe("After a provisioner failed, fixing the guest and running up again retries exactly that provisioner, then the ones after it, once each.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "counter_script", "prov")
load("lib/guest.star", "count_runs")

env = env_put([machine("m", provisioners = [
    shell("flaky", "#!/bin/sh\nmkdir -p /var/lib/e2e; echo ran >> /var/lib/e2e/flaky\necho failing-now\ntest -f /var/tmp/allow && exit 0\nexit 3\n"),
    shell("after", counter_script("after")),
])])
e = env["name"]
r = up(e, expect_fail = True)
assert_contains(r["error"], "flaky")
assert_contains(r["output"], "failing-now")
assert_eq(prov(e, "m", "flaky")["exit_code"], 3)
assert_eq(count_runs(e, "m", "after"), 0, "a provisioner after the failed one did not run")
assert_eq(status(e, "m")["state"], "running", "the machine stays up for debugging")

guest_exec(e, "m", "touch /var/tmp/allow")
up(e)
assert_eq(prov(e, "m", "flaky")["status"], "succeeded")
assert_eq(count_runs(e, "m", "after"), 1)
up(e)
assert_eq(count_runs(e, "m", "flaky"), 2, "one failure and one success, and no more")

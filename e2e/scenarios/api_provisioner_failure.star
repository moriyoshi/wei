describe("A failing provisioner fails the up with its exit code and output; provisioners after it do not run; the machine stays up.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "shell")

env = env_put([machine("m", provisioners = [
    shell("flaky", "#!/bin/sh\necho failing-now\nexit 3\n"),
    shell("after", "#!/bin/sh\necho after-ran\n"),
])])
r = up(env["name"], expect_fail = True)
assert_contains(r["error"], "flaky", "the error names the provisioner")
assert_contains(r["output"], "failing-now")
assert_not_contains(r["output"], "after-ran")
assert_eq(r["status"], "failed")

m = status(env["name"], "m")
assert_eq(m["state"], "running", "the machine stays up, for debugging")
by_name = {p["name"]: p for p in m["provisioners"]}
assert_eq(by_name["flaky"]["status"], "failed")
assert_eq(by_name["flaky"]["exit_code"], 3)
assert_true(by_name.get("after", {}).get("status", "pending") != "succeeded", "the provisioner after the failed one did not run")

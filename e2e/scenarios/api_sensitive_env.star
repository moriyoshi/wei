describe("A sensitive environment value never appears in operation output, the stored spec, or the operation list.")
targets("fake", "host", "podman")

load("lib/spec.star", "machine", "shell")

secret = "SECRET-" + RUN_ID + "-zq81"
env = env_put([machine("m", provisioners = [
    shell("env", "#!/bin/sh\necho greeting=$GREETING\necho token=$SECRET_TOKEN\n",
          env = {"GREETING": "hello", "SECRET_TOKEN": secret}, sensitive_env = ["SECRET_TOKEN"]),
])])
r = up(env["name"])
assert_contains(r["output"], "greeting", "the script ran or was echoed")
assert_not_contains(r["output"], secret, "operation output")
assert_not_contains(json.encode(env_spec(env["name"])), secret, "the stored spec as the API returns it")
assert_not_contains(json.encode(ops(env["name"])), secret, "the operation list")
assert_not_contains(json.encode(status(env["name"], "m")), secret, "machine status")
assert_not_contains(op_wait(r["id"])["output"], secret, "the replayed operation")

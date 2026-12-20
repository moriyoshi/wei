describe("A sensitive value reaches the script but is found nowhere the daemon or Incus store things: instance config, journal, operation logs.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell")

secret = "SECRET-" + RUN_ID + "-q7x2"
env = env_put([machine("m", provisioners = [
    shell("env", "#!/bin/sh\necho \"token=$SECRET_TOKEN\"\ntest -n \"$SECRET_TOKEN\" && echo token-was-set\n", env = {"SECRET_TOKEN": secret}, sensitive_env = ["SECRET_TOKEN"]),
])])
e = env["name"]
r = up(e)
assert_contains(r["output"], "token-was-set", "the script received the value")
inst = status(e, "m")["instance"]

assert_not_contains(json.encode(incus_query("/1.0/instances/" + inst + "?recursion=1")), secret, "instance config")
assert_not_contains(r["output"], secret, "operation output")
assert_contains(r["output"], "token=", "the script's own output is still there, redacted")
assert_not_contains(json.encode(env_spec(e)), secret, "GET spec")
assert_not_contains(json.encode(ops(e)), secret, "operation list")
assert_eq(sh("journalctl --no-pager -u weid -u incus 2>&1 | grep -c -- '%s' || true" % secret)["output"].strip(), "0", "matches in the journal")
found = sh("grep -rl -- " + secret + " /var/lib/wei/operations /var/log/incus 2>/dev/null || true")["output"].strip()
assert_eq(found, "", "files on disk that hold the value")

describe("A running machine says in `ssh` whether it has an SSH server, and why not when it has none, so a client does not have to read ssh-config's error text; a machine that is not running has no `ssh`.")
targets("fake", "podman", "host")

load("lib/spec.star", "machine")

env = env_put([machine("web")])
e = env["name"]
assert_true("ssh" not in status(e, "web"), "a machine that is not created has no ssh status")
up(e)

m = status(e, "web")
assert_eq(m["state"], "running")
ssh = m["ssh"]
assert_true(ssh["state"] in ["running", "stopped", "absent"], "the state of an SSH server of a Linux machine: " + ssh["state"])
assert_eq(ssh["server"], ssh["state"] == "running", "server says that the state is running")
assert_eq(type(ssh["watching"]), "bool")
if not ssh["server"]:
    assert_true(len(ssh["detail"]) > 0, "a machine without a server says why")

# ssh-config works exactly when the machine says it has a server; its refusal is not what a client reads.
cfg = attempt(lambda: ssh_config(e, "web"))
assert_eq(cfg["ok"], ssh["server"], "ssh-config and ssh.server agree: " + str(cfg))

halt(e)
assert_true("ssh" not in status(e, "web"), "a machine that is stopped has no ssh status")

describe("A machine with an SSH server reports the connection details a Vagrant client needs.")
targets("podman", "host")
requires("incus", "internet")

load("lib/spec.star", "machine", "shell")

# The guest agent never installs packages, and the debian cloud image has no
# SSH server, so the machine installs one.
env = env_put([machine("web", provisioners = [
    shell("sshd", "#!/bin/sh\nset -e\nexport DEBIAN_FRONTEND=noninteractive\napt-get update -qq\napt-get install -y -qq openssh-server\n"),
])])
up(env["name"])
cfg = ssh_config(env["name"], "web")
assert_true(cfg["port"] > 0)
assert_eq(cfg["user"], "vagrant")
assert_true(len(cfg["host_keys"]) > 0)
assert_true("private_key" not in cfg, "ssh-config holds no private key")
key = ssh_key(env["name"], "web")
assert_true("PRIVATE KEY" in key["private_key"])

# Destroy closes the SSH forward as well.
destroy(env["name"])
assert_eq(port_listening(cfg["port"]), False, "the ssh forward no longer listens after destroy")

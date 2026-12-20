describe("A virtual machine boots, gets the agent over the same channel as a container, runs a provisioner and is destroyed.")
targets("podman", "host")
requires("incus", "vm", "internet")

load("lib/spec.star", "machine", "shell", "DEBIAN")

env = env_put([machine("vm", box = DEBIAN, type = "vm", memory_mib = 1024, boot_timeout_seconds = 600, provisioners = [
    shell("whoami", "#!/bin/sh\nuname -r\necho vm-provisioned\n"),
])])
e = env["name"]
r = up(e)
assert_contains(op_output(r, machine = "vm", provisioner = "whoami"), "vm-provisioned")
m = status(e, "vm")
assert_eq(m["type"], "vm")
assert_true(m["agent"]["current"])
assert_eq(incus_query("/1.0/instances/" + m["instance"])["type"], "virtual-machine")
halt(e)
up(e)
assert_eq(status(e, "vm")["state"], "running")

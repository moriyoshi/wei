describe("A halted machine is packaged as a box, and a new machine made from that box has the packaged content; the box is removed with the scenario.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell")

env = env_put([machine("src", provisioners = [shell("mark", "#!/bin/sh\nmkdir -p /var/lib/e2e && echo packaged > /var/lib/e2e/mark\n")])])
e = env["name"]
up(e)
package(e, "src", "e2e/box-" + RUN_ID, expect_fail = True)   # a running machine cannot be packaged
halt(e)

name = "e2e/box-" + RUN_ID
package(e, "src", name)
mine = [b for b in boxes() if b["name"] == name]
assert_eq(len(mine), 1, "the box is listed")

env2 = env_put([machine("copy", box = name, provisioners = [shell("look", "#!/bin/sh\ncat /var/lib/e2e/mark\n")])])
r = up(env2["name"])
assert_contains(op_output(r, machine = "copy", provisioner = "look"), "packaged")

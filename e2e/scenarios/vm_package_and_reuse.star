describe("A halted VM is packaged as a box, and a new VM made from that box has the packaged content; the box is removed with the scenario.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "shell")

env = env_put([vm("src", provisioners = [shell("mark", "#!/bin/sh\nmkdir -p /var/lib/e2e && echo packaged > /var/lib/e2e/mark && sync\n")])])
e = env["name"]
up(e)
name = "e2e/vmbox-" + RUN_ID
package(e, "src", name, expect_fail = True)   # a running machine cannot be packaged
halt(e)
package(e, "src", name)
mine = [b for b in boxes() if b["name"] == name]
assert_eq(len(mine), 1, "the box is listed")
assert_eq(mine[0]["type"], "vm", "and it is a VM box")

env2 = env_put([vm("copy", box = name, provisioners = [shell("look", "#!/bin/sh\ncat /var/lib/e2e/mark\n")])])
r = up(env2["name"])
assert_contains(op_output(r, machine = "copy", provisioner = "look"), "packaged")
assert_eq(incus_query("/1.0/instances/" + status(env2["name"], "copy")["instance"])["type"], "virtual-machine")
assert_true(status(env2["name"], "copy")["agent"]["current"])

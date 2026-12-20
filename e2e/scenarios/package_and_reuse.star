describe("A halted machine is packaged as a box, and a new machine made from that box has the packaged content; the box's image is compressed with zstd where the host has the program (else it is stored as it is); the box is removed with the scenario.")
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

# The image is compressed with zstd (JOURNAL.md, 2026-12-28): the exported file starts with the zstd magic number. A host without
# the program keeps the image as it is, a tar.
out = temp_dir("export")
alias = "provision-box/c/" + name
sh("incus image export '%s' '%s/img' >/dev/null" % (alias, out))
magic = sh("head -c 4 \"$(ls '%s'/img*)\" | od -An -tx1" % out)["output"].strip()
if sh("command -v zstd", check = False)["code"] == 0:
    assert_eq(magic, "28 b5 2f fd", "the packaged box's image is a zstd file")
else:
    assert_ne(magic, "28 b5 2f fd", "no zstd program here, yet the image is zstd")

env2 = env_put([machine("copy", box = name, provisioners = [shell("look", "#!/bin/sh\ncat /var/lib/e2e/mark\n")])])
r = up(env2["name"])
assert_contains(op_output(r, machine = "copy", provisioner = "look"), "packaged")

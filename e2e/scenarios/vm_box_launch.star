describe("A virtual machine launched from a VM box runs as a VM, matches its box by name and type even though a container box has the same name, and is forgotten when destroyed.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "a_box", "DEBIAN")

# One name, two boxes: the container image and the VM image.
c = a_box(DEBIAN, "container")
v = a_box(DEBIAN, "vm")
assert_ne(c["id"], v["id"], "the two boxes are two images")

r = box_launch(v["id"], label = "vmbox", memory_mib = 512, cpus = 1)
e = r["environment"]
m = status(e, e)
assert_eq(m["type"], "vm", "a VM box makes a VM")
assert_eq(m["state"], "running")
assert_eq(incus_query("/1.0/instances/" + m["instance"])["type"], "virtual-machine")
same = [b for b in boxes() if b["name"] == m["box"] and b["type"] == m["type"]]
assert_eq([b["id"] for b in same], [v["id"]], "the machine belongs to the VM box, not the container box of the same name")
assert_eq(env_get(e)["launched_from"], v["name"])

destroy(e)
env_get(e, expect_fail = 404)

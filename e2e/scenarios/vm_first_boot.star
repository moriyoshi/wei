describe("A VM's first boot ends with a restart the image does by itself; up waits through it, the provisioner runs in the boot that lasts, and the state never shows an error on the way.")
targets("host")
requires("incus", "vm", "internet")

# Evidence of the bug this guards against (Incus 7.7, images:debian/13/cloud): the VM is RUNNING without an agent
# for about 13 s, passes through Error and Stopped for a few seconds without Incus reporting a stop (a guest-
# initiated reboot has no stop event: it holds an operation lock named "restart"), is RUNNING again and then
# answers. Up used to fail with "the machine is in an error state while waiting for its agent". The reasoning
# is in internal/engine/incusengine/life.go.

load("lib/spec.star", "vm", "shell")

env = env_put([vm("vm", provisioners = [
    shell("boot-id", "#!/bin/sh\ncat /proc/sys/kernel/random/boot_id\n"),
])])
e = env["name"]
op = up(e, wait = False)

# What the API and Incus show while it goes on. The API must never show the machine as powered off or in an
# error: the restart is the image's own. What Incus shows is logged, to see which timing a run had (Running,
# then Error and Stopped for a few seconds, then Running again, or less of it).
api_seen, incus_seen = [], []
def watch():
    m = status(e, "vm")
    if api_seen == [] or api_seen[-1] != m["state"]:
        api_seen.append(m["state"])
    if m["state"] != "not_created":
        i = incus("list", "^" + m["instance"] + "$", "-c", "s", "-f", "csv", check = False)["output"].strip()
        if i != "" and (incus_seen == [] or incus_seen[-1] != i):
            incus_seen.append(i)
    assert_ne(op_get(op["id"])["status"], "running", "the operation is still running")
retry(watch, timeout = 600, every = 0.2)
r = op_wait(op["id"])
log("the API showed: " + " > ".join(api_seen))
log("Incus showed:  " + " > ".join(incus_seen))
# Before the first start the machine is created and stopped; what matters is what follows the start.
started = api_seen[api_seen.index("running"):]
assert_eq(started, ["running"], "once started, the machine is shown as running through the image's own restart, not as powered off or in an error")

m = status(e, "vm")
assert_eq(m["type"], "vm")
assert_eq(m["state"], "running")
assert_true(m["agent"]["current"])
assert_eq(incus_query("/1.0/instances/" + m["instance"])["type"], "virtual-machine")

now = guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip()
assert_eq(op_output(r, machine = "vm", provisioner = "boot-id").strip(), now, "the provisioner ran in the boot that lasts")

# A second up changes nothing, and a halted VM comes back without the image's restart.
assert_eq(guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), now)
halt(e)
assert_eq(status(e, "vm")["state"], "poweroff")
up(e)
assert_eq(status(e, "vm")["state"], "running")
assert_ne(guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), now, "a new boot")

describe("A provisioner with reboot: true restarts the VM after it; the next provisioner runs in the new boot, and the one that rebooted is not run again.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "shell", "counter_script", "prov")
load("lib/guest.star", "count_runs")

env = env_put([vm("vm", provisioners = [
    shell("kernel", "#!/bin/sh\ncat /proc/sys/kernel/random/boot_id\nmkdir -p /var/lib/e2e && echo ran >> /var/lib/e2e/kernel\n", reboot = True),
    shell("after", "#!/bin/sh\ncat /proc/sys/kernel/random/boot_id\n"),
])])
e = env["name"]
r = up(e)
first = op_output(r, machine = "vm", provisioner = "kernel").strip()
second = op_output(r, machine = "vm", provisioner = "after").strip()
assert_ne(first, "")
assert_ne(first, second, "the provisioner after the reboot ran in another boot")
assert_eq(guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), second)
assert_eq(status(e, "vm")["state"], "running")
assert_eq(prov(e, "vm", "kernel")["status"], "succeeded")
assert_eq(prov(e, "vm", "after")["status"], "succeeded")
assert_true(status(e, "vm")["agent"]["current"])

# Run once: a second up does not reboot it again.
up(e)
assert_eq(guest_exec(e, "vm", "cat /proc/sys/kernel/random/boot_id")["output"].strip(), second, "no new boot")
assert_eq(count_runs(e, "vm", "kernel"), 1)

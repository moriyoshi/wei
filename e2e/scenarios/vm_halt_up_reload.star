describe("A VM is halted and started again, and reload applies a changed CPU count and memory size, which the guest then sees.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "shell")

m = vm("vm", cpus = 1, memory_mib = 512)
env = env_put([m])
e = env["name"]
up(e)
inst = status(e, "vm")["instance"]
assert_eq(guest_exec(e, "vm", "nproc")["output"].strip(), "1")
small_kb = int(guest_exec(e, "vm", "awk '/MemTotal/{print $2}' /proc/meminfo")["output"].strip())
assert_true(small_kb < 512 * 1024, "the guest has less than 512 MiB: %d kB" % small_kb)

halt(e)
assert_eq(status(e, "vm")["state"], "poweroff")
assert_eq(incus_query("/1.0/instances/" + inst)["status"], "Stopped")
up(e)
assert_eq(status(e, "vm")["state"], "running")
assert_true(status(e, "vm")["agent"]["current"])

m["cpus"] = 2
m["memory_mib"] = 768
env_put([m], update = env)
assert_true(status(e, "vm")["spec_pending"], "pending after changing cpus and memory")
reload(e, machines = ["vm"])
s = status(e, "vm")
assert_eq(s["state"], "running")
assert_eq(s["spec_pending"], False)
assert_eq(incus("config", "get", inst, "limits.cpu")["output"].strip(), "2")
assert_eq(incus("config", "get", inst, "limits.memory")["output"].strip(), "768MiB")
assert_eq(guest_exec(e, "vm", "nproc")["output"].strip(), "2", "the guest has two CPUs")
mem_kb = int(guest_exec(e, "vm", "awk '/MemTotal/{print $2}' /proc/meminfo")["output"].strip())
# The kernel keeps some of it, so the guest sees less than the limit: 256 MiB more than before, less 64 for that.
assert_true(mem_kb < 768 * 1024 and mem_kb > small_kb + 192 * 1024, "the guest has more memory than before (%d kB, was %d kB)" % (mem_kb, small_kb))

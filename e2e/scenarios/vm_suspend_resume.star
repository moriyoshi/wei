describe("A VM without synced folders is suspended by saving its memory (stateful stop) and resumes with its processes and boot intact; a VM with a synced folder is paused instead, and resumes too.")
targets("host")
requires("incus", "vm", "internet")

load("lib/spec.star", "vm", "folder")
load("lib/envsnap.star", "writer")

proj = temp_dir("vmsuspend")
env = env_put([
    vm("plain", provisioners = [writer()]),
    vm("shared", synced_folders = [folder(proj, "/vagrant")], provisioners = [writer()]),
], project = proj)
e = env["name"]
up(e)
inst = {m: status(e, m)["instance"] for m in ["plain", "shared"]}

def boot_id(m):
    return guest_exec(e, m, "cat /proc/sys/kernel/random/boot_id")["output"].strip()

def counter(m):
    return int(guest_exec(e, m, "tail -n1 /var/lib/e2e/ticks")["output"].split()[1])

ids = {m: boot_id(m) for m in ["plain", "shared"]}
retry(lambda: assert_true(counter("plain") > 20), timeout = 60)
before = counter("plain")

suspend(e, machines = ["plain"])
assert_eq(status(e, "plain")["state"], "saved")
i = incus_query("/1.0/instances/" + inst["plain"])
assert_eq(i["status"], "Stopped", "the memory is saved and the VM is stopped")
assert_true(i["stateful"], "Incus holds the saved memory")

resume(e, machines = ["plain"])
assert_eq(status(e, "plain")["state"], "running")
assert_eq(boot_id("plain"), ids["plain"], "the same boot: memory was restored, not a new start")
retry(lambda: assert_true(counter("plain") > before), timeout = 60)
assert_true(counter("plain") < before + 1000, "the writer's process went on (its counter did not restart)")

# With a folder the memory can't be saved (virtiofs): the VM is paused.
suspend(e, machines = ["shared"])
assert_eq(status(e, "shared")["state"], "saved")
assert_eq(incus_query("/1.0/instances/" + inst["shared"])["status"], "Frozen", "a VM with a folder is paused")
resume(e, machines = ["shared"])
assert_eq(status(e, "shared")["state"], "running")
assert_eq(boot_id("shared"), ids["shared"])
guest_exec(e, "shared", "ls /vagrant")

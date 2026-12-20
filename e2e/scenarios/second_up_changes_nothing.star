describe("A second up of a running environment changes nothing in Incus except the record of the run:always provisioner.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "private_net", "counter_script")
load("lib/guest.star", "count_runs")

def state(inst):
    i = incus_query("/1.0/instances/" + inst)
    cfg = dict(i["config"])
    cfg.pop("user.wei.provisioners", None)   # the run:always record is expected to differ
    return {"config": cfg, "devices": i["devices"], "profiles": i["profiles"]}

env = env_put([machine("m", networks = [private_net("192.168.64.10")], provisioners = [
    shell("count-once", counter_script("once")),
    shell("count-always", counter_script("always"), run = "always"),
])])
e = env["name"]
up(e)
inst = status(e, "m")["instance"]
before = state(inst)
pid1 = guest_exec(e, "m", "awk '{print $22}' /proc/1/stat")["output"]
net = incus_objects("/1.0/networks/" + bridge_name("192.168.64.0/24"))

r = up(e)
assert_eq(state(inst), before, "the instance's config, devices and profiles")
assert_eq(guest_exec(e, "m", "awk '{print $22}' /proc/1/stat")["output"], pid1, "the machine was not restarted")
assert_eq(incus_objects("/1.0/networks/" + bridge_name("192.168.64.0/24")), net, "the private network")
assert_eq(count_runs(e, "m", "once"), 1, "run:once does not run again")
assert_eq(count_runs(e, "m", "always"), 2, "run:always runs again")
assert_eq(op_output(r, machine = "m", provisioner = "count-once"), "")

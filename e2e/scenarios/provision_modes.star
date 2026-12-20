describe("--no-provision, --provision and provision-with (only) each run the provisioners they say, and run:never only when named.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "counter_script")
load("lib/guest.star", "count_runs")

env = env_put([machine("m", provisioners = [
    shell("count-once", counter_script("once")),
    shell("count-always", counter_script("always"), run = "always"),
    shell("count-never", counter_script("never"), run = "never"),
])])
e = env["name"]
up(e)
assert_eq(count_runs(e, "m", "always"), 1)

up(e, provision = "never")
assert_eq(count_runs(e, "m", "always"), 1, "provision=never ran nothing")

up(e, provision = "always")
assert_eq(count_runs(e, "m", "once"), 2, "provision=always reruns run:once")
assert_eq(count_runs(e, "m", "never"), 0, "but not run:never")

provision(e, machines = ["m"], only = ["count-never"])
assert_eq(count_runs(e, "m", "never"), 1, "naming a run:never provisioner runs it")

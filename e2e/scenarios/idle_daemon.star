describe("An idle daemon, with a machine running and nothing else going on, reads the instance list from Incus only on its timer and uses next to no CPU.")
targets("podman", "host")
requires("incus", "daemon-control")

# Evidence of the bug this guards against: after incusd restarted, the daemon took every event-stream error for
# its own resync timer, read the whole instance list about 1000 times a second and never reopened the stream.
# It looked fine from outside, because the reads kept the cache current. After a restart of Incus
# (idle_after_incus_restart) and without one (here) the load must be small.

load("lib/spec.star", "machine")
load("lib/idle.star", "assert_idle")

env = env_put([machine("m")])
e = env["name"]
up(e)
assert_idle("a running machine")

# The same with no machine at all.
destroy(e)
assert_idle("no machine")

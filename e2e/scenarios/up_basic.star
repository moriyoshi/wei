describe("Up creates a container, starts it, installs the agent and leaves the machine running with no operation attached.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine")

env = env_put([machine("web")])
e = env["name"]
r = up(e)
assert_true(r["ok"])

m = status(e, "web")
assert_eq(m["state"], "running")
assert_true(m["agent"]["current"], "the agent installed is the one this daemon carries")
assert_eq(m.get("operation", ""), "", "no operation is attached to the machine after up")
assert_true(len(m["instance"]) > 0)

# Incus agrees about what exists.
inst = incus_query("/1.0/instances/" + m["instance"])
assert_eq(inst["status"], "Running")
assert_eq(inst["type"], "container")

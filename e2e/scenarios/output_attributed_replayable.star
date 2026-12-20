describe("Provisioner output is attributed to the machine and provisioner that wrote it, and the finished operation's stream replays identically.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "shell", "counter_script")

env = env_put([
    machine("web", provisioners = [shell("count-once", counter_script("once"))]),
    machine("db"),
])
r = up(env["name"])

assert_contains(op_output(r, machine = "web", provisioner = "count-once"), "once-ran")
assert_eq(op_output(r, machine = "db", provisioner = "count-once"), "", "db has no count-once provisioner")

# The full output is available afterwards, identical.
again = op_events(r["id"], timeout = 30)
assert_eq(again["status"], "succeeded")
assert_eq(again["output"], r["output"], "the replayed output differs from the live one")
assert_eq(len(again["events"]), len(r["events"]))

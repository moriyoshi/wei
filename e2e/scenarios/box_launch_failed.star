describe("A launch whose first start fails keeps its environment, with the log, so that up can be repeated; once the machine is destroyed the environment goes.")
targets("fake", "host", "podman")

load("lib/spec.star", "a_box", "forward")

box = a_box()
port = free_port()

# One launched machine holds the host port; a second one that wants it can't start.
first = box_launch(box["id"], label = "holder", forwarded_ports = [forward(8080, port)])
holder = first["environment"]
assert_eq([p["host"] for p in status(holder, holder)["ports"] if p["guest"] == 8080], [port])

failed = box_launch(box["id"], label = "blocked", forwarded_ports = [forward(8080, port)], expect_fail = True)
e = failed["environment"]
assert_eq(failed["status"], "failed", "the operation failed, not the request")
assert_true(failed["error"] != "", "and says why")
assert_contains(failed["error"], str(port), "naming the port")

env = env_get(e)
assert_eq(env["launched_from"], box["name"], "the environment stays, with its box")
assert_true(env["machines"][0]["state"] in ["not_created", "error"], "the machine did not start")
assert_true(op_get(failed["id"])["status"] == "failed", "the failed operation is listed")
assert_true(len(op_events(failed["id"])["events"]) > 0, "and its log can be read")

# Free the port, and the same environment starts.
destroy(holder)
env_get(holder, expect_fail = 404)
up(e)
assert_eq(env_get(e)["machines"][0]["state"], "running")

# Destroy forgets it, even though its first start had failed once.
destroy(e)
env_get(e, expect_fail = 404)

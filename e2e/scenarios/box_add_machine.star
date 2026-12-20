describe("A second machine can be added to an environment that a launch made, one at a time: it goes into the environment's spec (which stays a launched one) and is brought up alone, so a halted first machine stays halted, it is made from the box it was asked for, a name in use, an unknown box, an unknown environment, a bad field and an environment made from a Vagrantfile are each refused naming the field or the reason and change nothing, the environment is forgotten only when its last machine is destroyed, and a machine whose first start failed stays in the spec and can be started again.")
targets("fake", "host", "podman")

load("lib/spec.star", "a_box", "forward", "machine")

box = a_box()
names_before = sorted([x["name"] for x in envs()])

r = box_launch(box["id"], label = "pair")
e = r["environment"]
assert_eq(env_get(e)["machines"][0]["state"], "running")

# The first machine is halted: an `up` of the environment would start it again, so a machine that stays halted shows that only the new one was brought up.
halt(e)
assert_eq(status(e, e)["state"], "poweroff")

# ---- the refusals change nothing ----
def refused(env, status_code, text, **kw):
    r = machine_add(env, box["id"], kw.pop("name", "second"), expect_fail = status_code, **kw)
    assert_eq(r["http_status"], status_code, str(r))
    assert_contains(str(r), text, "the refusal says why")
    return r

refused(e, 400, "/name", name = "bad name")
refused(e, 400, "/name", name = e)
refused(e, 400, "/cpus", cpus = -1)
refused("no-such-env-x", 404, "no environment")
r = machine_add(e, "0123456789ab", "ghost", expect_fail = 404)
assert_eq(r["http_status"], 404, str(r))
assert_eq([m["name"] for m in env_get(e)["machines"]], [e], "a refused add stored a machine")

# An environment of a Vagrantfile takes its machines from the Vagrantfile.
project = env_put([machine("web")])["name"]
r = machine_add(project, box["id"], "second", expect_fail = 409)
assert_contains(str(r), "its machines come from its Vagrantfile")
assert_contains(str(r), "machines_from_vagrantfile")

# ---- the machine is added, and only it comes up ----
r = machine_add(e, box["id"], "second", cpus = 1)
assert_eq(r["action"], "up")
assert_eq(r["machines"], ["second"], "the operation is for the new machine alone")
env = env_get(e)
assert_eq(env["launched_from"], box["name"], "it is still a launched environment")
assert_true("project_path" not in env)
assert_eq(sorted([m["name"] for m in env["machines"]]), sorted([e, "second"]))
assert_eq(status(e, "second")["state"], "running")
assert_eq(status(e, e)["state"], "poweroff", "the first machine was not started with it")
assert_eq([m["name"] for m in env_spec(e)["machines"]], [e, "second"])
assert_eq(status(e, "second")["box"], box["name"])

# A name in use is now the new machine's too.
refused(e, 400, "/name")

# ---- destroying one machine keeps the environment; destroying the last one forgets it ----
destroy(e, machines = [e])
assert_eq(status(e, "second")["state"], "running", "the other machine was not touched")
assert_true(e in [x["name"] for x in envs()], "the environment went with one of its two machines")
d = destroy(e, machines = ["second"])
env_get(e, expect_fail = 404)
assert_eq(sorted([x["name"] for x in envs()]), sorted(names_before + [project]), "only the Vagrantfile's environment is left besides the first ones")

# ---- a machine whose first start failed stays, and can be started again ----
port = free_port()
holder = box_launch(box["id"], label = "holder", forwarded_ports = [forward(8080, port)])["environment"]
second = box_launch(box["id"], label = "second")["environment"]
failed = machine_add(second, box["id"], "blocked", forwarded_ports = [forward(8080, port)], expect_fail = True)
assert_eq(failed["status"], "failed", str(failed))
assert_true(status(second, "blocked")["state"] in ["not_created", "error"], "the machine did not start")
assert_true("blocked" in [m["name"] for m in env_spec(second)["machines"]], "the machine stays in the spec")
destroy(holder)
up(second, machines = ["blocked"])
assert_eq(status(second, "blocked")["state"], "running", "the machine starts once the port is free")
destroy(second, machines = ["blocked"])
assert_true(second in [x["name"] for x in envs()], "the other machine is still there")

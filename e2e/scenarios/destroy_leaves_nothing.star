describe("Destroy removes instances, forwarded ports and the private network, and the environment can then be deleted.")
targets("podman", "host")
requires("incus")

load("lib/spec.star", "machine", "private_net", "forward")

port = free_port()
env = env_put([
    machine("web", networks = [private_net("192.168.65.10"), forward(8080, port, auto_correct = True)]),
    machine("db", networks = [private_net("192.168.65.11")]),
])
e = env["name"]
up(e)
insts = [status(e, "web")["instance"], status(e, "db")["instance"]]
assert_true(bridge_name("192.168.65.0/24") in [n["name"] for n in incus_query("/1.0/networks?recursion=1")])

destroy(e)
for n in ["web", "db"]:
    assert_eq(status(e, n)["state"], "not_created", n)
now = [i["name"] for i in incus_query("/1.0/instances?recursion=1")]
for i in insts:
    assert_true(i not in now, "instance %s still exists" % i)
assert_true(bridge_name("192.168.65.0/24") not in [n["name"] for n in incus_query("/1.0/networks?recursion=1")], "the private network is gone with its last machine")
assert_eq(port_listening(port), False, "the forwarded port no longer listens")
assert_eq(sh("ip -br addr | grep -c 192.168.65 || true")["output"].strip(), "0", "no interface keeps a 192.168.65.x address")

env_delete(e)
assert_true(e not in [x["name"] for x in envs()], "the environment is forgotten")

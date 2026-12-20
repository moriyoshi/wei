describe("Ports given to a launch are forwarded: the machine reports them and the host port answers.")
targets("host", "podman")
requires("incus")

load("lib/spec.star", "a_box", "forward", "http_server_script")

box = a_box()
port = free_port()
r = box_launch(box["id"], label = "ports", forwarded_ports = [forward(8080, port)])
e = r["environment"]

ports = [p for p in status(e, e)["ports"] if p["guest"] == 8080]
assert_eq(len(ports), 1, "the mapping is reported")
assert_eq(ports[0]["host"], port)
assert_eq(ports[0]["host_ip"], "127.0.0.1")

# A launch has no provisioners, so what listens in the guest is started by hand.
guest_exec(e, e, http_server_script(8080, "hello-from-launch"))
retry(lambda: assert_contains(http_get("http://127.0.0.1:%d/" % port)["body"], "hello-from-launch"), timeout = 60)

# The port belongs to the machine: it closes when the machine is destroyed,
# and the environment goes with it.
destroy(e)
assert_eq(port_listening(port), False, "the host port is closed")
env_get(e, expect_fail = 404)

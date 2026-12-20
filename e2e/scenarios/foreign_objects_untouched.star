describe("An instance and networks made by hand, including one named exactly like the daemon's own bridge, are never changed, stopped, attached or removed.")
targets("podman", "host")
requires("incus", "daemon-control")

load("lib/spec.star", "machine", "private_net", "forward", "DEBIAN")

foreign = "e2e-foreign-" + RUN_ID
plain = "fbr" + RUN_ID
lookalike = bridge_name("192.168.62.0/24")   # the name the daemon would choose, but without its marker
proxy_port = free_port()
on_cleanup("incus delete -f %s; incus network delete %s; incus network delete %s; true" % (foreign, plain, lookalike))

incus("network", "create", lookalike, "ipv4.address=192.168.62.1/24", "ipv4.nat=false", "ipv6.address=none")
incus("network", "create", plain, "ipv4.address=10.77.0.1/24", "ipv4.nat=true", "ipv6.address=none")
incus("launch", DEBIAN, foreign, "-n", plain)
incus("config", "device", "add", foreign, "p", "proxy", "listen=tcp:127.0.0.1:%d" % proxy_port, "connect=tcp:127.0.0.1:22", "bind=host")
incus("snapshot", "create", foreign, "keep")
retry(lambda: assert_eq(incus_query("/1.0/instances/" + foreign)["status"], "Running"), timeout = 120)

objs = ["/1.0/instances/" + foreign, "/1.0/networks/" + plain, "/1.0/networks/" + lookalike, "/1.0/instances/%s/snapshots/keep" % foreign]
before = incus_objects(*objs)
pid1 = incus("exec", foreign, "--", "awk", "{print $22}", "/proc/1/stat")["output"]

# A private network whose bridge name is taken by a foreign network: refusing or using another bridge is the
# daemon's choice; touching the foreign one is not.
e1 = env_put([machine("m", networks = [private_net("192.168.62.5"), forward(80, free_port(), auto_correct = True)])])
r = op_wait(up(e1["name"], wait = False), want = "any")
if r["status"] == "succeeded":
    halt(e1["name"])
    reload(e1["name"])
    destroy(e1["name"])

# A second environment, on an ordinary subnet, through the whole lifecycle.
e2 = env_put([machine("n", networks = [private_net("192.168.63.5")])])
up(e2["name"])
snapshot_save(e2["name"], "n", "s")
halt(e2["name"])
up(e2["name"])
daemon_restart()
destroy(e2["name"])
env_delete(e2["name"])

assert_eq(incus_query("/1.0/instances/" + foreign)["status"], "Running", "the foreign instance still runs")
assert_eq(incus("exec", foreign, "--", "awk", "{print $22}", "/proc/1/stat")["output"], pid1, "and was not restarted")
assert_eq(incus_objects(*objs), before, "no foreign object changed")
for env in envs():
    for m in env["machines"]:
        assert_ne(m.get("instance", ""), foreign, "the foreign instance is not listed as a machine")
env_get(foreign, expect_fail = 404)
assert_true(port_listening(proxy_port), "the foreign instance's proxy port still listens")

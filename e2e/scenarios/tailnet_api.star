describe("What a person is told and what they choose: the overview and a machine's membership through the daemon's API (off, joining, up, halted, off again), the choices that change a running device (SSH on port 22 and its removal, incoming only), and a machine that is made again is shown as replaced.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_tcp", "guest_serve", "guest_link_present", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)

# Not enabled: off, and nothing exists yet.
tailnet_start()
laptop = tn_peer("laptop")
st = tailnet_status(e, "web")
assert_eq(st["state"], "off", "a machine that was not enabled is off: %s" % st)
assert_true(not st["enabled"])

# The overview: the feature is on, the host program is there, nothing is a member, nothing is in the way.
def overview_ok():
    o = tailnet_overview()
    assert_true(o["configured"], "the feature is configured: %s" % o)
    assert_true(o["program"]["connected"], "the host program asked the daemon for its machines: %s" % o)
    assert_eq(o["problems"], [], "nothing is in the way")
    assert_eq(o["machines"], [])
retry(overview_ok, timeout = 30, every = 1)

# Enabling answers at once; the machine then comes up by itself.
m = tailnet_enable(e, "web", wait = False)
st = tailnet_status(e, "web")
assert_true(st["enabled"] and st["state"] != "off", "enabled: %s" % st)
assert_true(not st["incoming_only"] and st["dns"] and not st["ssh"] and not st["follow_recreate"], "the defaults are both ways, names, no SSH, bound to the machine: %s" % st)
def is_up():
    s = tailnet_status(e, "web")
    assert_eq(s["state"], "up", "state: %s" % s)
    return s
st = retry(is_up, timeout = 90, every = 1)
node = st["node"]
assert_eq(node, "web-%s" % e)
addrs = tailnet_call("node_addrs", target = node)
assert_eq(st["ip4"], addrs["ip4"], "the daemon shows the device's address")
assert_eq(st["ip6"], addrs["ip6"])
assert_true(st["dns_status"] != "", "how names were set up is told: %s" % st)
o = tailnet_overview()
assert_eq(len(o["machines"]), 1)
assert_eq(o["machines"][0]["state"], "up")
assert_true(o["tailnet"] != "", "the tailnet's name is told once a device has joined: %s" % o)
tn_ping(laptop, st["ip4"])

# SSH is off by default: port 22 is the machine's own.
# The machine has no SSH server of its own here, so a small service of ours stands on port 22: it echoes what it is sent.
guest_serve(e, "web", "tcp", 22)
banner = tn_tcp(laptop, st["ip4"], 22, data = "hello")
assert_eq(banner, "hello", "port 22 is the machine's own service when SSH was not asked for: %r" % banner)

# Switched on by the person: the device answers on port 22 with the network's SSH server, without a new device.
tailnet_enable(e, "web", ssh = True, wait = False)
def ssh_answers():
    b = tn_tcp(laptop, st["ip4"], 22, data = "hello")
    assert_true("Tailscale" in b, "port 22 answers with Tailscale SSH: %r" % b)
retry(ssh_answers, timeout = 40, every = 1)
assert_eq(tailnet_status(e, "web")["state"], "up")
assert_eq(tailnet_call("node_addrs", target = node)["ip4"], st["ip4"], "the same device, the same address")
assert_true(tailnet_status(e, "web")["ssh"])

# And off again: port 22 is the machine's own again.
tailnet_enable(e, "web", ssh = False, wait = False)
def ssh_gone():
    b = tn_tcp(laptop, st["ip4"], 22, data = "hello")
    assert_eq(b, "hello", "port 22 is the machine's own again: %r" % b)
retry(ssh_gone, timeout = 40, every = 1)
# ... and on once more (the listener can be opened again).
tailnet_enable(e, "web", ssh = True, wait = False)
retry(ssh_answers, timeout = 40, every = 1)
tailnet_enable(e, "web", wait = False)
retry(ssh_gone, timeout = 40, every = 1)

# Incoming only is a choice that applies to the running device.
tailnet_enable(e, "web", incoming_only = True, wait = False)
assert_true(tailnet_status(e, "web")["incoming_only"])
def starts_refused():
    r = guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], check = False)
    assert_true(r["code"] != 0, "the machine's own connection is refused: %s" % r["output"])
retry(starts_refused, timeout = 40, every = 1)
tn_ping(laptop, st["ip4"])
tailnet_enable(e, "web", wait = False)
retry(lambda: guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20), timeout = 40, every = 1)

# A stopped machine is shown as stopped, and comes back.
halt(e)
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "halted"), timeout = 40, every = 1)
up(e)
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "up"), timeout = 90, every = 2)

# A machine made again under the name is not the one that was enabled.
destroy(e)
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "missing"), timeout = 40, every = 1)
up(e)
retry(lambda: assert_eq(tailnet_status(e, "web")["state"], "replaced"), timeout = 40, every = 1)
assert_true(not guest_link_present(e, "web"))
assert_eq(len(tailnet_overview()["machines"]), 1, "it is still listed, so that a person sees it")

# Taking it off removes the entry.
tailnet_disable(e, "web")
assert_eq(tailnet_status(e, "web")["state"], "off")
assert_eq(tailnet_overview()["machines"], [])
tn_no_leaks()

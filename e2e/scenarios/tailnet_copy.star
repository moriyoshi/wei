describe("Two machines never share a device: an instance copied by hand from a member (its disk holds the member's link settings, even its address) is no member, can't reach the tailnet and does not take the original's place; there is still exactly one device, and the original keeps working.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
tailnet_start()
laptop = tn_peer("laptop")
m = tailnet_enable(e, "web")
node = m["node"]
guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20)

inst = instance(e, "web")
copy = inst + "-copy"
sh("incus stop %s --force >/dev/null 2>&1; incus copy %s %s && incus start %s" % (copy, inst, copy, copy))
retry(lambda: sh("incus exec %s -- true" % copy), timeout = 60, every = 2)
sleep(10)  # the copy's agent has had time to restore what the disk holds, and the daemon to look at it more than once

# What the copy holds: the link settings of the original, without any way to use them.
seen = sh("incus exec %s -- sh -c 'ip -br addr show wei0 2>&1; true'" % copy, check = False)["output"]
log("the copy's interface: " + seen.strip())
r = sh("incus exec %s -- ping -c 2 -W 2 %s" % (copy, laptop["ip4"]), check = False)
assert_true(r["code"] != 0, "the copy reaches the tailnet with the original's identity:\n" + r["output"])

# Still exactly one device, with the original's address, and the original is unharmed.
names = [n for n in tailnet_call("nodes")["names"] if n == node]
assert_eq(len(names), 1, "one device named %s: %s" % (node, names))
assert_eq(len(tailnet_call("state_dirs")["lines"]), 1, "one set of keys on the host: %s" % tailnet_call("state_dirs")["lines"])
assert_eq(tailnet_call("node_addrs", target = node)["ip4"], m["ip4"])
guest_exec(e, "web", "ping -c 1 -W 2 %s" % laptop["ip4"], timeout = 20)
tn_ping(laptop, m["ip4"])
sh("incus delete %s --force" % copy)
tn_no_leaks()

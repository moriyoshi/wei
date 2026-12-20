describe("A machine is not a member of a tailnet until it is enabled; then it is a node of its own (ping, TCP and UDP both ways, IPv4 and IPv6, the service sees the peer's real address) and disabling removes its interface, routes and device.")
targets("podman")
requires("incus", "daemon-control", "tailnet")

load("lib/spec.star", "machine")
load("lib/tailnet.star", "tn_peer", "tn_ping", "tn_tcp", "tn_udp", "guest_serve", "guest_seen", "guest_link", "guest_link_present", "tn_roundtrip", "tn_no_leaks")

env = env_put([machine("web")])
e = env["name"]
up(e)
assert_true(not guest_link_present(e, "web"), "a machine that was not enabled has no tailnet interface")

tailnet_start()
laptop = tn_peer("laptop")
assert_true(not guest_link_present(e, "web"), "starting a tailnet does not make any machine a member")

m = tailnet_enable(e, "web")
assert_true(m["ip4"].startswith("100."), "an IPv4 address of the tailnet: " + m["ip4"])
assert_true(m["ip6"].startswith("fd7a:115c:a1e0:"), "an IPv6 address of the tailnet: " + m["ip6"])
link = guest_link(e, "web")
assert_true(m["ip4"] in link and m["ip6"] in link, "the machine's interface carries both addresses:\n" + link)
assert_true("100.64.0.0/10" in link and "fd7a:115c:a1e0::/48" in link, "routes only for the network's ranges:\n" + link)

tn_roundtrip(e, "web", m, laptop)

# Disabling removes everything.
tailnet_disable(e, "web")
assert_true(not guest_link_present(e, "web"), "the interface is gone after disable")
left = guest_exec(e, "web", "ip route show | grep -E '^100\\.' ; ip -6 route show | grep -E '^fd7a:'; true", check = False)["output"].strip()
assert_eq(left, "", "no route of the network is left")
assert_true(tailnet_call("node_online", target = m["node"])["text"] != "online", "the device is no longer online in the tailnet")
tn_no_leaks()

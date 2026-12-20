describe("With the transparent way out a machine reaches nothing by its own means: a connection to any port the rules do not allow is reset, UDP other than DNS goes nowhere, DNS to any server is answered by the host's resolver alone, a route and a neighbour of its own make no difference, ICMP gets no answer, and the gateway answers on its two ports only.")
targets("podman")
requires("egress", "incus")
load("lib/egress.star", "transparent_machine", "egress_ready", "egress_pending", "egress_log", "machine_egress")

def egress_record(e, name):
    return json.decode(incus_query("/1.0/instances/" + instance(e, name))["config"]["user.wei.egress"])

ok = origin_start(name = "ok.example.org", kind = "http")
alt = origin_start(addr = ok["addr"], kind = "http", port = 8443)
env = env_put([transparent_machine("lab", ask = False, allow = [{"host": "ok.example.org", "ports": [80]}])])
e = env["name"]
up(e)
st = egress_ready(e, "lab")
gw = st["gateway"]

# What is allowed works, with no proxy.
r = direct_http(e, "lab", "ok.example.org", 80)
assert_eq(r["status"], 200, str(r))
assert_eq(len(origin_requests(ok)), 1)

# Another port of the same address: no rule, nobody to ask: reset, and the origin never hears of it.
r = direct_tcp(e, "lab", ok["addr"], 8443, send = "GET / HTTP/1.0\r\n\r\n", timeout = 15)
assert_eq(r.get("kind"), "reset", str(r))
assert_eq(origin_requests(alt), [], "nothing reached the other port")
# And by name, with a port that is not the rule's.
r = direct_http(e, "lab", "ok.example.org", 8443, timeout = 15)
assert_true(r.get("status", 0) != 200 and r.get("kind") in ["reset", "timeout"], str(r))
assert_eq(origin_requests(alt), [])

# UDP goes nowhere, however it is addressed: to a public address, to a public address on the port of NTP or QUIC.
for host, port in [("8.8.8.8", 123), ("8.8.4.4", 443), (ok["addr"], 9999)]:
    r = direct_udp(e, "lab", host, port, timeout = 3)
    assert_true(not r.get("reply", False), "%s:%d answered: %s" % (host, port, str(r)))
# The host's table dropped them (not forwarded: the host is not a router for the machine).
assert_matches(sh("nft list chain inet wei_isolate forward")["output"], "oifname != \"iso[0-9a-f]+\" counter packets [1-9]", "the forward rule dropped what it was sent")

# DNS to another server is answered by the host's resolver: a name that is not allowed is NXDOMAIN there too, an allowed one resolves.
for server in ["8.8.8.8", "1.1.1.1", gw]:
    assert_eq(direct_dns(e, "lab", "not-allowed.example.org", server = server)["rcode"], "NXDOMAIN", server)
    assert_eq(direct_dns(e, "lab", "ok.example.org", server = server)["answers"], [ok["addr"]], server)
    assert_eq(direct_dns(e, "lab", "ok.example.org", qtype = "TXT", server = server)["rcode"], "REFUSED", server)

# A route and a neighbour of its own: the packets go to the bridge, and what is allowed is what the host decides.
br = egress_record(e, "lab")["bridge"]
brmac = sh("cat /sys/class/net/%s/address" % br)["output"].strip()
guest_exec(e, "lab", "ip neigh replace 8.8.8.8 lladdr %s dev eth0 nud permanent; ip route replace 8.8.8.0/24 dev eth0; ip route replace default dev eth0; true" % brmac)
r = direct_tcp(e, "lab", "8.8.8.8", 8443, timeout = 15)
assert_eq(r.get("kind"), "reset", "a connection with a route of the machine's own is judged like any other: " + str(r))
assert_eq(guest_exec(e, "lab", "ping -c1 -W2 8.8.8.8 >/dev/null 2>&1; echo $?")["output"].strip() != "0", True, "ICMP gets no answer")
assert_eq(guest_exec(e, "lab", "ping -c1 -W2 %s >/dev/null 2>&1; echo $?" % gw)["output"].strip() != "0", True, "the gateway does not answer ICMP")

# The gateway: two ports, and the daemon does not dial itself. Any other port is dropped (a connect that times out).
r = direct_tcp(e, "lab", gw, 3129, timeout = 10)
assert_true(not r.get("connected", False) or r.get("kind") == "reset" or r.get("closed", False), "a connection to the redirect's port itself: " + str(r))
for port in [22, 80, 8080, 3128, 53000]:
    r = direct_tcp(e, "lab", gw, port, timeout = 3)
    assert_true(not r.get("connected", False), "the gateway answered on %d: %s" % (port, str(r)))
assert_eq([p for p in api_request("GET", "/environments/" + e + "/egress/pending")["json"]["metadata"] if p["state"] == "waiting"], [], "nobody was asked")

# No IPv6 way: the machine has no IPv6 default route and no global IPv6 address.
assert_eq(guest_exec(e, "lab", "ip -6 route show default | wc -l; ip -6 addr show scope global | wc -l")["output"].split(), ["0", "0"], "no IPv6 way out")

# The refusals are counted and logged.
m = machine_egress(e, "lab")
assert_true(m["counters"]["denied"] >= 3, str(m["counters"]))
assert_true(len(egress_log(e, "deny")) >= 1)
destroy(e)

describe("A machine that takes a peer's address gets nothing from the host: its packets to the gateway are dropped (the firewall binds each address to the card it was given), so it can't use the peer's approvals, can't be mistaken for it in the log, and raises no question for it (its DNS goes through its own resolver and is asked about as itself); the peer's own connections go on. This is the host's table on its own, so the peers' network is open; on the default, filtered peers, the port's filter stops the same machine before its frames leave the card, with its peer's address or its peer's MAC address too (the last section).")
targets("podman")
requires("egress", "incus")
load("lib/egress.star", "transparent_machine", "egress_ready", "egress_allow", "egress_pending", "egress_log", "machine_egress")

def egress_record(e, name):
    return json.decode(incus_query("/1.0/instances/" + instance(e, name))["config"]["user.wei.egress"])

mirror = origin_start(name = "mirror.example.org", kind = "http")
# open peers: nothing between the machines but the host's table, which is what is tried here (isolate_peers_hostile has the filter's own)
env = env_put([transparent_machine("web", peer_network = "open"), transparent_machine("db", peer_network = "open")])
e = env["name"]
up(e)
egress_ready(e, "web")
egress_ready(e, "db")
W, D = egress_record(e, "web")["address"], egress_record(e, "db")["address"]
assert_true(W != D)

# The approval is db's alone: a rule of the machine.
egress_allow(e, "mirror.example.org", machine = "db", ports = [80])
r = direct_http(e, "db", "mirror.example.org", 80)
assert_eq(r["status"], 200, "db, with its own address: " + str(r))
assert_eq(len(origin_requests(mirror)), 1)

# web takes db's address (as a second address: the agent keeps the machine's own) and uses it as its source.
guest_exec(e, "web", "ip addr add %s/24 dev eth0" % D)
before = len(origin_requests(mirror))
r = direct_http(e, "web", mirror["addr"], 80, bind = D, timeout = 8)
assert_true(r.get("status", 0) != 200, "the machine with a peer's address was served: " + str(r))
assert_true(r.get("kind") in ["timeout", "resolve", "reset"], str(r))
assert_eq(len(origin_requests(mirror)), before, "nothing reached the origin")
# Its DNS is the machine's own resolver's (the agent's, on the loopback: .agents/docs/design/agent-resolver.md), which does not cross the bridge, so an
# address taken from a peer changes nothing there: the question reaches the daemon through web's own session, is web's (a person is asked about web, never
# about db), gets no answer on db's rule, and a direct one to the gateway's two ports is still dropped.
r = direct_dns(e, "web", "mirror.example.org", bind = D, timeout = 4)
assert_true(r.get("rcode") == None, "the machine with a peer's address was answered on the peer's rule: " + str(r))
st = machine_egress(e, "web")
r = direct_tcp(e, "web", st["gateway"], 3129, bind = D, timeout = 4)
assert_true(not r.get("connected", False), "the gateway's port answered an address that is not the card's: " + str(r))
# An address that is nobody's is no better.
guest_exec(e, "web", "ip addr add %s.200/24 dev eth0" % W.rsplit(".", 1)[0])
r = direct_tcp(e, "web", "8.8.4.4", 80, bind = W.rsplit(".", 1)[0] + ".200", timeout = 4)
assert_true(not r.get("connected", False), str(r))

# The drops are counted in the host's table, and no question was raised for anyone but web (its DNS lookup, above, is web's own), and web was let through nowhere.
assert_matches(sh("nft list chain inet wei_isolate input")["output"], "iifname @bridges counter packets [1-9]", "the firewall dropped them")
waiting = [p for p in api_request("GET", "/environments/" + e + "/egress/pending")["json"]["metadata"] if p["state"] == "waiting"]
assert_eq([(p["kind"], p["machines"]) for p in waiting if p["machines"] != ["web"]], [], "no question about anyone but web: " + str(waiting))
assert_eq([x for x in egress_log(e) if x.get("machine") == "web" and x["kind"] == "allow"], [], "nothing of web was allowed")
assert_eq([x for x in egress_log(e) if x.get("machine") == "db" and x["kind"] == "prompt"], [], "db was not asked about")

# web with its own address is itself again: it has no rule (its question waits), db is as before.
guest_exec(e, "web", "ip addr del %s/24 dev eth0; ip addr del %s.200/24 dev eth0; true" % (D, W.rsplit(".", 1)[0]))
h = direct_http(e, "web", "mirror.example.org", 80, wait = False)
q = egress_pending(e, 1)[0]
assert_eq((q["kind"], q["machines"]), ("dns", ["web"]), "web is asked about, as web")
r = direct_http(e, "db", "mirror.example.org", 80)
assert_eq(r["status"], 200, "db is served as before: " + str(r))
destroy(e)

# --- On the default, filtered peers: the same machine, and one that takes its peer's MAC address as well ----------------------------
# (the table above can't tell a machine with a peer's MAC and address from the peer: the filter on the port does)
envf = env_put([transparent_machine("web"), transparent_machine("db")])
f = envf["name"]
up(f)
egress_ready(f, "web")
egress_ready(f, "db")
D = egress_record(f, "db")["address"]
DMAC = incus_query("/1.0/instances/" + instance(f, "db"))["devices"]["provision-iso0"]["hwaddr"]
egress_allow(f, "mirror.example.org", machine = "db", ports = [80])
assert_eq(direct_http(f, "db", "mirror.example.org", 80)["status"], 200, "db, with its own address")
before = len(origin_requests(mirror))
guest_exec(f, "web", "ip addr add %s/24 dev eth0" % D)
r = direct_http(f, "web", mirror["addr"], 80, bind = D, timeout = 8)
assert_true(r.get("status", 0) != 200, "web with db's address was served: " + str(r))
guest_exec(f, "web", "ip link set eth0 address %s" % DMAC)
r = direct_http(f, "web", mirror["addr"], 80, bind = D, timeout = 8)
assert_true(r.get("status", 0) != 200, "web with db's address and MAC address was served: " + str(r))
assert_eq(len(origin_requests(mirror)), before, "nothing reached the origin")
assert_eq([p for p in api_request("GET", "/environments/" + f + "/egress/pending")["json"]["metadata"] if p["state"] == "waiting"], [], "no question")
assert_eq(direct_http(f, "db", "mirror.example.org", 80)["status"], 200, "db is served as before")
destroy(f)

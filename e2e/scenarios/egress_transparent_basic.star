describe("A machine on an isolated network (peers) has the transparent way out by default: a program with no proxy settings at all reaches an origin that a rule allows, a connection to a destination no rule covers is accepted and held until a person decides (then it goes through, or is reset), and the daemon counts and logs what happened.")
targets("podman", "host")
requires("egress", "incus")
load("lib/egress.star", "egress_ready", "egress_allow", "egress_pending", "egress_decide", "egress_log", "machine_egress")
load("lib/spec.star", "machine")

def egress_record(e, name):
    return json.decode(incus_query("/1.0/instances/" + instance(e, name))["config"]["user.wei.egress"])

mirror = origin_start(name = "mirror.example.org", kind = "http")
unknown = origin_start(name = "unknown.example.org", kind = "http")
other = origin_start(name = "other.example.org", kind = "http")

# The spec says nothing about the way out: `peers` has the transparent one.
env = env_put([machine("lab", egress = {"isolation": "peers", "allow": [{"host": "mirror.example.org", "ports": [80]}]})])
e = env["name"]
up(e)
st = egress_ready(e, "lab")
assert_eq(st["via"], "transparent")
assert_eq(st["via_default"], True, "it is the default of the isolation")
assert_eq(st["isolation"], "peers")
rec = egress_record(e, "lab")
assert_eq(st["gateway"], rec["address"].rsplit(".", 1)[0] + ".1")
assert_eq(rec["via"], "transparent")

# The machine has nothing of ours for its programs: no proxy variable, no proxy file; a default route, which is the host's, and a resolver, which is the agent's (it asks the host for every name outside the environment).
assert_eq(guest_exec(e, "lab", "env | grep -ci proxy; true")["output"].strip(), "0", "no proxy setting in the environment")
assert_eq(guest_exec(e, "lab", "grep -rli proxy /etc/apt/apt.conf.d /etc/environment /etc/profile.d 2>/dev/null | wc -l")["output"].strip(), "0", "no proxy setting in a file")
assert_contains(guest_exec(e, "lab", "ip route show default")["output"], st["gateway"], "the default route is the gateway")
assert_contains(guest_exec(e, "lab", "cat /etc/resolv.conf; resolvectl status 2>/dev/null; true")["output"], "127.0.0.57", "the resolver is the agent's")

# The host can't be reached other than for the two ports: a hostile look at the gateway.
r = direct_tcp(e, "lab", st["gateway"], 22, timeout = 4)
assert_true(not r.get("connected", False), "the gateway answers on no other port: " + str(r))

# A rule allows the name: the program looks it up and connects, with no proxy anywhere.
r = direct_http(e, "lab", "mirror.example.org", 80, path = "/debian/dists/x")
assert_eq(r["status"], 200, str(r))
assert_eq(r["body"], "origin mirror.example.org GET /debian/dists/x")
seen = origin_requests(mirror)
assert_eq(len(seen), 1)
assert_eq(seen[0]["host"], "mirror.example.org")
m = machine_egress(e, "lab")
assert_true("mirror.example.org" in [l["name"] for l in m["lookups"]], "the lookup is in the machine's ring: " + str(m["lookups"]))
assert_true(m["counters"]["allowed"] >= 1, str(m["counters"]))

# A name no rule covers: the lookup is the first question (R3), and the answer waits for a person; the rule that a person gives
# for the name has no port, so the connection that follows is allowed too.
h = direct_http(e, "lab", "unknown.example.org", 80, wait = False)
q = egress_pending(e, 1)[0]
assert_eq((q["kind"], q["destination"], q["via"], q["port"]), ("dns", "unknown.example.org", "transparent", 0))
assert_eq(origin_requests(unknown), [], "nothing reached the origin while the question waited")
egress_decide(e, q["id"], "allow", "environment")
r = proxy_wait(h)
assert_eq(r["status"], 200, str(r))
assert_eq(r["body"], "origin unknown.example.org GET /")

# A connection to a bare address that no rule covers (the program had the address): accepted and held, then reset when denied.
bare = origin_start(addr = "8.8.50.50", kind = "http")
h = direct_tcp(e, "lab", "8.8.50.50", 80, send = "GET / HTTP/1.0\r\n\r\n", timeout = 60, wait = False)
q = egress_pending(e, 1)[0]
assert_eq((q["kind"], q["address"], q["port"], q["via"]), ("connect", "8.8.50.50", 80, "transparent"))
assert_true(q.get("program") == None, "the host can't see which program: the prompt says so")
sleep(2)
egress_decide(e, q["id"], "deny", "machine")
r = proxy_wait(h)
assert_true(r.get("connected", False), "the connection was accepted and held: " + str(r))
assert_eq(r.get("kind"), "reset", "and reset when denied: " + str(r))
assert_eq(origin_requests(bare), [], "nothing reached the origin")

# What is never reachable is refused at once, with no question (a private address).
r = direct_tcp(e, "lab", "10.0.0.5", 80, timeout = 10)
assert_eq(r.get("kind"), "reset", str(r))
assert_eq([p for p in api_request("GET", "/environments/" + e + "/egress/pending")["json"]["metadata"] if p["state"] == "waiting"], [], "nothing is asked about an address that is never reachable")

# Nobody to ask (the machine's ask is off): refused at once.
env_put([machine("lab", egress = {"isolation": "peers", "ask": False, "allow": [{"host": "mirror.example.org", "ports": [80]}]})], update = env)
r = direct_http(e, "lab", "other.example.org", 80, timeout = 20)
assert_true(r.get("kind") == "resolve" or r.get("kind") == "reset", "refused: " + str(r))
assert_eq(origin_requests(other), [])

# The audit says what happened, and the counters match.
assert_true(len(egress_log(e, "prompt")) >= 2, "the questions are in the log")
assert_true(len(egress_log(e, "deny")) >= 1, "the refusals are in the log")
destroy(e)

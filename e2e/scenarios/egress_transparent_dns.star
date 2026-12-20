describe("The daemon is the only resolver of a machine with the transparent way out (its agent's resolver asks it, and the gateway's DNS answers a program that goes there), whatever server its programs ask: names a rule allows resolve (on the host, A and AAAA, with the answers kept in the machine's ring), a name no rule covers raises a question and the answer waits for a person, a denied name is NXDOMAIN, an address that is never reachable is never given, and types other than the plain ones are refused.")
targets("podman", "host")
requires("egress", "incus")
load("lib/egress.star", "transparent_machine", "egress_ready", "egress_allow", "egress_pending", "egress_decide", "egress_log", "machine_egress")

ok = origin_start(name = "ok.example.org", kind = "http")
newo = origin_start(name = "new.example.org", kind = "http")
bad = origin_start(name = "bad.example.org", kind = "http")
priv = origin_start(name = "rebind.example.org", kind = "http", addr = "10.99.0.77")

env = env_put([transparent_machine("lab", allow = [{"host": "ok.example.org", "ports": [443]}, {"action": "deny", "host": "bad.example.org"}])])
e = env["name"]
up(e)
st = egress_ready(e, "lab")
gw = st["gateway"]
# The machine's resolver is its agent's (127.0.0.57), which asks the daemon for every name outside the environment's zone; the gateway's own DNS still
# answers a program that asks it (below), with the same judgement.
assert_contains(guest_exec(e, "lab", "cat /etc/resolv.conf; resolvectl dns 2>/dev/null; true")["output"], "127.0.0.57", "the machine's resolver is its agent's")

# A rule that lists a port allows the name (the machine asks for a name before it has a port), by any server it asks and any transport.
for server in ["", gw, "8.8.8.8", "1.1.1.1"]:
    for tcp in [False, True]:
        r = direct_dns(e, "lab", "ok.example.org", server = server, tcp = tcp)
        assert_eq(r["rcode"], "NOERROR", "%s %s: %s" % (server, tcp, str(r)))
        assert_eq(r["answers"], [ok["addr"]], "%s %s" % (server, tcp))
r = direct_resolve(e, "lab", "ok.example.org")
assert_eq(r["addresses"], [ok["addr"]], "the system's resolver, as every program uses it: " + str(r))

# The answers are in the machine's ring.
m = machine_egress(e, "lab")
assert_true("ok.example.org" in [l["name"] for l in m["lookups"]], str(m["lookups"]))

# A name that a rule denies is NXDOMAIN, and no question is raised.
r = direct_dns(e, "lab", "bad.example.org")
assert_eq(r["rcode"], "NXDOMAIN", str(r))
assert_true("bad.example.org" not in [l["name"] for l in machine_egress(e, "lab")["lookups"]], "a denied name is not in the ring")

# A name no rule covers: a question about the name, and the answer waits.
h = direct_dns(e, "lab", "new.example.org", wait = False)
q = egress_pending(e, 1)[0]
assert_eq((q["kind"], q["destination"], q["port"], q["via"]), ("dns", "new.example.org", 0, "transparent"))
assert_true(len(q["suggestions"]) > 0)
for s in q["suggestions"]:
    assert_eq(s["ports"], [], "a lookup has no port to offer: " + str(s))
sleep(3)
egress_decide(e, q["id"], "allow", "machine")
r = proxy_wait(h)
assert_eq((r["rcode"], r["answers"]), ("NOERROR", [newo["addr"]]), str(r))

# ... and denied: NXDOMAIN.
extra = origin_start(name = "denyme.example.org", kind = "http")
h = direct_dns(e, "lab", "denyme.example.org", wait = False)
q = egress_pending(e, 1)[0]
egress_decide(e, q["id"], "deny", "machine")
r = proxy_wait(h)
assert_eq(r["rcode"], "NXDOMAIN", str(r))
assert_eq(origin_requests(extra), [])

# An answer is never an address that can't be reached: the name that resolves to one is NXDOMAIN, however it is allowed.
egress_allow(e, "rebind.example.org")
r = direct_dns(e, "lab", "rebind.example.org")
assert_eq(r["rcode"], "NXDOMAIN", "the machine does not learn an address that is never reachable: " + str(r))

# Only the plain types: nothing is carried by a TXT, an MX or an ANY, and names of a local network mean nothing.
for t in ["TXT", "MX", "ANY", "NS", "PTR"]:
    r = direct_dns(e, "lab", "ok.example.org", qtype = t)
    assert_eq(r["rcode"], "REFUSED", t + ": " + str(r))
r = direct_dns(e, "lab", "ok.example.org", qtype = "HTTPS")
assert_eq((r["rcode"], r["answers"]), ("NOERROR", []))
for name in ["intranet", "printer.local", "x.internal"]:
    r = direct_dns(e, "lab", name)
    assert_eq(r["rcode"], "NXDOMAIN", name + ": " + str(r))

# The lookups are in the log (the questions and the refusals).
assert_true(len(egress_log(e, "prompt")) >= 2)
destroy(e)

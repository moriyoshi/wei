describe("A name outside the zone is the daemon's to judge, whatever way out the isolated machine has: its agent's resolver sends the question over the channel it keeps to the daemon, which applies the egress rules as the transparent way out's own DNS does. An isolated machine with the proxy resolves an allowed name and gets NXDOMAIN for a denied one, with an extended error that says why; an unknown name is a question to a person, and the lookup waits for the answer; a machine with no way out gets NXDOMAIN and the log names the name; types the daemon does not carry are refused and logged; and the agent keeps no answers.")
targets("fake", "podman")
requires("egress")
load("lib/egress.star", "resolver_machine", "resolver_ready", "zone_of", "machine_egress", "egress_pending", "egress_decide", "egress_log", "egress_allow")

ok = origin_start(name = "ok.example.org", kind = "http")
new = origin_start(name = "new.example.org", kind = "http")
nope = origin_start(name = "denyme.example.org", kind = "http")
late = origin_start(name = "late.example.org", kind = "http")
env = env_put([
    resolver_machine("web", via = "proxy", allow = [
        {"host": "ok.example.org", "ports": [443]},
        {"host": "denyme.example.org", "action": "deny"},
    ]),
    resolver_machine("none"),
])
e = env["name"]
up(e)
resolver_ready(e, "web")
resolver_ready(e, "none")

# An allowed name resolves, whatever the transport; a rule that lists a port allows the lookup.
for tcp in [False, True]:
    r = resolver_dns(e, "web", "ok.example.org", tcp = tcp, edns = True)
    assert_eq((r["rcode"], r["answers"]), ("NOERROR", [ok["addr"]]), "tcp=%s: %s" % (tcp, str(r)))
    assert_true(r["ttls"][0] <= 60, "the agent's TTL is short: " + str(r))
assert_eq(resolver_dns(e, "web", "ok.example.org", qtype = "HTTPS")["rcode"], "NOERROR")

# A denied name is NXDOMAIN, and the extended error carries the daemon's reason.
r = resolver_dns(e, "web", "denyme.example.org", edns = True)
assert_eq((r["rcode"], r["answers"]), ("NXDOMAIN", []), str(r))
assert_eq([x["code"] for x in r["ede"]], [15], str(r))
assert_true(r["ede"][0]["text"].startswith("wei:"), str(r))

# A name that is not looked up is NXDOMAIN at the agent, without a question to the daemon.
for name in ["intranet", "_dmarc.example.org"]:
    assert_eq(resolver_dns(e, "web", name)["rcode"], "NXDOMAIN", name)

# A type the daemon does not carry: refused, and the log has the name.
r = resolver_dns(e, "web", "ok.example.org", qtype = "TXT", edns = True)
assert_eq(r["rcode"], "REFUSED", str(r))
assert_eq([x["code"] for x in r["ede"]], [18], str(r))

# A name no rule covers is a question to a person, and the lookup waits for the answer.
h = resolver_dns(e, "web", "new.example.org", wait = False, timeout = 60)
q = egress_pending(e, 1)[0]
assert_eq((q["kind"], q["destination"], q["port"], q["machines"]), ("dns", "new.example.org", 0, ["web"]), str(q))
# A program that asks again does not raise a second question (the agent joins the lookup that waits).
h2 = resolver_dns(e, "web", "new.example.org", wait = False, timeout = 60)
sleep(2)
assert_eq(len([p for p in egress_pending(e, 1) if p["destination"] == "new.example.org"]), 1, "one question for the name")
egress_decide(e, q["id"], "allow", "machine")
for x in [h, h2]:
    r = proxy_wait(x)
    assert_eq((r["rcode"], r["answers"]), ("NOERROR", [new["addr"]]), str(r))
# The agent keeps no answers: a rule that is gone is felt by the next lookup.
rules = api_request("GET", "/environments/" + e + "/egress/rules")["json"]["metadata"]
mine = [x for x in rules if x["host"] == "new.example.org"]
assert_eq(len(mine), 1, str(rules))
api_request("DELETE", "/environments/" + e + "/egress/rules/" + mine[0]["id"])
sleep(1)
h = resolver_dns(e, "web", "new.example.org", wait = False, timeout = 60)
q = egress_pending(e, 1)[0]
egress_decide(e, q["id"], "deny", "machine")
assert_eq(proxy_wait(h)["rcode"], "NXDOMAIN", "the denial is the next lookup's answer")

# A machine with no way out: NXDOMAIN at once, the reason in the extended error, and a line in the log that names the name.
r = resolver_dns(e, "none", "ok.example.org", edns = True)
assert_eq((r["rcode"], r["answers"]), ("NXDOMAIN", []), str(r))
assert_eq([x["code"] for x in r["ede"]], [15], str(r))
assert_contains(r["ede"][0]["text"], "no way out", str(r))

def names_in_the_log():
    lines = egress_log(e, "refuse")
    mine = [x for x in lines if x["machine"] == "none" and x.get("destination") == "ok.example.org"]
    assert_true(len(mine) > 0, "no line of the log names the name: " + str(lines))
    deny = [x for x in egress_log(e, "deny") + egress_log(e, "refuse") if x["machine"] == "web" and x.get("destination") == "denyme.example.org"]
    assert_true(len(deny) > 0, "the denial is not in the log: " + str(deny))
    typ = [x for x in egress_log(e, "refuse") if x["machine"] == "web" and "TXT" in x.get("detail", "")]
    assert_true(len(typ) > 0, "the type that was refused is not in the log")
retry(names_in_the_log, timeout = 30, every = 1)

# The counters: what the agent sent, and what it answered itself.
def counted():
    c = machine_egress(e, "web")["resolver"]["counters"]
    assert_true(c["forwarded"] >= 5 and c["held"] >= 1, str(c))
    assert_eq(c["daemon_away"], 0, str(c))
retry(counted, timeout = 90, every = 2)
assert_eq(machine_egress(e, "web")["resolver"]["state"], "ok")
destroy(e)

describe("The guest agent of every machine answers the names of its environment's zone itself, on 127.0.0.57, from records the daemon pushes: an isolated machine (peers, with no way out or with the proxy) resolves its peers by `<machine>.<zone>` and by any name under it, a machine that is not isolated resolves the machines that are not isolated, no machine learns of one on another network or in another environment, a name outside the zone is the daemon's to judge (a machine with no way out gets NXDOMAIN with an extended error that says why, and the others are asked of the daemon: egress_resolver_outward), and types the resolver does not carry are refused. The state, the generation and the counters are in the machine's egress view.")
targets("fake", "podman")
requires("egress")
load("lib/egress.star", "resolver_machine", "resolver_ready", "zone_of", "machine_egress")

env = env_put([
    resolver_machine("web"),
    resolver_machine("db", via = "proxy", allow = [{"host": "mirror.example.org", "ports": [80]}]),
    resolver_machine("solo", isolation = "alone"),
    resolver_machine("plain", isolation = "none"),
    resolver_machine("plain2", isolation = "none"),
])
e = env["name"]
zone = zone_of(e)
up(e)

web = resolver_ready(e, "web")
db = resolver_ready(e, "db")
solo = resolver_ready(e, "solo")
assert_eq((web["mode"], db["mode"], solo["mode"]), ("all", "all", "all"))
assert_eq(web["verified"], True, str(web))
def two_records():
    w = resolver_ready(e, "web")
    assert_true(w["generation"] > 0 and w.get("records", 0) == 2, "web knows its own name and db's: " + str(w))
    return w
web = retry(two_records, timeout = 60, every = 1)
assert_eq(solo.get("records", 0), 0, "an alone machine has no address to give: " + str(solo))
# A machine that is not isolated has its own DNS for every other name: the zone is the resolver's, through a file systemd-resolved reads
# (258 or later) or lines of /etc/hosts.
plain = resolver_ready(e, "plain", states = ["ok", "fallback"])
assert_eq(plain["mode"], "zone")

def address(name):
    def check():
        a = machine_egress(e, name).get("address", "")
        assert_true(a != "", name + " has no address in the egress view yet")
        return a
    return retry(check, timeout = 60, every = 1)
addr_db = address("db")
addr_web = address("web")
assert_true(addr_db != "" and addr_web != "" and addr_db != addr_web, "the peers have addresses: %s %s" % (addr_web, addr_db))

# The zone: a machine's own name, and any name under it, whatever the transport (the agent's resolver itself is asked: see resolver_dns).
for tcp in [False, True]:
    for name in ["db." + zone, "DB." + zone.upper(), "x.y.db." + zone]:
        r = resolver_dns(e, "web", name, tcp = tcp)
        assert_eq((r["rcode"], r["answers"]), ("NOERROR", [addr_db]), "%s tcp=%s: %s" % (name, tcp, str(r)))
        assert_true(r["authoritative"] and r["ttls"][0] <= 60, str(r))
assert_eq(resolver_dns(e, "db", "web." + zone)["answers"], [addr_web], "the proxy machine resolves its peer too")
assert_eq(resolver_dns(e, "web", "web." + zone)["answers"], [addr_web], "and a machine its own name")
# IPv6 is a type the name has no address of: it exists.
r = resolver_dns(e, "web", "db." + zone, qtype = "AAAA")
assert_eq((r["rcode"], r["answers"]), ("NOERROR", []), str(r))
# The zone's start of authority carries the generation of the records.
soa = resolver_dns(e, "web", zone, qtype = "SOA")
assert_eq(soa["rcode"], "NOERROR", str(soa))
assert_eq(soa["serial"], machine_egress(e, "web")["resolver"]["generation"] & 0xffffffff, str(soa))

# The reverse name of a peer's address is answered from the records too (sshd logs by name), over either transport, and never goes to the daemon: the
# machine's own name, not an alias. An address that is no machine's is a name outside the zone: the daemon carries no PTR and says so (REFUSED, and the log has the type).
def reverse(a):
    return ".".join(reversed(a.split("."))) + ".in-addr.arpa"
for tcp in [False, True]:
    r = resolver_dns(e, "web", reverse(addr_db), qtype = "PTR", tcp = tcp)
    assert_eq((r["rcode"], r["answers"]), ("NOERROR", ["db." + zone]), "tcp=%s: %s" % (tcp, str(r)))
    assert_true(r["authoritative"] and r["ttls"][0] <= 60, str(r))
assert_eq(resolver_dns(e, "db", reverse(addr_web), qtype = "PTR")["answers"], ["web." + zone], "the proxy machine too")
assert_eq(resolver_dns(e, "web", reverse(addr_db))["answers"], [], "the same name has no address of type A")
r = resolver_dns(e, "web", "99.99.99.99.in-addr.arpa", qtype = "PTR")
assert_eq((r["rcode"], r["answers"]), ("REFUSED", []), str(r))

# What is no machine of the environment, what is on another network, and another environment's zone, do not exist.
for name in ["nobody." + zone, "plain." + zone, "db.other-env.wei.internal", "db.wei.internal"]:
    r = resolver_dns(e, "web", name)
    assert_eq((r["rcode"], r["answers"]), ("NXDOMAIN", []), name + ": " + str(r))
assert_eq(resolver_dns(e, "solo", "web." + zone)["rcode"], "NXDOMAIN", "an alone machine has no peers")
assert_eq(resolver_dns(e, "solo", "solo." + zone)["rcode"], "NXDOMAIN", "a machine with no address has no name to give, its own included")
# Machines that are not isolated know each other and not the isolated ones.
assert_true(len(resolver_dns(e, "plain", "plain2." + zone)["answers"]) <= 1)
assert_eq(resolver_dns(e, "plain", "web." + zone)["rcode"], "NXDOMAIN", "a machine that is not isolated is not told of the isolated network")

# A name outside the zone: a machine with no way out is told so (NXDOMAIN, and the extended error says why), at once. The names of a machine with the proxy are
# the daemon's to judge (egress_resolver_outward).
r = resolver_dns(e, "web", "example.org", edns = True)
assert_eq((r["rcode"], r["answers"]), ("NXDOMAIN", []), str(r))
assert_eq([x["code"] for x in r["ede"]], [15], str(r))
assert_contains(r["ede"][0]["text"], "no way out", "the reason is the machine's isolation: " + str(r))
for qt in ["AAAA", "HTTPS"]:
    assert_eq(resolver_dns(e, "web", "example.org", qtype = qt)["rcode"], "NXDOMAIN", qt)

# Types it does not carry: refused (the zone does not hold a TXT or an MX); a TXT of a zone name exists and is empty.
for qt in ["MX", "NS", "ANY"]:
    assert_eq(resolver_dns(e, "web", "db." + zone, qtype = qt)["rcode"], "REFUSED", qt)
r = resolver_dns(e, "web", "db." + zone, qtype = "TXT")
assert_eq((r["rcode"], r["answers"]), ("NOERROR", []), str(r))

# The agent counts, and the daemon shows it.
def counted():
    c = machine_egress(e, "web")["resolver"]["counters"]
    assert_true(c["zone_answered"] >= 8 and c["outward"] >= 3 and c["refused_type"] >= 3 and c["forwarded"] >= 3, str(c))
    assert_eq(c["foreign_source"], 0)
    assert_eq(c["ptr_answered"], 3, "the reverse names the agent answered itself, and not the unknown one: " + str(c))
    assert_eq(c["displaced"], 0, str(c))
retry(counted, timeout = 90, every = 2)   # the daemon asks an ok resolver every 60 s (resolverQuietFactor): the counters it shows can be that old

# What it refused goes to the log, once a minute, with its count.
def logged():
    ents = [x for x in api_request("GET", "/environments/" + e + "/egress/log")["json"]["metadata"]["entries"] if x["kind"] == "refuse"]
    assert_true(len([x for x in ents if x["machine"] == "web"]) > 0, "no refusal of web's names in the log: " + str(ents))
retry(logged, timeout = 150, every = 5)
destroy(e)
